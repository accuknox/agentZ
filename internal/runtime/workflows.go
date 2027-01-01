package runtime

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/resourceversion"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/workflow"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// workflows publishes revisions and admits runs on the agent’s cluster.
type workflows struct {
	pb.UnimplementedWorkflowsServer
	scopedTarget
	// client reads runs from a cache, so listing them costs the API server
	// nothing.
	client  client.Client
	local   agentexec.Local
	objects *workflow.Objects
}

func invalidWorkflow(message string, fields []gatewayapi.FieldError) error {
	detail := &pb.WorkflowInvalid{}
	for _, field := range fields {
		detail.Fields = append(detail.Fields, &pb.WorkflowInvalid_Field{Field: field.Field, Message: field.Message})
	}
	st, err := status.New(codes.InvalidArgument, message).WithDetails(detail)
	if err != nil {
		return err
	}
	return st.Err()
}

// WorkflowFields returns the fields a cluster refused, or nil.
func WorkflowFields(err error) []gatewayapi.FieldError {
	for _, detail := range status.Convert(err).Details() {
		invalid, ok := detail.(*pb.WorkflowInvalid)
		if !ok {
			continue
		}
		fields := make([]gatewayapi.FieldError, 0, len(invalid.Fields))
		for _, field := range invalid.Fields {
			fields = append(fields, gatewayapi.FieldError{Field: field.Field, Message: field.Message})
		}
		return fields
	}
	return nil
}

func workflowError(err error) error {
	switch {
	case err == nil:
		return nil
	case apierrors.IsNotFound(err):
		return status.Error(codes.NotFound, "The workflow or run no longer exists")
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		if fields := causes(err, "spec.continue_run"); len(fields) > 0 {
			return invalidWorkflow("The run cannot be continued", fields)
		}
		if fields := causes(err, "spec.inputs"); len(fields) > 0 {
			return invalidWorkflow("The inputs do not match the workflow", fields)
		}
		return status.Error(codes.InvalidArgument, "The cluster did not accept the workflow: "+err.Error())
	case apierrors.IsConflict(err):
		return status.Error(codes.Aborted, "The workflow changed during the request")
	}
	return err
}

// causes returns what an invalid run reports under prefix. Admission validates
// inputs against the exact revision it pins, including on a concurrent publish.
func causes(err error, prefix string) []gatewayapi.FieldError {
	var invalid *apierrors.StatusError
	if !errors.As(err, &invalid) || invalid.ErrStatus.Details == nil {
		return nil
	}
	var fields []gatewayapi.FieldError
	for _, cause := range invalid.ErrStatus.Details.Causes {
		if !strings.HasPrefix(cause.Field, prefix) {
			continue
		}
		fields = append(fields, gatewayapi.FieldError{
			Field:   strings.TrimPrefix(cause.Field, "spec."),
			Message: cause.Message,
		})
	}
	return fields
}

func workflowRecord(definition *api.Workflow) *pb.WorkflowRecord {
	return &pb.WorkflowRecord{
		Name:       definition.Name,
		ResourceId: definition.Annotations[configuration.ResourceID],
		Uid:        string(definition.UID),
		Generation: definition.Generation,
		Decision:   definition.Annotations[configuration.Decision],
		Staged:     configuration.Staged(definition),
		Revision:   definition.Spec.Revision,
	}
}

// HostedWorkflows applies publications locally after PostgreSQL has stored the revision.
func HostedWorkflows(target configuration.Target, ns string, local agentexec.Local) *workflows {
	return &workflows{
		scopedTarget: hostedTarget(target, ns, metav1.OwnerReference{}),
		local:        local,
	}
}

// workflowServer handles the streamed publication for a worker.
type workflowServer struct{ *workflows }

// Publish reassembles one bounded definition before committing it.
func (s workflowServer) Publish(stream grpc.ClientStreamingServer[pb.WorkflowWrite, pb.WorkflowRecord]) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	if req.Agent == nil || req.Change == nil || len(req.DefinitionJson) != 0 {
		return status.Error(codes.InvalidArgument, "expected workflow identity")
	}
	reader := &chunkReader{next: func() ([]byte, error) {
		msg, err := stream.Recv()
		return msg.GetDefinitionJson(), err
	}}
	req.DefinitionJson, err = io.ReadAll(io.LimitReader(reader, workflow.MaxDefinitionBytes+1))
	if err != nil {
		return err
	}
	if len(req.DefinitionJson) > workflow.MaxDefinitionBytes {
		return status.Error(codes.ResourceExhausted, "workflow exceeds revision size limit")
	}
	item, err := s.workflows.Publish(stream.Context(), req)
	if err != nil {
		return err
	}
	return stream.SendAndClose(item)
}

// PublishRemoteWorkflow sends one publication in bounded link messages.
func PublishRemoteWorkflow(ctx context.Context, remote pb.WorkflowsClient, req *pb.WorkflowWrite) (*pb.WorkflowRecord, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := remote.Publish(ctx)
	if err != nil {
		return nil, err
	}
	err = stream.Send(&pb.WorkflowWrite{Agent: req.Agent, Change: req.Change})
	if err == nil {
		err = sendChunks(bytes.NewReader(req.DefinitionJson), func(data []byte) error {
			return stream.Send(&pb.WorkflowWrite{DefinitionJson: data})
		})
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return stream.CloseAndRecv()
}

func (s *workflows) checkSkills(ctx context.Context, agt *api.Agent, definition *gatewayapi.Workflow) error {
	assigned := map[string]bool{}
	for _, skill := range agt.Spec.Skills {
		assigned[skill.Name] = true
	}
	var available map[string]bool
	var missing []gatewayapi.FieldError
	for i, node := range definition.Nodes {
		for j, name := range ptr.Deref(node.PreferredSkills, nil) {
			if assigned[name] {
				continue
			}
			// The agent can also create skills in its home, which only it can list.
			if available == nil {
				var err error
				if available, err = s.agentSkills(ctx, agt); err != nil {
					return err
				}
			}
			if available[name] {
				continue
			}
			missing = append(missing, gatewayapi.FieldError{
				Field:   fmt.Sprintf("nodes.%d.preferred_skills.%d", i, j),
				Message: fmt.Sprintf("the agent has no skill named %q on its cluster", name),
			})
		}
	}
	if len(missing) > 0 {
		return invalidWorkflow("The workflow prefers skills the agent does not have", missing)
	}
	return nil
}

type skillList struct {
	Data []gatewayapi.OpencodeSkillInfo `json:"data"`
}

func (s *workflows) agentSkills(ctx context.Context, agt *api.Agent) (map[string]bool, error) {
	starting := status.Error(codes.FailedPrecondition, "The agent is starting, so its skills could not be checked. Publish again shortly.")
	err := s.local.Wake(ctx, agt.Namespace, agt.Name, true)
	if errors.Is(err, agentexec.ErrAsleep) {
		return nil, starting
	}
	if err != nil {
		return nil, fmt.Errorf("wake agent: %w", err)
	}
	transport, err := AgentTransport(ctx, s.Reader, agentexec.Target{
		Namespace: agt.Namespace,
		Agent:     agt.Name,
		AgentUID:  string(agt.UID),
	})
	if errors.Is(err, agentexec.ErrAsleep) {
		return nil, starting
	}
	if err != nil {
		return nil, err
	}
	query := url.Values{"location[directory]": {"/home/agentz"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://opencode/api/skill?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, status.Error(codes.Unavailable, "The agent's skills could not be read")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, status.Errorf(codes.Unavailable, "The agent's skills could not be read: %s", resp.Status)
	}
	var listed skillList
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
		return nil, status.Error(codes.Unavailable, "The agent's skills could not be read")
	}
	names := make(map[string]bool, len(listed.Data))
	for _, skill := range listed.Data {
		names[skill.Name] = true
	}
	return names, nil
}

// checkSchedules refuses a definition that saved schedules could no longer run.
func (s *workflows) checkSchedules(ctx context.Context, ns string, definition *gatewayapi.Workflow) error {
	var schedules api.WorkflowScheduleList
	if err := s.List(ctx, &schedules, client.InNamespace(ns)); err != nil {
		return err
	}
	var fields []gatewayapi.FieldError
	for i := range schedules.Items {
		schedule := &schedules.Items[i]
		other := schedule.Spec.AgentName != definition.AgentName || schedule.Spec.WorkflowName != definition.WorkflowName
		if other || !schedule.DeletionTimestamp.IsZero() {
			continue
		}
		issues, err := workflow.ValidateValues(schedule.Spec.Inputs.Raw, definition.Inputs, definition.ArbitraryJson, "inputs")
		if err != nil {
			return fmt.Errorf("validate schedule %q: %w", schedule.Name, err)
		}
		for _, issue := range issues {
			fields = append(fields, gatewayapi.FieldError{
				Field:   "schedules." + schedule.Name + "." + issue.Field,
				Message: issue.Message,
			})
		}
	}
	if len(fields) > 0 {
		return invalidWorkflow(
			"This version would invalidate saved schedule inputs. Adjust the definition or the affected schedules first",
			fields,
		)
	}
	return nil
}

// Stage reserves the name with a definition no run can use.
func (s *workflows) Stage(ctx context.Context, req *pb.WorkflowWrite) (*pb.WorkflowRecord, error) {
	change := req.GetChange()
	agt, err := s.boundAgent(ctx, req.GetAgent())
	if err != nil {
		return nil, err
	}
	name, ok := strings.CutPrefix(change.GetName(), agt.Name+".")
	if !ok || name == "" {
		return nil, status.Error(codes.InvalidArgument, "invalid workflow name")
	}
	definition := &api.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       agt.Namespace,
			Name:            change.Name,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(agt, api.SchemeGroupVersion.WithKind("Agent"))},
		},
		Spec: api.WorkflowSpec{
			AgentName:    agt.Name,
			WorkflowName: name,
			Revision:     change.OperationId,
		},
	}
	if s.objects != nil {
		definition.Finalizers = []string{workflow.RevisionFinalizer}
	}
	existing := &api.Workflow{}
	err = s.Get(ctx, client.ObjectKeyFromObject(definition), existing)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	abandoned := err == nil && configuration.Staged(existing) && existing.Annotations[configuration.ResourceID] != change.ResourceId
	if abandoned {
		// The control plane reserves a name for one workflow at a time, so it has
		// given up on the attempt that left this stage.
		if err := configuration.Delete(ctx, s.Target, existing); err != nil {
			return nil, workflowError(err)
		}
	}
	if err := configuration.Stage(ctx, s.Target, definition, change); err != nil {
		return nil, workflowError(err)
	}
	return workflowRecord(definition), nil
}

// Publish switches new runs to a complete revision in one update.
func (s *workflows) Publish(ctx context.Context, req *pb.WorkflowWrite) (*pb.WorkflowRecord, error) {
	record, err := s.publish(ctx, req)
	return s.settle(ctx, req.GetChange(), record, err)
}

func (s *workflows) publish(ctx context.Context, req *pb.WorkflowWrite) (*pb.WorkflowRecord, error) {
	agt, err := s.boundAgent(ctx, req.GetAgent())
	if err != nil {
		return nil, err
	}
	var graph gatewayapi.Workflow
	if err := json.Unmarshal(req.DefinitionJson, &graph); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid workflow definition")
	}
	if graph.AgentName != agt.Name || req.GetChange().GetName() != api.WorkflowName(agt.Name, graph.WorkflowName) {
		return nil, status.Error(codes.InvalidArgument, "the change names another workflow")
	}
	if _, err := s.sandbox(ctx, agt); err != nil {
		return nil, err
	}
	if err := s.checkSkills(ctx, agt, &graph); err != nil {
		return nil, err
	}
	if err := s.checkSchedules(ctx, agt.Namespace, &graph); err != nil {
		return nil, err
	}
	return s.decide(ctx, req.Change, func(w *api.Workflow) error {
		if !metav1.IsControlledBy(w, agt) {
			return status.Error(codes.Aborted, "workflow owner changed")
		}
		w.Spec.Revision = req.Change.OperationId
		if s.objects != nil {
			err := s.objects.Put(ctx, workflow.CurrentRevision(w), req.DefinitionJson)
			if err != nil {
				return fmt.Errorf("store workflow revision: %w", err)
			}
		}
		w.Spec.Title = graph.Title
		w.Spec.Summary = graph.Summary
		return nil
	})
}

// Resolve settles a publication whose reply was lost. The record's decision
// tells whether it took effect or is closed.
func (s *workflows) Resolve(ctx context.Context, change *pb.ConfigurationChange) (*pb.WorkflowRecord, error) {
	record, err := s.decide(ctx, change, nil)
	return s.settle(ctx, change, record, err)
}

// settle removes the stage of a creation that can no longer take effect. The
// control plane records this answer as final and never asks again, so a failed
// removal replaces it.
func (s *workflows) settle(ctx context.Context, change *pb.ConfigurationChange, record *pb.WorkflowRecord, err error) (*pb.WorkflowRecord, error) {
	switch status.Code(err) {
	case codes.OK:
		if !record.Staged {
			return record, nil
		}
	case codes.NotFound, codes.InvalidArgument, codes.FailedPrecondition, codes.Aborted:
	default:
		return nil, err
	}
	if err := s.discardStage(ctx, change); err != nil {
		return nil, err
	}
	return record, err
}

func (s *workflows) discardStage(ctx context.Context, change *pb.ConfigurationChange) error {
	ns, err := s.deletionNamespace(ctx, change.GetScope())
	if err != nil {
		return err
	}
	definition := &api.Workflow{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: change.GetName()},
	}
	return configuration.DiscardStage(ctx, s.Target, definition, change)
}

// decide switches the active revision or closes a change whose reply was lost.
func (s *workflows) decide(ctx context.Context, change *pb.ConfigurationChange, publish func(*api.Workflow) error) (*pb.WorkflowRecord, error) {
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	definition := &api.Workflow{
		ObjectMeta: metav1.ObjectMeta{Namespace: meta.Namespace, Name: change.Name},
	}
	var apply func() error
	if publish != nil {
		apply = func() error { return publish(definition) }
	}
	err = configuration.Decide(ctx, s.Target, definition, change, apply)
	closed := definition.Annotations[configuration.Decision] == "-"+change.OperationId+"."+change.Digest
	closed = closed && publish == nil && definition.Generation == change.Generation && status.Code(err) == codes.Aborted
	if err != nil && !closed {
		return nil, workflowError(err)
	}
	return workflowRecord(definition), nil
}

// Delete removes one incarnation of a workflow. Kubernetes removes the
// schedules and runs it owns first.
func (s *workflows) Delete(ctx context.Context, change *pb.ConfigurationChange) (*pb.WorkflowDeletion, error) {
	if change.GetUid() == "" && change.GetResourceId() != "" {
		// The control plane records the UID before it publishes, so only a stage
		// can be known by its resource ID alone.
		err := s.discardStage(ctx, change)
		return &pb.WorkflowDeletion{Complete: err == nil}, err
	}
	ns, err := s.deletionNamespace(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	if change.Name == "" || change.Uid == "" {
		return nil, status.Error(codes.InvalidArgument, "workflow identity is required")
	}
	definition := &api.Workflow{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: change.Name},
	}
	complete, err := s.remove(ctx, definition, change.Uid)
	return &pb.WorkflowDeletion{Complete: complete}, err
}

// remove deletes obj if it still has uid, and reports whether that incarnation
// is gone.
func (s *workflows) remove(ctx context.Context, obj client.Object, uid string) (bool, error) {
	err := s.Get(ctx, client.ObjectKeyFromObject(obj), obj)
	if apierrors.IsNotFound(err) || err == nil && string(obj.GetUID()) != uid {
		return true, nil
	}
	if err != nil || !obj.GetDeletionTimestamp().IsZero() {
		return false, err
	}
	pre := client.Preconditions{UID: new(types.UID(uid))}
	err = s.Target.Delete(ctx, obj, pre, client.PropagationPolicy(metav1.DeletePropagationForeground))
	if apierrors.IsConflict(err) {
		return true, nil
	}
	return false, client.IgnoreNotFound(err)
}

// WorkflowRunRecord describes a run for the control plane.
func WorkflowRunRecord(run *api.WorkflowRun) (*pb.WorkflowRunRecord, error) {
	record := &pb.WorkflowRunRecord{
		Name:      run.Name,
		Uid:       string(run.UID),
		CreatedAt: timestamppb.New(run.CreationTimestamp.Time),
		Deleting:  !run.DeletionTimestamp.IsZero(),
	}
	if owner := metav1.GetControllerOf(run); owner != nil && owner.Kind == "WorkflowSchedule" {
		record.ScheduleUid = string(owner.UID)
	}
	var err error
	if run.Spec.Delivery != nil {
		if record.DeliveryJson, err = json.Marshal(run.Spec.Delivery); err != nil {
			return nil, err
		}
	}
	record.DetailJson, err = json.Marshal(workflowstore.RunDetail(run))
	return record, err
}

// StartRun admits a run for the control plane.
func (s *workflows) StartRun(ctx context.Context, req *pb.StartRunRequest) (*pb.WorkflowRunRecord, error) {
	agt, err := s.boundAgent(ctx, req.GetAgent())
	if err != nil {
		return nil, err
	}
	run, err := LocalWorkflows{Target: s.Target}.Start(ctx, agt, req)
	if err != nil {
		return nil, err
	}
	return WorkflowRunRecord(run)
}

// LocalWorkflows starts runs in the cluster it runs in, with or without the
// control plane.
type LocalWorkflows struct {
	configuration.Target
}

// Start admits a run of the revision that is active when it is created. The
// caller has authorized agt. Repeating a request key returns the first run.
func (s LocalWorkflows) Start(ctx context.Context, agt *api.Agent, req *pb.StartRunRequest) (*api.WorkflowRun, error) {
	if req.WorkflowName == "" || req.RequestKey == "" {
		return nil, status.Error(codes.InvalidArgument, "a workflow and a request key are required")
	}
	run, err := s.plannedRun(ctx, agt, req)
	if err != nil {
		return nil, err
	}
	// A retry gets the run its first attempt created, even after the workflow
	// changed.
	planned := run.DeepCopy()
	err = s.Get(ctx, client.ObjectKeyFromObject(run), run)
	if apierrors.IsNotFound(err) {
		run = planned
		if err := s.admit(ctx, agt, run); err != nil {
			return nil, err
		}
		if req.ContinueRun != "" {
			if err := workflowstore.ContinueRun(ctx, s.Reader, run, req.ContinueRun); err != nil {
				return nil, workflowError(err)
			}
		}
		err = s.Create(ctx, run)
		if apierrors.IsAlreadyExists(err) {
			err = s.Get(ctx, client.ObjectKeyFromObject(run), run)
		}
	}
	if err != nil {
		return nil, workflowError(err)
	}
	same := run.Spec.AgentName == agt.Name && run.Spec.WorkflowName == req.WorkflowName
	if same && planned.Spec.ScheduleRef != nil {
		owner, schedule := metav1.GetControllerOf(run), metav1.GetControllerOf(planned)
		same = owner != nil && schedule != nil && owner.UID == schedule.UID
	}
	if !same {
		return nil, status.Error(codes.AlreadyExists, "Another run already uses this name")
	}
	return run, nil
}

func (s LocalWorkflows) plannedRun(ctx context.Context, agt *api.Agent, req *pb.StartRunRequest) (*api.WorkflowRun, error) {
	if req.ScheduleName != "" {
		schedule := &api.WorkflowSchedule{}
		err := s.Get(ctx, client.ObjectKey{Namespace: agt.Namespace, Name: req.ScheduleName}, schedule)
		if client.IgnoreNotFound(err) != nil {
			return nil, err
		}
		replaced := err != nil || string(schedule.UID) != req.ScheduleUid || !configuration.Live(schedule)
		other := schedule.Spec.AgentName != agt.Name || schedule.Spec.WorkflowName != req.WorkflowName
		if replaced || other {
			return nil, status.Error(codes.NotFound, "The schedule was deleted or replaced")
		}
		return workflowstore.RequestedRun(schedule, req.RequestKey), nil
	}
	var delivery *api.WorkflowDelivery
	if len(req.DeliveryJson) > 0 {
		if err := json.Unmarshal(req.DeliveryJson, &delivery); err != nil {
			return nil, status.Error(codes.InvalidArgument, "Invalid delivery")
		}
	}
	// admit binds the owner once it knows the workflow is live.
	return workflowstore.DirectRun(agt.Namespace, agt.Name, req.WorkflowName, metav1.OwnerReference{},
		req.InputsJson, req.TimeoutSeconds, req.WebhookApiKeyId, req.RequestKey, delivery), nil
}

func (s LocalWorkflows) admit(ctx context.Context, agt *api.Agent, run *api.WorkflowRun) error {
	definition, err := workflow.ActiveDefinition(ctx, s.Reader, agt.Namespace, agt.Name, run.Spec.WorkflowName)
	if err != nil {
		return workflowError(err)
	}
	if !metav1.IsControlledBy(definition, agt) {
		return status.Error(codes.NotFound, "workflow owner changed")
	}
	if run.Spec.ScheduleRef == nil {
		owner := metav1.NewControllerRef(definition, api.SchemeGroupVersion.WithKind("Workflow"))
		run.OwnerReferences = []metav1.OwnerReference{*owner}
	}
	return nil
}

const (
	// maxRunPage leaves room in a message for one more run.
	maxRunPage = 160 << 10
	// maxListedRun leaves inputs out of the list for larger runs.
	maxListedRun = 32 << 10
)

func listedRun(run *api.WorkflowRun) (*pb.WorkflowRunRecord, error) {
	record, err := WorkflowRunRecord(run)
	if err != nil || proto.Size(record) <= maxListedRun {
		return record, err
	}
	summary := *run
	summary.Spec.Inputs = apiextensionsv1.JSON{}
	return WorkflowRunRecord(&summary)
}

// ListRuns returns the runs that changed since a version the caller has seen.
func (s *workflows) ListRuns(req *pb.ListRunsRequest, stream grpc.ServerStreamingServer[pb.WorkflowRunPage]) error {
	ctx := stream.Context()
	meta, err := s.scope(ctx, req.GetAgent().GetScope())
	if err != nil {
		return err
	}
	after := cmp.Or(req.AfterVersion, "1")
	if _, err := resourceversion.CompareResourceVersion(after, after); err != nil {
		return status.Error(codes.InvalidArgument, "invalid version")
	}
	var list api.WorkflowRunList
	if err := s.client.List(ctx, &list, client.InNamespace(meta.Namespace)); err != nil {
		return err
	}
	var live []string
	var changed []*api.WorkflowRun
	for i := range list.Items {
		run := &list.Items[i]
		if req.Agent.Name != "" && run.Spec.AgentName != req.Agent.Name {
			continue
		}
		live = append(live, string(run.UID))
		order, err := resourceversion.CompareResourceVersion(run.ResourceVersion, after)
		if err != nil {
			return fmt.Errorf("version of run %s: %w", run.Name, err)
		}
		if req.AfterVersion == "" || order > 0 {
			changed = append(changed, run)
		}
	}
	slices.SortFunc(changed, func(a, b *api.WorkflowRun) int {
		order, _ := resourceversion.CompareResourceVersion(a.ResourceVersion, b.ResourceVersion)
		return order
	})
	page := &pb.WorkflowRunPage{Version: req.AfterVersion, More: true}
	flush := func() error {
		if err := stream.Send(page); err != nil {
			return err
		}
		page = &pb.WorkflowRunPage{Version: page.Version, More: true}
		return nil
	}
	size := 0
	for _, run := range changed {
		if size >= maxRunPage {
			if err := flush(); err != nil {
				return err
			}
			size = 0
		}
		record, err := listedRun(run)
		if err != nil {
			return err
		}
		size += proto.Size(record)
		page.Items = append(page.Items, record)
		page.Version = run.ResourceVersion
	}
	size = proto.Size(page)
	for _, uid := range live {
		n := protowire.SizeTag(4) + protowire.SizeBytes(len(uid))
		if size+n > maxRunPage {
			if err := flush(); err != nil {
				return err
			}
			size = proto.Size(page)
		}
		page.LiveUids = append(page.LiveUids, uid)
		size += n
	}
	page.More = false
	return stream.Send(page)
}

// GetRun reads one run, including its pinned revision ID.
func (s *workflows) GetRun(ctx context.Context, req *pb.GetRunRequest) (*pb.WorkflowRunRecord, error) {
	agt, err := s.boundAgent(ctx, req.GetAgent())
	if err != nil {
		return nil, err
	}
	run := &api.WorkflowRun{}
	err = s.Get(ctx, client.ObjectKey{Namespace: agt.Namespace, Name: req.Name}, run)
	if err != nil {
		return nil, workflowError(err)
	}
	if run.Spec.AgentName != agt.Name || run.Spec.WorkflowName != req.WorkflowName {
		return nil, status.Error(codes.NotFound, "The run no longer exists")
	}
	return WorkflowRunRecord(run)
}

// boundRun reads the run ref names, or reports that it is gone.
func (s *workflows) boundRun(ctx context.Context, ref *pb.WorkflowRunRef) (*api.WorkflowRun, error) {
	ns, err := s.deletionNamespace(ctx, ref.GetAgent().GetScope())
	if err != nil {
		return nil, err
	}
	if ref.Name == "" || ref.Uid == "" {
		return nil, status.Error(codes.InvalidArgument, "run identity is required")
	}
	run := &api.WorkflowRun{}
	err = s.Get(ctx, client.ObjectKey{Namespace: ns, Name: ref.Name}, run)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	same := string(run.UID) == ref.Uid && run.Spec.AgentName == ref.Agent.Name && run.Spec.WorkflowName == ref.WorkflowName
	if err != nil || !same {
		return nil, status.Error(codes.NotFound, "The run no longer exists")
	}
	return run, nil
}

// CancelRun ends a run and leaves aborting its session to the controller.
func (s *workflows) CancelRun(ctx context.Context, req *pb.CancelRunRequest) (*pb.WorkflowRunRecord, error) {
	run, err := s.boundRun(ctx, req.GetRun())
	if err != nil {
		return nil, err
	}
	err = workflowstore.CancelRun(ctx, s.client, run, req.UserId, req.Message)
	if errors.Is(err, workflowstore.ErrWorkflowRunTerminal) {
		return nil, status.Error(codes.FailedPrecondition, "The run already finished")
	}
	if err != nil {
		return nil, workflowError(err)
	}
	slog.InfoContext(ctx, "canceled workflow run", "namespace", run.Namespace, "run", run.Name)
	return WorkflowRunRecord(run)
}

// DeleteRun removes one run, its session and its steps.
func (s *workflows) DeleteRun(ctx context.Context, ref *pb.WorkflowRunRef) (*pb.WorkflowDeletion, error) {
	run, err := s.boundRun(ctx, ref)
	if status.Code(err) == codes.NotFound {
		return &pb.WorkflowDeletion{Complete: true}, nil
	}
	if err != nil {
		return nil, err
	}
	complete, err := s.remove(ctx, run, ref.Uid)
	return &pb.WorkflowDeletion{Complete: complete}, err
}
