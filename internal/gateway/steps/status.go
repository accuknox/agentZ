package steps

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	visibility "sigs.k8s.io/kueue/apis/visibility/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	nodeIDAnnotation = "workflows.argoproj.io/node-id"
	admissionGate    = "kueue.x-k8s.io/admission"
	// maxResult bounds the step result the orchestrator reads inline.
	maxResult = 64 << 10
)

// Status derives a run's batches and steps from its Argo Workflows, their
// pods, and the Kueue workloads still pending in the Agent's queue. Steps
// never report their own status.
func Status(wfs []wfv1.Workflow, pods []corev1.Pod, pending []visibility.PendingWorkload) gatewayapi.GetStepsResponse {
	podByNode := make(map[string]*corev1.Pod, len(pods))
	for i := range pods {
		podByNode[pods[i].Annotations[nodeIDAnnotation]] = &pods[i]
	}
	position := make(map[types.UID]int, len(pending))
	for _, workload := range pending {
		for _, owner := range workload.OwnerReferences {
			if owner.Kind == "Pod" {
				position[owner.UID] = int(workload.PositionInClusterQueue) + 1
			}
		}
	}
	slices.SortFunc(wfs, func(a, b wfv1.Workflow) int {
		return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time), strings.Compare(a.Name, b.Name))
	})

	out := gatewayapi.GetStepsResponse{Batches: []gatewayapi.RunBatch{}, Steps: []gatewayapi.RunStep{}}
	retriedBy := map[string][]string{}
	for i := range wfs {
		wf := &wfs[i]
		out.Batches = append(out.Batches, gatewayapi.RunBatch{
			Id:        wf.Name,
			BatchKey:  wf.Annotations[batchKeyAnnotation],
			Rationale: wf.Annotations[rationaleAnnotation],
			CreatedAt: wf.CreationTimestamp.Time,
		})
		requested, canceling := cancelRequested(wf)
		starts := recordedStarts(wf)
		for _, task := range wf.Spec.Templates[0].DAG.Tasks {
			def := stored(wf, task)
			step := gatewayapi.RunStep{
				Id:             stepID(wf, task.Name),
				BatchId:        wf.Name,
				Name:           def.Name,
				NodeName:       def.Node,
				Kind:           def.Kind,
				Model:          def.Subagent.Model,
				DependsOn:      def.DependsOn,
				Outputs:        def.Outputs,
				TimeoutSeconds: def.Timeout,
				CreatedAt:      wf.CreationTimestamp.Time,
			}
			if def.Kind == gatewayapi.StepKindSubagent {
				step.Outputs = append(step.Outputs, gatewayapi.StepOutput{Name: agentzv1alpha1.StepTranscriptOutput, Type: gatewayapi.StepOutputTypeFile})
			}
			if def.RetryOf != "" {
				step.RetryOf = &def.RetryOf
				retriedBy[def.RetryOf] = append(retriedBy[def.RetryOf], step.Id)
			}
			if node := wf.Status.Nodes.FindByName(step.Id); node != nil {
				observe(&step, node, podByNode[node.ID], position)
				if at, ok := starts[node.ID]; ok && step.StartedAt == nil {
					step.StartedAt = &at
				}
			} else {
				notStarted(&step, wf)
			}
			if canceling && stoppedBy(step, requested) {
				step.Status = gatewayapi.StepStatusCanceled
				step.Reason = new("its batch was cancelled")
				step.QueuePosition = nil
			}
			out.Steps = append(out.Steps, step)
		}
	}
	for i := range out.Steps {
		if later, ok := retriedBy[out.Steps[i].Id]; ok {
			out.Steps[i].RetriedBy = &later
		}
	}
	return out
}

// stoppedBy reports whether cancelling the batch at requested stopped the
// step: it had neither succeeded nor already failed.
func stoppedBy(step gatewayapi.RunStep, requested time.Time) bool {
	switch step.Status {
	case gatewayapi.StepStatusSucceeded:
		return false
	case gatewayapi.StepStatusFailed:
		return step.CompletedAt == nil || !step.CompletedAt.Before(requested)
	}
	return true
}

func notStarted(step *gatewayapi.RunStep, wf *wfv1.Workflow) {
	switch {
	case wf.Status.Phase.Completed():
		step.Status = gatewayapi.StepStatusFailed
		step.Reason = new(cmp.Or(wf.Status.Message, "the batch ended before this step started"))
	case len(step.DependsOn) > 0:
		step.Status = gatewayapi.StepStatusQueued
		step.Reason = new("waiting for " + strings.Join(step.DependsOn, ", "))
	default:
		step.Status = gatewayapi.StepStatusQueued
		step.Reason = new("waiting to start")
	}
}

func observe(step *gatewayapi.RunStep, node *wfv1.NodeStatus, pod *corev1.Pod, position map[types.UID]int) {
	if pod != nil && pod.Status.StartTime != nil {
		step.StartedAt = &pod.Status.StartTime.Time
	}
	if !node.FinishedAt.IsZero() {
		step.CompletedAt = &node.FinishedAt.Time
	}
	if outputs := node.Outputs; outputs != nil {
		if outputs.ExitCode != nil {
			if code, err := strconv.Atoi(*outputs.ExitCode); err == nil {
				step.ExitCode = &code
			}
		}
		for _, param := range outputs.Parameters {
			value := param.Value.String()
			switch param.Name {
			case resultParam:
				if value != "" && len(value) <= maxResult {
					step.Result = &value
				}
			case tokensParam:
				if tokens, err := strconv.ParseInt(value, 10, 64); err == nil {
					step.Tokens = &tokens
				}
			}
		}
	}
	switch node.Phase {
	case wfv1.NodeSucceeded:
		step.Status = gatewayapi.StepStatusSucceeded
	case wfv1.NodeOmitted, wfv1.NodeSkipped:
		step.Status = gatewayapi.StepStatusFailed
		step.Reason = new("a dependency did not succeed")
	case wfv1.NodeFailed, wfv1.NodeError:
		step.Status = gatewayapi.StepStatusFailed
		step.Reason = new(cmp.Or(node.Message, string(node.Phase)))
	case wfv1.NodeRunning:
		step.Status = gatewayapi.StepStatusRunning
	default:
		queued(step, pod, position)
	}
}

// queued distinguishes a pod Kueue has not admitted yet from one that holds
// quota and is still starting.
func queued(step *gatewayapi.RunStep, pod *corev1.Pod, position map[types.UID]int) {
	if pod != nil && !slices.ContainsFunc(pod.Spec.SchedulingGates, func(gate corev1.PodSchedulingGate) bool {
		return gate.Name == admissionGate
	}) {
		if _, waiting := position[pod.UID]; !waiting {
			step.Status = gatewayapi.StepStatusRunning
			return
		}
	}
	step.Status = gatewayapi.StepStatusQueued
	step.Reason = new("waiting for quota")
	if pod != nil {
		if p, ok := position[pod.UID]; ok {
			step.QueuePosition = &p
		}
	}
}

// Finished reports whether a step reached a status it never leaves.
func Finished(status gatewayapi.StepStatus) bool {
	return status == gatewayapi.StepStatusSucceeded || status == gatewayapi.StepStatusFailed || status == gatewayapi.StepStatusCanceled
}
