package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ErrRunAtPassed reports resuming a one-off schedule whose time passed while
// it was paused.
var ErrRunAtPassed = errors.New("run_at passed while the schedule was paused. Give a new run_at to resume it")

const (
	defaultRunsHistoryLimit int32 = 3
	defaultTimeoutSeconds   int32 = 3600
)

// NewScheduleSpec returns the defaults of a schedule for one workflow.
func NewScheduleSpec(agent, workflow string, delivery *agentzv1alpha1.WorkflowDelivery) agentzv1alpha1.WorkflowScheduleSpec {
	return agentzv1alpha1.WorkflowScheduleSpec{
		AgentName:                  agent,
		WorkflowName:               workflow,
		Delivery:                   delivery,
		Inputs:                     apiextensionsv1.JSON{Raw: []byte("null")},
		TimeoutSeconds:             defaultTimeoutSeconds,
		SuccessfulRunsHistoryLimit: new(defaultRunsHistoryLimit),
		FailedRunsHistoryLimit:     new(defaultRunsHistoryLimit),
	}
}

// EditSchedule writes the fields req gives to schedule and keeps the rest.
// Delivery is bound separately.
func EditSchedule(schedule *agentzv1alpha1.WorkflowSchedule, req gatewayapi.UpdateWorkflowScheduleRequest, now time.Time) error {
	spec := &schedule.Spec
	resuming := spec.Suspend && req.Suspend != nil && !*req.Suspend
	if req.Schedule != nil {
		spec.Schedule = *req.Schedule
		spec.RunAt = nil
	}
	if req.RunAt != nil {
		spec.RunAt = &metav1.Time{Time: *req.RunAt}
		spec.Schedule = ""
	}
	if req.TimeZone != nil {
		spec.TimeZone = *req.TimeZone
	}
	if req.Inputs != nil {
		raw, err := json.Marshal(req.Inputs)
		if err != nil {
			return err
		}
		spec.Inputs = apiextensionsv1.JSON{Raw: raw}
	}
	if req.TimeoutSeconds != nil {
		spec.TimeoutSeconds = *req.TimeoutSeconds
	}
	if req.Suspend != nil {
		spec.Suspend = *req.Suspend
	}
	if req.SuccessfulRunsHistoryLimit != nil {
		spec.SuccessfulRunsHistoryLimit = historyLimit(*req.SuccessfulRunsHistoryLimit)
	}
	if req.FailedRunsHistoryLimit != nil {
		spec.FailedRunsHistoryLimit = historyLimit(*req.FailedRunsHistoryLimit)
	}
	last := schedule.Status.LastScheduledAt
	passed := resuming && spec.RunAt != nil && !spec.RunAt.After(now)
	if passed && (last == nil || last.Before(spec.RunAt)) {
		return ErrRunAtPassed
	}
	return nil
}

func historyLimit(limit int32) *int32 {
	if limit == 0 {
		return new(defaultRunsHistoryLimit)
	}
	return new(limit)
}

// TickRunName names the run of a schedule's tick at t the way the CronJob
// controller names the Job it starts for that tick, so each tick has one run
// whoever records it.
func TickRunName(schedule string, t time.Time) string {
	return fmt.Sprintf("%s-%d", schedule, t.Unix()/60)
}

// TickTime is the tick a run named by TickRunName belongs to. It is zero for
// any other name, such as a Job someone started by hand.
func TickTime(schedule, name string) time.Time {
	suffix, ok := strings.CutPrefix(name, schedule+"-")
	minutes, err := strconv.ParseInt(suffix, 10, 64)
	if !ok || err != nil {
		return time.Time{}
	}
	return time.Unix(minutes*60, 0)
}

// NextRun is when schedule fires after now, or nil when it is suspended,
// unparsable, or a one-off whose time has passed. Kubernetes CronJobs parse
// with cron.ParseStandard and default to UTC.
func NextRun(schedule *agentzv1alpha1.WorkflowSchedule, now time.Time) *time.Time {
	if schedule.Spec.Suspend {
		return nil
	}
	if at := schedule.Spec.RunAt; at != nil {
		if at.After(now) {
			return &at.Time
		}
		return nil
	}
	cronSchedule, location, err := ParseSchedule(schedule)
	if err != nil {
		return nil
	}
	next := cronSchedule.Next(now.In(location))
	return &next
}

// ParseSchedule reads a recurring schedule's cron expression and time zone.
func ParseSchedule(schedule *agentzv1alpha1.WorkflowSchedule) (cron.Schedule, *time.Location, error) {
	cronSchedule, err := cron.ParseStandard(schedule.Spec.Schedule)
	if err != nil {
		return nil, nil, err
	}
	location, err := time.LoadLocation(schedule.Spec.TimeZone)
	if err != nil {
		return nil, nil, err
	}
	return cronSchedule, location, nil
}

// workStages is the part of a workflow definition that decides its work.
type workStages struct {
	Nodes any `json:"nodes"`
	Edges any `json:"edges"`
}

// WorkKey identifies the work a run does: its workflow's stages and the inputs
// it runs with. A baseline recorded by different work does not apply. JSON is
// compared decoded, so the API server's re-encoding does not change the key.
func WorkKey(definition, inputs []byte) string {
	var stages workStages
	_ = json.Unmarshal(definition, &stages)
	var values any
	_ = json.Unmarshal(inputs, &values)
	canonical, _ := json.Marshal([]any{stages.Nodes, stages.Edges, values})
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:16])
}
