package gateway

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	nethttpmiddleware "github.com/oapi-codegen/nethttp-middleware"
	baoapi "github.com/openbao/openbao/api/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/client-go/kubernetes"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/client/config"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"
	visibilityclient "sigs.k8s.io/kueue/client-go/clientset/versioned/typed/visibility/v1beta2"

	"gocloud.dev/blob"
	"gocloud.dev/blob/s3blob"
	"golang.org/x/sync/semaphore"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	dashboarddb "github.com/accuknox/agentz/internal/gateway/dashboard/db"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/steps"
	"github.com/accuknox/agentz/internal/inference"
	baoclient "github.com/accuknox/agentz/internal/openbao"
	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
	agentzclient "github.com/accuknox/agentz/pkg/controller/clientset/versioned"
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

type cleanupJobPayload struct {
	Operation   gatewaydb.DestructiveOperation `json:"operation"`
	OwnedAgents []cleanupAgent                 `json:"owned_agents"`
	WorkspaceID string                         `json:"workspace_id"`
}

type cleanupAgent struct {
	AgentName   string `json:"agent_name"`
	WorkspaceID string `json:"workspace_id"`
}

const cleanupMaxAttempts = 8

// Config describes how to start the gateway.
type Config struct {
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
	PostgresDSN                    string
	ExternalJWTJWKSURL             string
	ExternalJWTIssuer              string
	ExternalJWTAudience            string
	InternalK8sTokenAudience       string
	TargetOverride                 string
	FilesystemTargetOverride       string
	BrowserTargetOverride          string
	AgentTraceEndpoint             string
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
	copilotStudioKeys map[string]keyfunc.Keyfunc
	copilotStudioMu   sync.RWMutex
	gatewayapi.Unimplemented
	delegationRequests  chan struct{}
	delegationBodies    *semaphore.Weighted
	delegationTransport http.RoundTripper
	delegationUpgrades  http.RoundTripper
	delegationTarget    *url.URL
	ctx                 context.Context
	resolver            *resolver
	queries             gatewaydb.Querier
	dashboards          dashboarddb.Querier
	db                  *pgxpool.Pool
	lockDB              *pgxpool.Pool
	controlDB           *pgxpool.Pool
	workflowDB          *pgxpool.Pool
	cfg                 Config
	bao                 *baoapi.Client
	baoKV               *baoapi.KVv2
	k8sClient           ctrlclient.Client
	queues              visibilityclient.VisibilityV1beta2Interface
	usageReader         ctrlclient.Reader
	// steps caches every WorkflowRun's step batches and their pods.
	steps              ctrlclient.Reader
	k8s                kubernetes.Interface
	agentz             agentzclient.Interface
	externalJWTKeyfunc jwt.Keyfunc
	skillStore         *skill.Client
	// files is the bucket holding WorkflowRun step files. Only the gateway
	// holds its credential. Everyone else gets presigned URLs.
	files *blob.Bucket
	// downloads signs people's downloads of step files for the bucket's
	// public endpoint. It is never used to transfer bytes.
	downloads           *blob.Bucket
	skillImports        chan struct{}
	chatSessionEvents   chatSessionEvents
	streamAuthEvents    chatSessionEvents
	streamsReady        atomic.Bool
	chatInputWake       chan struct{}
	chatExpiryWake      chan struct{}
	chatPoliciesDirty   atomic.Bool
	codingEvents        chatSessionEvents
	externalAgentEvents chatSessionEvents
	catalog             *inference.Catalog
	openAPI             *openapi3.T
	outboundHTTP        *http.Client
	openCodePasswordsMu sync.Mutex
	openCodePasswords   map[string]openCodeCredential
	agentHTTP           *http.Client
	wakes               sync.Map // types.NamespacedName to *agentWake
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	apiCode string
	cause   error
}

// WriteHeader records the status code for request logging before sending it.
func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// SetAPIError stores the structured error details for request logging.
func (r *statusRecorder) SetAPIError(code string, cause error) {
	r.apiCode = code
	r.cause = cause
}

// Flush forwards streaming responses to writers that support flushing.
func (r *statusRecorder) Flush() {
	flusher, ok := r.ResponseWriter.(http.Flusher)
	if ok {
		flusher.Flush()
	}
}

// Hijack hands the connection to callers when the underlying writer supports it.
func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("response writer does not support hijacking")
	}
	return hijacker.Hijack()
}

// ReadFrom preserves the underlying writer's optimized copy path.
func (r *statusRecorder) ReadFrom(src io.Reader) (int64, error) {
	readerFrom, ok := r.ResponseWriter.(io.ReaderFrom)
	if ok {
		return readerFrom.ReadFrom(src)
	}
	return io.Copy(r.ResponseWriter, src)
}

// Unwrap exposes the original writer to http.ResponseController.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// Serve starts the agent gateway HTTP server and blocks until shutdown.
func Serve(ctx context.Context, cfg Config) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if strings.TrimSpace(cfg.PostgresDSN) == "" {
		return fmt.Errorf("postgres dsn is required")
	}
	if strings.TrimSpace(cfg.ExternalJWTJWKSURL) == "" {
		return fmt.Errorf("external jwt jwks url is required")
	}
	if strings.TrimSpace(cfg.ExternalJWTIssuer) == "" {
		return fmt.Errorf("external jwt issuer is required")
	}
	if strings.TrimSpace(cfg.ExternalJWTAudience) == "" {
		return fmt.Errorf("external jwt audience is required")
	}
	if strings.TrimSpace(cfg.InternalK8sTokenAudience) == "" {
		return fmt.Errorf("internal k8s token audience is required")
	}
	if strings.TrimSpace(cfg.AgentTraceEndpoint) == "" {
		return fmt.Errorf("agent trace endpoint is required")
	}
	if strings.TrimSpace(cfg.OpenBaoAddr) == "" {
		return fmt.Errorf("openbao addr is required")
	}
	if strings.TrimSpace(cfg.OpenBaoSecretMountPath) == "" {
		return fmt.Errorf("openbao secret mount path is required")
	}
	if strings.TrimSpace(cfg.OpenBaoK8sAuthRole) == "" {
		return fmt.Errorf("openbao k8s auth role is required")
	}
	if cfg.MCPProbeStaleAfter <= 0 {
		return fmt.Errorf("mcp probe stale after is required")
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
		if err != nil || target.Host == "" || target.Scheme != "http" {
			return errors.New("delegation gateway URL must use internal HTTP")
		}
		delegationTarget = target
		missingIdentity := cfg.GatewayServiceAccountName == "" || cfg.GatewayServiceAccountNamespace == ""
		if missingIdentity {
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

	resolver, err := newResolver(ctx, cfg.TargetOverride)
	if err != nil {
		return err
	}
	defer resolver.Close()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		return fmt.Errorf("add core scheme: %w", err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		return fmt.Errorf("add agentz scheme: %w", err)
	}
	if err := agw.Install(scheme); err != nil {
		return fmt.Errorf("add agentgateway scheme: %w", err)
	}
	if err := gwv1.Install(scheme); err != nil {
		return fmt.Errorf("add gateway API scheme: %w", err)
	}
	if err := esv1.AddToScheme(scheme); err != nil {
		return fmt.Errorf("add external secrets scheme: %w", err)
	}
	if err := ciliumv2.AddToScheme(scheme); err != nil {
		return fmt.Errorf("add Cilium scheme: %w", err)
	}
	if err := wfv1.AddToScheme(scheme); err != nil {
		return fmt.Errorf("add Argo Workflows scheme: %w", err)
	}
	if err := kueue.AddToScheme(scheme); err != nil {
		return fmt.Errorf("add Kueue scheme: %w", err)
	}
	kubeCfg, err := ctrlconfig.GetConfig()
	if err != nil {
		return fmt.Errorf("load kube config: %w", err)
	}
	k8sClient, err := ctrlclient.New(kubeCfg, ctrlclient.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("create k8s client: %w", err)
	}
	ofRuns, err := labels.NewRequirement(agentzv1alpha1.WorkflowRunUIDLabel, selection.Exists, nil)
	if err != nil {
		return fmt.Errorf("select step objects: %w", err)
	}
	stepObjects := ctrlcache.ByObject{Label: labels.NewSelector().Add(*ofRuns)}
	kubeCache, err := ctrlcache.New(kubeCfg, ctrlcache.Options{
		Scheme:                      scheme,
		ReaderFailOnMissingInformer: true,
		ByObject: map[ctrlclient.Object]ctrlcache.ByObject{
			&agentzv1alpha1.Sandbox{}:       {},
			&agentzv1alpha1.InferencePool{}: {},
			// Live runs re-read their step batches and pods every
			// couple of seconds.
			&wfv1.Workflow{}: stepObjects,
			&corev1.Pod{}:    stepObjects,
		},
	})
	if err != nil {
		return fmt.Errorf("create kubernetes cache: %w", err)
	}
	if err := inference.IndexSandboxes(ctx, kubeCache); err != nil {
		return fmt.Errorf("index sandboxes by inference provider: %w", err)
	}
	if err := inference.IndexPools(ctx, kubeCache); err != nil {
		return fmt.Errorf("index inference pool references: %w", err)
	}
	for _, obj := range []ctrlclient.Object{&wfv1.Workflow{}, &corev1.Pod{}} {
		if _, err := kubeCache.GetInformer(ctx, obj); err != nil {
			return fmt.Errorf("watch %T: %w", obj, err)
		}
	}
	runCtx, stopRun := context.WithCancel(ctx)
	defer stopRun()
	cacheErrCh := make(chan error, 1)
	go func() {
		cacheErrCh <- kubeCache.Start(runCtx)
	}()
	if !kubeCache.WaitForCacheSync(runCtx) {
		return fmt.Errorf("sync kubernetes cache")
	}
	k8s, err := kubernetes.NewForConfig(kubeCfg)
	if err != nil {
		return fmt.Errorf("create kubernetes clientset: %w", err)
	}
	agentz, err := agentzclient.NewForConfig(kubeCfg)
	if err != nil {
		return fmt.Errorf("create agentz clientset: %w", err)
	}
	queues, err := visibilityclient.NewForConfig(kubeCfg)
	if err != nil {
		return fmt.Errorf("create Kueue visibility client: %w", err)
	}

	db, err := pgxpool.New(ctx, cfg.PostgresDSN)
	if err != nil {
		return fmt.Errorf("create postgres pool: %w", err)
	}
	defer db.Close()

	if err := db.Ping(ctx); err != nil {
		return fmt.Errorf("ping postgres: %w", err)
	}
	// Lock waiters must leave query connections available to lock holders.
	lockCfg := db.Config()
	lockCfg.MaxConns = 4
	lockCfg.MinConns = 0
	lockCfg.MinIdleConns = 0
	lockDB, err := pgxpool.NewWithConfig(ctx, lockCfg)
	if err != nil {
		return fmt.Errorf("create postgres lock pool: %w", err)
	}
	defer lockDB.Close()
	if err := lockDB.Ping(ctx); err != nil {
		return fmt.Errorf("ping postgres lock pool: %w", err)
	}

	// Cancellation and event persistence must remain available when long
	// executions occupy every project-lock connection.
	controlDB, err := pgxpool.NewWithConfig(ctx, lockCfg.Copy())
	if err != nil {
		return fmt.Errorf("create postgres control pool: %w", err)
	}
	defer controlDB.Close()

	// Prompts hold execution connections while waiting for workflow tools.
	// Mutation lock waiters must also leave query connections available.
	workflowDB, err := pgxpool.NewWithConfig(ctx, lockCfg.Copy())
	if err != nil {
		return fmt.Errorf("create postgres workflow pool: %w", err)
	}
	defer workflowDB.Close()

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
	files, err := s3blob.OpenBucket(ctx, s3Client, cfg.SkillStore.Bucket, nil)
	if err != nil {
		return fmt.Errorf("open step file bucket: %w", err)
	}
	defer files.Close()
	public := cfg.SkillStore
	public.Endpoint = cmp.Or(cfg.FilesPublicEndpoint, public.Endpoint)
	publicClient, err := public.S3(ctx)
	if err != nil {
		return fmt.Errorf("create step file download signer: %w", err)
	}
	downloads, err := s3blob.OpenBucket(ctx, publicClient, public.Bucket, nil)
	if err != nil {
		return fmt.Errorf("open step file download signer: %w", err)
	}
	defer downloads.Close()
	openAPISpec, err := gatewayapi.GetSwagger()
	if err != nil {
		return fmt.Errorf("load gateway OpenAPI schema: %w", err)
	}

	svc := &Service{
		ctx:                ctx,
		resolver:           resolver,
		queries:            gatewaydb.New(db),
		dashboards:         dashboarddb.New(db),
		db:                 db,
		lockDB:             lockDB,
		controlDB:          controlDB,
		workflowDB:         workflowDB,
		cfg:                cfg,
		delegationTarget:   delegationTarget,
		bao:                baoClient,
		baoKV:              baoClient.KVv2(cfg.OpenBaoSecretMountPath),
		k8sClient:          k8sClient,
		usageReader:        kubeCache,
		steps:              kubeCache,
		k8s:                k8s,
		agentz:             agentz,
		queues:             queues,
		externalJWTKeyfunc: externalKeys.Keyfunc,
		skillStore:         skillStore,
		files:              files,
		downloads:          downloads,
		skillImports:       make(chan struct{}, 4),
		chatInputWake:      make(chan struct{}, 1),
		chatExpiryWake:     make(chan struct{}, 1),
		catalog:            inference.NewCatalog(nil),
		openAPI:            openAPISpec,
		outboundHTTP:       &http.Client{Timeout: 10 * time.Second},
		agentHTTP:          &http.Client{Timeout: 10 * time.Second, Transport: agentTransport()},
	}
	if err := svc.recoverWorkspaceProvisioning(ctx); err != nil {
		return err
	}
	var workers sync.WaitGroup
	backgroundJobs := []func(context.Context){
		svc.runEventTrailRetention,
		svc.runDashboardRetention,
		svc.runChatInputs,
		svc.runChatCleanup,
		svc.runCoding,
		svc.listenCoding,
		svc.runCleanupJobs,
		svc.runChatSessionNotifications,
		svc.runChatSessionExpiry,
		svc.runStepFileCleanup,
	}
	for _, job := range backgroundJobs {
		workers.Go(func() { job(runCtx) })
	}
	// Reserve a cleanup worker so judge requests cannot delay deletion.
	cleanupModes := []bool{false, true}
	for _, cleanup := range cleanupModes {
		workers.Go(func() { svc.runEvaluations(runCtx, cleanup) })
	}

	if cfg.DelegationNamespace != "" {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		// Go's HTTP/2 client cannot carry WebSocket upgrades.
		svc.delegationUpgrades = transport.Clone()
		transport.Protocols = new(http.Protocols)
		transport.Protocols.SetUnencryptedHTTP2(true)
		defer transport.CloseIdleConnections()
		svc.delegationTransport = transport
		svc.delegationRequests = make(chan struct{}, 64)
		svc.delegationBodies = semaphore.NewWeighted(128 << 20)
		workers.Go(func() { svc.runDelegationRuntime(runCtx) })
		if cfg.CopilotStudioAudience != "" {
			workers.Go(func() { svc.runCopilotStudioRuntime(runCtx) })
		}
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           svc.routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.InfoContext(
			ctx,
			"starting agent gateway HTTP server",
			slog.String("addr", cfg.Addr),
			slog.String("target_override", cfg.TargetOverride),
		)
		errCh <- srv.ListenAndServe()
	}()

	var serverStopped bool

	select {
	case <-ctx.Done():
	case err = <-errCh:
		serverStopped = true
	case cacheErr := <-cacheErrCh:
		if ctx.Err() != nil && (cacheErr == nil || errors.Is(cacheErr, context.Canceled)) {
			break
		}
		if cacheErr == nil {
			cacheErr = errors.New("inference usage cache stopped")
		}
		err = fmt.Errorf("run inference usage cache: %w", cacheErr)
	}

	if !serverStopped {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		shutdownErr := srv.Shutdown(shutdownCtx)
		cancel()
		if shutdownErr != nil {
			shutdownErr = errors.Join(shutdownErr, srv.Close())
			err = errors.Join(err, fmt.Errorf("shutdown http server: %w", shutdownErr))
		}
		serveErr := <-errCh
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			err = errors.Join(err, serveErr)
		}
	}
	stopRun()
	workers.Wait()

	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve http: %w", err)
	}
	return nil
}

func (s *Service) runCleanupJobs(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		s.drainCleanupJobs(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) drainCleanupJobs(ctx context.Context) {
	for {
		now := time.Now()
		token := fmt.Sprintf("gateway-%d", now.UnixNano())
		job, err := s.queries.GatewayClaimCleanupJob(ctx, gatewaydb.GatewayClaimCleanupJobParams{
			LeaseToken:     pgtype.Text{String: token, Valid: true},
			LeaseExpiresAt: pgtype.Timestamptz{Time: now.Add(2 * time.Minute), Valid: true},
			NowAt:          pgtype.Timestamptz{Time: now, Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "claim cleanup job", slog.Any("err", err))
			return
		}

		if err := s.processCleanupJob(ctx, job); err != nil {
			now = time.Now()
			if job.Attempts >= cleanupMaxAttempts {
				updated, failErr := s.queries.GatewayFailCleanupJob(ctx, gatewaydb.GatewayFailCleanupJobParams{
					FailedAt:   pgtype.Timestamptz{Time: now, Valid: true},
					LastError:  pgtype.Text{String: err.Error(), Valid: true},
					ID:         job.ID,
					LeaseToken: job.LeaseToken,
				})
				if failErr != nil {
					slog.ErrorContext(ctx, "fail cleanup job", slog.String("job_id", job.ID), slog.Any("err", failErr))
					continue
				}
				if updated == 0 {
					slog.WarnContext(ctx, "cleanup job lease lost", slog.String("job_id", job.ID))
				}
				continue
			}

			next := now.Add(time.Duration(job.Attempts) * time.Minute)
			updated, retryErr := s.queries.GatewayRetryCleanupJob(ctx, gatewaydb.GatewayRetryCleanupJobParams{
				NextAttemptAt: pgtype.Timestamptz{Time: next, Valid: true},
				LastError:     pgtype.Text{String: err.Error(), Valid: true},
				UpdatedAt:     pgtype.Timestamptz{Time: now, Valid: true},
				ID:            job.ID,
				LeaseToken:    job.LeaseToken,
			})
			if retryErr != nil {
				slog.ErrorContext(ctx, "retry cleanup job", slog.String("job_id", job.ID), slog.Any("err", retryErr))
				continue
			}
			if updated == 0 {
				slog.WarnContext(ctx, "cleanup job lease lost", slog.String("job_id", job.ID))
			}
			continue
		}

		updated, err := s.queries.GatewayCompleteCleanupJob(ctx, gatewaydb.GatewayCompleteCleanupJobParams{
			CompletedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
			ID:          job.ID,
			LeaseToken:  job.LeaseToken,
		})
		if err != nil {
			slog.ErrorContext(ctx, "complete cleanup job", slog.String("job_id", job.ID), slog.Any("err", err))
			continue
		}
		if updated == 0 {
			slog.WarnContext(ctx, "cleanup job lease lost", slog.String("job_id", job.ID))
		}
	}
}

func (s *Service) processCleanupJob(ctx context.Context, job gatewaydb.CleanupJob) error {
	var payload cleanupJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return fmt.Errorf("decode cleanup payload: %w", err)
	}
	if payload.Operation != job.Operation {
		return fmt.Errorf("cleanup payload operation %q does not match job operation %q", payload.Operation, job.Operation)
	}
	if job.Operation == gatewaydb.DestructiveOperationWorkspaceDelete {
		return s.processWorkspaceCleanup(ctx, job, payload)
	}
	switch job.Operation {
	case gatewaydb.DestructiveOperationMembershipDisable,
		gatewaydb.DestructiveOperationMembershipRemove,
		gatewaydb.DestructiveOperationTeamDelete,
		gatewaydb.DestructiveOperationRoleReduce,
		gatewaydb.DestructiveOperationAccessRevoke:
	default:
		return fmt.Errorf("unsupported cleanup operation %q", job.Operation)
	}

	for _, agent := range payload.OwnedAgents {
		workspace, err := s.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
			ID:             agent.WorkspaceID,
			OrganizationID: job.OrganizationID,
		})
		if err != nil {
			return fmt.Errorf("get workspace %q for cleanup: %w", agent.WorkspaceID, err)
		}

		schedules, err := s.agentz.AgentzV1alpha1().WorkflowSchedules(workspace.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return fmt.Errorf("list Agent %q WorkflowSchedules: %w", agent.AgentName, err)
		}
		for i := range schedules.Items {
			if schedules.Items[i].Spec.AgentName != agent.AgentName {
				continue
			}
			err = s.agentz.AgentzV1alpha1().WorkflowSchedules(workspace.Namespace).Delete(
				ctx,
				schedules.Items[i].Name,
				metav1.DeleteOptions{PropagationPolicy: new(metav1.DeletePropagationBackground)},
			)
			if err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete Agent %q WorkflowSchedule %q: %w", agent.AgentName, schedules.Items[i].Name, err)
			}
		}

		runs, err := s.agentz.AgentzV1alpha1().WorkflowRuns(workspace.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return fmt.Errorf("list Agent %q WorkflowRuns: %w", agent.AgentName, err)
		}
		for i := range runs.Items {
			if runs.Items[i].Spec.AgentName != agent.AgentName {
				continue
			}
			err = s.agentz.AgentzV1alpha1().WorkflowRuns(workspace.Namespace).Delete(
				ctx,
				runs.Items[i].Name,
				metav1.DeleteOptions{PropagationPolicy: new(metav1.DeletePropagationBackground)},
			)
			if err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete Agent %q WorkflowRun %q: %w", agent.AgentName, runs.Items[i].Name, err)
			}
		}

		err = s.resolver.client.AgentzV1alpha1().Agents(workspace.Namespace).Delete(
			ctx,
			agent.AgentName,
			metav1.DeleteOptions{PropagationPolicy: new(metav1.DeletePropagationForeground)},
		)
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete Agent %q: %w", agent.AgentName, err)
		}
		err = s.deleteAgentSecretResources(ctx, workspace.Namespace, agent.AgentName)
		if err != nil {
			return fmt.Errorf("delete Agent %q secrets: %w", agent.AgentName, err)
		}

		schedules, err = s.agentz.AgentzV1alpha1().WorkflowSchedules(workspace.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return fmt.Errorf("confirm Agent %q WorkflowSchedule cleanup: %w", agent.AgentName, err)
		}
		for i := range schedules.Items {
			if schedules.Items[i].Spec.AgentName == agent.AgentName {
				return fmt.Errorf("agent %q WorkflowSchedule %q cleanup is pending", agent.AgentName, schedules.Items[i].Name)
			}
		}

		runs, err = s.agentz.AgentzV1alpha1().WorkflowRuns(workspace.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return fmt.Errorf("confirm Agent %q WorkflowRun cleanup: %w", agent.AgentName, err)
		}
		for i := range runs.Items {
			if runs.Items[i].Spec.AgentName == agent.AgentName {
				return fmt.Errorf("agent %q WorkflowRun %q cleanup is pending", agent.AgentName, runs.Items[i].Name)
			}
		}

		_, err = s.resolver.client.AgentzV1alpha1().Agents(workspace.Namespace).Get(ctx, agent.AgentName, metav1.GetOptions{})
		if err == nil {
			return fmt.Errorf("agent %q cleanup is pending", agent.AgentName)
		}
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("confirm Agent %q cleanup: %w", agent.AgentName, err)
		}

		secrets, err := s.listAgentSecrets(workspace.Namespace, agent.AgentName)
		if err != nil {
			return fmt.Errorf("confirm Agent %q secret cleanup: %w", agent.AgentName, err)
		}
		if len(secrets) != 0 {
			return fmt.Errorf("agent %q secret cleanup is pending", agent.AgentName)
		}

		_, err = s.queries.GatewayDeleteAgent(ctx, gatewaydb.GatewayDeleteAgentParams{
			TenantNamespace: workspace.Namespace,
			AgentName:       agent.AgentName,
		})
		if err != nil {
			return fmt.Errorf("delete Agent %q row: %w", agent.AgentName, err)
		}
	}
	return nil
}

func (s *Service) processWorkspaceCleanup(ctx context.Context, job gatewaydb.CleanupJob, payload cleanupJobPayload) error {
	if payload.WorkspaceID == "" || payload.WorkspaceID != job.TargetID {
		return errors.New("workspace cleanup payload does not match its target")
	}
	workspace, err := s.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             payload.WorkspaceID,
		OrganizationID: job.OrganizationID,
	})
	if err != nil {
		return fmt.Errorf("get Workspace %q for cleanup: %w", payload.WorkspaceID, err)
	}
	revoke := gatewaydb.GatewayRevokeWorkspaceCopilotStudioIntegrationsParams{
		WorkspaceID:    workspace.ID,
		OrganizationID: job.OrganizationID,
	}
	err = s.queries.GatewayRevokeWorkspaceCopilotStudioIntegrations(ctx, revoke)
	if err != nil {
		return fmt.Errorf("revoke Workspace %q integrations: %w", workspace.ID, err)
	}
	err = s.agentz.AgentzV1alpha1().Workspaces().Delete(
		ctx,
		workspace.Namespace,
		metav1.DeleteOptions{PropagationPolicy: new(metav1.DeletePropagationForeground)},
	)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete Workspace %q: %w", workspace.Namespace, err)
	}
	_, err = s.agentz.AgentzV1alpha1().Workspaces().Get(ctx, workspace.Namespace, metav1.GetOptions{})
	if err == nil {
		return fmt.Errorf("workspace %q cleanup is pending", workspace.Namespace)
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("confirm Workspace %q cleanup: %w", workspace.Namespace, err)
	}
	_, err = s.queries.GatewayDeleteWorkspaceAgents(ctx, workspace.Namespace)
	if err != nil {
		return fmt.Errorf("delete Workspace %q Agent rows: %w", workspace.Namespace, err)
	}
	return nil
}

func (s *Service) routes() http.Handler {
	r := chi.NewRouter()
	r.Use(requestLog)
	r.Use(func(next http.Handler) http.Handler {
		browser := s.ptyWebsocketAuth(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/coding/") {
				r.Body = http.MaxBytesReader(w, r.Body, 90<<20)
			}
			agentPath, isAgent := strings.CutPrefix(r.URL.Path, "/api/agent/")
			_, route, _ := strings.Cut(agentPath, "/")
			if isAgent && strings.HasPrefix(route, "browser/") {
				limit := int64(50 << 20)
				if r.Method == http.MethodPut {
					limit = 50_000_000
					if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
						// The worker checks the decoded files against the 50 MB limit.
						limit += 1 << 20
					}
				}
				r.Body = http.MaxBytesReader(w, r.Body, limit)
				browser.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	managementCORS := cors.Handler(cors.Options{
		AllowedOrigins:   s.cfg.AllowedWebOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"*"},
		ExposedHeaders:   []string{"X-Next-Cursor"},
		AllowCredentials: false,
		MaxAge:           300,
	})
	r.With(managementCORS, s.ptyWebsocketAuth, requireTenantRequest(s)).HandleFunc(opencodePrefix+"/{agentName}", s.handleOpenCodeProxy)
	r.With(managementCORS, s.ptyWebsocketAuth, requireTenantRequest(s)).HandleFunc(opencodePrefix+"/{agentName}/*", s.handleOpenCodeProxy)

	if s.cfg.DelegationNamespace != "" {
		preflight := func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}
		r.Route("/api/inference/v1", func(r chi.Router) {
			r.Use(s.delegationCORS)
			r.Get("/models", s.handleDelegatedRequest)
			r.Options("/models", preflight)
			r.Get("/catalog", s.GetDelegatedCatalog)
			r.Options("/catalog", preflight)
			r.Post("/traces", s.handleDelegatedRequest)
			for _, operation := range inference.DelegatedOperations {
				r.Method(operation.Method(), string(operation), http.HandlerFunc(s.handleDelegatedRequest))
				r.Options(string(operation), preflight)
			}
			notFound := func(w http.ResponseWriter, r *http.Request) {
				s.delegationError(w, r, http.StatusNotFound, "not_found", "This inference endpoint is unavailable.")
			}
			// Native Gemini, Vertex and Bedrock paths carry their model.
			modelPath := func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					_, ok := inference.ParseModelPath(strings.TrimPrefix(r.URL.Path, "/api/inference/v1"))
					if !ok {
						notFound(w, r)
						return
					}
					next(w, r)
				}
			}
			r.Post("/*", modelPath(s.handleDelegatedRequest))
			r.Options("/*", modelPath(preflight))
			r.NotFound(notFound)
			r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
				s.delegationError(
					w,
					r,
					http.StatusMethodNotAllowed,
					"method_not_allowed",
					"Use the supported HTTP method for this endpoint.",
				)
			})
		})
		// Cohere v2 clients call /v2/rerank, which agentgateway parses as rerank.
		rerank := r.With(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r = r.Clone(r.Context())
				r.URL.Path = "/api/inference/v1" + string(inference.Rerank)
				next.ServeHTTP(w, r)
			})
		}, s.delegationCORS)
		rerank.Post("/api/inference/v2/rerank", s.handleDelegatedRequest)
		rerank.Options("/api/inference/v2/rerank", preflight)
		r.With(s.delegationCORS).HandleFunc("/api/mcp", s.handleDelegatedRequest)
	}

	r.Post(steps.ArtifactRoute, s.stepArtifact)

	if s.cfg.CopilotStudioAudience != "" {
		r.Post("/api/copilot-studio/webhooks/{integrationId}/validate", s.copilotStudioWebhook)
		r.Post("/api/copilot-studio/webhooks/{integrationId}/analyze-tool-execution", s.copilotStudioWebhook)
		r.Post("/internal/guardrails/completion", func(w http.ResponseWriter, _ *http.Request) {
			apiutil.WriteJSON(w, http.StatusOK, map[string]any{
				"id":      "guardrail-evaluation",
				"object":  "chat.completion",
				"created": 0,
				"model":   "guardrail-evaluation",
				"choices": []map[string]any{{
					"index":         0,
					"message":       map[string]string{"role": "assistant", "content": ""},
					"finish_reason": "stop",
				}},
			})
		})
	}
	apiRouter := chi.NewRouter()
	apiRouter.Use(managementCORS)
	apiRouter.Use(nethttpmiddleware.OapiRequestValidatorWithOptions(s.openAPI, &nethttpmiddleware.Options{
		Options: openapi3filter.Options{
			AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
		},
		ErrorHandlerWithOpts: func(_ context.Context, err error, w http.ResponseWriter, r *http.Request, opts nethttpmiddleware.ErrorHandlerOpts) {
			converted := openapi3filter.ConvertErrors(err)
			status := opts.StatusCode
			if statusErr, ok := converted.(openapi3filter.StatusCoder); ok {
				status = statusErr.StatusCode()
			}
			fields := openAPIRequestFields(err)
			apiutil.WriteError(w, r, apiutil.NewError(
				status,
				"invalid_request",
				"request does not match the API contract. Correct the listed fields and retry",
				err,
				fields...,
			))
		},
		DoNotValidateServers: true,
	}))
	gatewayapi.HandlerWithOptions(s, gatewayapi.ChiServerOptions{
		BaseRouter: apiRouter,
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadRequest, "invalid_request", "request is invalid", err))
		},
		Middlewares: []gatewayapi.MiddlewareFunc{
			requireExplicitCapability,
			requireTenantRequest(s),
			requireAgentBoundAccess(s),
		},
	})
	r.Mount("/", apiRouter)
	return r
}

func openAPIRequestFields(err error) []gatewayapi.FieldError {
	var requestErr *openapi3filter.RequestError
	if !errors.As(err, &requestErr) {
		return nil
	}
	field := "request"
	message := requestErr.Reason
	if requestErr.RequestBody != nil {
		field = "body"
	}
	if requestErr.Parameter != nil {
		field = requestErr.Parameter.Name
	}
	if schemaErr, ok := errors.AsType[*openapi3.SchemaError](requestErr); ok {
		// A discriminated oneOf validates only its selected schema, whose
		// error names the offending field.
		for schemaErr.SchemaField == "oneOf" && schemaErr.Schema.Discriminator != nil {
			selected, ok := errors.AsType[*openapi3.SchemaError](schemaErr.Origin)
			if !ok {
				break
			}
			schemaErr = selected
		}
		path := schemaErr.JSONPointer()
		if len(path) > 0 {
			field = strings.Join(path, ".")
		}
		message = schemaErr.Reason
	}
	if strings.TrimSpace(message) == "" {
		message = "does not match the declared schema"
	}
	return []gatewayapi.FieldError{{Field: field, Message: message}}
}

func validateWebOrigins(origins []string) ([]string, error) {
	if len(origins) == 0 {
		return nil, errors.New("at least one allowed web origin is required")
	}

	validated := make([]string, 0, len(origins))
	seen := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		if strings.Contains(origin, "*") {
			return nil, fmt.Errorf("allowed web origin %q must not contain a wildcard", origin)
		}

		parsed, err := url.Parse(origin)
		if err != nil {
			return nil, fmt.Errorf("parse allowed web origin %q: %w", origin, err)
		}
		validScheme := parsed.Scheme == "http" || parsed.Scheme == "https"
		rootPath := parsed.Path == "" || parsed.Path == "/"
		validHost := parsed.Host != "" && parsed.User == nil
		originOnly := rootPath && parsed.RawQuery == "" && parsed.Fragment == ""
		if !validScheme || !validHost || !originOnly {
			return nil, fmt.Errorf("allowed web origin %q must be an absolute HTTP(S) origin", origin)
		}

		canonical := parsed.Scheme + "://" + parsed.Host
		if _, duplicate := seen[canonical]; duplicate {
			continue
		}
		seen[canonical] = struct{}{}
		validated = append(validated, canonical)
	}

	return validated, nil
}

func requestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		debug := slog.Default().Enabled(r.Context(), slog.LevelDebug)

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		attrs := []slog.Attr{
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", rec.status),
			slog.Duration("duration", time.Since(start)),
			slog.String("request_id", requestID(r)),
		}
		if rec.apiCode != "" {
			attrs = append(attrs, slog.String("code", rec.apiCode))
		}
		// The OAuth server depends on this check to renew delegated grants.
		// Record the validation category without logging bearer input.
		if rec.status == http.StatusUnauthorized && r.URL.Path == "/api/delegations/catalog" {
			reason := "bearer_rejected"
			switch {
			case errors.Is(rec.cause, jwt.ErrTokenUsedBeforeIssued):
				reason = "issued_in_future"
			case errors.Is(rec.cause, jwt.ErrTokenExpired):
				reason = "expired"
			case errors.Is(rec.cause, jwt.ErrTokenUnverifiable):
				reason = "unverifiable"
			case errors.Is(rec.cause, jwt.ErrTokenSignatureInvalid):
				reason = "invalid_signature"
			case errors.Is(rec.cause, jwt.ErrTokenInvalidClaims):
				reason = "invalid_claims"
			}
			attrs = append(attrs, slog.String("auth_reason", reason))
		}
		if rec.cause != nil && shouldLogRequestCause(r.Context(), rec.status) {
			attrs = append(attrs, slog.Any("err", rec.cause))
		}
		if rec.status >= http.StatusInternalServerError {
			slog.LogAttrs(r.Context(), slog.LevelError, "gateway request completed", attrs...)
			return
		}
		if rec.status >= http.StatusBadRequest && debug {
			slog.LogAttrs(r.Context(), slog.LevelDebug, "gateway request completed", attrs...)
			return
		}
		slog.LogAttrs(r.Context(), slog.LevelInfo, "gateway request completed", attrs...)
	})
}

type gatewayScopeType string

const (
	gatewayScopeOrganization gatewayScopeType = "organization"
	gatewayScopeWorkspace    gatewayScopeType = "workspace"
)

type gatewayAgentAccess struct {
	AgentName    string                           `json:"agent_name"`
	Capabilities []gatewaydb.AgentShareCapability `json:"capabilities"`
	Owner        bool                             `json:"owner"`
}

// gatewayClaims binds identity and its issuance-time authority snapshot to one
// selected scope. Handlers still resolve PostgreSQL authority for revocation.
type gatewayClaims struct {
	jwt.RegisteredClaims
	OrganizationID       string                `json:"organization_id"`
	ScopeType            gatewayScopeType      `json:"scope_type"`
	ScopeID              string                `json:"scope_id"`
	UserID               string                `json:"user_id"`
	UserName             string                `json:"user_name"`
	BrowserSessionID     string                `json:"browser_session_id,omitempty"`
	Capabilities         *[]string             `json:"capabilities"`
	AdministrativeBypass *bool                 `json:"administrative_bypass"`
	AgentACL             *[]gatewayAgentAccess `json:"agent_acl"`
	WorkspaceID          string                `json:"-"`
}

func newExternalJWTKeyfunc(ctx context.Context, jwksURL string) (keyfunc.Keyfunc, error) {
	k, err := keyfunc.NewDefaultCtx(ctx, []string{jwksURL})
	if err != nil {
		return nil, fmt.Errorf("create external jwt keyfunc: %w", err)
	}
	return k, nil
}

func shouldLogRequestCause(ctx context.Context, status int) bool {
	if status >= http.StatusInternalServerError || status == http.StatusOK {
		return true
	}
	if status < http.StatusBadRequest {
		return false
	}
	return slog.Default().Enabled(ctx, slog.LevelDebug)
}
