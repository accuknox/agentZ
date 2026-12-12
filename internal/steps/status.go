package steps

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	visibility "sigs.k8s.io/kueue/apis/visibility/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	admissionGate = "kueue.x-k8s.io/admission"
	// maxResult bounds the step result the orchestrator reads inline.
	maxResult = 64 << 10
	// Argo's containers of a step pod.
	mainContainer = "main"
	waitContainer = "wait"
	// InadmissibleReason is the pod status reason of a step Kueue can never
	// admit.
	InadmissibleReason = "Inadmissible"
	interrupted        = "Interrupted by the cluster before it finished"
)

// OfRun selects a WorkflowRun's batches and their pods.
func OfRun(run metav1.Object) []ctrlclient.ListOption {
	return []ctrlclient.ListOption{
		ctrlclient.InNamespace(run.GetNamespace()),
		ctrlclient.MatchingLabels{
			agentzv1alpha1.WorkflowRunUIDLabel: string(run.GetUID()),
		},
	}
}

// List reads a run's batches and their pods, the input of Status.
func List(ctx context.Context, c ctrlclient.Reader, run metav1.Object) ([]wfv1.Workflow, []corev1.Pod, error) {
	batches := &wfv1.WorkflowList{}
	if err := c.List(ctx, batches, OfRun(run)...); err != nil {
		return nil, nil, fmt.Errorf("list step batches: %w", err)
	}
	if len(batches.Items) == 0 {
		return nil, nil, nil
	}
	pods := &corev1.PodList{}
	if err := c.List(ctx, pods, OfRun(run)...); err != nil {
		return nil, nil, fmt.Errorf("list step pods: %w", err)
	}
	return batches.Items, pods.Items, nil
}

// Status derives a run's batches and steps from its Argo Workflows, their
// pods, and the Kueue workloads still pending in the Agent's queue. Steps
// never report their own status. A step its batch's cancellation stops keeps
// its last status until the manager confirms nothing of the batch is left.
func Status(wfs []wfv1.Workflow, pods []corev1.Pod, pending []visibility.PendingWorkload) (gatewayapi.GetStepsResponse, error) {
	podByNode := make(map[string]*corev1.Pod, len(pods))
	for i := range pods {
		podByNode[pods[i].Annotations[agentzv1alpha1.ArgoNodeIDAnnotation]] = &pods[i]
	}
	position := make(map[types.UID]int, len(pending))
	for _, workload := range pending {
		for _, owner := range workload.OwnerReferences {
			if owner.Kind == "Pod" {
				position[owner.UID] = int(workload.PositionInClusterQueue) + 1
			}
		}
	}
	wfs = slices.SortedFunc(slices.Values(wfs), func(a, b wfv1.Workflow) int {
		return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time), strings.Compare(a.Name, b.Name))
	})

	out := gatewayapi.GetStepsResponse{
		Batches: []gatewayapi.RunBatch{},
		Steps:   []gatewayapi.RunStep{},
	}
	retriedBy := map[string][]string{}
	refs := fileRefs(wfs)
	for i := range wfs {
		wf := &wfs[i]
		out.Batches = append(out.Batches, gatewayapi.RunBatch{
			Id:        wf.Name,
			BatchKey:  wf.Annotations[batchKeyAnnotation],
			Rationale: wf.Annotations[rationaleAnnotation],
			CreatedAt: wf.CreationTimestamp.Time,
		})
		requested, cancel := cancelRequested(wf)
		confirmed := Canceled(wf)
		starts, err := recordedStarts(wf)
		if err != nil {
			return gatewayapi.GetStepsResponse{}, err
		}
		defs, err := definitions(wf)
		if err != nil {
			return gatewayapi.GetStepsResponse{}, err
		}
		for _, def := range defs {
			step := gatewayapi.RunStep{
				Id:             stepID(wf, def.Name),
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
			if len(def.Inputs) > 0 {
				inputs := make([]gatewayapi.StepInput, len(def.Inputs))
				for j, input := range def.Inputs {
					inputs[j] = gatewayapi.StepInput{Name: input.Name, From: refs[input.File.Key]}
				}
				step.Inputs = &inputs
			}
			if def.Kind == agentzv1alpha1.StepKindSubagent {
				step.Outputs = append(step.Outputs, transcript)
			}
			if def.RetryOf != "" {
				step.RetryOf = &def.RetryOf
				retriedBy[def.RetryOf] = append(retriedBy[def.RetryOf], step.Id)
			}
			switch node := wf.Status.Nodes.FindByName(step.Id); node {
			case nil:
				notStarted(&step, wf)
			default:
				observe(&step, node, podByNode[node.ID], position)
				if at, ok := starts[node.ID]; ok && step.StartedAt == nil {
					step.StartedAt = &at
				}
			}
			if cancel && stoppedBy(step, requested) {
				canceling(&step, confirmed)
			}
			out.Steps = append(out.Steps, step)
		}
	}
	for i := range out.Steps {
		if later, ok := retriedBy[out.Steps[i].Id]; ok {
			out.Steps[i].RetriedBy = &later
		}
	}
	return out, nil
}

// fileRefs names each file of a run's steps and uploads by the reference an
// input gives for it, keyed by the file's storage key.
func fileRefs(wfs []wfv1.Workflow) map[string]gatewayapi.ArtifactRef {
	refs := map[string]gatewayapi.ArtifactRef{}
	for i := range wfs {
		for _, task := range wfs[i].Spec.Templates[0].DAG.Tasks {
			id := stepID(&wfs[i], task.Name)
			tmpl := wfs[i].GetTemplateByName(task.Template)
			refs[logKey(tmpl)] = gatewayapi.ArtifactRef{StepId: &id, Log: new(true)}
			for _, art := range tmpl.Outputs.Artifacts {
				refs[art.Plugin.Key] = gatewayapi.ArtifactRef{StepId: &id, Output: new(fileName(art))}
			}
			for _, art := range tmpl.Inputs.Artifacts {
				if upload, ok := strings.CutPrefix(art.Plugin.Key, uploadsDir); ok {
					refs[art.Plugin.Key] = gatewayapi.ArtifactRef{Upload: &upload}
				}
			}
		}
	}
	return refs
}

// canceling sets the status of a step that its batch's cancellation stops.
// The step is Canceled once the cancellation is confirmed. Until then it keeps
// the status it had, so nothing waiting on it sees it finish early.
func canceling(step *gatewayapi.RunStep, confirmed bool) {
	step.QueuePosition = nil
	if confirmed {
		step.Status = gatewayapi.StepStatusCanceled
		step.Reason = new("Its batch was canceled")
		return
	}
	if step.Status == gatewayapi.StepStatusFailed {
		step.Status = gatewayapi.StepStatusRunning
		if step.StartedAt == nil {
			step.Status = gatewayapi.StepStatusQueued
		}
		step.CompletedAt = nil
		step.ExitCode = nil
	}
	step.Reason = new("Its batch is being canceled")
}

// stoppedBy reports whether cancelling the batch at requested stopped the
// step, meaning it had neither succeeded nor already failed.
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
		step.Reason = new("Its batch ended before it started")
	case len(step.DependsOn) > 0:
		step.Status = gatewayapi.StepStatusQueued
		step.Reason = new("Waiting for " + strings.Join(step.DependsOn, ", "))
	default:
		step.Status = gatewayapi.StepStatusQueued
		step.Reason = new("Waiting to start")
	}
}

func observe(step *gatewayapi.RunStep, node *wfv1.NodeStatus, pod *corev1.Pod, position map[types.UID]int) {
	if pod != nil {
		step.StartedAt = startedAt(containerState(pod, mainContainer))
	}
	if !node.FinishedAt.IsZero() {
		step.CompletedAt = &node.FinishedAt.Time
	}
	// A recreated pod's node keeps the last attempt's outputs until it finishes.
	if outputs := node.Outputs; outputs != nil && node.Phase.Completed() {
		if outputs.ExitCode != nil {
			if code, err := strconv.Atoi(*outputs.ExitCode); err == nil {
				step.ExitCode = &code
			}
		}
		for _, param := range outputs.Parameters {
			value := param.Value.String()
			switch param.Name {
			case resultParam:
				switch {
				case len(value) > maxResult:
					// A failed step's reason replaces this one.
					step.Reason = new(fmt.Sprintf("Result not shown because it is %.1f KiB, over the %d KiB limit. Write large output to a declared output file.",
						float64(len(value))/1024, maxResult>>10))
				case value != "":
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
		step.Reason = new("A dependency did not succeed")
	case wfv1.NodeFailed, wfv1.NodeError:
		step.Status = gatewayapi.StepStatusFailed
		step.Reason = new(failure(step, node, pod))
	case wfv1.NodeRunning:
		step.Status = gatewayapi.StepStatusRunning
	default:
		queued(step, pod, position)
	}
}

// failure explains why a step failed in AgentZ's terms. Kubernetes and Argo
// word failures for cluster operators, who still find their text on the pod
// and the Workflow.
func failure(step *gatewayapi.RunStep, node *wfv1.NodeStatus, pod *corev1.Pod) string {
	exited := func(code int) string {
		if step.Kind == agentzv1alpha1.StepKindSubagent {
			return fmt.Sprintf("Exited with code %d. See its transcript", code)
		}
		return fmt.Sprintf("Exited with code %d. See its log", code)
	}
	if pod == nil {
		switch {
		case step.ExitCode != nil && *step.ExitCode != 0:
			return exited(*step.ExitCode)
		case node.HostNodeName == "":
			return "Its runtime could not start"
		}
		return interrupted
	}
	main, wait := containerState(pod, mainContainer), containerState(pod, waitContainer)
	// Only a command that ran for its whole timeout can have been stopped
	// for it. A command may exit with any code by itself.
	timeout := time.Duration(step.TimeoutSeconds) * time.Second
	if ran := main.Terminated; ran != nil && ran.FinishedAt.Sub(ran.StartedAt.Time) >= timeout {
		timedOut := "Timed out after " + clock(step.TimeoutSeconds)
		switch ran.ExitCode {
		case agentzv1alpha1.StepTimedOutExitCode:
			return timedOut
		case 128 + int32(syscall.SIGKILL):
			grace := clock(agentzv1alpha1.StepStopGraceSeconds)
			return fmt.Sprintf("%s. It ignored the stop signal and was killed %s later", timedOut, grace)
		}
	}
	switch pod.Status.Reason {
	case "DeadlineExceeded":
		// The pod's deadline leaves its command its whole timeout once it
		// starts within StepStartupSeconds.
		started := startedAt(main)
		if started == nil || started.Sub(pod.Status.StartTime.Time) > agentzv1alpha1.StepStartupSeconds*time.Second {
			return "Could not start within " + clock(agentzv1alpha1.StepStartupSeconds)
		}
	case InadmissibleReason:
		return "Can never start because it needs more than the organization's whole step quota"
	case "":
	default:
		return interrupted
	}
	disrupted := slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.DisruptionTarget && c.Status == corev1.ConditionTrue
	})
	if disrupted {
		return interrupted
	}
	switch {
	case main.Terminated == nil:
		return "Its runtime could not start"
	case main.Terminated.Reason == "OOMKilled":
		i := slices.IndexFunc(pod.Spec.Containers, func(c corev1.Container) bool { return c.Name == mainContainer })
		return fmt.Sprintf("Ran out of memory (limit %s)", pod.Spec.Containers[i].Resources.Limits.Memory())
	case main.Terminated.ExitCode != 0:
		return exited(int(main.Terminated.ExitCode))
	}
	for _, output := range step.Outputs {
		missing := agentzv1alpha1.StepOutputsDir + "/" + output.Name + " "
		if wait.Terminated != nil && strings.Contains(wait.Terminated.Message, missing) {
			return "Did not write its declared output " + output.Name
		}
	}
	return "Could not save its outputs"
}

// clock writes a duration as the web does: 45s, 1m 30s, 2h 5m.
func clock(seconds int) string {
	switch h, m := seconds/3600, seconds/60%60; {
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, seconds%60)
	}
	return fmt.Sprintf("%ds", seconds)
}

// queued distinguishes a pod Kueue has not admitted yet from one that holds
// quota and is still starting.
func queued(step *gatewayapi.RunStep, pod *corev1.Pod, position map[types.UID]int) {
	gated, p, waiting := true, 0, false
	if pod != nil {
		gated = slices.ContainsFunc(pod.Spec.SchedulingGates, func(gate corev1.PodSchedulingGate) bool {
			return gate.Name == admissionGate
		})
		p, waiting = position[pod.UID]
	}
	if !gated && !waiting {
		step.Status = gatewayapi.StepStatusRunning
		return
	}
	step.Status = gatewayapi.StepStatusQueued
	step.Reason = new("Waiting for capacity")
	if waiting {
		step.QueuePosition = &p
	}
}

// Finished reports whether a step reached a status it never leaves.
func Finished(status gatewayapi.StepStatus) bool {
	return status == gatewayapi.StepStatusSucceeded ||
		status == gatewayapi.StepStatusFailed ||
		status == gatewayapi.StepStatusCanceled
}

func containerState(pod *corev1.Pod, name string) *corev1.ContainerState {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == name {
			return &status.State
		}
	}
	return &corev1.ContainerState{}
}

// startedAt is when a container started, if it did. A step's main container
// starts its command.
func startedAt(state *corev1.ContainerState) *time.Time {
	switch {
	case state.Running != nil:
		return &state.Running.StartedAt.Time
	case state.Terminated != nil && !state.Terminated.StartedAt.IsZero():
		return &state.Terminated.StartedAt.Time
	}
	return nil
}
