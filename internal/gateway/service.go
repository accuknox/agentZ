package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	keyfunc "github.com/MicahParks/keyfunc/v3"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	baoapi "github.com/openbao/openbao/api/v2"
	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	baoclient "github.com/accuknox/agentz/internal/openbao"
	"github.com/accuknox/agentz/internal/skill"
)

// DefaultListenAddr is the default gateway listen address.
const DefaultListenAddr = "localhost:8090"

// DefaultMCPProbeStaleAfter bounds how long an MCP probe remains fresh.
const DefaultMCPProbeStaleAfter = 5 * time.Minute

const labelManagedBy = "app.kubernetes.io/managed-by"

var (
	errAgentNotFound = errors.New("agent not found")
	errBadRequest    = errors.New("bad request")
)

// Config describes how to start the gateway.
type Config struct {
	PrometheusURL                  string
	CopilotStudioBaseURL           string
	CopilotStudioAudience          string
	GuardrailStubURL               string
	CodingGitHubClientID           string
	CodingGitHubClientSecret       string
	CodingGitHubEncryptionKey      string
	DelegationNamespace            string
	GatewayServiceAccountName      string
	GatewayServiceAccountNamespace string
	DelegationGatewayURL           string
	Addr                           string
	OpenCodeAddr                   string
	PostgresDSN                    string
	ExternalJWTJWKSURL             string
	ExternalJWTIssuer              string
	ExternalJWTAudience            string
	InternalK8sTokenAudience       string
	TargetOverride                 string
	InferenceTargetOverride        string
	FilesystemTargetOverride       string
	BrowserTargetOverride          string
	OpenBaoAddr                    string
	OpenBaoSecretMountPath         string
	OpenBaoK8sAuthRole             string
	OpenBaoK8sAuthMountPath        string
	OpenBaoK8sAuthTokenPath        string
	MCPProbeStaleAfter             time.Duration
	AllowedWebOrigins              []string
	SkillStore                     skill.Config
	// FilesPublicEndpoint is where browsers reach the step file bucket,
	// when that differs from SkillStore.Endpoint.
	FilesPublicEndpoint string
}

// Service implements the agent gateway HTTP API.
type Service struct {
	compute            *computeClient
	ctx                context.Context
	cfg                Config
	openAPI            *openapi3.T
	externalJWTKeyfunc func(context.Context) jwt.Keyfunc
	outboundHTTP       *http.Client
	baoKV              *baoapi.KVv2
	catalog            *inference.Catalog
	db                 database
	cleanup            *river.Client[pgx.Tx]
	kube               kubeClients
	storage            objectStorage
	delegation         delegationProxy
	streams            streamHub
	chat               chatWorkers
	agents             agentConnections
	copilot            copilotKeyCache
}

type objectStorage struct {
	skills       *skill.Client
	skillImports chan struct{}
	// Only the gateway holds the bucket credential. Callers get presigned URLs.
	files      stepFileStore
	fileSigner *s3.PresignClient
}

type delegationProxy struct {
	target    *url.URL
	transport http.RoundTripper
	upgrades  http.RoundTripper
	requests  chan struct{}
	bodies    *semaphore.Weighted
	wake      chan struct{}
}

func newDelegationProxy(target *url.URL) delegationProxy {
	proxy := delegationProxy{target: target, wake: make(chan struct{}, 1)}
	if target == nil {
		return proxy
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxIdleConnsPerHost = 32
	// Go's HTTP/2 client cannot carry WebSocket upgrades.
	proxy.upgrades = transport.Clone()
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetUnencryptedHTTP2(true)

	proxy.transport = transport
	proxy.requests = make(chan struct{}, 64)
	proxy.bodies = semaphore.NewWeighted(128 << 20)
	return proxy
}

func (p *delegationProxy) close() {
	for _, rt := range []http.RoundTripper{p.transport, p.upgrades} {
		if t, ok := rt.(*http.Transport); ok {
			t.CloseIdleConnections()
		}
	}
}

type streamHub struct {
	authority      atomic.Pointer[streamAuthority]
	revocations    topicEvents
	chat           topicEvents
	coding         topicEvents
	externalAgents topicEvents
}

type chatWorkers struct {
	inputWake     chan struct{}
	expiryWake    chan struct{}
	policiesDirty atomic.Bool
}

type agentConnections struct {
	http      *http.Client
	wakes     sync.Map // types.NamespacedName to *agentWake
	loads     singleflight.Group
	mu        sync.Mutex
	passwords map[string]openCodeCredential
}

type copilotKeyCache struct {
	mu   sync.RWMutex
	keys map[string]keyfunc.Keyfunc
}

// Serve starts the agent gateway HTTP server and blocks until shutdown.
func Serve(ctx context.Context, cfg Config) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if strings.TrimSpace(cfg.PostgresDSN) == "" {
		return errors.New("postgres dsn is required")
	}
	if strings.TrimSpace(cfg.ExternalJWTJWKSURL) == "" {
		return errors.New("external jwt jwks url is required")
	}
	if strings.TrimSpace(cfg.ExternalJWTIssuer) == "" {
		return errors.New("external jwt issuer is required")
	}
	if strings.TrimSpace(cfg.ExternalJWTAudience) == "" {
		return errors.New("external jwt audience is required")
	}
	if strings.TrimSpace(cfg.InternalK8sTokenAudience) == "" {
		return errors.New("internal k8s token audience is required")
	}
	if strings.TrimSpace(cfg.OpenBaoAddr) == "" {
		return errors.New("openbao addr is required")
	}
	if strings.TrimSpace(cfg.OpenBaoSecretMountPath) == "" {
		return errors.New("openbao secret mount path is required")
	}
	if strings.TrimSpace(cfg.OpenBaoK8sAuthRole) == "" {
		return errors.New("openbao k8s auth role is required")
	}
	if cfg.MCPProbeStaleAfter <= 0 {
		return errors.New("mcp probe stale after is required")
	}
	var delegationTarget *url.URL
	if cfg.CopilotStudioAudience != "" {
		if _, err := uuid.Parse(cfg.CopilotStudioAudience); err != nil {
			return errors.New("the Copilot Studio audience must be the provider application's client ID")
		}
		endpoint, err := url.Parse(cfg.CopilotStudioBaseURL)
		if err != nil {
			return fmt.Errorf("parse Copilot Studio base URL: %w", err)
		}
		invalidEndpoint := endpoint.Scheme != "https" || endpoint.Host == "" || endpoint.User != nil
		invalidEndpoint = invalidEndpoint || endpoint.RawQuery != "" || endpoint.Fragment != ""
		if invalidEndpoint {
			return errors.New("the Copilot Studio base URL must be an HTTPS endpoint without credentials, query or fragment")
		}
		if cfg.DelegationNamespace == "" || cfg.GuardrailStubURL == "" {
			return errors.New("enabling Copilot Studio requires a private guardrail runtime and completion endpoint")
		}
		stub, err := url.Parse(cfg.GuardrailStubURL)
		if err != nil {
			return fmt.Errorf("parse guardrail completion URL: %w", err)
		}
		invalidStub := stub.Scheme != "http" || stub.Host == "" || stub.User != nil
		invalidStub = invalidStub || stub.RawQuery != "" || stub.Fragment != ""
		if invalidStub {
			return errors.New("guardrail completion URL must use internal HTTP without credentials, query or fragment")
		}
	}
	if cfg.DelegationNamespace != "" {
		if cfg.DelegationGatewayURL == "" {
			cfg.DelegationGatewayURL = "http://delegations." + cfg.DelegationNamespace + ".svc.cluster.local:8080"
		}
		target, err := url.Parse(cfg.DelegationGatewayURL)
		internalOrigin := err == nil && target.Scheme == "http" && target.Hostname() != "" && target.User == nil
		internalOrigin = internalOrigin && (target.Path == "" || target.Path == "/") && target.RawQuery == "" && target.Fragment == ""
		if !internalOrigin {
			return errors.New("delegation gateway URL must be an internal HTTP origin")
		}
		if override := cfg.InferenceTargetOverride; override != "" {
			host, port, err := net.SplitHostPort(override)
			if err != nil || host == "" || port == "" || strings.ContainsAny(override, "/?#@") {
				return errors.New("inference target override must be a host:port")
			}
		}
		delegationTarget = target
		if cfg.GatewayServiceAccountName == "" || cfg.GatewayServiceAccountNamespace == "" {
			return errors.New("delegation requires gateway service account identity")
		}
	}
	allowedWebOrigins, err := validateWebOrigins(cfg.AllowedWebOrigins)
	if err != nil {
		return err
	}
	cfg.AllowedWebOrigins = allowedWebOrigins
	if err := cfg.SkillStore.Validate(); err != nil {
		return err
	}

	kube, kubeCache, err := newKubeClients(ctx, cfg.TargetOverride)
	if err != nil {
		return err
	}
	runCtx, stopRun := context.WithCancel(ctx)
	defer stopRun()
	cacheErrCh := make(chan error, 1)
	go func() {
		cacheErrCh <- kubeCache.Start(runCtx)
		stopRun()
	}()
	syncCtx, cancelSync := context.WithTimeout(runCtx, 2*time.Minute)
	synced := kubeCache.WaitForCacheSync(syncCtx)
	cancelSync()
	if !synced || runCtx.Err() != nil {
		return errors.New("sync kubernetes cache")
	}
	var db database
	defer db.close()
	if err := db.open(ctx, cfg.PostgresDSN); err != nil {
		return err
	}

	baoClient, err := baoclient.NewClient(
		ctx,
		cfg.OpenBaoAddr,
		cfg.OpenBaoK8sAuthRole,
		cfg.OpenBaoK8sAuthMountPath,
		cfg.OpenBaoK8sAuthTokenPath,
	)
	if err != nil {
		return err
	}

	externalKeys, err := newExternalJWTKeyfunc(ctx, cfg.ExternalJWTJWKSURL)
	if err != nil {
		return err
	}
	skillStore, err := skill.New(ctx, cfg.SkillStore)
	if err != nil {
		return fmt.Errorf("create immutable skill store: %w", err)
	}
	s3Client, err := cfg.SkillStore.S3(ctx)
	if err != nil {
		return fmt.Errorf("create step file store: %w", err)
	}
	openAPISpec, err := gatewayapi.GetSwagger()
	if err != nil {
		return fmt.Errorf("load gateway OpenAPI schema: %w", err)
	}

	compute, err := newComputeClient(cfg.PrometheusURL)
	if err != nil {
		return err
	}
	svc := &Service{
		compute: compute,
		db:      db,
		kube:    kube,
		storage: objectStorage{
			skills:       skillStore,
			skillImports: make(chan struct{}, 4),
			files:        s3Client,
			fileSigner:   s3.NewPresignClient(s3Client),
		},
		delegation: newDelegationProxy(delegationTarget),
		chat: chatWorkers{
			inputWake:  make(chan struct{}, 1),
			expiryWake: make(chan struct{}, 1),
		},
		agents: agentConnections{
			http: &http.Client{Timeout: 10 * time.Second, Transport: agentTransport()},
		},
		ctx:                ctx,
		cfg:                cfg,
		baoKV:              baoClient.KVv2(cfg.OpenBaoSecretMountPath),
		externalJWTKeyfunc: externalKeys.KeyfuncCtx,
		catalog:            inference.NewCatalog(nil),
		openAPI:            openAPISpec,
		outboundHTTP:       &http.Client{Timeout: 10 * time.Second},
	}
	defer svc.delegation.close()
	if err := svc.recoverWorkspaceProvisioning(ctx); err != nil {
		return err
	}
	if cfg.DelegationNamespace != "" {
		if err := svc.wakeDelegations(runCtx, kubeCache); err != nil {
			return fmt.Errorf("watch delegation inputs: %w", err)
		}
	}
	if err := svc.startCleanup(runCtx); err != nil {
		return fmt.Errorf("start River cleanup: %w", err)
	}
	var workers sync.WaitGroup
	backgroundJobs := []func(context.Context){
		svc.runAgentRowRepair,
		svc.runChatInputs,
		svc.runChatCleanup,
		svc.runChatStatuses,
		svc.runStepDelivery,
		svc.runCoding,
		svc.runStreamNotifications,
		svc.runChatSessionExpiry,
	}
	for _, job := range backgroundJobs {
		workers.Go(func() { job(runCtx) })
	}
	// One slow agent holds a worker for up to a step's timeout, so a second
	// keeps other evaluations moving. Cleanup has its own so neither delays deletion.
	cleanupModes := []bool{false, false, true}
	for _, cleanup := range cleanupModes {
		workers.Go(func() { svc.runEvaluations(runCtx, cleanup) })
	}

	if cfg.DelegationNamespace != "" {
		workers.Go(func() { svc.runDelegationRuntime(runCtx) })
		if cfg.CopilotStudioAudience != "" {
			workers.Go(func() { svc.runCopilotStudioRuntime(runCtx) })
		}
	}

	servers := []*http.Server{{Addr: cfg.Addr, Handler: svc.routes()}}
	if cfg.OpenCodeAddr != "" {
		servers = append(servers, &http.Server{Addr: cfg.OpenCodeAddr, Handler: svc.openCodeRoutes()})
	}
	serving, servingCtx := errgroup.WithContext(ctx)
	for _, srv := range servers {
		srv.ReadHeaderTimeout = 10 * time.Second
		serving.Go(func() error {
			slog.InfoContext(
				ctx,
				"starting agent gateway HTTP server",
				slog.String("addr", srv.Addr),
				slog.String("target_override", cfg.TargetOverride),
			)
			if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		})
	}

	select {
	case <-servingCtx.Done():
	case cacheErr := <-cacheErrCh:
		if ctx.Err() != nil && (cacheErr == nil || errors.Is(cacheErr, context.Canceled)) {
			break
		}
		if cacheErr == nil {
			cacheErr = errors.New("kubernetes cache stopped")
		}
		err = fmt.Errorf("run kubernetes cache: %w", cacheErr)
	}

	stopRun()
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	var shutdown errgroup.Group
	for _, srv := range servers {
		shutdown.Go(func() error {
			if err := srv.Shutdown(shutdownCtx); err != nil {
				return fmt.Errorf("shutdown http server: %w", errors.Join(err, srv.Close()))
			}
			return nil
		})
	}
	err = errors.Join(err, shutdown.Wait(), serving.Wait())
	cancel()
	<-svc.cleanup.Stopped()
	workers.Wait()

	if err != nil {
		return fmt.Errorf("serve http: %w", err)
	}
	return nil
}

type gatewayScopeType string

const (
	gatewayScopeOrganization gatewayScopeType = "organization"
	gatewayScopeWorkspace    gatewayScopeType = "workspace"
)

// gatewayClaims binds an identity to one selected scope. Authority is resolved in PostgreSQL.
type gatewayClaims struct {
	jwt.RegisteredClaims
	OrganizationID   string           `json:"organization_id"`
	ScopeType        gatewayScopeType `json:"scope_type"`
	ScopeID          string           `json:"scope_id"`
	UserID           string           `json:"user_id"`
	UserName         string           `json:"user_name"`
	BrowserSessionID string           `json:"browser_session_id,omitempty"`
	WorkspaceID      string           `json:"-"`
}

func newExternalJWTKeyfunc(ctx context.Context, jwksURL string) (keyfunc.Keyfunc, error) {
	k, err := keyfunc.NewDefaultCtx(ctx, []string{jwksURL})
	if err != nil {
		return nil, fmt.Errorf("create external jwt keyfunc: %w", err)
	}
	return k, nil
}

type proxyBufferPool struct{ pool sync.Pool }

var proxyBuffers = proxyBufferPool{pool: sync.Pool{New: func() any { return new([32 << 10]byte) }}}

// Get returns a 32 KiB proxy copy buffer.
func (p *proxyBufferPool) Get() []byte { return p.pool.Get().(*[32 << 10]byte)[:] }

// Put returns a buffer obtained from Get to the pool.
func (p *proxyBufferPool) Put(buf []byte) { p.pool.Put((*[32 << 10]byte)(buf)) }
