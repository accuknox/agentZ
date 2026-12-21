package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/robfig/cron/v3"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TickRunName names the run of a schedule's tick at t the way the CronJob
// controller names the Job it starts for that tick, so each tick has one run
// whoever records it.
func TickRunName(schedule string, t time.Time) string {
	return fmt.Sprintf("%s-%d", schedule, t.Unix()/60)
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
