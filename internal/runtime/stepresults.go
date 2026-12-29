package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	visibility "sigs.k8s.io/kueue/apis/visibility/v1beta2"
	visibilityclient "sigs.k8s.io/kueue/client-go/clientset/versioned/typed/visibility/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/steps"
	"github.com/accuknox/agentz/internal/workflow"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type stepExecution struct {
	pb.UnimplementedStepExecutionServer
	cfg Config
}

func pendingSteps(ctx context.Context, reader client.Reader) bool {
	var runs api.StepRunList
	err := reader.List(ctx, &runs, client.MatchingFields{ActiveChatIndex: "pending"}, client.Limit(1))
	return err == nil && len(runs.Items) != 0
}

func conversationStepRun(ctx context.Context, reader client.Reader, ref *pb.ConversationRef) (*api.StepRun, error) {
	agent, err := BoundAgent(ctx, reader, ref.GetAgent())
	if err != nil {
		return nil, err
	}
	return boundConversationStepRun(ctx, reader, agent, ref)
}

func boundConversationStepRun(ctx context.Context, reader client.Reader, agent *api.Agent, ref *pb.ConversationRef) (*api.StepRun, error) {
	run := &api.StepRun{}
	key := client.ObjectKey{
		Namespace: agent.Namespace,
		Name:      steps.ChatRunName(agent.UID, ref.SessionId, ref.Generation),
	}
	if err := reader.Get(ctx, key, run); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	same := run.Spec.AgentName == agent.Name && run.Spec.SessionID == ref.SessionId && run.Spec.Generation == ref.Generation
	if !same || !metav1.IsControlledBy(run, agent) || !run.DeletionTimestamp.IsZero() {
		return nil, status.Error(codes.NotFound, "The conversation changed")
	}
	return run, nil
}

func workflowStepParent(ctx context.Context, reader client.Reader, ref *pb.AgentRef, name string) (*api.WorkflowRun, *pb.WorkflowFileBinding, error) {
	agent, err := BoundAgent(ctx, reader, ref)
	if err != nil {
		return nil, nil, err
	}
	parent := &api.WorkflowRun{}
	err = reader.Get(ctx, client.ObjectKey{Namespace: agent.Namespace, Name: name}, parent)
	if err != nil {
		return nil, nil, workflowError(err)
	}
	own, err := workflow.BelongsTo(ctx, reader, parent, agent)
	if err != nil {
		return nil, nil, err
	}
	if !own || parent.UID == "" || !parent.DeletionTimestamp.IsZero() {
		return nil, nil, status.Error(codes.NotFound, "The workflow run changed")
	}
	binding := &pb.WorkflowFileBinding{Uid: string(parent.UID)}
	if parent.Spec.Delivery != nil {
		binding.DeliveryJson, err = json.Marshal(parent.Spec.Delivery)
		if err != nil {
			return nil, nil, err
		}
	}
	return parent, binding, nil
}

// Inspect streams the steps of a conversation or workflow run.
func (s *stepExecution) Inspect(req *pb.StepInspection, stream grpc.ServerStreamingServer[pb.StepSnapshot]) error {
	ctx := stream.Context()
	delivered := map[string]bool{}
	var run *api.StepRun
	var delivery []byte
	var err error
	switch req.WorkflowRun {
	case "":
		run, err = conversationStepRun(ctx, s.cfg.APIReader, req.Conversation)
		if err != nil {
			return err
		}
		if run != nil {
			for id, receipt := range run.Status.Receipts {
				delivered[id] = receipt.State == api.ChatStepReceived
			}
		}
	default:
		parent, binding, err := workflowStepParent(ctx, s.cfg.APIReader, req.GetConversation().GetAgent(), req.WorkflowRun)
		if err != nil {
			return err
		}
		delivery = binding.DeliveryJson
		run, err = steps.ForWorkflow(ctx, s.cfg.APIReader, parent)
		if err != nil {
			return err
		}
		for _, d := range parent.Status.Deliveries {
			delivered[d.Step] = true
		}
	}
	result, err := RunSteps(ctx, s.cfg.APIReader, s.cfg.Queues, run, req.Detail)
	if err != nil {
		return err
	}
	FilterSteps(&result, req)
	for i := range result.Steps {
		step := &result.Steps[i]
		step.Delivered = new(delivered[step.Id])
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	for part := range slices.Chunk(raw, 128<<10) {
		snapshot := &pb.StepSnapshot{StatusJson: part, DeliveryJson: delivery}
		if err := stream.Send(snapshot); err != nil {
			return err
		}
		delivery = nil
	}
	return nil
}

// Pending freezes each set of attempts before streaming it. A lost reply
// leaves the same delivery ID for the next connection to pick up.
func (s *stepExecution) Pending(req *pb.StepDestination, stream grpc.ServerStreamingServer[pb.StepResult]) error {
	ctx := stream.Context()
	if req.GetInstallationId() == "" || req.GetOrganizationId() == "" {
		return status.Error(codes.InvalidArgument, "installation and organization required")
	}
	workspace := &pb.WorkspaceRef{
		OrganizationId: req.OrganizationId,
		InstallationId: req.InstallationId,
	}
	if _, err := workerTenant(ctx, s.cfg.APIReader, workspace); err != nil {
		return err
	}
	var runs api.StepRunList
	pending := client.MatchingFields{ActiveChatIndex: "pending"}
	if err := s.cfg.Client.List(ctx, &runs, pending); err != nil {
		return err
	}
	for i := range runs.Items {
		run := &runs.Items[i]
		pending, err := s.claim(ctx, req, run)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.WarnContext(ctx, "read pending steps", "run", run.Name, "error", err)
			continue
		}
		for _, result := range pending {
			if err := stream.Send(result); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *stepExecution) claim(ctx context.Context, req *pb.StepDestination, run *api.StepRun) ([]*pb.StepResult, error) {
	var ws api.Workspace
	if err := s.cfg.APIReader.Get(ctx, client.ObjectKey{Name: run.Namespace}, &ws); err != nil {
		return nil, err
	}
	if ws.Spec.OrganizationID != req.OrganizationId || !ws.DeletionTimestamp.IsZero() {
		return nil, status.Error(codes.PermissionDenied, "Workspace unavailable")
	}
	var agent api.Agent
	err := s.cfg.APIReader.Get(ctx, client.ObjectKey{Namespace: ws.Name, Name: run.Spec.AgentName}, &agent)
	if err != nil {
		return nil, err
	}
	owned := metav1.IsControlledBy(&agent, &ws) && metav1.IsControlledBy(run, &agent)
	current := agent.DeletionTimestamp.IsZero() && run.Name == steps.ChatRunName(agent.UID, run.Spec.SessionID, run.Spec.Generation)
	if !owned || !current {
		return nil, status.Error(codes.NotFound, "Agent changed")
	}
	batches, pods, err := steps.List(ctx, s.cfg.APIReader, run)
	if err != nil {
		return nil, err
	}
	view, err := steps.Status(batches, pods, nil)
	if err != nil {
		return nil, err
	}
	annotations := map[string]map[string]string{}
	for i := range batches {
		wf := &batches[i]
		annotations[wf.Name] = wf.Annotations
	}
	byID := map[string]*pb.StepResult{}
	var results []*pb.StepResult
	patch := client.MergeFromWithOptions(run.DeepCopy(), client.MergeFromWithOptimisticLock{})
	changed := false
	remaining := make(map[string]bool)
	for id, r := range run.Status.Receipts {
		if r.State == api.ChatStepPending || r.State == api.ChatStepSending {
			remaining[id] = true
		}
	}
	for _, step := range view.Steps {
		r := run.Status.Receipts[step.Id]
		if r.State != api.ChatStepPending && r.State != api.ChatStepSending {
			continue
		}
		delete(remaining, step.Id)
		info := annotations[step.BatchId]
		attributed := info[steps.AuthorAnnotation] != "" && info[steps.InputAnnotation] != ""
		if !attributed || !steps.Finished(step.Status) || r.Message == "" {
			return nil, errors.New("incomplete step handoff")
		}
		result := byID[r.Message]
		if result == nil {
			scope := &pb.ConfigurationScope{
				ActorId:        info[steps.AuthorAnnotation],
				InstallationId: req.InstallationId,
				Workspace: &pb.WorkspaceRef{
					OrganizationId: req.OrganizationId,
					InstallationId: req.InstallationId,
					WorkspaceId:    ws.Spec.WorkspaceID,
					Uid:            string(ws.UID),
				},
			}
			ref := &pb.AgentRef{
				Scope:      scope,
				Name:       agent.Name,
				Uid:        string(agent.UID),
				ResourceId: agent.Annotations[configuration.ResourceID],
			}
			dest := &pb.ConversationRef{
				Agent:      ref,
				SessionId:  run.Spec.SessionID,
				Generation: run.Spec.Generation,
			}
			result = &pb.StepResult{
				Receipt: &pb.StepReceipt{
					Conversation: dest,
					RunUid:       string(run.UID),
					DeliveryId:   r.Message,
				},
				ActorId: scope.ActorId,
				InputId: info[steps.InputAnnotation],
			}
			results = append(results, result)
			byID[r.Message] = result
		}
		consistent := result.ActorId == info[steps.AuthorAnnotation] && result.InputId == info[steps.InputAnnotation]
		if !consistent {
			return nil, errors.New("inconsistent step participant")
		}
		result.StepIds = append(result.StepIds, step.Id)
		if r.State == api.ChatStepPending {
			changed = true
			r.State = api.ChatStepSending
			run.Status.Receipts[step.Id] = r
		}
	}
	if len(remaining) != 0 {
		return nil, errors.New("missing attempt in step handoff")
	}
	if changed {
		if err := s.cfg.Client.Status().Patch(ctx, run, patch); err != nil {
			return nil, err
		}
	}
	for _, result := range results {
		result.Summary, _ = steps.Summary(result.StepIds, view.Steps)
	}
	return results, nil
}

// Acknowledge records that the control plane queued or suppressed a delivery.
func (s *stepExecution) Acknowledge(ctx context.Context, ack *pb.StepAcknowledgement) (*emptypb.Empty, error) {
	receipt := ack.GetReceipt()
	run, err := conversationStepRun(ctx, s.cfg.APIReader, receipt.GetConversation())
	if err != nil {
		return nil, err
	}
	if run == nil || receipt.RunUid != string(run.UID) || receipt.DeliveryId == "" {
		return nil, status.Error(codes.NotFound, "Step run changed")
	}
	patch := client.MergeFromWithOptions(run.DeepCopy(), client.MergeFromWithOptimisticLock{})
	changed := false
	for id, r := range run.Status.Receipts {
		if r.Message == receipt.DeliveryId && r.State == api.ChatStepSending {
			r.State = api.ChatStepQueued
			if ack.Suppressed {
				r.State = api.ChatStepSuppressed
			}
			run.Status.Receipts[id] = r
			changed = true
		}
	}
	if changed {
		err = s.cfg.Client.Status().Patch(ctx, run, patch)
	}
	return &emptypb.Empty{}, err
}

// Only admission to the native session confirms delivery. The control plane
// can reserve the continuation and then go offline before issuing it.
func (s *conversations) confirmStepAdmission(ctx context.Context, ref *pb.ConversationRef, ids []string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		run, err := conversationStepRun(ctx, s.reader, ref)
		if err != nil || run == nil {
			return err
		}
		patch := client.MergeFromWithOptions(run.DeepCopy(), client.MergeFromWithOptimisticLock{})
		changed := false
		for _, id := range ids {
			receipt := run.Status.Receipts[id]
			if receipt.State == api.ChatStepQueued || receipt.State == api.ChatStepSending {
				run.Status.Receipts[id] = api.ChatStepReceipt{State: api.ChatStepReceived}
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return client.IgnoreNotFound(s.local.Resources.Status().Patch(ctx, run, patch))
	})
}

// FilterSteps selects a page before a worker transmits potentially large
// scripts and previews.
func FilterSteps(page *gatewayapi.GetStepsResponse, params *pb.StepInspection) {
	page.Steps = slices.DeleteFunc(page.Steps, func(step gatewayapi.RunStep) bool {
		unselected := len(params.StepIds) > 0 && !slices.Contains(params.StepIds, step.Id)
		return unselected || len(params.Names) > 0 && !slices.Contains(params.Names, step.Name)
	})
	page.Total = new(len(page.Steps))
	page.Steps = page.Steps[min(params.Offset, uint64(len(page.Steps))):]
	if params.Limit > 0 && params.Limit < uint64(len(page.Steps)) {
		page.Steps = page.Steps[:params.Limit]
	}
	included := make(map[string]bool)
	for _, step := range page.Steps {
		included[step.BatchId] = true
	}
	page.Batches = slices.DeleteFunc(page.Batches, func(batch gatewayapi.RunBatch) bool {
		return !included[batch.Id]
	})
}

// RunSteps reads one run's attempts, including queue positions for gated pods.
func RunSteps(ctx context.Context, reader client.Reader, queues visibilityclient.VisibilityV1beta2Interface, run *api.StepRun, detail bool) (gatewayapi.GetStepsResponse, error) {
	if run == nil {
		return steps.Status(nil, nil, nil)
	}
	batches, pods, err := steps.List(ctx, reader, run)
	if err != nil {
		return gatewayapi.GetStepsResponse{}, err
	}
	gated := slices.ContainsFunc(pods, func(pod corev1.Pod) bool { return len(pod.Spec.SchedulingGates) > 0 })
	var positions []visibility.PendingWorkload
	if gated {
		queue := queues.LocalQueues(run.Namespace)
		pending, err := queue.GetPendingWorkloadsSummary(ctx, run.Spec.AgentName, metav1.GetOptions{})
		if err != nil {
			slog.WarnContext(ctx, "read Kueue queue positions", "namespace", run.Namespace, "queue", run.Spec.AgentName, "error", err)
			pending = &visibility.PendingWorkloadsSummary{}
		}
		positions = pending.Items
	}
	if detail {
		return steps.Details(batches, pods, positions, run.Spec.Environment.Image)
	}
	return steps.Status(batches, pods, positions)
}

// ActiveChatIndex indexes active conversation runs and pending handoffs.
const ActiveChatIndex = "ActiveStepChats"

// ActiveStepChats returns the lookup keys for the local step delivery loop.
func ActiveStepChats(obj client.Object) []string {
	run := obj.(*api.StepRun)
	owner := metav1.GetControllerOf(run)
	chatStep := owner != nil && owner.Kind == "Agent"
	if !chatStep || !run.DeletionTimestamp.IsZero() {
		return nil
	}
	var keys []string
	if run.Status.Active {
		keys = []string{"*", run.Spec.AgentName + "/" + run.Spec.SessionID}
	}
	for _, claim := range run.Status.Receipts {
		if claim.State == api.ChatStepPending || claim.State == api.ChatStepSending {
			return append(keys, "pending")
		}
	}
	return keys
}
