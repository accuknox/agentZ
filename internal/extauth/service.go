package extauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
	statuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	health "google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/oauth"
	baoclient "github.com/accuknox/agentz/internal/openbao"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/scope"
	mcpconnwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/mcpconn"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// DefaultListenAddr is the default gRPC listen address for ext-auth.
	DefaultListenAddr = ":18081"
	// DefaultNamespace is the default namespace for authorized resources.
	DefaultNamespace = "default"
	// DefaultMCPProbeInterval bounds how often MCP health is refreshed.
	DefaultMCPProbeInterval = time.Minute * 2
	// DefaultMCPProbeTimeout bounds one end-to-end MCP probe.
	DefaultMCPProbeTimeout = 15 * time.Second

	sessionHeaderName             = "x-opencode-session-id"
	contextNamespaceKey           = "agentz.namespace"
	contextSandboxKey             = "agentz.sandbox"
	contextConnectionKey          = "agentz.mcp_connection"
	contextConnectionNamespaceKey = "agentz.mcp_connection_namespace"
	contextConnectionUIDKey       = "agentz.mcp_connection_uid"
	contextProviderKey            = "agentz.inference_provider"
	contextPoolKey                = "agentz.inference_pool"
	kubeRequestTimeout            = 5 * time.Second
	grpcShutdownTimeout           = 15 * time.Second
	httpClientTimeout             = 15 * time.Second
	probeQueueName                = "extauth-mcp-probe"
	// AgentGateway abandons an ext_authz call after 2s and fails closed with a
	// 403 that clients treat as a permanent auth failure. Deciding first lets a
	// slow dependency surface as a retryable 503 instead.
	checkBudget = 1500 * time.Millisecond
)

var (
	errCredentialPending     = errors.New("credential pending")
	errCredentialUnavailable = errors.New("credential unavailable")
)

// Config describes how to start the ext-auth gRPC service.
type Config struct {
	Addr                    string
	Namespace               string
	OpenBaoAddr             string
	OpenBaoSecretMountPath  string
	OpenBaoK8sAuthRole      string
	OpenBaoK8sAuthMountPath string
	OpenBaoK8sAuthTokenPath string
	DelegationEnabled       bool
	Destinations            networkpolicy.Destinations
}

// Serve starts the Envoy-compatible ext-auth gRPC service.
func Serve(ctx context.Context, cfg Config) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if strings.TrimSpace(cfg.OpenBaoAddr) == "" {
		return errors.New("openbao addr is required")
	}
	if strings.TrimSpace(cfg.OpenBaoSecretMountPath) == "" {
		return errors.New("openbao secret mount path is required")
	}
	if strings.TrimSpace(cfg.OpenBaoK8sAuthRole) == "" {
		return errors.New("openbao k8s auth role is required")
	}

	addr := strings.TrimSpace(cfg.Addr)
	if addr == "" {
		addr = DefaultListenAddr
	}

	namespace := strings.TrimSpace(cfg.Namespace)
	if namespace == "" {
		namespace = DefaultNamespace
	}
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		return fmt.Errorf("add core scheme: %w", err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		return fmt.Errorf("add agentz scheme: %w", err)
	}

	kubeCfg, err := ctrlconfig.GetConfig()
	if err != nil {
		return fmt.Errorf("load kube config: %w", err)
	}

	direct, err := ctrlclient.New(kubeCfg, ctrlclient.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("create scope reader: %w", err)
	}
	org, err := scope.Namespace(ctx, direct, namespace, agentzv1alpha1.ResourceScopeOrganisation)
	if err != nil {
		return fmt.Errorf("resolve ext auth scope: %w", err)
	}
	named := func(name string) ctrlcache.ByObject {
		return ctrlcache.ByObject{Field: fields.OneTermEqualSelector("metadata.name", name)}
	}
	objects := map[ctrlclient.Object]ctrlcache.ByObject{
		&corev1.Namespace{}:                   named(namespace),
		&agentzv1alpha1.Tenant{}:              named(org),
		&agentzv1alpha1.Sandbox{}:             {},
		&agentzv1alpha1.InferenceProvider{}:   {},
		&agentzv1alpha1.InferencePool{}:       {},
		&agentzv1alpha1.MCPConnection{}:       {},
		&agentzv1alpha1.GuardrailConnection{}: {},
		&agentzv1alpha1.GuardrailPolicy{}:     {},
	}
	if namespace != org {
		objects[&agentzv1alpha1.Workspace{}] = named(namespace)
	}
	kubeCache, err := ctrlcache.New(kubeCfg, ctrlcache.Options{
		Scheme:                      scheme,
		ReaderFailOnMissingInformer: true,
		DefaultNamespaces:           map[string]ctrlcache.Config{namespace: {}},
		ByObject:                    objects,
	})
	if err != nil {
		return fmt.Errorf("create ext auth cache: %w", err)
	}
	for obj := range objects {
		if _, err := kubeCache.GetInformer(ctx, obj); err != nil {
			return fmt.Errorf("watch %T: %w", obj, err)
		}
	}
	kubeClient, err := ctrlclient.New(kubeCfg, ctrlclient.Options{
		Scheme: scheme,
		Cache: &ctrlclient.CacheOptions{
			Reader: scopeReader{
				Reader:    kubeCache,
				direct:    direct,
				namespace: namespace,
				org:       org,
			},
			DisableFor: []ctrlclient.Object{&corev1.Secret{}, &corev1.ConfigMap{}},
		},
	})
	if err != nil {
		return fmt.Errorf("create cached ext auth client: %w", err)
	}

	baoClient, err := baoclient.NewClient(
		ctx, cfg.OpenBaoAddr, cfg.OpenBaoK8sAuthRole, cfg.OpenBaoK8sAuthMountPath, cfg.OpenBaoK8sAuthTokenPath,
	)
	if err != nil {
		return err
	}

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen ext auth grpc %s: %w", addr, err)
	}
	defer lis.Close()
	mcpAddr := fmt.Sprintf(":%d", mcp.ExtAuthMCPPort)
	mcpListener, err := net.Listen("tcp", mcpAddr)
	if err != nil {
		return fmt.Errorf("listen ext auth mcp %s: %w", mcpAddr, err)
	}
	defer mcpListener.Close()

	svc := &Service{
		namespace:     namespace,
		probeInterval: DefaultMCPProbeInterval,
		probeTimeout:  DefaultMCPProbeTimeout,
		kube:          kubeClient,
		liveReader:    direct,
		kv:            baoClient.KVv2(cfg.OpenBaoSecretMountPath),
		http:          oauth.NewHTTPClient(cfg.Destinations),
		probeQueue:    workqueue.NewTypedWithConfig(workqueue.TypedQueueConfig[string]{Name: probeQueueName}),
		probeTimes:    map[string]time.Time{},
		destinations:  cfg.Destinations,
	}

	discovery, err := svc.watchDiscovery(ctx, kubeCache)
	if err != nil {
		return err
	}
	mcpInformer, err := kubeCache.GetInformer(ctx, &agentzv1alpha1.MCPConnection{})
	if err != nil {
		return err
	}

	_, err = mcpInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			if conn, ok := obj.(*agentzv1alpha1.MCPConnection); ok {
				svc.probeQueue.Add(conn.Name)
			}
		},
		UpdateFunc: func(oldObj, newObj any) {
			oldConn, oldOK := oldObj.(*agentzv1alpha1.MCPConnection)
			newConn, newOK := newObj.(*agentzv1alpha1.MCPConnection)
			if !oldOK || !newOK {
				return
			}
			activated := configuration.Staged(oldConn) && !configuration.Staged(newConn)
			if activated || oldConn.Generation != newConn.Generation {
				svc.probeQueue.Add(newConn.Name)
			}
		},
		DeleteFunc: func(obj any) {
			conn, ok := obj.(*agentzv1alpha1.MCPConnection)
			if !ok {
				tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
				if !ok {
					return
				}
				conn, ok = tombstone.Obj.(*agentzv1alpha1.MCPConnection)
				if !ok {
					return
				}
			}
			svc.probeTimesMu.Lock()
			delete(svc.probeTimes, conn.Name)
			svc.probeTimesMu.Unlock()
		},
	})
	if err != nil {
		return fmt.Errorf("subscribe to MCP connections: %w", err)
	}
	go func() {
		if err := kubeCache.Start(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "ext auth cache stopped", "error", err)
		}
		cancel()
	}()
	syncCtx, cancelSync := context.WithTimeout(ctx, 2*time.Minute)
	synced := kubeCache.WaitForCacheSync(syncCtx)
	cancelSync()
	if !synced || ctx.Err() != nil {
		return errors.New("sync ext auth cache")
	}

	// agentgateway forwards bodies of up to 32Mi as lossy UTF-8, which turns
	// each invalid byte of an upload into three.
	maxCheck := grpc.MaxRecvMsgSize(3*32<<20 + 2<<20)
	var delegatedServer *grpc.Server
	var delegatedListener net.Listener
	if cfg.DelegationEnabled {
		delegatedListener, err = net.Listen("tcp", ":18084")
		if err != nil {
			return err
		}
		defer delegatedListener.Close()
		delegatedServer = grpc.NewServer()
		authv3.RegisterAuthorizationServer(delegatedServer, &delegationServer{Service: svc})
	}
	srv := grpc.NewServer(maxCheck)
	authv3.RegisterAuthorizationServer(srv, svc)

	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(srv, healthSrv)
	healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	mcpHelper := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "agentz-extauth", Version: "v0.0.1"}, nil)
	mcpHandler := mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server {
			return mcpHelper
		},
		&mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
	)
	mcpServer := &http.Server{
		Addr:              mcpAddr,
		Handler:           mcpHandler,
		ReadHeaderTimeout: httpClientTimeout,
	}

	var bg sync.WaitGroup
	serverGroup, serverCtx := errgroup.WithContext(ctx)
	if delegatedServer != nil {
		serverGroup.Go(func() error { return delegatedServer.Serve(delegatedListener) })
	}
	serverGroup.Go(func() error {
		slog.InfoContext(serverCtx, "starting ext auth service", slog.String("addr", addr), slog.String("namespace", namespace))
		err := srv.Serve(lis)
		if err == nil || errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return fmt.Errorf("serve ext auth grpc: %w", err)
	})
	serverGroup.Go(func() error {
		slog.InfoContext(serverCtx, "starting internal mcp helper", slog.String("addr", mcpAddr), slog.String("namespace", namespace))
		err := mcpServer.Serve(mcpListener)
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve ext auth mcp helper: %w", err)
	})
	// One hanging provider must not make the others look unavailable. The queue
	// never gives the same provider to two workers.
	for range 4 {
		bg.Go(func() { svc.runDiscovery(ctx, discovery) })
	}
	bg.Go(func() {
		svc.runMCPProbes(ctx)
	})
	bg.Go(func() {
		svc.runProbeQueue(ctx)
	})

	// Stop sibling listeners before waiting for Serve calls to finish.
	<-serverCtx.Done()
	cancel()
	healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
	svc.probeQueue.ShutDown()
	discovery.ShutDown()
	if delegatedServer != nil {
		delegatedServer.Stop()
	}
	shutdownCtx, stopShutdown := context.WithTimeout(context.WithoutCancel(ctx), grpcShutdownTimeout)
	defer stopShutdown()
	doneCh := make(chan struct{})
	go func() {
		srv.GracefulStop()
		close(doneCh)
	}()
	select {
	case <-doneCh:
	case <-shutdownCtx.Done():
		srv.Stop()
	}
	shutdownErr := mcpServer.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		shutdownErr = errors.Join(shutdownErr, mcpServer.Close())
	}
	bg.Wait()
	return errors.Join(serverGroup.Wait(), shutdownErr)
}

// Service implements Envoy ext_authz for workload authorization and credential injection.
type Service struct {
	authv3.UnimplementedAuthorizationServer

	namespace     string
	probeInterval time.Duration
	probeTimeout  time.Duration
	kube          ctrlclient.Client
	liveReader    ctrlclient.Reader
	kv            *baoapi.KVv2
	http          *http.Client
	oauthRefresh  singleflight.Group
	destinations  networkpolicy.Destinations

	probeQueue   workqueue.TypedInterface[string]
	probeTimes   map[string]time.Time
	probeTimesMu sync.Mutex
}

var _ authv3.AuthorizationServer = (*Service)(nil)

func (s *Service) mcpCredentials(ctx context.Context, connection *agentzv1alpha1.MCPConnection) (*authv3.OkHttpResponse, error) {
	var injection injectedRequest
	if connection.Spec.Auth != nil {
		var err error
		injection, err = s.resolveInjectedRequest(ctx, connection, &requestAttrs{})
		if err != nil {
			return nil, err
		}
	}
	headers := make([]*corev3.HeaderValueOption, 0, len(connection.Spec.Endpoint.Headers)+len(injection.headers))
	for name, value := range connection.Spec.Endpoint.Headers {
		headers = append(headers, overwriteHeader(name, value))
	}
	headers = append(headers, injection.headers...)
	return &authv3.OkHttpResponse{
		Headers: headers,
		HeadersToRemove: append(
			injection.headersToRemove,
			"authorization",
			"cookie",
			"api-key",
			"x-api-key",
			"openai-organization",
			"openai-project",
			"chatgpt-account-id",
		),
		QueryParametersToSet: injection.queryParameters,
	}, nil
}

// clientCredentialHeaders are agent-supplied placeholders that must not reach
// an upstream, where they would compete with the injected credential.
var clientCredentialHeaders = []string{
	"authorization",
	"cookie",
	"api-key",
	"x-api-key",
	"x-goog-api-key",
	"openai-organization",
	"openai-project",
	"chatgpt-account-id",
}

func (s *Service) inferenceCredentials(ctx context.Context, provider *agentzv1alpha1.InferenceProvider) (*authv3.OkHttpResponse, error) {
	response := &authv3.OkHttpResponse{HeadersToRemove: slices.Clone(clientCredentialHeaders)}
	if !provider.Spec.Kind.IsSubscription() {
		return response, nil
	}
	record, _, err := inference.ResolveSubscription(ctx, s.authorityReader(), s.http, s.kv, provider)
	if err != nil {
		return nil, err
	}
	response.Headers = []*corev3.HeaderValueOption{
		overwriteHeader("authorization", "Bearer "+record.Token.AccessToken),
	}
	if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindOpenAICodex {
		response.Headers = append(response.Headers, overwriteHeader("chatgpt-account-id", record.AccountID))
	}
	return response, nil
}

// Check authorizes one gateway request and supplies upstream credentials.
func (s *Service) Check(ctx context.Context, req *authv3.CheckRequest) (*authv3.CheckResponse, error) {
	if req.GetAttributes().GetContextExtensions()["agentz.operation"] != "" {
		return denyDecision(
			codes.PermissionDenied,
			typev3.StatusCode_Forbidden,
			"delegation requires the private authorization listener",
			"delegation_listener",
			slog.LevelWarn,
		).response, nil
	}
	evaluateCtx, cancel := context.WithTimeout(ctx, checkBudget)
	defer cancel()
	decision, attrs := s.evaluate(evaluateCtx, req)

	logAttrs := []slog.Attr{
		slog.String("namespace", attrs.namespace),
		slog.String("sandbox_namespace", attrs.sandboxNamespace),
		slog.String("sandbox", attrs.sandbox),
		slog.String("connection", attrs.connection),
		slog.String("source_ip", attrs.sourceIP),
		slog.String("session_id", attrs.sessionID),
		slog.String("outcome", decision.outcome),
		slog.String("reason", decision.reason),
		slog.Bool("refresh_attempted", attrs.refresh.attempted),
		slog.Bool("refresh_succeeded", attrs.refresh.succeeded),
	}

	slog.LogAttrs(ctx, decision.level, "ext auth request completed", logAttrs...)
	return decision.response, nil
}

type requestAttrs struct {
	namespace           string
	sandboxNamespace    string
	sandbox             string
	connection          string
	connectionNamespace string
	connectionUID       string
	provider            string
	pool                string
	sourceIP            string
	sessionID           string
	refresh             refreshStatus
}

type checkDecision struct {
	response *authv3.CheckResponse
	outcome  string
	reason   string
	level    slog.Level
}

func (s *Service) evaluate(ctx context.Context, req *authv3.CheckRequest) (checkDecision, requestAttrs) {
	attrs := requestAttrs{namespace: s.namespace}

	checkAttrs := req.GetAttributes()
	if checkAttrs == nil {
		return denyDecision(
			codes.InvalidArgument,
			typev3.StatusCode_BadRequest,
			"invalid ext auth request",
			"missing_attributes",
			slog.LevelWarn,
		), attrs
	}
	if checkAttrs.GetContextExtensions()["agentz.guardrail_revision"] != "" {
		return s.evaluateGuardrailRevision(ctx, checkAttrs, attrs)
	}
	providerName := strings.TrimSpace(checkAttrs.GetContextExtensions()[contextProviderKey])
	if providerName != "" {
		attrs.provider = providerName
		attrs.pool = strings.TrimSpace(checkAttrs.GetContextExtensions()[contextPoolKey])
		return s.evaluateInference(ctx, checkAttrs, attrs)
	}

	connName := strings.TrimSpace(checkAttrs.GetContextExtensions()[contextConnectionKey])
	if connName == "" {
		return denyDecision(
			codes.Unavailable,
			typev3.StatusCode_ServiceUnavailable,
			"mcp connection context is missing",
			"missing_connection_context",
			slog.LevelError,
		), attrs
	}
	attrs.connection = connName
	attrs.connectionNamespace = strings.TrimSpace(checkAttrs.GetContextExtensions()[contextConnectionNamespaceKey])
	if attrs.connectionNamespace == "" {
		return denyDecision(
			codes.Unavailable,
			typev3.StatusCode_ServiceUnavailable,
			"mcp connection namespace context is missing",
			"missing_connection_namespace_context",
			slog.LevelError,
		), attrs
	}

	attrs.connectionUID = checkAttrs.GetContextExtensions()[contextConnectionUIDKey]

	sandboxName := strings.TrimSpace(checkAttrs.GetContextExtensions()[contextSandboxKey])
	if sandboxName == "" {
		return denyDecision(
			codes.Unavailable,
			typev3.StatusCode_ServiceUnavailable,
			"mcp sandbox context is missing",
			"missing_sandbox_context",
			slog.LevelError,
		), attrs
	}
	attrs.sandbox = sandboxName

	if ns := strings.TrimSpace(checkAttrs.GetContextExtensions()[contextNamespaceKey]); ns != "" {
		attrs.namespace = ns
	}

	httpReq := checkAttrs.GetRequest().GetHttp()
	if httpReq == nil {
		return denyDecision(
			codes.InvalidArgument,
			typev3.StatusCode_BadRequest,
			"invalid ext auth request",
			"missing_http_request",
			slog.LevelWarn,
		), attrs
	}

	sessionID := strings.TrimSpace(httpReq.GetHeaders()[sessionHeaderName])
	attrs.sessionID = sessionID

	sourceIP, err := peerAddress(checkAttrs.GetSource())
	if err != nil {
		return denyDecision(
			codes.PermissionDenied,
			typev3.StatusCode_Forbidden,
			"request source is not allowed",
			"missing_source_ip",
			slog.LevelWarn,
		), attrs
	}
	attrs.sourceIP = sourceIP

	conn, err := s.authorizeMCPTarget(ctx, attrs.namespace, sandboxName, attrs.connectionNamespace, connName)
	if err == nil && (string(conn.UID) != attrs.connectionUID || !configuration.Live(conn)) {
		// The route may still lead to the server of an earlier connection with
		// this name, which must not receive the current credential.
		err = fmt.Errorf("mcp connection %q was replaced: %w", connName, errCredentialUnavailable)
	}
	if err != nil {
		if errors.Is(err, errCredentialUnavailable) {
			return denyDecision(
				codes.Unavailable,
				typev3.StatusCode_ServiceUnavailable,
				"mcp connection is unavailable",
				"authorization_lookup_failed",
				slog.LevelError,
			), attrs
		}
		return denyDecision(
			codes.PermissionDenied,
			typev3.StatusCode_Forbidden,
			"request is not allowed for this mcp connection",
			"target_not_authorized",
			slog.LevelWarn,
		), attrs
	}

	injection, err := s.resolveInjectedRequest(ctx, conn, &attrs)
	if err != nil {
		return denyDecision(
			codes.Unavailable,
			typev3.StatusCode_ServiceUnavailable,
			"mcp connection is unavailable",
			"credential_resolution_failed",
			slog.LevelError,
		), attrs
	}

	return allowDecision(injection), attrs
}

func (s *Service) authorizeMCPTarget(ctx context.Context, sandboxNamespace, sandboxName, connectionNamespace, connectionName string) (*agentzv1alpha1.MCPConnection, error) {
	// Cilium admits only controller-selected Agent pods on the exact Sandbox
	// route. Its L7 proxy then SNATs the connection, so authorization binds the
	// controller-owned backend context to the Sandbox's resolved connection.
	targetCtx, cancel := context.WithTimeout(ctx, kubeRequestTimeout)
	defer cancel()

	sandbox := &agentzv1alpha1.Sandbox{}
	sandboxKey := ctrlclient.ObjectKey{Namespace: sandboxNamespace, Name: sandboxName}
	if err := s.authorityReader().Get(targetCtx, sandboxKey, sandbox); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("sandbox %q does not exist", sandboxName)
		}
		return nil, fmt.Errorf("get sandbox %q: %w: %w", sandboxName, err, errCredentialUnavailable)
	}

	reader := scope.Snapshot(s.authorityReader())
	var scopeErr error
	for _, ref := range sandbox.Spec.MCPConnectionRefs {
		if ref.Name != connectionName {
			continue
		}
		ns, err := scope.SelectedNamespace(targetCtx, reader, sandbox.Namespace, scope.Selection{
			Scope: ref.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindMCPConnection,
			Name:  ref.Name,
		})
		if err != nil {
			// a same-named reference in the other scope may still match.
			scopeErr = err
			continue
		}
		if ns != connectionNamespace {
			continue
		}
		conn := &agentzv1alpha1.MCPConnection{}
		key := ctrlclient.ObjectKey{Namespace: ns, Name: ref.Name}
		if err := reader.Get(targetCtx, key, conn); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("mcp connection %q does not exist", ref.Name)
			}
			return nil, fmt.Errorf("get mcp connection %q: %w: %w", ref.Name, err, errCredentialUnavailable)
		}
		return conn, nil
	}
	if scopeErr != nil {
		return nil, fmt.Errorf("resolve mcp connection %q scope: %w: %w", connectionName, scopeErr, errCredentialUnavailable)
	}
	return nil, fmt.Errorf("sandbox %q does not include mcp connection %q", sandboxName, connectionName)
}

type injectedRequest struct {
	headers         []*corev3.HeaderValueOption
	headersToRemove []string
	queryParameters []*corev3.QueryParameter
}

func (s *Service) resolveInjectedRequest(ctx context.Context, conn *agentzv1alpha1.MCPConnection, attrs *requestAttrs) (injectedRequest, error) {
	conn = conn.DeepCopy()
	mcpconnwebhook.ApplyDefaults(&conn.Spec)

	if conn.Spec.Auth == nil {
		return injectedRequest{}, fmt.Errorf("mcp connection %q has no auth mode: %w", conn.Name, errCredentialUnavailable)
	}

	switch {
	case conn.Spec.Auth.Bearer != nil:
		return s.resolveBearerRequest(ctx, conn)
	case conn.Spec.Auth.OAuth != nil:
		return s.resolveOAuthRequest(ctx, conn, attrs)
	default:
		return injectedRequest{}, fmt.Errorf("mcp connection %q has no supported auth mode: %w", conn.Name, errCredentialUnavailable)
	}
}

func (s *Service) resolveBearerRequest(ctx context.Context, conn *agentzv1alpha1.MCPConnection) (injectedRequest, error) {
	auth := conn.Spec.Auth.Bearer
	if auth == nil || auth.SecretRef == nil {
		return injectedRequest{}, fmt.Errorf("bearer secret ref is missing: %w", errCredentialUnavailable)
	}

	record, err := s.readBearerRecord(ctx, *auth.SecretRef)
	if err != nil {
		return injectedRequest{}, err
	}

	token := strings.TrimSpace(record.Token)
	if token == "" {
		return injectedRequest{}, fmt.Errorf("bearer token is missing: %w", errCredentialUnavailable)
	}

	return injectionForLocation(auth.Location, token)
}

func peerAddress(peer *authv3.AttributeContext_Peer) (string, error) {
	if peer == nil || peer.GetAddress() == nil {
		return "", errors.New("peer address is missing")
	}

	socketAddr := peer.GetAddress().GetSocketAddress()
	if socketAddr == nil {
		return "", errors.New("peer socket address is missing")
	}

	addr := strings.TrimSpace(socketAddr.GetAddress())
	if addr == "" {
		return "", errors.New("peer socket address is empty")
	}
	return addr, nil
}

type authHeaderLocation struct {
	name   string
	prefix string
}

// value is the header value carrying token after the location's prefix.
func (l authHeaderLocation) value(token string) string {
	if l.prefix == "" {
		return token
	}
	return l.prefix + " " + token
}

func headerLocation(location *agentzv1alpha1.MCPConnectionAuthLocation) (authHeaderLocation, error) {
	if location != nil && (location.QueryParameter != nil || location.Cookie != nil) {
		return authHeaderLocation{}, fmt.Errorf("only header auth locations are supported: %w", errCredentialUnavailable)
	}
	if location == nil || location.Header == nil {
		return authHeaderLocation{name: "Authorization"}, nil
	}

	name := strings.TrimSpace(location.Header.Name)
	if name == "" {
		name = "Authorization"
	}

	var prefix string
	if location.Header.Prefix != nil {
		prefix = strings.TrimSpace(*location.Header.Prefix)
	}

	return authHeaderLocation{name: name, prefix: prefix}, nil
}

func injectionForLocation(location *agentzv1alpha1.MCPConnectionAuthLocation, token string) (injectedRequest, error) {
	if location == nil || location.Header != nil {
		header, err := headerLocation(location)
		if err != nil {
			return injectedRequest{}, err
		}
		return injectedRequest{
			headers: []*corev3.HeaderValueOption{{
				Header: &corev3.HeaderValue{Key: header.name, Value: header.value(token)},
			}},
		}, nil
	}

	if location.QueryParameter != nil {
		return injectedRequest{
			queryParameters: []*corev3.QueryParameter{{Key: location.QueryParameter.Name, Value: token}},
		}, nil
	}

	if location.Cookie != nil {
		return injectedRequest{
			headers: []*corev3.HeaderValueOption{{
				Header: &corev3.HeaderValue{
					Key:   "Cookie",
					Value: (&http.Cookie{Name: location.Cookie.Name, Value: token}).String(),
				},
			}},
		}, nil
	}

	return injectedRequest{}, fmt.Errorf("auth location is empty: %w", errCredentialUnavailable)
}

func allowDecision(injection injectedRequest) checkDecision {
	okResp := &authv3.OkHttpResponse{
		Headers:         injection.headers,
		HeadersToRemove: injection.headersToRemove,
	}
	if len(injection.queryParameters) > 0 {
		okResp.QueryParametersToSet = injection.queryParameters
	}

	return checkDecision{
		response: &authv3.CheckResponse{
			Status:       &statuspb.Status{Code: int32(codes.OK)},
			HttpResponse: &authv3.CheckResponse_OkResponse{OkResponse: okResp},
		},
		outcome: "allow",
		reason:  "authorized",
		level:   slog.LevelInfo,
	}
}

func denyDecision(code codes.Code, httpCode typev3.StatusCode, message string, reason string, level slog.Level) checkDecision {
	return checkDecision{
		response: &authv3.CheckResponse{
			Status: &statuspb.Status{Code: int32(code), Message: message},
			HttpResponse: &authv3.CheckResponse_DeniedResponse{
				DeniedResponse: &authv3.DeniedHttpResponse{
					Status: &typev3.HttpStatus{Code: httpCode},
					Body:   message,
					Headers: []*corev3.HeaderValueOption{{
						Header: &corev3.HeaderValue{Key: "content-type", Value: "text/plain; charset=utf-8"},
					}},
				},
			},
		},
		outcome: "deny",
		reason:  reason,
		level:   level,
	}
}

const notDelegated = "inference endpoint is not delegated"

// delegationServer binds credentials to owner-local resource revisions. Its
// separate listener admits only local native gateways through Cilium policy.
type delegationServer struct {
	*Service
}

// Check authorizes native gateway requests against owner-scoped delegation grants.
func (s *delegationServer) Check(ctx context.Context, request *authv3.CheckRequest) (*authv3.CheckResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, checkBudget)
	defer cancel()
	extensions := request.GetAttributes().GetContextExtensions()
	if extensions["agentz.namespace"] != s.namespace {
		return denyDecision(
			codes.PermissionDenied, typev3.StatusCode_Forbidden,
			"delegation owner mismatch", "delegation_owner", slog.LevelWarn,
		).response, nil
	}
	httpRequest := request.GetAttributes().GetRequest().GetHttp()
	if httpRequest == nil {
		return denyDecision(
			codes.PermissionDenied, typev3.StatusCode_Forbidden,
			"delegation HTTP request missing", "delegation_request", slog.LevelWarn,
		).response, nil
	}
	operation := extensions["agentz.operation"]
	var endpoint inference.ModelPath
	if operation == "inference" {
		path, rawQuery, _ := strings.Cut(httpRequest.GetPath(), "?")
		if prefix := extensions["agentz.route"]; prefix != "" && strings.HasPrefix(path, prefix+"/") {
			path = strings.TrimPrefix(path, prefix)
			if !strings.HasPrefix(path, "/model/") {
				path = "/v1" + path
			}
		}
		decoded, err := url.PathUnescape(path)
		if err != nil {
			return denyDecision(
				codes.PermissionDenied, typev3.StatusCode_Forbidden, notDelegated, "delegation_endpoint", slog.LevelWarn,
			).response, nil
		}
		var addressed bool
		endpoint, addressed = inference.ParseModelPath(decoded)
		nativePrefix := strings.HasPrefix(decoded, "/v1/models/") || strings.HasPrefix(decoded, "/v1/projects/") ||
			strings.HasPrefix(decoded, "/model/")
		if addressed && !nativePrefix {
			endpoint.Operation = ""
		}
		if !addressed {
			suffix, ok := strings.CutPrefix(path, "/v1")
			if path == "/v2/rerank" {
				suffix, ok = "/rerank", true
			}
			endpoint.Operation = inference.Operation(suffix)
			if !ok || !slices.Contains(inference.DelegatedOperations, endpoint.Operation) {
				endpoint.Operation = ""
			}
		}
		if endpoint.Operation == "" || httpRequest.GetMethod() != endpoint.Operation.Method() {
			return denyDecision(
				codes.PermissionDenied, typev3.StatusCode_Forbidden, notDelegated, "delegation_endpoint", slog.LevelWarn,
			).response, nil
		}
		target := extensions["agentz.target"]
		query, err := url.ParseQuery(rawQuery)
		mismatch := target == "" || httpRequest.GetHeaders()[inference.DelegatedTargetHeader] != url.QueryEscape(target)
		if addressed {
			mismatch = mismatch || endpoint.Model != target
		}
		if endpoint.Operation == inference.Realtime {
			mismatch = mismatch || len(query["model"]) != 1 || query.Get("model") != target || extensions["agentz.model"] == ""
		}
		if err != nil || mismatch {
			return denyDecision(
				codes.PermissionDenied, typev3.StatusCode_Forbidden,
				"invalid delegated inference request", "delegation_target", slog.LevelWarn,
			).response, nil
		}
	}
	// A spec change must reach the native route before it can receive current
	// credentials. UIDs alone do not bind credentials to an upstream endpoint.
	var injection *authv3.OkHttpResponse
	var err error
	key := ctrlclient.ObjectKey{Namespace: s.namespace, Name: extensions["agentz.name"]}
	switch operation {
	case "inference":
		provider := &agentzv1alpha1.InferenceProvider{}
		if err = s.authorityReader().Get(ctx, key, provider); err != nil {
			break
		}
		if routeOutdated(provider, extensions) {
			err = errors.New("provider changed, waiting for its delegated route")
			break
		}
		if !slices.Contains(inference.ProviderOperations(provider.Spec), endpoint.Operation) {
			return denyDecision(
				codes.PermissionDenied, typev3.StatusCode_Forbidden,
				"inference endpoint is not served by the provider", "delegation_endpoint", slog.LevelWarn,
			).response, nil
		}
		if injection, err = s.inferenceCredentials(ctx, provider); err != nil {
			break
		}
		injection.HeadersToRemove = append(injection.HeadersToRemove, inference.DelegatedTargetHeader)
		// agentgateway pins the upstream model in bodies only.
		if endpoint.Operation == inference.Realtime {
			injection.QueryParametersToSet = []*corev3.QueryParameter{{Key: "model", Value: extensions["agentz.model"]}}
		}
	case "mcp":
		connection := &agentzv1alpha1.MCPConnection{}
		if err = s.authorityReader().Get(ctx, key, connection); err != nil {
			break
		}
		if routeOutdated(connection, extensions) {
			err = errors.New("MCP connection changed, waiting for its delegated route")
			break
		}
		injection, err = s.mcpCredentials(ctx, connection)
	default:
		err = errors.New("invalid delegation operation")
	}
	if err != nil {
		slog.ErrorContext(ctx, "owner delegation credentials unavailable", slog.Any("error", err))
		return denyDecision(
			codes.Unavailable,
			typev3.StatusCode_ServiceUnavailable,
			"delegated credentials unavailable",
			"delegation_credentials",
			slog.LevelError,
		).response, nil
	}
	return &authv3.CheckResponse{
		Status:       &statuspb.Status{Code: int32(codes.OK)},
		HttpResponse: &authv3.CheckResponse_OkResponse{OkResponse: injection},
	}, nil
}

// routeOutdated reports whether the native route was rendered for another
// revision of object, which then must not receive current credentials.
func routeOutdated(object ctrlclient.Object, extensions map[string]string) bool {
	return !object.GetDeletionTimestamp().IsZero() || string(object.GetUID()) != extensions["agentz.uid"] ||
		strconv.FormatInt(object.GetGeneration(), 10) != extensions["agentz.generation"]
}

// scopeReader reads cross-namespace scope identities live. Cross-namespace
// access is granted and revoked by individual RoleBindings, so those resources
// never stay in the local runtime's watch cache.
type scopeReader struct {
	ctrlclient.Reader
	direct         ctrlclient.Reader
	namespace, org string
}

// Get reads local identities from the cache and every other object live.
func (r scopeReader) Get(ctx context.Context, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
	local := key.Namespace == r.namespace
	switch obj.(type) {
	case *corev1.Namespace:
		local = key.Name == r.namespace
	case *agentzv1alpha1.Workspace:
		local = r.namespace != r.org && key.Name == r.namespace
	case *agentzv1alpha1.Tenant:
		local = key.Name == r.org
	}
	if !local {
		return r.direct.Get(ctx, key, obj, opts...)
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

// The watch is eventually consistent. A cached grant or credential revision
// alone cannot authorize injection after a revocation on another replica.
func (s *Service) authorityReader() ctrlclient.Reader {
	if s.liveReader != nil {
		return s.liveReader
	}
	return s.kube
}
