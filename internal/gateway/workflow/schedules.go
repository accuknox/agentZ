package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/robfig/cron/v3"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ErrScheduleAgentMismatch reports a schedule outside the requested agent or workflow.
var ErrScheduleAgentMismatch = errors.New("workflow schedule agent mismatch")

const defaultRunsHistoryLimit int32 = 3

// ValidateScheduleCreateRequest trims and validates a new schedule definition.
func ValidateScheduleCreateRequest(agtName, wfName string, req *gatewayapi.CreateWorkflowScheduleRequest) []gatewayapi.FieldError {
	req.Name = strings.TrimSpace(req.Name)
	req.Schedule = strings.TrimSpace(req.Schedule)
	if req.TimeZone != nil {
		timeZone := strings.TrimSpace(*req.TimeZone)
		req.TimeZone = nil
		if timeZone != "" {
			req.TimeZone = &timeZone
		}
	}
	return validateScheduleRequest(agtName, wfName, req.Name, req.Schedule, req.TimeZone)
}

// ValidateScheduleUpdateRequest trims and validates a replacement schedule.
func ValidateScheduleUpdateRequest(agtName, wfName, name string, req *gatewayapi.UpdateWorkflowScheduleRequest) []gatewayapi.FieldError {
	req.Schedule = strings.TrimSpace(req.Schedule)
	if req.TimeZone != nil {
		timeZone := strings.TrimSpace(*req.TimeZone)
		req.TimeZone = nil
		if timeZone != "" {
			req.TimeZone = &timeZone
		}
	}
	return validateScheduleRequest(agtName, wfName, name, req.Schedule, req.TimeZone)
}

// ValidateScheduleLookup checks the names identifying a schedule.
func ValidateScheduleLookup(agtName, wfName, name string) []gatewayapi.FieldError {
	fields := make([]gatewayapi.FieldError, 0, 3)
	fields = append(fields, validateScheduleDNSLabel("agentName", agtName)...)
	fields = append(fields, validateScheduleDNSLabel("workflowName", wfName)...)
	fields = append(fields, validateScheduleDNSLabel("scheduleName", name)...)
	return fields
}

// ValidateScheduleList checks the agent and workflow names used to list schedules.
func ValidateScheduleList(agtName, wfName string) []gatewayapi.FieldError {
	fields := make([]gatewayapi.FieldError, 0, 2)
	fields = append(fields, validateScheduleDNSLabel("agentName", agtName)...)
	fields = append(fields, validateScheduleDNSLabel("workflowName", wfName)...)
	return fields
}

// ValidateAgentScheduleList checks the agent name used to list its schedules.
func ValidateAgentScheduleList(agtName string) []gatewayapi.FieldError {
	return validateScheduleDNSLabel("agentName", agtName)
}

// ValidateScheduleInputs checks inputs while the caller holds the workflow mutation lock.
func ValidateScheduleInputs(ctx context.Context, tx pgx.Tx, ns, agentName, workflowName string, inputs *gatewayapi.JSONValue) ([]gatewayapi.FieldError, error) {
	raw, err := marshalInputsJSON(inputs)
	if err != nil {
		return nil, err
	}
	return ValidateRunInputs(ctx, tx, ns, agentName, workflowName, raw)
}

// ValidateRunInputs validates runtime input values for one workflow.
func ValidateRunInputs(ctx context.Context, db workflowdb.DBTX, tenantNamespace, agtName, wfName string, raw []byte) ([]gatewayapi.FieldError, error) {
	row, err := workflowdb.New(db).WorkflowGet(ctx, workflowdb.WorkflowGetParams{
		TenantNamespace: tenantNamespace,
		AgentName:       agtName,
		WorkflowName:    wfName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrWorkflowNotFound
	}
	if err != nil {
		return nil, err
	}

	inputs, arbitrary, err := decodeInputContract(row.InputSchema)
	if err != nil {
		return nil, err
	}
	issues, err := inputworkflow.ValidateValues(raw, inputs, arbitrary, "inputs")
	if err != nil {
		return nil, err
	}
	if len(issues) == 0 {
		return nil, nil
	}

	fields := make([]gatewayapi.FieldError, 0, len(issues))
	for _, issue := range issues {
		fields = append(fields, gatewayapi.FieldError{Field: issue.Field, Message: issue.Message})
	}
	return fields, nil
}

// CreateSchedule stores a schedule owned by its agent and returns the stored object.
func CreateSchedule(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName string, req gatewayapi.CreateWorkflowScheduleRequest, delivery *agentzv1alpha1.WorkflowDelivery) (gatewayapi.WorkflowSchedule, error) {
	spec := gatewayapi.UpdateWorkflowScheduleRequest{
		Schedule:                   req.Schedule,
		TimeZone:                   req.TimeZone,
		Inputs:                     req.Inputs,
		TimeoutSeconds:             req.TimeoutSeconds,
		Suspend:                    req.Suspend,
		SuccessfulRunsHistoryLimit: req.SuccessfulRunsHistoryLimit,
		FailedRunsHistoryLimit:     req.FailedRunsHistoryLimit,
	}

	inputsJSON, err := marshalInputsJSON(spec.Inputs)
	if err != nil {
		return gatewayapi.WorkflowSchedule{}, err
	}

	agt := &agentzv1alpha1.Agent{}
	agtKey := ctrlclient.ObjectKey{Name: agtName, Namespace: ns}
	err = k8sClient.Get(ctx, agtKey, agt)
	if err != nil {
		return gatewayapi.WorkflowSchedule{}, fmt.Errorf("get agent %q: %w", agtName, err)
	}

	schedule := &agentzv1alpha1.WorkflowSchedule{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "WorkflowSchedule",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      req.Name,
			Namespace: ns,
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(agt, agentzv1alpha1.SchemeGroupVersion.WithKind("Agent")),
			},
		},
	}
	applyScheduleSpec(&schedule.Spec, agtName, wfName, spec, inputsJSON)
	schedule.Spec.Delivery = delivery

	if err := k8sClient.Create(ctx, schedule); err != nil {
		return gatewayapi.WorkflowSchedule{}, err
	}
	if err := k8sClient.Get(ctx, ctrlclient.ObjectKeyFromObject(schedule), schedule); err != nil {
		return gatewayapi.WorkflowSchedule{}, err
	}

	return scheduleViewFromCRD(schedule)
}

// ListSchedules returns a sorted page of schedules for an agent and optional workflow.
func ListSchedules(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName string, sortBy gatewayapi.WorkflowScheduleSortByQuery, sortOrder gatewayapi.SortOrderQuery, limit, offset int, destinations map[string]int64) ([]gatewayapi.WorkflowSchedule, int, error) {
	list := &agentzv1alpha1.WorkflowScheduleList{}
	if err := k8sClient.List(ctx, list, ctrlclient.InNamespace(ns)); err != nil {
		return nil, 0, err
	}

	items := make([]gatewayapi.WorkflowSchedule, 0, len(list.Items))
	for i := range list.Items {
		schedule := &list.Items[i]
		if !delivered(schedule.Spec.Delivery, destinations) {
			continue
		}
		if schedule.Spec.AgentName != agtName {
			continue
		}
		if wfName != "" && schedule.Spec.WorkflowName != wfName {
			continue
		}

		item, err := scheduleViewFromCRD(schedule)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}

	slices.SortFunc(items, func(a, b gatewayapi.WorkflowSchedule) int {
		var order int
		switch sortBy {
		case gatewayapi.WorkflowScheduleSortByQueryWorkflowScheduleSortWorkflowName:
			order = cmp.Compare(a.WorkflowName, b.WorkflowName)
		case gatewayapi.WorkflowScheduleSortByQueryWorkflowScheduleSortSchedule:
			order = cmp.Compare(a.Schedule, b.Schedule)
		case gatewayapi.WorkflowScheduleSortByQueryWorkflowScheduleSortCreatedAt:
			order = a.CreatedAt.Compare(b.CreatedAt)
		default:
			order = cmp.Compare(a.Name, b.Name)
		}
		if sortOrder == gatewayapi.SortOrderQueryDesc {
			order = -order
		}
		if order != 0 {
			return order
		}
		return cmp.Compare(a.Name, b.Name)
	})

	page, next := paginate(items, limit, offset)
	return page, next, nil
}

// NextRuns returns when each workflow's soonest active schedule fires next, for the agents in destinations.
// destinations maps each agent to its chat sessions, as in LatestRuns.
func NextRuns(ctx context.Context, k8sClient ctrlclient.Client, ns string, destinations map[string]map[string]int64) (map[Key]*time.Time, error) {
	list := &agentzv1alpha1.WorkflowScheduleList{}
	if err := k8sClient.List(ctx, list, ctrlclient.InNamespace(ns)); err != nil {
		return nil, err
	}
	next := make(map[Key]*time.Time)
	for i := range list.Items {
		schedule := &list.Items[i]
		sessions, ok := destinations[schedule.Spec.AgentName]
		if !ok || !delivered(schedule.Spec.Delivery, sessions) {
			continue
		}
		key := Key{
			AgentName:    schedule.Spec.AgentName,
			WorkflowName: schedule.Spec.WorkflowName,
		}
		at, soonest := nextRun(schedule), next[key]
		if at != nil && (soonest == nil || at.Before(*soonest)) {
			next[key] = at
		}
	}
	return next, nil
}

// nextRun is when a schedule fires next, or nil when it is suspended or unparsable.
// Kubernetes CronJobs parse with cron.ParseStandard and default to UTC.
func nextRun(schedule *agentzv1alpha1.WorkflowSchedule) *time.Time {
	cronSchedule, cronErr := cron.ParseStandard(schedule.Spec.Schedule)
	location, locationErr := time.LoadLocation(schedule.Spec.TimeZone)
	if schedule.Spec.Suspend || cronErr != nil || locationErr != nil {
		return nil
	}
	next := cronSchedule.Next(time.Now().In(location))
	return &next
}

// DeleteSchedule removes a schedule after checking its agent and workflow scope.
func DeleteSchedule(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName, name string) error {
	schedule := &agentzv1alpha1.WorkflowSchedule{}
	key := ctrlclient.ObjectKey{Name: name, Namespace: ns}
	if err := k8sClient.Get(ctx, key, schedule); err != nil {
		return err
	}
	if schedule.Spec.AgentName != agtName || schedule.Spec.WorkflowName != wfName {
		return ErrScheduleAgentMismatch
	}
	return k8sClient.Delete(ctx, schedule)
}

// UpdateSchedule replaces a schedule specification, retrying concurrent updates.
func UpdateSchedule(ctx context.Context, k8sClient ctrlclient.Client, ns, agtName, wfName, name string, req gatewayapi.UpdateWorkflowScheduleRequest, delivery *agentzv1alpha1.WorkflowDelivery) (gatewayapi.WorkflowSchedule, error) {
	current := &agentzv1alpha1.WorkflowSchedule{}
	key := ctrlclient.ObjectKey{Name: name, Namespace: ns}

	inputsJSON, err := marshalInputsJSON(req.Inputs)
	if err != nil {
		return gatewayapi.WorkflowSchedule{}, err
	}

	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := k8sClient.Get(ctx, key, current); err != nil {
			return err
		}

		if current.Spec.AgentName != agtName || current.Spec.WorkflowName != wfName {
			return ErrScheduleAgentMismatch
		}

		applyScheduleSpec(&current.Spec, agtName, wfName, req, inputsJSON)
		if delivery != nil {
			current.Spec.Delivery = delivery
		}

		return k8sClient.Update(ctx, current)
	})
	if err != nil {
		return gatewayapi.WorkflowSchedule{}, err
	}
	if err := k8sClient.Get(ctx, key, current); err != nil {
		return gatewayapi.WorkflowSchedule{}, err
	}

	return scheduleViewFromCRD(current)
}

func scheduleViewFromCRD(schedule *agentzv1alpha1.WorkflowSchedule) (gatewayapi.WorkflowSchedule, error) {
	inputs := gatewayapi.JSONValue{}
	raw := schedule.Spec.Inputs.Raw
	if len(raw) == 0 {
		raw = []byte("null")
	}
	if err := inputs.UnmarshalJSON(raw); err != nil {
		return gatewayapi.WorkflowSchedule{}, fmt.Errorf("decode schedule inputs: %w", err)
	}

	view := gatewayapi.WorkflowSchedule{
		Name:           schedule.Name,
		AgentName:      schedule.Spec.AgentName,
		WorkflowName:   schedule.Spec.WorkflowName,
		Schedule:       schedule.Spec.Schedule,
		Inputs:         &inputs,
		TimeoutSeconds: schedule.Spec.TimeoutSeconds,
		Suspend:        schedule.Spec.Suspend,
		NextRunAt:      nextRun(schedule),
		CreatedAt:      schedule.CreationTimestamp.Time,
	}
	if schedule.Spec.Delivery != nil {
		view.Delivery = &gatewayapi.WorkflowDelivery{SessionId: schedule.Spec.Delivery.SessionID}
	}
	if schedule.Spec.TimeZone != "" {
		view.TimeZone = &schedule.Spec.TimeZone
	}
	if schedule.Spec.SuccessfulRunsHistoryLimit != nil {
		view.SuccessfulRunsHistoryLimit = *schedule.Spec.SuccessfulRunsHistoryLimit
	}
	if schedule.Spec.FailedRunsHistoryLimit != nil {
		view.FailedRunsHistoryLimit = *schedule.Spec.FailedRunsHistoryLimit
	}
	return view, nil
}

func marshalInputsJSON(value *gatewayapi.JSONValue) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal inputs: %w", err)
	}
	return raw, nil
}

func validateScheduleRequest(agtName, wfName, name, schedule string, timeZone *string) []gatewayapi.FieldError {
	fields := make([]gatewayapi.FieldError, 0, 5)
	fields = append(fields, validateScheduleDNSLabel("agentName", agtName)...)
	fields = append(fields, validateScheduleDNSLabel("workflowName", wfName)...)
	fields = append(fields, validateScheduleDNSLabel("scheduleName", name)...)
	if schedule == "" {
		fields = append(fields, gatewayapi.FieldError{Field: "schedule", Message: "required"})
	}
	if schedule != "" {
		err := inputworkflow.ValidateCronSchedule(schedule)
		if err != nil {
			fields = append(fields, gatewayapi.FieldError{Field: "schedule", Message: err.Error()})
		}
	}
	if timeZone != nil {
		err := inputworkflow.ValidateTimeZone(*timeZone)
		if err != nil {
			fields = append(fields, gatewayapi.FieldError{Field: "time_zone", Message: err.Error()})
		}
	}
	return fields
}

// applyScheduleSpec writes the schedule fields of req to spec. Delivery is
// bound separately.
func applyScheduleSpec(spec *agentzv1alpha1.WorkflowScheduleSpec, agtName, wfName string, req gatewayapi.UpdateWorkflowScheduleRequest, inputsJSON []byte) {
	spec.AgentName = agtName
	spec.WorkflowName = wfName
	spec.Schedule = req.Schedule
	spec.TimeZone = ""
	if req.TimeZone != nil {
		spec.TimeZone = *req.TimeZone
	}
	spec.Inputs = apiextensionsv1.JSON{Raw: inputsJSON}
	spec.TimeoutSeconds = req.TimeoutSeconds
	spec.Suspend = false
	if req.Suspend != nil {
		spec.Suspend = *req.Suspend
	}
	spec.SuccessfulRunsHistoryLimit = req.SuccessfulRunsHistoryLimit
	if spec.SuccessfulRunsHistoryLimit != nil && *spec.SuccessfulRunsHistoryLimit == 0 {
		value := defaultRunsHistoryLimit
		spec.SuccessfulRunsHistoryLimit = &value
	}

	spec.FailedRunsHistoryLimit = req.FailedRunsHistoryLimit
	if spec.FailedRunsHistoryLimit != nil && *spec.FailedRunsHistoryLimit == 0 {
		value := defaultRunsHistoryLimit
		spec.FailedRunsHistoryLimit = &value
	}
}

func validateScheduleDNSLabel(fieldName, value string) []gatewayapi.FieldError {
	if value == "" {
		return []gatewayapi.FieldError{{Field: fieldName, Message: "required"}}
	}
	if len(value) > 32 {
		return []gatewayapi.FieldError{{Field: fieldName, Message: "must be at most 32 characters"}}
	}
	if errs := validation.IsDNS1123Label(value); len(errs) > 0 {
		return []gatewayapi.FieldError{{Field: fieldName, Message: "must be a valid DNS label"}}
	}
	return nil
}
