// Package runtime serves the operations that act on the cluster it runs in.
package runtime

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/transport"

	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/controller-runtime/pkg/client"
	visibility "sigs.k8s.io/kueue/client-go/clientset/versioned/typed/visibility/v1beta2"

	"github.com/accuknox/agentz/internal/compute"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// reviewTTL bounds how long a token review is reused.
const reviewTTL = time.Minute

// Config describes the cluster the runtime acts on and who may call it.
type Config struct {
	Delegations     runtimepb.DelegationsServer
	WorkflowResults *WorkflowResults
	// Observations reaches the observer, which owns captured Lens detail.
	Observations runtimepb.ObservationsClient
	Queues       visibility.VisibilityV1beta2Interface
	// Client reads from a cache and writes to the API server.
	Client    client.Client
	APIReader client.Reader
	Kube      kubernetes.Interface
	// OpenBao stores credentials and the keys that decrypt them. Credential
	// operations and cluster removal are unsupported without it.
	OpenBao *baoapi.KVv2
	// Compute reads usage history. Nil means the cluster keeps none.
	Compute *compute.Client
	// Destinations limits the hosts that resources on this cluster may name.
	Destinations networkpolicy.Destinations
	// OAuth reaches authorization servers. It defaults to a client that is
	// limited to Destinations.
	OAuth *http.Client
	// Namespace holds the AgentZ release.
	Namespace string
	// Audience and Caller identify the only accepted ServiceAccount token.
	Audience string
	Caller   string
	// StepFiles reads this cluster's bucket. Step file downloads are
	// unsupported without it. Its PublicEndpoint allows direct downloads.
	StepFiles  *StepFiles
	SkillStore skill.Config
	// Updates tells that this cluster installs authorized releases itself.
	Updates bool
	// Skills stores this cluster's immutable skills. Skill operations are
	// unsupported without it.
	Skills *skill.Client
}

// NewServer returns the runtime's gRPC server. Streams without an end of their
// own close when ctx ends, so that Drain does not wait for them.
func NewServer(ctx context.Context, cfg Config, opts ...grpc.ServerOption) *grpc.Server {
	server := grpc.NewServer(append(opts, AdmitCallers(cfg.Kube, cfg.Audience, cfg.Caller)...)...)
	worker := scopedTarget{
		Target:       configuration.Target{Reader: cfg.APIReader, Writer: cfg.Client},
		destinations: cfg.Destinations,
	}
	if cfg.Kube != nil {
		worker.leases = cfg.Kube.CoordinationV1()
	}
	healthpb.RegisterHealthServer(server, health.NewServer())
	runtimepb.RegisterReadinessServer(server, &readiness{cfg: cfg, server: server})
	var authorizations *Authorizations
	if cfg.OpenBao != nil {
		credentials := newCredentialServer(cfg)
		authorizations = newAuthorizations(cfg, worker, credentials)
		runtimepb.RegisterCredentialsServer(server, credentials)
		runtimepb.RegisterAuthorizationsServer(server, authorizations)
		runtimepb.RegisterAgentSecretsServer(server, newAgentSecrets(cfg))
		runtimepb.RegisterInstallationsServer(server, &installations{
			client:       cfg.Client,
			reader:       cfg.APIReader,
			leases:       worker.leases,
			observations: cfg.Observations,
			keys:         credentials.keys,
		})
	}
	if cfg.Delegations != nil {
		runtimepb.RegisterDelegationsServer(server, cfg.Delegations)
	}
	spaces := &workspaces{
		client:       cfg.Client,
		reader:       cfg.APIReader,
		leases:       worker.leases,
		results:      cfg.WorkflowResults,
		observations: cfg.Observations,
	}
	runtimepb.RegisterWorkspacesServer(server, spaces)
	local := NewAgentExecution(cfg)
	runtimepb.RegisterInteractiveServer(server, &interactive{stopping: ctx, reader: cfg.APIReader, local: local})
	runtimepb.RegisterAgentLifecycleServer(server, &agents{scopedTarget: worker, local: local})
	runtimepb.RegisterAgentFilesServer(server, &agentFiles{
		local:  LocalFiles{Execution: local, Transport: NewAgentTransport()},
		reader: cfg.APIReader,
	})
	if cfg.WorkflowResults != nil {
		runtimepb.RegisterWorkflowResultsServer(server, cfg.WorkflowResults)
	}
	if cfg.StepFiles != nil {
		runtimepb.RegisterStepFilesServer(server, &stepFiles{store: *cfg.StepFiles, reader: cfg.APIReader})
	}
	runtimepb.RegisterStepExecutionServer(server, &stepExecution{cfg: cfg})
	runtimepb.RegisterConversationsServer(server, NewConversations(cfg.APIReader, local))
	runs := &workflows{scopedTarget: worker, client: cfg.Client, local: local}
	runtimepb.RegisterWorkflowsServer(server, runs)
	runtimepb.RegisterEvaluationsServer(server, &LocalEvaluations{runs: runs})
	if cfg.Skills != nil {
		runtimepb.RegisterSkillsServer(server, &skillServer{
			local: &LocalSkills{scopedTarget: worker, lists: cfg.APIReader, store: cfg.Skills},
		})
	}
	runtimepb.RegisterComputeServer(server, &computeServer{reader: cfg.APIReader, source: cfg.Compute})
	runtimepb.RegisterSandboxesServer(server, &sandboxes{scopedTarget: worker})
	runtimepb.RegisterWorkflowSchedulesServer(server, &workflowSchedules{scopedTarget: worker})
	runtimepb.RegisterInferenceServer(server, &inferenceServer{scopedTarget: worker, authorizations: authorizations})
	runtimepb.RegisterMCPConnectionsServer(server, &mcpConnections{scopedTarget: worker})
	runtimepb.RegisterGuardrailsServer(server, &guardrailServer{scopedTarget: worker, openBao: cfg.OpenBao})
	return server
}

// drainLimit leaves handlers most of a pod's 30 second grace period to unwind.
const drainLimit = 10 * time.Second

// Drain stops server once the calls in progress finish. After drainLimit it
// cancels the rest, whose callers must treat the outcome as unknown.
func Drain(server *grpc.Server) {
	defer time.AfterFunc(drainLimit, server.Stop).Stop()
	server.GracefulStop()
}

type readiness struct {
	runtimepb.UnimplementedReadinessServer
	cfg    Config
	server *grpc.Server
}

// Check reports whether AgentZ can run agents in this cluster.
func (r *readiness) Check(ctx context.Context, _ *runtimepb.CheckRequest) (*runtimepb.Status, error) {
	current := &runtimepb.Status{
		ObservedAt: timestamppb.Now(),
		Checks:     []*runtimepb.Check{r.kubernetes(ctx), r.manager(ctx), r.organization(ctx)},
	}
	if r.cfg.WorkflowResults != nil {
		current.WorkflowResultsPending = r.cfg.WorkflowResults.pending.Load()
	}
	current.StepResultsPending = pendingSteps(ctx, r.cfg.Client)
	current.UpdateNotice = r.updateNotice(ctx)
	contracts := runtimepb.Contracts()
	for name := range r.server.GetServiceInfo() {
		short := name[strings.LastIndex(name, ".")+1:]
		if contract, ok := contracts[short]; ok {
			current.Features = append(current.Features, &runtimepb.Feature{Name: short, Contract: contract})
		}
	}
	slices.SortFunc(current.Features, func(a, b *runtimepb.Feature) int { return strings.Compare(a.Name, b.Name) })

	capacity, err := readCapacity(ctx, r.cfg.Client)
	if err != nil {
		slog.WarnContext(ctx, "read cluster capacity", slog.Any("err", err))
	}
	current.Capacity = capacity
	return current, nil
}

// updateNotice explains an update that waits for work or for an administrator.
// It never affects readiness, so the cluster keeps accepting work.
func (r *readiness) updateNotice(ctx context.Context) string {
	if !r.cfg.Updates {
		return ""
	}
	var installation agentzv1alpha1.Installation
	err := r.cfg.Client.Get(ctx, client.ObjectKey{Name: agentzv1alpha1.InstallationName}, &installation)
	if err != nil {
		slog.WarnContext(ctx, "check for update notices", slog.Any("err", err))
		return ""
	}
	update := apimeta.FindStatusCondition(installation.Status.Conditions, agentzv1alpha1.InstallationConditionUpToDate)
	if update == nil || update.Status == metav1.ConditionTrue {
		return ""
	}
	return update.Message
}

func (r *readiness) kubernetes(ctx context.Context) *runtimepb.Check {
	check := &runtimepb.Check{Name: "kubernetes", Ready: true}
	err := r.cfg.Kube.Discovery().RESTClient().Get().AbsPath("/readyz").Do(ctx).Error()
	if err != nil {
		slog.WarnContext(ctx, "check Kubernetes API", slog.Any("err", err))
		check.Ready = false
		check.Message = "The cluster itself is not responding normally. Ask its administrator to check its health."
	}
	return check
}

func (r *readiness) manager(ctx context.Context) *runtimepb.Check {
	check := &runtimepb.Check{Name: "manager"}
	var managers appsv1.DeploymentList
	err := r.cfg.Client.List(ctx, &managers, client.InNamespace(r.cfg.Namespace), client.MatchingLabels{
		"app.kubernetes.io/name": "manager",
		"control-plane":          "controller-manager",
	})
	if err != nil {
		slog.WarnContext(ctx, "check AgentZ manager", slog.Any("err", err))
		check.Message = "The worker could not verify that agents can start. Ask the cluster's administrator to check the manager deployment."
		return check
	}
	for _, manager := range managers.Items {
		for _, condition := range manager.Status.Conditions {
			if condition.Type == appsv1.DeploymentAvailable && condition.Status == corev1.ConditionTrue {
				check.Ready = true
				return check
			}
		}
	}
	check.Message = "Agents cannot start or change because the manager is unavailable. Ask the cluster's administrator to check the manager deployment."
	return check
}

// AdmitCallers returns options for a server that only these ServiceAccounts may
// call. Agents share the cluster network, so the port alone proves nothing.
func AdmitCallers(kube kubernetes.Interface, audience string, callers ...string) []grpc.ServerOption {
	auth := &callerAuth{
		kube:     kube,
		audience: audience,
		callers:  callers,
		reviewed: map[[sha256.Size]byte]time.Time{},
	}
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(auth.unary),
		grpc.ChainStreamInterceptor(auth.stream),
	}
}

type callerAuth struct {
	kube     kubernetes.Interface
	audience string
	callers  []string

	mu sync.Mutex
	// reviewed holds when each accepted token, by hash, must be reviewed again.
	reviewed map[[sha256.Size]byte]time.Time
}

func (a *callerAuth) unary(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	if err := a.authorize(ctx, info.FullMethod); err != nil {
		return nil, err
	}
	return next(ctx, req)
}

func (a *callerAuth) stream(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
	if err := a.authorize(stream.Context(), info.FullMethod); err != nil {
		return err
	}
	return next(srv, stream)
}

func (a *callerAuth) authorize(ctx context.Context, method string) error {
	if method == healthpb.Health_Check_FullMethodName {
		return nil
	}
	if err := a.reviewCaller(ctx); err != nil {
		return err
	}
	if want := runtimeContract(method); want != "" {
		got := metadata.ValueFromIncomingContext(ctx, contractHeader)
		if len(got) != 1 || got[0] != want {
			st, err := status.New(
				codes.FailedPrecondition,
				"Worker components on this cluster have incompatible versions. Ask its administrator to finish the upgrade.",
			).WithDetails(
				&runtimepb.ContractMismatch{},
			)
			if err != nil {
				return err
			}
			return st.Err()
		}
	}
	return nil
}

const contractHeader = "agentz-runtime-contract"

// A rollout can replace the worker after its last readiness report. Readiness
// itself remains callable across versions to negotiate the available features.
func runtimeContract(method string) string {
	op, ok := runtimepb.Lookup(method)
	if !ok || method == runtimepb.Readiness_Check_FullMethodName {
		return ""
	}
	return strconv.FormatUint(uint64(op.Contract), 10)
}

func (a *callerAuth) reviewCaller(ctx context.Context) error {
	header := metadata.ValueFromIncomingContext(ctx, "authorization")
	if len(header) != 1 || !strings.HasPrefix(header[0], "Bearer ") {
		return status.Error(codes.Unauthenticated, "a bearer token is required")
	}
	token := strings.TrimPrefix(header[0], "Bearer ")
	hash := sha256.Sum256([]byte(token))
	a.mu.Lock()
	known := time.Now().Before(a.reviewed[hash])
	a.mu.Unlock()
	if known {
		return nil
	}

	review, err := a.kube.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{
		Spec: authenticationv1.TokenReviewSpec{Token: token, Audiences: []string{a.audience}},
	}, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "review caller token", slog.Any("err", err))
		return status.Error(codes.Unavailable, "the caller's token could not be reviewed")
	}
	if !review.Status.Authenticated || !slices.Contains(review.Status.Audiences, a.audience) || !slices.Contains(a.callers, review.Status.User.Username) {
		return status.Error(codes.PermissionDenied, "this caller is not allowed")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Only accepted tokens are kept, so this holds a few rotations per caller.
	now := time.Now()
	maps.DeleteFunc(a.reviewed, func(_ [sha256.Size]byte, until time.Time) bool { return !now.Before(until) })
	a.reviewed[hash] = now.Add(reviewTTL)
	return nil
}

// localConnect finds a restarted server soon after its pod is ready. The few
// clients are in the same cluster, so gRPC's two minute backoff protects nothing.
var localConnect = grpc.ConnectParams{
	Backoff: backoff.Config{
		BaseDelay:  250 * time.Millisecond,
		Multiplier: 1.6,
		Jitter:     0.2,
		MaxDelay:   2 * time.Second,
	},
	MinConnectTimeout: 3 * time.Second,
}

// Dial returns a client of a server in this cluster that AdmitCallers protects.
func Dial(addr, tokenFile string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	return grpc.NewClient(addr, append(opts,
		grpc.WithConnectParams(localConnect),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(CallerToken(tokenFile)),
		grpc.WithNoProxy(),
		grpc.WithDisableRetry(),
		grpc.WithDisableServiceConfig(),
	)...)
}

// CallerToken returns credentials that present the ServiceAccount token in
// path, following its rotation.
func CallerToken(path string) credentials.PerRPCCredentials {
	return callerToken{source: transport.NewCachedFileTokenSource(path)}
}

type callerToken struct{ source oauth2.TokenSource }

// GetRequestMetadata adds the token and the caller's contract to a call.
func (c callerToken) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	token, err := c.source.Token()
	if err != nil {
		return nil, status.Error(codes.Unauthenticated, err.Error())
	}
	headers := map[string]string{"authorization": "Bearer " + token.AccessToken}
	info, _ := credentials.RequestInfoFromContext(ctx)
	if contract := runtimeContract(info.Method); contract != "" {
		headers[contractHeader] = contract
	}
	return headers, nil
}

// RequireTransportSecurity allows the cluster's own network, where the token's
// audience limits it to the runtime.
func (callerToken) RequireTransportSecurity() bool { return false }
