package steps

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// A batch is cancelled in two recorded stages: the intent, persisted together
// with stopping its Workflow, then the manager's confirmation once no pod or
// Kueue workload of the batch remains. Only a confirmed batch is reported
// cancelled.
const (
	cancelRequestedAnnotation = "agentz.accuknox.com/cancel-requested-at"
	canceledAnnotation        = "agentz.accuknox.com/canceled-at"
	// startedAnnotation and finishedAnnotation map the node IDs of a batch's
	// pods to when their commands started and finished, as JSON.
	startedAnnotation  = "agentz.accuknox.com/started-at"
	finishedAnnotation = "agentz.accuknox.com/finished-at"
)

// Cancel persists the intent to cancel a batch and stops its Workflow, so no
// step starts afterwards. Repeating it changes nothing.
func Cancel(ctx context.Context, c ctrlclient.Client, wf *wfv1.Workflow) error {
	_, requested := cancelRequested(wf)
	if requested && wf.Spec.Shutdown == wfv1.ShutdownStrategyStop {
		return nil
	}
	patch := ctrlclient.MergeFrom(wf.DeepCopy())
	if !requested {
		mark(wf, cancelRequestedAnnotation)
	}
	wf.Spec.Shutdown = wfv1.ShutdownStrategyStop
	return c.Patch(ctx, wf, patch)
}

// Canceling reports whether a batch is being cancelled but its cleanup is not
// confirmed yet.
func Canceling(wf *wfv1.Workflow) bool {
	_, requested := cancelRequested(wf)
	return requested && !Canceled(wf)
}

// Canceled reports whether a batch's cancellation is confirmed.
func Canceled(wf *wfv1.Workflow) bool {
	_, ok := wf.Annotations[canceledAnnotation]
	return ok
}

// ConfirmCanceled records that a cancelled batch left nothing behind.
func ConfirmCanceled(ctx context.Context, c ctrlclient.Client, wf *wfv1.Workflow) error {
	patch := ctrlclient.MergeFrom(wf.DeepCopy())
	mark(wf, canceledAnnotation)
	return c.Patch(ctx, wf, patch)
}

// Settled reports whether a batch holds no more quota and starts no more
// pods. That is the case once it finished on its own or its cancellation is
// confirmed.
func Settled(wf *wfv1.Workflow) bool {
	_, requested := cancelRequested(wf)
	return Canceled(wf) || !requested && wf.Status.Phase.Completed()
}

// RecordTimes keeps on the batch when each of its steps' commands started and
// finished, so its steps still report them once the pods are deleted.
// Repeating it changes nothing.
func RecordTimes(ctx context.Context, c ctrlclient.Client, wf *wfv1.Workflow, pods []corev1.Pod) error {
	starts, err := recordedTimes(wf, startedAnnotation)
	if err != nil {
		return err
	}
	finishes, err := recordedTimes(wf, finishedAnnotation)
	if err != nil {
		return err
	}
	recorded := len(starts) + len(finishes)
	for _, pod := range pods {
		node := pod.Annotations[agentzv1alpha1.ArgoNodeIDAnnotation]
		main := containerState(&pod, mainContainer)
		keep(starts, node, startedAt(main))
		if ran := main.Terminated; ran != nil && !ran.FinishedAt.IsZero() {
			keep(finishes, node, &ran.FinishedAt.Time)
		}
	}
	if len(starts)+len(finishes) == recorded {
		return nil
	}
	patch := ctrlclient.MergeFrom(wf.DeepCopy())
	recordedAt := map[string]map[string]time.Time{
		startedAnnotation:  starts,
		finishedAnnotation: finishes,
	}
	for annotation, times := range recordedAt {
		raw, _ := json.Marshal(times)
		metav1.SetMetaDataAnnotation(&wf.ObjectMeta, annotation, string(raw))
	}
	return c.Patch(ctx, wf, patch)
}

// StartsUnrecorded reports whether Argo runs a step whose start the batch
// does not keep yet.
func StartsUnrecorded(wf *wfv1.Workflow) bool {
	starts, err := recordedTimes(wf, startedAnnotation)
	if err != nil {
		return true
	}
	for id, node := range wf.Status.Nodes {
		_, recorded := starts[id]
		if !recorded && node.Type == wfv1.NodeTypePod && node.Phase == wfv1.NodeRunning {
			return true
		}
	}
	return false
}

func keep(times map[string]time.Time, node string, at *time.Time) {
	if _, ok := times[node]; !ok && at != nil {
		times[node] = *at
	}
}

func recordedTimes(wf *wfv1.Workflow, annotation string) (map[string]time.Time, error) {
	times := map[string]time.Time{}
	if raw, ok := wf.Annotations[annotation]; ok {
		if err := json.Unmarshal([]byte(raw), &times); err != nil {
			return nil, fmt.Errorf("read step times of batch %s: %w", wf.Name, err)
		}
	}
	return times, nil
}

func cancelRequested(wf *wfv1.Workflow) (time.Time, bool) {
	value, ok := wf.Annotations[cancelRequestedAnnotation]
	if !ok {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, value)
	return at, err == nil
}

func mark(wf *wfv1.Workflow, annotation string) {
	metav1.SetMetaDataAnnotation(&wf.ObjectMeta, annotation, time.Now().UTC().Format(time.RFC3339))
}
