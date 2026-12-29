package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/workflow"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// scheduleRestriction records the newest restriction applied to a schedule.
	scheduleRestriction = "agentz.accuknox.com/restriction"
	// restrictionWait bounds how long a pause waits for the schedule controller.
	restrictionWait = 3 * time.Second
	// schedulePageBytes keeps a page within the connection's message limit.
	schedulePageBytes = 250 << 10
)

var errScheduleGone = status.Error(codes.NotFound, "The schedule no longer exists")

// workflowSchedules serves the schedules of a customer cluster. The schedule
// controller runs them there, with or without the control plane.
type workflowSchedules struct {
	pb.UnimplementedWorkflowSchedulesServer
	scopedTarget
}

func scheduleRecord(obj *api.WorkflowSchedule) (*pb.ScheduleRecord, error) {
	spec, observed, err := recordJSON(obj.Spec, obj.Status)
	if err != nil {
		return nil, err
	}
	return &pb.ScheduleRecord{
		Name:       obj.Name,
		ResourceId: obj.Annotations[configuration.ResourceID],
		Uid:        string(obj.UID),
		Generation: obj.Generation,
		Decision:   obj.Annotations[configuration.Decision],
		CreatedAt:  timestamppb.New(obj.CreationTimestamp.Time),
		SpecJson:   spec,
		StatusJson: observed,
		Staged:     configuration.Staged(obj),
	}, nil
}

func scheduleError(err error) error {
	switch {
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		var rejected apierrors.APIStatus
		if errors.As(err, &rejected) && rejected.Status().Details != nil {
			for _, cause := range rejected.Status().Details.Causes {
				if cause.Message != "" {
					return status.Error(codes.InvalidArgument, cause.Field+": "+cause.Message)
				}
			}
		}
		return status.Error(codes.InvalidArgument, "The schedule was not admitted. Check its timing and inputs.")
	case apierrors.IsNotFound(err):
		return errScheduleGone
	case apierrors.IsConflict(err):
		return status.Error(codes.Aborted, "The schedule changed during the request")
	}
	return err
}

// List serves the live schedules of a workspace, or of one of its agents.
func (s *workflowSchedules) List(ctx context.Context, req *pb.ListSchedulesRequest) (*pb.SchedulePage, error) {
	meta, err := s.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	for limit := client.Limit(64); limit > 0; limit /= 2 {
		var list api.WorkflowScheduleList
		switch req.Name {
		case "":
			err = s.Target.List(ctx, &list, client.InNamespace(meta.Namespace), limit, client.Continue(req.PageToken))
		default:
			var obj api.WorkflowSchedule
			err = s.Get(ctx, client.ObjectKey{Namespace: meta.Namespace, Name: req.Name}, &obj)
			if err == nil {
				list.Items = []api.WorkflowSchedule{obj}
			}
			err = client.IgnoreNotFound(err)
		}
		if err != nil {
			return nil, err
		}
		page := &pb.SchedulePage{NextPageToken: list.Continue}
		for i := range list.Items {
			obj := &list.Items[i]
			otherAgent := req.AgentName != "" && obj.Spec.AgentName != req.AgentName
			if !configuration.Live(obj) || otherAgent {
				continue
			}
			record, err := scheduleRecord(obj)
			if err != nil {
				return nil, err
			}
			page.Items = append(page.Items, record)
		}
		if proto.Size(page) <= schedulePageBytes {
			return page, nil
		}
		if len(list.Items) <= 1 {
			break
		}
	}
	return nil, status.Error(codes.ResourceExhausted, "The schedule's inputs are too large to read")
}

func editSchedule(obj *api.WorkflowSchedule, req *pb.ScheduleWrite) error {
	var settings gatewayapi.UpdateWorkflowScheduleRequest
	if err := json.Unmarshal(req.SettingsJson, &settings); err != nil {
		return status.Error(codes.InvalidArgument, "Invalid schedule settings")
	}
	if err := workflow.EditSchedule(obj, settings, time.Now()); err != nil {
		if errors.Is(err, workflow.ErrRunAtPassed) {
			return validationError(&errdetails.BadRequest{
				FieldViolations: []*errdetails.BadRequest_FieldViolation{
					{Field: "run_at", Description: err.Error()},
				},
			})
		}
		return err
	}
	if len(req.DeliveryJson) == 0 {
		return nil
	}
	delivery := &api.WorkflowDelivery{}
	if err := json.Unmarshal(req.DeliveryJson, delivery); err != nil {
		return status.Error(codes.InvalidArgument, "Invalid schedule destination")
	}
	obj.Spec.Delivery = delivery
	return nil
}

// Stage persists a schedule that the controller ignores until it is saved. The
// published workflow owns it, so deleting the workflow removes its schedules.
func (s *workflowSchedules) Stage(ctx context.Context, req *pb.ScheduleWrite) (*pb.ScheduleRecord, error) {
	meta, err := s.scope(ctx, req.GetChange().GetScope())
	if err != nil {
		return nil, err
	}
	ref := req.GetAgent()
	if ref.GetScope().GetWorkspace().GetUid() != req.Change.Scope.Workspace.Uid {
		return nil, status.Error(codes.InvalidArgument, "The agent belongs to another workspace")
	}
	agent, err := s.boundAgent(ctx, ref)
	if err != nil {
		return nil, err
	}
	definition := &api.WorkflowDefinition{}
	key := client.ObjectKey{
		Namespace: meta.Namespace,
		Name:      api.WorkflowDefinitionName(agent.Name, req.WorkflowName),
	}
	err = s.Get(ctx, key, definition)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	if err != nil || !configuration.Live(definition) || !metav1.IsControlledBy(definition, agent) {
		return nil, status.Error(codes.FailedPrecondition, "Publish this workflow to the cluster before scheduling it")
	}
	obj := &api.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      req.Change.Name,
			Namespace: meta.Namespace,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(definition, api.SchemeGroupVersion.WithKind("WorkflowDefinition")),
			},
		},
		Spec: workflow.NewScheduleSpec(agent.Name, req.WorkflowName, nil),
	}
	if err := editSchedule(obj, req); err != nil {
		return nil, err
	}
	if err := configuration.Stage(ctx, s.Target, obj, req.Change); err != nil {
		return nil, scheduleError(err)
	}
	return scheduleRecord(obj)
}

// Save activates a bound stage or conditionally edits a live schedule.
func (s *workflowSchedules) Save(ctx context.Context, req *pb.ScheduleWrite) (*pb.ScheduleRecord, error) {
	return s.decide(ctx, req.GetChange(), req)
}

// Resolve closes an uncertain save without submitting its contents again.
func (s *workflowSchedules) Resolve(ctx context.Context, change *pb.ConfigurationChange) (*pb.ScheduleRecord, error) {
	return s.decide(ctx, change, nil)
}

func (s *workflowSchedules) decide(ctx context.Context, change *pb.ConfigurationChange, req *pb.ScheduleWrite) (*pb.ScheduleRecord, error) {
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	obj := &api.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: change.Name, Namespace: meta.Namespace},
	}
	var apply func() error
	if req != nil {
		apply = func() error {
			if configuration.Staged(obj) {
				return nil
			}
			return editSchedule(obj, req)
		}
	}
	if err := configuration.Decide(ctx, s.Target, obj, change, apply); err != nil {
		return nil, scheduleError(err)
	}
	return scheduleRecord(obj)
}

// Restrict pauses or deletes one incarnation of a schedule. It wins over any
// edit still in flight, because both change what that edit expects to find.
func (s *workflowSchedules) Restrict(ctx context.Context, req *pb.ScheduleRestriction) (*pb.ScheduleRestricted, error) {
	meta, err := s.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	if req.Name == "" || req.ResourceId == "" || req.Sequence < 1 {
		return nil, status.Error(codes.InvalidArgument, "A schedule restriction needs an identity and a sequence")
	}
	switch req.Action {
	case pb.ScheduleRestriction_DELETE:
		return s.remove(ctx, meta.Namespace, req)
	case pb.ScheduleRestriction_SUSPEND:
		return s.suspend(ctx, meta.Namespace, req)
	}
	return nil, status.Error(codes.InvalidArgument, "Unknown schedule restriction")
}

// restricted reads the schedule req names, or returns errScheduleGone when it
// was deleted or replaced.
func (s *workflowSchedules) restricted(ctx context.Context, namespace string, req *pb.ScheduleRestriction) (*api.WorkflowSchedule, error) {
	obj := &api.WorkflowSchedule{}
	if err := s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: req.Name}, obj); err != nil {
		return nil, scheduleError(err)
	}
	replaced := req.Uid != "" && string(obj.UID) != req.Uid
	if replaced || obj.Annotations[configuration.ResourceID] != req.ResourceId {
		return nil, errScheduleGone
	}
	return obj, nil
}

func (s *workflowSchedules) remove(ctx context.Context, namespace string, req *pb.ScheduleRestriction) (*pb.ScheduleRestricted, error) {
	// Nothing starts from a schedule that is being deleted, however long its
	// runs take to finish their own cleanup.
	obj, err := s.restricted(ctx, namespace, req)
	if err == nil && obj.DeletionTimestamp.IsZero() {
		background := client.PropagationPolicy(metav1.DeletePropagationBackground)
		err = client.IgnoreNotFound(s.Delete(ctx, obj, client.Preconditions{UID: &obj.UID}, background))
	}
	if err != nil && status.Code(err) != codes.NotFound {
		return nil, err
	}
	return &pb.ScheduleRestricted{Complete: true}, nil
}

func (s *workflowSchedules) suspend(ctx context.Context, namespace string, req *pb.ScheduleRestriction) (*pb.ScheduleRestricted, error) {
	var obj *api.WorkflowSchedule
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var err error
		obj, err = s.restricted(ctx, namespace, req)
		if err != nil {
			return err
		}
		if !obj.DeletionTimestamp.IsZero() {
			return errScheduleGone
		}
		// A pause delivered twice must not undo a resume that came between.
		applied, _ := strconv.ParseInt(obj.Annotations[scheduleRestriction], 10, 64)
		if applied >= req.Sequence {
			return nil
		}
		obj.Spec.Suspend = true
		metav1.SetMetaDataAnnotation(&obj.ObjectMeta, scheduleRestriction, strconv.FormatInt(req.Sequence, 10))
		return s.Update(ctx, obj)
	})
	if err != nil {
		if apierrors.IsConflict(err) {
			return nil, status.Error(codes.Unavailable, "The schedule is busy")
		}
		return nil, scheduleError(err)
	}
	// The controller starts one-off runs itself, so it has to see the pause.
	err = wait.PollUntilContextTimeout(ctx, 200*time.Millisecond, restrictionWait, true, func(ctx context.Context) (bool, error) {
		if obj.Status.ObservedGeneration == obj.Generation {
			return true, nil
		}
		current, err := s.restricted(ctx, namespace, req)
		if err != nil {
			return false, err
		}
		obj = current
		return obj.Status.ObservedGeneration == obj.Generation, nil
	})
	if err != nil && !wait.Interrupted(err) {
		return nil, err
	}
	record, recordErr := scheduleRecord(obj)
	if recordErr != nil {
		return nil, recordErr
	}
	return &pb.ScheduleRestricted{Complete: err == nil, Schedule: record}, nil
}
