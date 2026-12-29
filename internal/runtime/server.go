// Package runtime serves the operations that act on the cluster it runs in.
package runtime

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	baoapi "github.com/openbao/openbao/api/v2"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/controller-runtime/pkg/client"
	visibility "sigs.k8s.io/kueue/client-go/clientset/versioned/typed/visibility/v1beta2"

	"github.com/accuknox/agentz/internal/compute"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Config describes the cluster the runtime acts on.
type Config struct {
	Delegations     runtimepb.DelegationsServer
	WorkflowResults *WorkflowResults
	WorkflowObjects workflow.Objects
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
	// Namespace holds the AgentZ release.
	Namespace string
	// StepFiles reads this cluster's bucket. Step file downloads are
	// unsupported without it. Its PublicEndpoint allows direct downloads.
	StepFiles *StepFiles
	// Updates tells that this cluster installs authorized releases itself.
	Updates bool
	// Skills stores this cluster's immutable skills. Skill operations are
	// unsupported without it.
	Skills *skill.Client
}

// Register binds the cluster operations and returns the status check for periodic reports.
func Register(ctx context.Context, target grpc.ServiceRegistrar, cfg Config) func(context.Context) *runtimepb.Status {
	server := &services{ServiceRegistrar: target, contracts: runtimepb.Contracts()}
	worker := scopedTarget{
		Target:       configuration.Target{Reader: cfg.APIReader, Writer: cfg.Client},
		destinations: cfg.Destinations,
		leases:       cfg.Kube.CoordinationV1(),
	}
	ready := &readiness{cfg: cfg}
	runtimepb.RegisterReadinessServer(server, ready)
	if cfg.Observations != nil {
		runtimepb.RegisterObservationsServer(server, &observations{client: cfg.Observations})
	}
	var authorizations *Authorizations
	if cfg.OpenBao != nil {
		credentials := newCredentialServer(cfg, worker)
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
	runtimepb.RegisterConversationsServer(server, &conversations{reader: cfg.APIReader, local: local})
	runs := &workflows{
		scopedTarget: worker,
		client:       cfg.Client,
		local:        local,
		objects:      &cfg.WorkflowObjects,
	}
	runtimepb.RegisterWorkflowsServer(server, workflowServer{runs})
	runtimepb.RegisterEvaluationsServer(server, &LocalEvaluations{runs: runs})
	if cfg.Skills != nil {
		runtimepb.RegisterSkillsServer(server, skillServer{&LocalSkills{scopedTarget: worker, lists: cfg.APIReader, store: cfg.Skills}})
	}
	runtimepb.RegisterComputeServer(server, &computeServer{reader: cfg.APIReader, source: cfg.Compute})
	runtimepb.RegisterSandboxesServer(server, &sandboxes{scopedTarget: worker})
	runtimepb.RegisterWorkflowSchedulesServer(server, &workflowSchedules{scopedTarget: worker})
	runtimepb.RegisterInferenceServer(server, &inferenceServer{scopedTarget: worker, authorizations: authorizations})
	runtimepb.RegisterMCPConnectionsServer(server, &mcpConnections{scopedTarget: worker})
	runtimepb.RegisterGuardrailsServer(server, &guardrailServer{scopedTarget: worker, openBao: cfg.OpenBao})
	slices.SortFunc(server.features, func(a, b *runtimepb.Feature) int { return strings.Compare(a.Name, b.Name) })
	ready.features = server.features
	return ready.status
}

type services struct {
	grpc.ServiceRegistrar
	contracts map[string]uint32
	features  []*runtimepb.Feature
}

// RegisterService advertises exactly the operations enabled on this worker.
func (s *services) RegisterService(desc *grpc.ServiceDesc, impl any) {
	s.ServiceRegistrar.RegisterService(desc, impl)
	name := desc.ServiceName[strings.LastIndexByte(desc.ServiceName, '.')+1:]
	s.features = append(s.features, &runtimepb.Feature{Name: name, Contract: s.contracts[name]})
}

type readiness struct {
	runtimepb.UnimplementedReadinessServer
	cfg      Config
	features []*runtimepb.Feature
}

// Check reports whether AgentZ can run agents in this cluster.
func (r *readiness) Check(ctx context.Context, _ *runtimepb.CheckRequest) (*runtimepb.Status, error) {
	return r.status(ctx), nil
}

func (r *readiness) status(ctx context.Context) *runtimepb.Status {
	current := &runtimepb.Status{
		Features:   r.features,
		ObservedAt: timestamppb.Now(),
		Checks:     []*runtimepb.Check{r.kubernetes(ctx), r.manager(ctx), r.organization(ctx)},
	}
	if r.cfg.WorkflowResults != nil {
		current.WorkflowResultsPending = r.cfg.WorkflowResults.pending.Load()
	}
	current.StepResultsPending = pendingSteps(ctx, r.cfg.Client)
	current.UpdateNotice = r.updateNotice(ctx)
	capacity, err := readCapacity(ctx, r.cfg.Client)
	if err != nil {
		slog.WarnContext(ctx, "read cluster capacity", slog.Any("err", err))
	}
	current.Capacity = capacity
	return current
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
			available := condition.Type == appsv1.DeploymentAvailable && condition.Status == corev1.ConditionTrue
			if available {
				check.Ready = true
				return check
			}
		}
	}
	check.Message = "Agents cannot start or change because the manager is unavailable. Ask the cluster's administrator to check the manager deployment."
	return check
}

// observations passes Lens requests to the observer, which owns captured detail.
type observations struct {
	runtimepb.UnimplementedObservationsServer
	client runtimepb.ObservationsClient
}

// Retire asks the observer to remove the detail of a workspace.
func (o *observations) Retire(ctx context.Context, req *runtimepb.WorkspaceRef) (*runtimepb.ObservationRetirement, error) {
	return o.client.Retire(ctx, req)
}

// Purge asks the observer to remove the detail of one external agent or app.
func (o *observations) Purge(ctx context.Context, req *runtimepb.ObservationOwner) (*emptypb.Empty, error) {
	return o.client.Purge(ctx, req)
}

// Read streams the requested values from the observer.
func (o *observations) Read(req *runtimepb.ReadObservationsRequest, stream grpc.ServerStreamingServer[runtimepb.ObservedChunk]) error {
	source, err := o.client.Read(stream.Context(), req)
	if err != nil {
		return err
	}
	for {
		chunk, err := source.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := stream.Send(chunk); err != nil {
			return err
		}
	}
}
