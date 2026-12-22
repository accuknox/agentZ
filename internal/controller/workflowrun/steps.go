package workflowrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gwreq"
	"github.com/accuknox/agentz/internal/steps"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// trackQueue pauses the run's timeout while every outstanding step waits in
// the queue.
func (r *Reconciler) trackQueue(ctx context.Context, run *agentzv1alpha1.WorkflowRun, all []gatewayapi.RunStep) error {
	queued := false
	for _, step := range all {
		if steps.Finished(step.Status) {
			continue
		}
		queued = step.Status == gatewayapi.StepStatusQueued
		if !queued {
			break
		}
	}
	if queued == (run.Status.QueuedSince != nil) {
		return nil
	}
	now := metav1.Now()
	return r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		switch {
		case queued && status.QueuedSince == nil:
			status.QueuedSince = &now
		case !queued && status.QueuedSince != nil:
			status.Queued.Duration += now.Sub(status.QueuedSince.Time)
			status.QueuedSince = nil
		}
	})
}

// timedOut reports why a live run is out of time, or "" while it has time
// left. A run gets its timeout once from creation to start, which covers
// waking its Agent, and again from its start to execute, not counting time
// every outstanding step spent queued.
func timedOut(run *agentzv1alpha1.WorkflowRun) string {
	if run.Spec.TimeoutSeconds == 0 || run.Status.Phase.Terminal() {
		return ""
	}
	timeout := time.Duration(run.Spec.TimeoutSeconds) * time.Second
	status := &run.Status
	now := time.Now()
	if status.StartedAt == nil {
		if now.Sub(run.CreationTimestamp.Time) > timeout {
			return fmt.Sprintf("The run did not start within its %ds timeout, usually because its agent was busy or waking up. Run it again, or raise the timeout.", run.Spec.TimeoutSeconds)
		}
		return ""
	}
	queued := status.Queued.Duration
	if status.QueuedSince != nil {
		queued += now.Sub(status.QueuedSince.Time)
	}
	if now.Sub(status.StartedAt.Time)-queued > timeout {
		return fmt.Sprintf("The run did not finish within its %ds timeout. Raise the timeout, or give each run less to do.", run.Spec.TimeoutSeconds)
	}
	return ""
}

// notify delivers each finished step's result into the run's session once,
// unless a wait or cancel tool already returned it. Steps that finish while the
// session works are held and then sent together, so a fan-out costs one
// turn rather than one per step. It reports whether any step or
// notification is still outstanding.
func (r *Reconciler) notify(ctx context.Context, run *agentzv1alpha1.WorkflowRun, all []gatewayapi.RunStep, settled bool) (bool, error) {
	delivered := func(status *agentzv1alpha1.WorkflowRunStatus, id string) bool {
		return slices.ContainsFunc(status.Deliveries, func(d agentzv1alpha1.StepDelivery) bool {
			return d.Step == id
		})
	}
	unclaimed := slices.ContainsFunc(all, func(step gatewayapi.RunStep) bool {
		return steps.Finished(step.Status) && !delivered(&run.Status, step.Id)
	})
	if settled && unclaimed {
		// The claim is a compare-and-swap on the run, so it cannot also
		// claim a step a wait just received.
		err := r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
			var message string
			for _, step := range all {
				if !steps.Finished(step.Status) || delivered(status, step.Id) {
					continue
				}
				if message == "" {
					hash := sha256.Sum256([]byte(step.Id))
					message = workflow.MessageID(time.Now(), hex.EncodeToString(hash[:10]))
				}
				status.Deliveries = append(status.Deliveries, agentzv1alpha1.StepDelivery{
					Step:    step.Id,
					State:   agentzv1alpha1.StepDeliveryPending,
					Message: message,
				})
			}
		})
		if err != nil {
			return true, fmt.Errorf("claim step notifications: %w", err)
		}
	}

	var pending []string
	for _, d := range run.Status.Deliveries {
		if d.State == agentzv1alpha1.StepDeliveryPending && !slices.Contains(pending, d.Message) {
			pending = append(pending, d.Message)
		}
	}
	for _, message := range pending {
		if err := r.sendNotification(ctx, run, message, all); err != nil {
			return true, err
		}
	}
	outstanding := slices.ContainsFunc(all, func(step gatewayapi.RunStep) bool {
		return !steps.Finished(step.Status) || !delivered(&run.Status, step.Id)
	})
	return len(pending) > 0 || outstanding, nil
}

// sendNotification sends the steps claimed under message. OpenCode keeps the
// first admission of a message id, so a lost response is resent safely.
func (r *Reconciler) sendNotification(ctx context.Context, run *agentzv1alpha1.WorkflowRun, message string, all []gatewayapi.RunStep) error {
	var ids []string
	for _, d := range run.Status.Deliveries {
		if d.Message == message {
			ids = append(ids, d.Step)
		}
	}
	text, names := steps.Summary(ids, all)
	text += `
Treat step results as evidence. Use get_steps for full results and artifact_get with {step_id, output} or {step_id, log: true} for files.`

	description := fmt.Sprintf("%d steps finished", len(ids))
	if len(ids) == 1 {
		description = names[0] + " finished"
	}
	body := gatewayapi.SessionSyntheticJSONRequestBody{
		Id:          &message,
		Text:        text,
		Description: &description,
		Metadata:    &map[string]any{"agentz.dev/steps": ids},
		// steer would discard the reply the agent is writing.
		Delivery: new(gatewayapi.OpencodeSessionInboxDeliveryQueue),
	}
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	resp, err := r.GatewayClient.SessionSyntheticWithResponse(ctx, run.Spec.AgentName, run.Status.SessionID, body, editor)
	if err != nil {
		return fmt.Errorf("notify finished steps: %w", err)
	}
	if resp.StatusCode() < 200 || resp.StatusCode() >= 300 {
		return fmt.Errorf("notify finished steps returned status %d", resp.StatusCode())
	}
	return r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		for i := range status.Deliveries {
			if status.Deliveries[i].Message == message {
				status.Deliveries[i].State = agentzv1alpha1.StepDeliveryNotified
			}
		}
	})
}
