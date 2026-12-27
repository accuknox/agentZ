package steps

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// admittedAnnotation maps the UIDs of a batch's pods to their admissions, as JSON.
const admittedAnnotation = "agentz.accuknox.com/admitted-at"

// admission is when a step's pod was created and when it got capacity. Argo
// creates a step's pod again if someone deletes it before its command starts,
// so a step can have several.
type admission struct {
	Node    string    `json:"node"`
	Created time.Time `json:"created"`
	At      time.Time `json:"at"`
}

type span struct {
	from, to time.Time
}

// AdmittedAt is when Kueue gave a workload capacity.
func AdmittedAt(workload *kueue.Workload) (time.Time, bool) {
	admitted := apimeta.FindStatusCondition(workload.Status.Conditions, kueue.WorkloadAdmitted)
	if admitted == nil || admitted.Status != metav1.ConditionTrue {
		return time.Time{}, false
	}
	return admitted.LastTransitionTime.Time, true
}

func recordedAdmissions(wf *wfv1.Workflow) (map[types.UID]admission, error) {
	admissions := map[types.UID]admission{}
	if raw, ok := wf.Annotations[admittedAnnotation]; ok {
		if err := json.Unmarshal([]byte(raw), &admissions); err != nil {
			return nil, fmt.Errorf("read admissions of batch %s: %w", wf.Name, err)
		}
	}
	return admissions, nil
}

// admissions adds to the batch's recorded admissions those its pods and their
// workloads still show.
func admissions(wf *wfv1.Workflow, pods []corev1.Pod, workloads []kueue.Workload) (map[types.UID]admission, error) {
	known, err := recordedAdmissions(wf)
	if err != nil {
		return nil, err
	}
	capacity := capacityTimes(workloads)
	for i := range pods {
		pod := &pods[i]
		if _, ok := known[pod.UID]; ok || pod.Labels[agentzv1alpha1.ArgoWorkflowLabel] != wf.Name {
			continue
		}
		if at, ok := capacityAt(pod, capacity); ok {
			node := pod.Annotations[agentzv1alpha1.ArgoNodeIDAnnotation]
			known[pod.UID] = admission{Node: node, Created: pod.CreationTimestamp.Time, At: at}
		}
	}
	return known, nil
}

// capacityTimes maps the UIDs of pods to when Kueue admitted their workloads.
func capacityTimes(workloads []kueue.Workload) map[types.UID]time.Time {
	times := make(map[types.UID]time.Time, len(workloads))
	for i := range workloads {
		owner := metav1.GetControllerOf(&workloads[i])
		if at, ok := AdmittedAt(&workloads[i]); ok && owner != nil {
			times[owner.UID] = at
		}
	}
	return times
}

func capacityAt(pod *corev1.Pod, capacity map[types.UID]time.Time) (time.Time, bool) {
	at, ok := capacity[pod.UID]
	// A node only starts a pod that has capacity.
	if start := pod.Status.StartTime; !ok && start != nil {
		at, ok = start.Time, true
	}
	return at, ok
}

// CapacityWait is how long between from and to every unfinished step of a run
// waited for capacity. A step whose dependencies are unfinished waits with
// them. A step that has yet to reach the queue, or left it, is starting or
// running. It derives this from what Kubernetes, Argo and Kueue recorded, so
// the result does not depend on who was watching.
func CapacityWait(wfs []wfv1.Workflow, pods []corev1.Pod, workloads []kueue.Workload, from, to time.Time) (time.Duration, error) {
	capacity := capacityTimes(workloads)
	podsByBatch := make(map[string][]*corev1.Pod, len(wfs))
	for i := range pods {
		batch := pods[i].Labels[agentzv1alpha1.ArgoWorkflowLabel]
		podsByBatch[batch] = append(podsByBatch[batch], &pods[i])
	}
	var waiting, working []span
	for i := range wfs {
		wf := &wfs[i]
		recorded, err := recordedAdmissions(wf)
		if err != nil {
			return 0, err
		}
		waits := map[string][]span{}
		for _, a := range recorded {
			waits[a.Node] = append(waits[a.Node], span{a.Created, a.At})
		}
		for _, pod := range podsByBatch[wf.Name] {
			if _, ok := recorded[pod.UID]; ok {
				continue
			}
			at, ok := capacityAt(pod, capacity)
			if !ok {
				at = to
			}
			node := pod.Annotations[agentzv1alpha1.ArgoNodeIDAnnotation]
			waits[node] = append(waits[node], span{pod.CreationTimestamp.Time, at})
		}
		nodes := make(map[string]*wfv1.NodeStatus, len(wf.Status.Nodes))
		for _, node := range wf.Status.Nodes {
			nodes[node.Name] = &node
		}
		tasks := wf.Spec.Templates[0].DAG.Tasks
		ends := make(map[string]time.Time, len(tasks))
		for _, task := range tasks {
			ends[task.Name] = stepEnd(wf, nodes[stepID(wf, task.Name)], to)
		}
		for _, task := range tasks {
			at, end := wf.CreationTimestamp.Time, ends[task.Name]
			for _, dep := range task.Dependencies {
				at = later(at, ends[dep])
			}
			if node := nodes[stepID(wf, task.Name)]; node != nil {
				queue := waits[node.ID]
				slices.SortFunc(queue, func(a, b span) int { return a.from.Compare(b.from) })
				if len(queue) > 0 {
					// Someone may have deleted the step's first pods while they waited.
					queue[0].from = node.StartedAt.Time
				}
				for _, wait := range queue {
					wait.from, wait.to = later(wait.from, at), earlier(wait.to, end)
					if wait.from.Before(wait.to) {
						working = append(working, span{at, wait.from})
						waiting = append(waiting, wait)
						at = wait.to
					}
				}
			}
			working = append(working, span{at, end})
		}
	}
	return paused(waiting, working, from, to), nil
}

// stepEnd is when a step stopped being outstanding, or now while it still is.
func stepEnd(wf *wfv1.Workflow, node *wfv1.NodeStatus, now time.Time) time.Time {
	end := now
	if node != nil && !node.FinishedAt.IsZero() {
		end = earlier(end, node.FinishedAt.Time)
	}
	if !wf.Status.FinishedAt.IsZero() {
		end = earlier(end, wf.Status.FinishedAt.Time)
	}
	if requested, ok := cancelRequested(wf); ok {
		end = earlier(end, requested)
	}
	return end
}

type capacityEdge struct {
	at               time.Time
	waiting, working int
}

// paused is how long between from and to a step was waiting and none working.
func paused(waiting, working []span, from, to time.Time) time.Duration {
	var edges []capacityEdge
	add := func(spans []span, waiting, working int) {
		for _, s := range spans {
			start, end := later(s.from, from), earlier(s.to, to)
			if start.Before(end) {
				edges = append(edges, capacityEdge{start, waiting, working}, capacityEdge{end, -waiting, -working})
			}
		}
	}
	add(waiting, 1, 0)
	add(working, 0, 1)
	slices.SortFunc(edges, func(a, b capacityEdge) int { return a.at.Compare(b.at) })
	var total time.Duration
	var now capacityEdge
	for _, e := range edges {
		if now.waiting > 0 && now.working == 0 {
			total += e.at.Sub(now.at)
		}
		now = capacityEdge{e.at, now.waiting + e.waiting, now.working + e.working}
	}
	return total
}

func earlier(a, b time.Time) time.Time {
	return slices.MinFunc([]time.Time{a, b}, time.Time.Compare)
}

func later(a, b time.Time) time.Time {
	return slices.MaxFunc([]time.Time{a, b}, time.Time.Compare)
}

// Unstarted reports whether Argo still waits for the containers of a pod the
// batch recorded as admitted.
func Unstarted(wf *wfv1.Workflow, pod types.UID) bool {
	recorded, err := recordedAdmissions(wf)
	return err == nil && wf.Status.Nodes[recorded[pod].Node].Phase == wfv1.NodePending
}
