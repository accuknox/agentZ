package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/scope"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type agents struct {
	pb.UnimplementedAgentLifecycleServer
	scopedTarget
	local agentexec.Local
	// slots serializes the count and creation of agents on a worker.
	slots sync.Mutex
}

// HostedAgents runs the same operations with a scope already verified by the
// local gateway, which wakes agents itself.
func HostedAgents(target configuration.Target, ns string, owner metav1.OwnerReference) pb.AgentLifecycleServer {
	return &agents{scopedTarget: hostedTarget(target, ns, owner)}
}

// BoundAgent reads the agent ref names on a worker. It refuses a replacement,
// and an agent that is not active yet or is being deleted.
func BoundAgent(ctx context.Context, reader client.Reader, ref *pb.AgentRef) (*api.Agent, error) {
	scope := scopedTarget{Target: configuration.Target{Reader: reader}}
	return scope.boundAgent(ctx, ref)
}

func (s *scopedTarget) boundAgent(ctx context.Context, ref *pb.AgentRef) (*api.Agent, error) {
	workspace := ref.GetScope().GetWorkspace().GetWorkspaceId()
	if ref.GetName() == "" || ref.GetUid() == "" || workspace == "" {
		// The scope is judged first, as for a complete identity.
		if _, err := s.scope(ctx, ref.GetScope()); err != nil {
			return nil, err
		}
		return nil, status.Error(codes.InvalidArgument, "agent identity is required")
	}
	key := client.ObjectKey{
		Namespace: api.ScopeNamespace(api.ResourceScopeWorkspace, workspace),
		Name:      ref.Name,
	}
	if s.hosted != nil {
		key.Namespace = s.hosted.Namespace
	}
	agt := &api.Agent{}
	var readErr error
	var read sync.WaitGroup
	read.Go(func() { readErr = s.Get(ctx, key, agt) })
	_, err := s.scope(ctx, ref.Scope)
	read.Wait()
	// Nothing read from an unverified scope is used.
	if err != nil {
		return nil, err
	}
	if client.IgnoreNotFound(readErr) != nil {
		return nil, readErr
	}
	gone := apierrors.IsNotFound(readErr) || string(agt.UID) != ref.Uid || agt.Annotations[configuration.ResourceID] != ref.ResourceId
	if gone || !configuration.Live(agt) {
		return nil, status.Error(codes.NotFound, "The agent was deleted or replaced")
	}
	return agt, nil
}

// AgentsFull explains a cluster without a free agent slot.
func AgentsFull(limit int) string {
	return fmt.Sprintf("All %d agent slots are in use. Delete an agent or raise the agent limit in the cluster's Helm values.", limit)
}

func slotsExhausted(message string) error {
	st, err := status.New(codes.ResourceExhausted, message).WithDetails(&pb.AgentSlotsExhausted{})
	if err != nil {
		return err
	}
	return st.Err()
}

// SlotsExhausted reports whether err refuses an agent for want of a slot.
func SlotsExhausted(err error) bool {
	return slices.ContainsFunc(status.Convert(err).Details(), func(detail any) bool {
		_, ok := detail.(*pb.AgentSlotsExhausted)
		return ok
	})
}

// agentRecord leaves out scripts and environment, which no caller shows.
func agentRecord(agt *api.Agent) (*pb.AgentRecord, error) {
	spec := agt.Spec
	spec.Tools, spec.Env = nil, nil
	specJSON, statusJSON, err := recordJSON(spec, agt.Status)
	if err != nil {
		return nil, err
	}
	return &pb.AgentRecord{
		Name:       agt.Name,
		ResourceId: agt.Annotations[configuration.ResourceID],
		Uid:        string(agt.UID),
		Generation: agt.Generation,
		Decision:   agt.Annotations[configuration.Decision],
		CreatedAt:  timestamppb.New(agt.CreationTimestamp.Time),
		SpecJson:   specJSON,
		StatusJson: statusJSON,
		Staged:     configuration.Staged(agt),
	}, nil
}

// maxAgentPage leaves room for the rest of a reply.
const maxAgentPage = 200 << 10

// List includes staged and terminating agents, which hold a slot.
func (s *agents) List(ctx context.Context, req *pb.ListAgentsRequest) (*pb.AgentPage, error) {
	meta, err := s.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	if req.Name != "" {
		agt := &api.Agent{}
		err := s.Get(ctx, client.ObjectKey{Namespace: meta.Namespace, Name: req.Name}, agt)
		if apierrors.IsNotFound(err) {
			return &pb.AgentPage{}, nil
		}
		if err != nil {
			return nil, err
		}
		record, err := agentRecord(agt)
		return &pb.AgentPage{Items: []*pb.AgentRecord{record}}, err
	}
	// Instructions vary widely in size, so a page that is too large is read
	// again with fewer agents.
	for limit := int64(32); ; limit /= 2 {
		var list api.AgentList
		err := s.Target.List(ctx, &list, client.InNamespace(meta.Namespace), client.Limit(limit), client.Continue(req.PageToken))
		if err != nil {
			return nil, err
		}
		page := &pb.AgentPage{NextPageToken: list.Continue}
		for i := range list.Items {
			record, err := agentRecord(&list.Items[i])
			if err != nil {
				return nil, err
			}
			page.Items = append(page.Items, record)
		}
		if limit == 1 || proto.Size(page) <= maxAgentPage {
			return page, nil
		}
	}
}

// Read sends an agent and its tools as they were at one moment.
func (s *agents) Read(req *pb.ReadAgentRequest, stream grpc.ServerStreamingServer[pb.AgentRecordChunk]) error {
	ctx := stream.Context()
	meta, err := s.scope(ctx, req.GetScope())
	if err != nil {
		return err
	}
	agt := &api.Agent{}
	err = s.Get(ctx, client.ObjectKey{Namespace: meta.Namespace, Name: req.Name}, agt)
	if apierrors.IsNotFound(err) || err == nil && !configuration.Live(agt) {
		return status.Error(codes.NotFound, "The agent no longer exists")
	}
	if err != nil {
		return err
	}
	record, err := agentRecord(agt)
	if err != nil {
		return err
	}
	if record.ToolsJson, err = json.Marshal(agt.Spec.Tools); err != nil {
		return err
	}
	data, err := proto.Marshal(record)
	if err != nil {
		return err
	}
	return sendChunks(bytes.NewReader(data), func(chunk []byte) error {
		return stream.Send(&pb.AgentRecordChunk{Data: chunk})
	})
}

// maxAgentRecord holds an agent with every tool and instruction it may have.
const maxAgentRecord = 4 << 20

// ReadRemoteAgent reads an agent and its tools from the cluster at the other
// end of conn.
func ReadRemoteAgent(ctx context.Context, conn grpc.ClientConnInterface, req *pb.ReadAgentRequest) (*pb.AgentRecord, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := pb.NewAgentLifecycleClient(conn).Read(ctx, req)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(&chunkReader{
		next: func() ([]byte, error) {
			chunk, err := stream.Recv()
			return chunk.GetData(), err
		},
	}, maxAgentRecord+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAgentRecord {
		return nil, status.Error(codes.ResourceExhausted, "The agent is too large")
	}
	record := &pb.AgentRecord{}
	return record, proto.Unmarshal(data, record)
}

func applyAgentSettings(agt *api.Agent, raw []byte, actor string) error {
	var req gatewayapi.UpdateAgentRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return status.Error(codes.InvalidArgument, "Invalid agent configuration")
	}
	ref := func(ref gatewayapi.ResourceReference) api.ResourceReference {
		return api.ResourceReference{Scope: api.ResourceScope(ref.Scope), Name: ref.Name}
	}
	if req.Appearance != nil {
		agt.Spec.Appearance = req.Appearance
	}
	if req.Env != nil {
		agt.Spec.Env = make([]corev1.EnvVar, 0, len(*req.Env))
		for _, key := range slices.Sorted(maps.Keys(*req.Env)) {
			agt.Spec.Env = append(agt.Spec.Env, corev1.EnvVar{Name: key, Value: (*req.Env)[key]})
		}
	}
	if req.Sandbox != nil {
		agt.Spec.SandboxRef = ref(*req.Sandbox)
	}
	if req.AutoArchiveHours != nil {
		agt.Spec.AutoArchiveHours = *req.AutoArchiveHours
	}
	if req.Skills != nil {
		agt.Spec.Skills = make([]api.ResourceReference, 0, len(*req.Skills))
		for _, skill := range *req.Skills {
			agt.Spec.Skills = append(agt.Spec.Skills, ref(skill))
		}
	}
	if req.Browser != nil {
		agt.Spec.Browser.Enabled = req.Browser.Enabled
	}
	if req.Memory != nil {
		agt.Spec.Memory.Enabled = req.Memory.Enabled
	}
	if cfg := req.Opencode; cfg != nil {
		if cfg.Instruction != nil {
			agt.Spec.Instruction = *cfg.Instruction
		}
		if cfg.OverrideBaseInstructions != nil {
			agt.Spec.OverrideBaseInstructions = *cfg.OverrideBaseInstructions
		}
	}
	agt.Spec.LastModifiedByUserID = actor
	return nil
}

func applyAgentTool(agt *api.Agent, change *pb.AgentToolChange, actor string) error {
	index := slices.IndexFunc(agt.Spec.Tools, func(tool api.AgentTool) bool { return tool.Name == change.Name })
	if change.Create != (index < 0) {
		return status.Error(codes.Aborted, "The agent's tools changed during the request")
	}
	agt.Spec.LastModifiedByUserID = actor
	if len(change.ToolJson) == 0 {
		agt.Spec.Tools = slices.Delete(agt.Spec.Tools, index, index+1)
		return nil
	}
	var tool api.AgentTool
	if err := json.Unmarshal(change.ToolJson, &tool); err != nil || tool.Name != change.Name {
		return status.Error(codes.InvalidArgument, "Invalid tool")
	}
	if change.Create {
		agt.Spec.Tools = append(agt.Spec.Tools, tool)
	} else {
		agt.Spec.Tools[index] = tool
	}
	return nil
}

// Stage reserves the name and a slot with an agent the controllers ignore.
func (s *agents) Stage(ctx context.Context, req *pb.AgentWrite) (*pb.AgentRecord, error) {
	change := req.GetChange()
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	meta.Name = change.Name
	meta.Labels = map[string]string{"app.kubernetes.io/managed-by": "agentz-agent-gateway"}
	agt := &api.Agent{
		ObjectMeta: meta,
		Spec:       api.AgentSpec{Telemetry: api.TelemetryConfig{Enabled: true}},
	}
	agt.Spec.CreatedByUserID = change.Scope.ActorId
	if err := applyAgentSettings(agt, req.SettingsJson, change.Scope.ActorId); err != nil {
		return nil, err
	}

	s.slots.Lock()
	defer s.slots.Unlock()
	existing := &api.Agent{}
	err = s.Get(ctx, client.ObjectKeyFromObject(agt), existing)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	found := err == nil
	if found && configuration.Staged(existing) && existing.Annotations[configuration.ResourceID] != change.ResourceId {
		// The control plane gives a name to one agent at a time, so this stage
		// belongs to a creation it has given up on.
		if err := configuration.Delete(ctx, s.Target, existing); err != nil {
			return nil, agentError(err)
		}
		found = false
	}
	if !found && s.hosted == nil {
		used, limit, err := s.agentSlots(ctx, change.Scope.Workspace.OrganizationId)
		if err != nil {
			return nil, err
		}
		if used >= limit {
			return nil, slotsExhausted(AgentsFull(limit))
		}
	}
	if err := configuration.Stage(ctx, s.Target, agt, change); err != nil {
		return nil, agentError(err)
	}
	return agentRecord(agt)
}

func (s *agents) agentSlots(ctx context.Context, organizationID string) (used, limit int, err error) {
	name := api.ScopeNamespace(api.ResourceScopeOrganisation, organizationID)
	var tenant api.Tenant
	if err := s.Get(ctx, client.ObjectKey{Name: name}, &tenant); err != nil {
		return 0, 0, fmt.Errorf("get Tenant: %w", err)
	}
	if tenant.Spec.TierSpec == nil {
		return 0, 0, status.Error(codes.FailedPrecondition, "This cluster has no agent limit yet")
	}
	agents, err := scope.TenantAgents(ctx, s.Reader, name)
	return len(agents), int(tenant.Spec.TierSpec.Agents.Count), err
}

func agentError(err error) error {
	if cause, ok := apierrors.StatusCause(err, api.AgentQuotaExceededCause); ok {
		return slotsExhausted(cause.Message)
	}
	switch {
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return admissionError(err, "The agent's configuration was not accepted")
	case apierrors.IsNotFound(err):
		return status.Error(codes.NotFound, "The agent no longer exists")
	case apierrors.IsConflict(err):
		return status.Error(codes.Aborted, "The agent changed during the request")
	}
	return err
}

// Save activates a bound stage or conditionally edits a live agent.
func (s *agents) Save(ctx context.Context, req *pb.AgentWrite) (*pb.AgentRecord, error) {
	return s.decide(ctx, req.GetChange(), req)
}

// Resolve closes an uncertain save without submitting its contents again.
func (s *agents) Resolve(ctx context.Context, change *pb.ConfigurationChange) (*pb.AgentRecord, error) {
	return s.decide(ctx, change, nil)
}

func (s *agents) decide(ctx context.Context, change *pb.ConfigurationChange, req *pb.AgentWrite) (*pb.AgentRecord, error) {
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	agt := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: change.Name, Namespace: meta.Namespace},
	}
	var apply func() error
	if req != nil {
		apply = func() error {
			if configuration.Staged(agt) {
				return nil
			}
			if req.Tool != nil {
				return applyAgentTool(agt, req.Tool, change.Scope.ActorId)
			}
			return applyAgentSettings(agt, req.SettingsJson, change.Scope.ActorId)
		}
	}
	if err := configuration.Decide(ctx, s.Target, agt, change, apply); err != nil {
		return nil, agentError(err)
	}
	return agentRecord(agt)
}

// Delete removes one incarnation of an agent. It never touches a replacement
// with the same name, which can only exist once the original object is gone.
func (s *agents) Delete(ctx context.Context, ref *pb.AgentRef) (*pb.AgentDeletion, error) {
	ns, err := s.deletionNamespace(ctx, ref.GetScope())
	if err != nil {
		return nil, err
	}
	if ref.Name == "" {
		return nil, status.Error(codes.InvalidArgument, "agent identity is required")
	}
	// Secrets can name their agent without owning a reference to it. Read them
	// before the agent, so a retry cannot pick up those of a replacement.
	var secrets api.SecretList
	if err := s.Target.List(ctx, &secrets, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	agt := &api.Agent{}
	err = s.Get(ctx, client.ObjectKey{Namespace: ns, Name: ref.Name}, agt)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	uid := types.UID(ref.Uid)
	found := err == nil
	if found && uid == "" && ref.ResourceId == "" {
		return nil, status.Error(codes.FailedPrecondition, "The agent's identity could not be confirmed")
	}
	if found && uid == "" && agt.Annotations[configuration.ResourceID] == ref.ResourceId {
		uid = agt.UID
	}
	original := found && agt.UID == uid
	pending := original
	if original && agt.DeletionTimestamp.IsZero() {
		pre := client.Preconditions{UID: &agt.UID}
		err := s.Target.Delete(ctx, agt, pre, client.PropagationPolicy(metav1.DeletePropagationForeground))
		if client.IgnoreNotFound(err) != nil {
			return nil, err
		}
	}

	owned := func(obj client.Object, named bool) bool {
		for _, owner := range obj.GetOwnerReferences() {
			if owner.Kind == "Agent" {
				return uid != "" && owner.UID == uid
			}
		}
		return named && (original || !found)
	}
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if !owned(secret, secret.Spec.AgentRef.Name == ref.Name) {
			continue
		}
		pending = true
		// A stored value needs the controller's OpenBao cleanup finalizer first.
		unprotected := secret.Spec.Revision != "" && !slices.Contains(secret.Finalizers, api.SecretFinalizer)
		if !secret.DeletionTimestamp.IsZero() || unprotected {
			continue
		}
		err := s.Target.Delete(ctx, secret, client.Preconditions{UID: &secret.UID})
		if client.IgnoreNotFound(err) != nil {
			return nil, err
		}
	}
	if pending {
		return &pb.AgentDeletion{}, nil
	}

	// An agent deleted elsewhere can disappear before garbage collection
	// reaches its home and its work.
	home := &corev1.PersistentVolumeClaim{}
	err = s.Get(ctx, client.ObjectKey{Namespace: ns, Name: ref.Name + api.AgentHomeSuffix}, home)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	if err == nil && owned(home, false) {
		return &pb.AgentDeletion{}, nil
	}
	var schedules api.WorkflowScheduleList
	if err := s.Target.List(ctx, &schedules, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	for i := range schedules.Items {
		if owned(&schedules.Items[i], schedules.Items[i].Spec.AgentName == ref.Name) {
			return &pb.AgentDeletion{}, nil
		}
	}
	if s.hosted == nil {
		var definitions api.WorkflowDefinitionList
		if err := s.Target.List(ctx, &definitions, client.InNamespace(ns)); err != nil {
			return nil, err
		}
		for i := range definitions.Items {
			if owned(&definitions.Items[i], definitions.Items[i].Spec.AgentName == ref.Name) {
				return &pb.AgentDeletion{}, nil
			}
		}
	}
	var runs api.WorkflowRunList
	if err := s.Target.List(ctx, &runs, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	for i := range runs.Items {
		if owned(&runs.Items[i], runs.Items[i].Spec.AgentName == ref.Name) {
			return &pb.AgentDeletion{}, nil
		}
	}
	return &pb.AgentDeletion{Complete: true}, nil
}

// Wake starts a sleeping agent, or keeps an awake one up.
func (s *agents) Wake(ctx context.Context, req *pb.WakeAgentRequest) (*pb.WakeAgentResponse, error) {
	if s.hosted != nil {
		return nil, status.Error(codes.Unimplemented, "the gateway wakes hosted agents")
	}
	agt, err := BoundAgent(ctx, s.Reader, req.GetAgent())
	if err != nil {
		return nil, err
	}
	err = s.local.Wake(ctx, agt.Namespace, agt.Name, req.RetryFailed)
	if errors.Is(err, agentexec.ErrAsleep) {
		return &pb.WakeAgentResponse{Stopping: true}, nil
	}
	if err != nil {
		return nil, status.Error(codes.Unavailable, "The agent's activity could not be recorded")
	}
	return &pb.WakeAgentResponse{}, nil
}

// ActiveSessions reports whether an agent on this cluster runs a turn.
func ActiveSessions(ctx context.Context, reader client.Reader, agt *api.Agent) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	native, err := OpenAgent(ctx, reader, agentexec.Target{
		Namespace: agt.Namespace,
		Agent:     agt.Name,
		AgentUID:  string(agt.UID),
	})
	if err != nil {
		return false, err
	}
	active, err := native.SessionActiveWithResponse(ctx, agt.Name)
	if err != nil {
		return false, err
	}
	if active.JSON200 == nil {
		return false, fmt.Errorf("read active sessions: %s", active.Status())
	}
	return len(active.JSON200.Data) > 0, nil
}

// Models lists what an agent on this worker can use.
func (s *agents) Models(ctx context.Context, ref *pb.AgentRef) (*pb.AgentModels, error) {
	if s.hosted != nil {
		return nil, status.Error(codes.Unimplemented, "the gateway reads the models of hosted agents")
	}
	agt, err := BoundAgent(ctx, s.Reader, ref)
	if err != nil {
		return nil, err
	}
	ns, err := scope.SelectedNamespace(ctx, s.Reader, agt.Namespace, scope.Selection{
		Scope: agt.Spec.SandboxRef.Scope,
		Kind:  api.OrganizationResourceKindSandbox,
		Name:  agt.Spec.SandboxRef.Name,
	})
	if err != nil {
		return nil, err
	}
	sandbox := &api.Sandbox{}
	if err := s.Get(ctx, client.ObjectKey{Namespace: ns, Name: agt.Spec.SandboxRef.Name}, sandbox); err != nil {
		return nil, err
	}
	catalog, err := AgentModelCatalog(ctx, s.Reader, sandbox)
	if err != nil {
		return nil, err
	}
	models := &pb.AgentModels{}
	for _, entry := range catalog {
		models.Models = append(models.Models, &pb.AgentModel{
			ProviderId: entry.ProviderId,
			ModelId:    entry.ModelId,
			Providers:  entry.Providers,
		})
	}
	return models, nil
}

// AgentModelCatalog names the models of a sandbox and the brands behind them.
func AgentModelCatalog(ctx context.Context, reader client.Reader, sandbox *api.Sandbox) ([]gatewayapi.AgentModelCatalogEntry, error) {
	catalog := make([]gatewayapi.AgentModelCatalogEntry, 0, len(sandbox.Spec.Inference.Models))
	providers := make(map[client.ObjectKey]string)
	for _, model := range sandbox.Spec.Inference.Models {
		members := []api.InferencePoolMember{{
			Scope:    model.Scope,
			Provider: model.Provider,
			Model:    model.Model,
		}}
		memberNamespace := sandbox.Namespace
		if model.Provider == api.InferencePoolProvider {
			namespace, err := scope.Namespace(ctx, reader, sandbox.Namespace, model.Scope)
			if err != nil {
				return nil, err
			}
			var pool api.InferencePool
			key := client.ObjectKey{Namespace: namespace, Name: model.Model}
			if err := reader.Get(ctx, key, &pool); err != nil {
				return nil, err
			}
			members = pool.Spec.Members
			memberNamespace = pool.Namespace
		}
		entry := gatewayapi.AgentModelCatalogEntry{
			ProviderId: model.Provider,
			ModelId:    model.Model,
			Providers:  []string{},
		}
		for _, member := range members {
			namespace, err := scope.SelectedNamespace(ctx, reader, memberNamespace, scope.Selection{
				Scope: member.Scope,
				Kind:  api.OrganizationResourceKindInferenceProvider,
				Name:  member.Provider,
			})
			if err != nil {
				return nil, err
			}
			key := client.ObjectKey{Namespace: namespace, Name: member.Provider}
			brand, found := providers[key]
			if !found {
				var provider api.InferenceProvider
				if err := reader.Get(ctx, key, &provider); err != nil {
					return nil, err
				}
				switch provider.Spec.Kind {
				case api.InferenceProviderKindOpenAICodex:
					brand = "codex"
				case api.InferenceProviderKindClaudeSubscription:
					brand = "claude"
				default:
					brand = provider.Spec.CatalogProvider
				}
				providers[key] = brand
			}
			if !slices.Contains(entry.Providers, brand) {
				entry.Providers = append(entry.Providers, brand)
			}
		}
		catalog = append(catalog, entry)
	}
	return catalog, nil
}
