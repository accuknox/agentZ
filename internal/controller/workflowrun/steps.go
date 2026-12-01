package workflowrun

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/steps"
	"github.com/accuknox/agentz/internal/gwreq"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// +kubebuilder:rbac:groups=argoproj.io,resources=workflows,verbs=list
// +kubebuilder:rbac:groups="",resources=pods,verbs=list

// runSteps reads the run's steps past the cache: a batch the agent submitted
// just before its session settled must keep the run open.
func (r *Reconciler) runSteps(ctx context.Context, run *agentzv1alpha1.WorkflowRun) ([]gatewayapi.RunStep, error) {
	ofRun := []client.ListOption{
		client.InNamespace(run.Namespace),
		client.MatchingLabels{agentzv1alpha1.WorkflowRunUIDLabel: string(run.UID)},
	}
	batches := &wfv1.WorkflowList{}
	if err := r.APIReader.List(ctx, batches, ofRun...); err != nil {
		return nil, fmt.Errorf("list step batches: %w", err)
	}
	if len(batches.Items) == 0 {
		return nil, nil
	}
	pods := &corev1.PodList{}
	if err := r.APIReader.List(ctx, pods, ofRun...); err != nil {
		return nil, fmt.Errorf("list step pods: %w", err)
	}
	return steps.Status(batches.Items, pods.Items, nil).Steps, nil
}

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

// timedOut reports whether the run has run longer than its timeout, not
// counting time every outstanding step spent queued.
func timedOut(run *agentzv1alpha1.WorkflowRun) bool {
	status := run.Status
	if status.StartedAt == nil || run.Spec.TimeoutSeconds <= 0 {
		return false
	}
	now := time.Now()
	queued := status.Queued.Duration
	if status.QueuedSince != nil {
		queued += now.Sub(status.QueuedSince.Time)
	}
	return now.Sub(status.StartedAt.Time)-queued > time.Duration(run.Spec.TimeoutSeconds)*time.Second
}

// notify delivers each finished step's result into the run's session once,
// unless wait_for_steps already returned it. Steps that finish while the
// session works are held and then sent together, so a fan-out costs one
// turn rather than one per step. It reports whether any step or
// notification is still outstanding.
func (r *Reconciler) notify(ctx context.Context, run *agentzv1alpha1.WorkflowRun, all []gatewayapi.RunStep, settled bool) (bool, error) {
	delivered := func(status *agentzv1alpha1.WorkflowRunStatus, id string) bool {
		return slices.ContainsFunc(status.Deliveries, func(d agentzv1alpha1.StepDelivery) bool { return d.Step == id })
	}
	unclaimed := slices.ContainsFunc(all, func(step gatewayapi.RunStep) bool {
		return steps.Finished(step.Status) && !delivered(&run.Status, step.Id)
	})
	if settled && unclaimed {
		// The claim is a compare-and-swap on the run, so it cannot also
		// claim a step wait_for_steps just received.
		err := r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
			var message string
			for _, step := range all {
				if !steps.Finished(step.Status) || delivered(status, step.Id) {
					continue
				}
				if message == "" {
					hash := sha256.Sum256([]byte(step.Id))
					message = fmt.Sprintf("msg_%012x%x", (time.Now().UnixMilli()<<12)&0xffffffffffff, hash[:10])
				}
				status.Deliveries = append(status.Deliveries, agentzv1alpha1.StepDelivery{
					Step: step.Id, State: agentzv1alpha1.StepDeliveryPending, Message: message,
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

// A notification shows the start of each step's result, within a budget for
// all of them, so a fan-out cannot flood the session.
const (
	resultSummary = 500
	resultBudget  = 8 << 10
)

// sendNotification sends the steps claimed under message. OpenCode keeps the
// first admission of a message id, so a lost response is resent safely.
func (r *Reconciler) sendNotification(ctx context.Context, run *agentzv1alpha1.WorkflowRun, message string, all []gatewayapi.RunStep) error {
	var ids []string
	for _, d := range run.Status.Deliveries {
		if d.Message == message {
			ids = append(ids, d.Step)
		}
	}
	var text strings.Builder
	text.WriteString("<step-results>\n")
	budget := resultBudget
	for _, id := range ids {
		i := slices.IndexFunc(all, func(step gatewayapi.RunStep) bool { return step.Id == id })
		if i < 0 {
			fmt.Fprintf(&text, "- %s finished\n", id)
			continue
		}
		step := all[i]
		fmt.Fprintf(&text, "- %s [%s] node %s", step.Id, step.Status, step.NodeName)
		if step.ExitCode != nil {
			fmt.Fprintf(&text, ", exit code %d", *step.ExitCode)
		}
		if step.Reason != nil {
			fmt.Fprintf(&text, ": %s", *step.Reason)
		}
		text.WriteString("\n")
		if len(step.Outputs) > 0 {
			outputs := make([]string, len(step.Outputs))
			for i, output := range step.Outputs {
				outputs[i] = fmt.Sprintf("%s (%s)", output.Name, output.Type)
			}
			fmt.Fprintf(&text, "  outputs: %s\n", strings.Join(outputs, ", "))
		}
		if step.Result != nil {
			result := *step.Result
			switch {
			case budget <= 0:
				result = "not shown, use get_steps"
			case len(result) > resultSummary:
				result = strings.ToValidUTF8(result[:resultSummary], "") + "… (truncated, use get_steps)"
			}
			budget -= len(result)
			fmt.Fprintf(&text, "  result: %s\n", result)
		}
	}
	text.WriteString("</step-results>\nThese steps of the workflow run finished. Use get_steps for full results and artifact_get for output files.")

	description := fmt.Sprintf("%d steps finished", len(ids))
	if len(ids) == 1 {
		description = ids[0] + " finished"
	}
	resp, err := r.GatewayClient.SessionSyntheticWithResponse(
		ctx, run.Spec.AgentName, run.Status.SessionID,
		gatewayapi.SessionSyntheticJSONRequestBody{
			Id:          &message,
			Text:        text.String(),
			Description: &description,
			Metadata:    &map[string]any{"agentz.dev/steps": ids},
			// steer would discard the reply the agent is writing.
			Delivery: new(gatewayapi.OpencodeSessionInboxDeliveryQueue),
		},
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if err != nil {
		return fmt.Errorf("notify finished steps: %w", err)
	}
	if resp.StatusCode() != 200 {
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
