package runtime

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/steps"
	"github.com/accuknox/agentz/internal/workflow"
	"github.com/accuknox/agentz/internal/workflow/results"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const removingWorkspace = "agentz.accuknox.com/removing-workspace"

var removalConflict = status.Error(codes.FailedPrecondition, "Workspace ownership or storage could not be verified")

// The marker lives with the Tenant, outside the namespace being removed. It
// fences late provisioning and distinguishes a lost delete reply from loss
// of a previously bound workspace.
func (s *workspaces) removalMarker(ctx context.Context, tenant *api.Tenant, ref *pb.WorkspaceRef, create bool) (bool, error) {
	if s.leases == nil {
		return false, status.Error(codes.Unavailable, "Workspace retirement records unavailable")
	}
	leases := s.leases.Leases(tenant.Name)
	name := "retired-" + api.ScopeNamespace(api.ResourceScopeWorkspace, ref.WorkspaceId)
	if create {
		_, err := leases.Create(ctx, &coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{
				Name:        name,
				Annotations: map[string]string{api.WorkspaceIDAnnotation: ref.WorkspaceId},
			},
			Spec: coordinationv1.LeaseSpec{HolderIdentity: &ref.Uid},
		}, metav1.CreateOptions{})
		if !apierrors.IsAlreadyExists(err) {
			return err == nil, err
		}
	}
	marker, err := leases.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	holder := marker.Spec.HolderIdentity
	held := holder != nil && *holder == ref.Uid
	if marker.Annotations[api.WorkspaceIDAnnotation] != ref.WorkspaceId || !held {
		return false, removalConflict
	}
	return true, nil
}

func (s *workspaces) namespace(ctx context.Context, ref *pb.WorkspaceRef) (*corev1.Namespace, error) {
	var ns corev1.Namespace
	name := api.ScopeNamespace(api.ResourceScopeWorkspace, ref.WorkspaceId)
	if err := s.reader.Get(ctx, client.ObjectKey{Name: name}, &ns); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	owner := metav1.GetControllerOf(&ns)
	other := owner == nil || owner.Kind != "Workspace" || owner.Name != name
	if ref.Uid == "" || other || string(owner.UID) != ref.Uid {
		return nil, removalConflict
	}
	return &ns, nil
}

// PrepareRemoval runs twice, on either side of the existing agent deletion
// jobs. Each pass waits for controllers to finish their own finalizers.
func (s *workspaces) PrepareRemoval(ctx context.Context, req *pb.WorkspaceRemoval) (*pb.WorkspaceObservation, error) {
	ref := req.GetWorkspace()
	if ref.GetInstallationId() == "" || req.ActorId == "" {
		return nil, status.Error(codes.InvalidArgument, "removal needs a target and an actor")
	}
	tenant, ws, err := workerWorkspace(ctx, s.reader, ref)
	if err != nil {
		return nil, err
	}
	if ws == nil {
		if ref.Uid != "" {
			return nil, removalConflict
		}
		ns, err := s.namespace(ctx, ref)
		if err != nil {
			return nil, err
		}
		if ns != nil || len(req.Resources) > 0 {
			return nil, removalConflict
		}
		if _, err := s.removalMarker(ctx, tenant, ref, true); err != nil {
			return nil, err
		}
		return &pb.WorkspaceObservation{State: pb.WorkspaceObservation_DELETED}, nil
	}
	out := &pb.WorkspaceObservation{Uid: string(ws.UID)}
	if ref.Uid == "" {
		return out, nil
	}
	ns, err := s.namespace(ctx, ref)
	if err != nil {
		return nil, err
	}
	lost := ns == nil && ws.Status.Namespace != ""
	if lost || !ws.DeletionTimestamp.IsZero() || ns != nil && !ns.DeletionTimestamp.IsZero() {
		return nil, removalConflict
	}
	if ws.Annotations[removingWorkspace] == "" {
		metav1.SetMetaDataAnnotation(&ws.ObjectMeta, removingWorkspace, ref.Uid)
		if err := s.client.Update(ctx, ws); err != nil {
			return nil, err
		}
	}
	if ns == nil && len(req.Resources) > 0 {
		return nil, removalConflict
	}
	if ns != nil {
		drained, err := s.drained(ctx, tenant, ws, req)
		if err != nil || !drained {
			return out, err
		}
	}
	if req.AgentsRemoved && ws.Annotations[removingWorkspace] != "settled/"+ref.Uid {
		metav1.SetMetaDataAnnotation(&ws.ObjectMeta, removingWorkspace, "settled/"+ref.Uid)
		if err := s.client.Update(ctx, ws); err != nil {
			return nil, err
		}
	}
	out.State = pb.WorkspaceObservation_SETTLED
	return out, nil
}

// drained stops the work in the namespace of ws and reports whether it and the
// workspace's storage hold nothing more to remove.
func (s *workspaces) drained(ctx context.Context, tenant *api.Tenant, ws *api.Workspace, req *pb.WorkspaceRemoval) (bool, error) {
	ref := req.Workspace
	owned := newRemovalScope(req.Resources)
	stopped, err := s.stopWorkspace(ctx, ws, owned, req.ActorId, req.AgentsRemoved)
	if err != nil || !stopped {
		return false, err
	}
	if s.results == nil || s.results.Store.Files == nil {
		return false, status.Error(codes.DataLoss, "Cannot verify workspace storage")
	}
	store := s.results.Store
	prefixes := []string{"workflow-results/" + ref.InstallationId + "/pending/" + ref.Uid + "/"}
	if req.AgentsRemoved {
		if s.observations == nil {
			return false, status.Error(codes.Unavailable, "Cannot verify Lens cleanup")
		}
		retired, err := s.observations.Retire(ctx, ref)
		if err != nil || !retired.Settled {
			return false, err
		}
		empty, err := removeOwnedResources(ctx, s.client, s.reader, ws, owned)
		if err != nil || !empty {
			return false, err
		}
		// The step file sweeper skips namespaces it can no longer verify.
		prefixes = append(prefixes, steps.RunsDir+tenant.Name+"/"+ws.Name+"/")
	}
	for _, prefix := range prefixes {
		page, err := store.Files.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:  &store.Bucket,
			Prefix:  &prefix,
			MaxKeys: aws.Int32(1),
		})
		if err != nil {
			return false, status.Error(codes.DataLoss, "Cannot verify workspace storage")
		}
		if len(page.Contents) != 0 || aws.ToBool(page.IsTruncated) {
			return false, nil
		}
	}
	return true, nil
}

type removalScope map[string][]*pb.OwnedResource

func newRemovalScope(resources []*pb.OwnedResource) removalScope {
	scope := make(removalScope, len(resources))
	for _, obj := range resources {
		key := obj.Kind + "/" + obj.Name
		scope[key] = append(scope[key], obj)
	}
	return scope
}

func (scope removalScope) matches(kind string, obj client.Object) bool {
	if obj.GetUID() == "" {
		return false
	}
	id := obj.GetAnnotations()[configuration.ResourceID]
	var reserved, bound bool
	for _, resource := range scope[kind+"/"+obj.GetName()] {
		if resource.Uid == string(obj.GetUID()) {
			return true
		}
		if id == "" || resource.ResourceId != id {
			continue
		}
		bound = bound || resource.Uid != ""
		reserved = reserved || resource.Uid == ""
	}
	// A reservation cannot authorize a replacement once the UID is known.
	return reserved && !bound
}

func (s *workspaces) stopWorkspace(ctx context.Context, ws *api.Workspace, scope removalScope, actor string, removed bool) (bool, error) {
	in := client.InNamespace(ws.Name)
	var agents api.AgentList
	if err := s.reader.List(ctx, &agents, in); err != nil {
		return false, err
	}
	live := make(map[string]*api.Agent, len(agents.Items))
	for i := range agents.Items {
		a := &agents.Items[i]
		if removed || !scope.matches("Agent", a) || !metav1.IsControlledBy(a, ws) {
			return false, removalConflict
		}
		if a.Status.Home != nil && a.DeletionTimestamp.IsZero() {
			degraded := apimeta.FindStatusCondition(a.Status.Conditions, api.ConditionTypeDegraded.String())
			lost := degraded != nil && degraded.Status == metav1.ConditionTrue
			homeLost := lost && (degraded.Reason == api.ReasonHomeUnavailable || degraded.Reason == api.ReasonHomeRegressed)
			if homeLost {
				return false, removalConflict
			}
			claim := &corev1.PersistentVolumeClaim{}
			err := s.reader.Get(ctx, client.ObjectKey{Namespace: ws.Name, Name: a.Name + api.AgentHomeSuffix}, claim)
			if client.IgnoreNotFound(err) != nil {
				return false, err
			}
			original := err == nil && metav1.IsControlledBy(claim, a) && claim.DeletionTimestamp.IsZero()
			bound := original && claim.Status.Phase == corev1.ClaimBound && claim.Spec.VolumeName == a.Status.Home.VolumeName
			if !bound {
				return false, removalConflict
			}
		}
		live[a.Name] = a
	}
	var schedules api.WorkflowScheduleList
	if err := s.reader.List(ctx, &schedules, in); err != nil {
		return false, err
	}
	for i := range schedules.Items {
		schedule := &schedules.Items[i]
		if !scope.matches("WorkflowSchedule", schedule) {
			return false, removalConflict
		}
		if !schedule.Spec.Suspend && schedule.DeletionTimestamp.IsZero() {
			schedule.Spec.Suspend = true
			if err := s.client.Update(ctx, schedule); err != nil {
				return false, err
			}
		}
	}
	var runs api.WorkflowRunList
	if err := s.reader.List(ctx, &runs, in, client.Limit(64)); err != nil {
		return false, err
	}
	for i := range runs.Items {
		run := &runs.Items[i]
		if !run.DeletionTimestamp.IsZero() {
			continue
		}
		a := live[run.Spec.AgentName]
		if a == nil {
			return false, removalConflict
		}
		belongs, err := workflow.BelongsTo(ctx, s.reader, run, a)
		if err != nil {
			return false, err
		}
		if !belongs || scope["WorkflowRun/"+run.Name] != nil && !scope.matches("WorkflowRun", run) {
			return false, removalConflict
		}
		if !run.Status.Phase.Terminal() {
			err = workflowstore.CancelRun(ctx, s.client, run, actor, "Workspace deletion requested")
			terminal := errors.Is(err, workflowstore.ErrWorkflowRunTerminal)
			if !terminal && client.IgnoreNotFound(err) != nil {
				return false, err
			}
			continue
		}
		unsaved := run.Spec.Delivery != nil && !apimeta.IsStatusConditionTrue(run.Status.Conditions, results.Saved)
		if unsaved {
			continue
		}
		if err := removeChild(ctx, s.client, run); err != nil {
			return false, err
		}
	}
	if len(runs.Items) != 0 || runs.Continue != "" {
		return false, nil
	}
	for i := range schedules.Items {
		if err := removeChild(ctx, s.client, &schedules.Items[i]); err != nil {
			return false, err
		}
	}
	var steps api.StepRunList
	if err := s.reader.List(ctx, &steps, in, client.Limit(64)); err != nil {
		return false, err
	}
	for i := range steps.Items {
		run := &steps.Items[i]
		a := live[run.Spec.AgentName]
		if a == nil || !metav1.IsControlledBy(run, a) {
			return false, removalConflict
		}
		// The deletion request revokes every continuation for this workspace.
		// Record suppression before foreground deletion removes its batches.
		patch := client.MergeFromWithOptions(run.DeepCopy(), client.MergeFromWithOptimisticLock{})
		suppressed := false
		for id, receipt := range run.Status.Receipts {
			switch receipt.State {
			case api.ChatStepPending, api.ChatStepSending, api.ChatStepQueued:
				receipt.State = api.ChatStepSuppressed
				run.Status.Receipts[id] = receipt
				suppressed = true
			}
		}
		if suppressed {
			if err := s.client.Status().Patch(ctx, run, patch); err != nil {
				return false, err
			}
			continue
		}
		if err := removeChild(ctx, s.client, run); err != nil {
			return false, err
		}
	}
	if len(schedules.Items) != 0 || len(steps.Items) != 0 || steps.Continue != "" {
		return false, nil
	}
	var definitions api.WorkflowDefinitionList
	if err := s.reader.List(ctx, &definitions, in, client.Limit(64)); err != nil {
		return false, err
	}
	for i := range definitions.Items {
		definition := &definitions.Items[i]
		a := live[definition.Spec.AgentName]
		owned := a != nil && metav1.IsControlledBy(definition, a)
		if !owned || !scope.matches("WorkflowDefinition", definition) {
			return false, removalConflict
		}
		if err := removeChild(ctx, s.client, definition); err != nil {
			return false, err
		}
	}
	return len(definitions.Items) == 0 && definitions.Continue == "", nil
}

func removeChild(ctx context.Context, writer client.Client, obj client.Object) error {
	if !obj.GetDeletionTimestamp().IsZero() {
		return nil
	}
	return configuration.Delete(ctx, writer, obj, client.PropagationPolicy(metav1.DeletePropagationForeground))
}

// removeOwnedResources deletes what scope names in the namespace of owner, a
// Workspace or Tenant, and reports whether nothing is left.
func removeOwnedResources(ctx context.Context, writer client.Client, reader client.Reader, owner client.Object, scope removalScope) (bool, error) {
	lists := []client.ObjectList{
		&corev1.PersistentVolumeClaimList{}, &api.SecretList{},
		&api.SandboxList{}, &api.InferencePoolList{}, &api.GuardrailPolicyList{}, &api.SkillList{},
		&api.MCPConnectionList{}, &api.InferenceProviderList{}, &api.GuardrailConnectionList{},
	}
	in := client.InNamespace(owner.GetName())
	for _, list := range lists {
		if err := reader.List(ctx, list, in, client.Limit(64)); err != nil {
			return false, err
		}
		if apimeta.LenList(list) == 0 && list.GetContinue() == "" {
			continue
		}
		err := apimeta.EachListItem(list, func(raw runtime.Object) error {
			obj := raw.(client.Object)
			if !obj.GetDeletionTimestamp().IsZero() {
				return nil
			}
			kind, err := writer.GroupVersionKindFor(obj)
			if err != nil {
				return err
			}
			if !metav1.IsControlledBy(obj, owner) || !scope.matches(kind.Kind, obj) {
				return removalConflict
			}
			return removeChild(ctx, writer, obj)
		})
		return false, err
	}
	return true, nil
}

// Delete requires the same UID that settled the children. A namespace may
// outlive its Workspace while foreground garbage collection finishes.
func (s *workspaces) Delete(ctx context.Context, ref *pb.WorkspaceRef) (*pb.WorkspaceObservation, error) {
	if ref.GetUid() == "" || ref.GetInstallationId() == "" {
		return nil, removalConflict
	}
	tenant, ws, err := workerWorkspace(ctx, s.reader, ref)
	if err != nil {
		return nil, err
	}
	ns, err := s.namespace(ctx, ref)
	if err != nil {
		return nil, err
	}
	out := &pb.WorkspaceObservation{Uid: ref.Uid}
	if ws != nil && ws.Annotations[removingWorkspace] != "settled/"+ref.Uid {
		return nil, removalConflict
	}
	if ws != nil && ws.DeletionTimestamp.IsZero() && ns != nil {
		// A delayed creation can land between preparation and deletion. No
		// resource is authorized for removal by this final, UID-only request.
		if stopped, err := s.stopWorkspace(ctx, ws, nil, "", true); err != nil || !stopped {
			return out, err
		}
		empty, err := removeOwnedResources(ctx, s.client, s.reader, ws, nil)
		if err != nil || !empty {
			return out, err
		}
	}
	recorded, err := s.removalMarker(ctx, tenant, ref, ws != nil)
	if err != nil {
		return nil, err
	}
	if !recorded {
		return nil, removalConflict
	}
	if ws != nil {
		return out, removeChild(ctx, s.client, ws)
	}
	if ns == nil {
		out.State = pb.WorkspaceObservation_DELETED
	}
	return out, nil
}
