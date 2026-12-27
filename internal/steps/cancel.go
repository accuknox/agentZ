package steps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// A released batch is cancelled in two recorded stages: the intent, persisted
// together with stopping its Workflow, then the manager's confirmation once no
// pod or Kueue workload of the batch remains. Only a confirmed batch is reported
// cancelled.
const (
	cancelRequestedAnnotation = "agentz.accuknox.com/cancel-requested-at"
	canceledAnnotation        = "agentz.accuknox.com/canceled-at"
	// startedAnnotation and finishedAnnotation map the node IDs of a batch's
	// pods to when their commands started and finished, as JSON.
	startedAnnotation  = "agentz.accuknox.com/started-at"
	finishedAnnotation = "agentz.accuknox.com/finished-at"
)

// resultGrace gives Argo about three passes to record a step that ended before
// its batch was cancelled.
const resultGrace = 30 * time.Second

// ErrCanceled reports a release that lost to the batch's cancellation.
var ErrCanceled = errors.New("step batch is canceled")

// Held reports a batch no Argo controller may act on yet. Compile creates
// every batch held, so one that is never released never runs.
func Held(wf *wfv1.Workflow) bool {
	return wf.Labels[agentzv1alpha1.ArgoInstanceIDLabel] == "" && !Canceled(wf)
}

// Release hands a held batch to Argo. It competes with Cancel for the held
// batch's version, so only one of them takes effect. Repeating it changes
// nothing.
func Release(ctx context.Context, c ctrlclient.Client, wf *wfv1.Workflow) error {
	return onConflict(ctx, c, wf, func() error {
		if _, requested := cancelRequested(wf); requested {
			return ErrCanceled
		}
		if !Held(wf) {
			return nil
		}
		held := wf.DeepCopy()
		metav1.SetMetaDataLabel(&wf.ObjectMeta, agentzv1alpha1.ArgoInstanceIDLabel, agentzv1alpha1.ArgoInstanceID)
		wf.Spec.Suspend = nil
		return c.Patch(ctx, wf, ctrlclient.MergeFromWithOptions(held, ctrlclient.MergeFromWithOptimisticLock{}))
	})
}

// Cancel persists the intent to cancel a batch and stops its Workflow, so no
// step starts afterwards. A held batch never had a pod, so its cancellation is
// confirmed at once. Repeating it changes nothing.
func Cancel(ctx context.Context, c ctrlclient.Client, wf *wfv1.Workflow) error {
	return onConflict(ctx, c, wf, func() error {
		_, requested := cancelRequested(wf)
		if requested && wf.Spec.Shutdown == wfv1.ShutdownStrategyStop {
			return nil
		}
		previous, held := wf.DeepCopy(), Held(wf)
		patch := ctrlclient.MergeFromWithOptions(previous, ctrlclient.MergeFromWithOptimisticLock{})
		if !requested {
			mark(wf, cancelRequestedAnnotation)
		}
		if held {
			mark(wf, canceledAnnotation)
		}
		wf.Spec.Shutdown = wfv1.ShutdownStrategyStop
		return c.Patch(ctx, wf, patch)
	})
}

// onConflict rereads the same batch before it retries a conflicting change.
func onConflict(ctx context.Context, c ctrlclient.Client, wf *wfv1.Workflow, change func() error) error {
	uid, conflicted := wf.UID, false
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if conflicted {
			current := &wfv1.Workflow{}
			if err := c.Get(ctx, ctrlclient.ObjectKeyFromObject(wf), current); err != nil {
				return err
			}
			if current.UID != uid {
				return apierrors.NewNotFound(wfv1.Resource("workflows"), wf.Name)
			}
			*wf = *current
		}
		err := change()
		conflicted = apierrors.IsConflict(err)
		return err
	})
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

// ResultPending reports whether to keep the pod of a cancelled batch's step that
// ended, because Argo has not recorded its result and fails a step whose pod is
// gone. Argo never records it if the step could not finish reporting, so this
// ends resultGrace after the cancellation was requested.
func ResultPending(wf *wfv1.Workflow, pod *corev1.Pod) bool {
	requested, ok := cancelRequested(wf)
	waited := time.Since(requested)
	if !ok || waited < 0 || waited >= resultGrace || wf.Status.Phase.Completed() {
		return false
	}
	ended := pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
	return ended && !wf.Status.Nodes[pod.Annotations[agentzv1alpha1.ArgoNodeIDAnnotation]].Fulfilled()
}

// Settled reports whether a batch holds no more quota and starts no more
// pods. That is the case once it finished on its own or its cancellation is
// confirmed.
func Settled(wf *wfv1.Workflow) bool {
	_, requested := cancelRequested(wf)
	return Canceled(wf) || !requested && wf.Status.Phase.Completed()
}

// RecordTimes keeps on the batch when each of its steps got capacity and when
// its command started and finished, so they are still known once the pods are
// deleted. Repeating it changes nothing.
func RecordTimes(ctx context.Context, c ctrlclient.Client, wf *wfv1.Workflow, pods []corev1.Pod, workloads []kueue.Workload) error {
	starts, err := recordedTimes(wf, startedAnnotation)
	if err != nil {
		return err
	}
	finishes, err := recordedTimes(wf, finishedAnnotation)
	if err != nil {
		return err
	}
	recorded, err := recordedAdmissions(wf)
	if err != nil {
		return err
	}
	admitted, err := admissions(wf, pods, workloads)
	if err != nil {
		return err
	}
	commands := len(starts) + len(finishes)
	for _, pod := range pods {
		node := pod.Annotations[agentzv1alpha1.ArgoNodeIDAnnotation]
		main := containerState(&pod, mainContainer)
		keep(starts, node, startedAt(main))
		if ran := main.Terminated; ran != nil && !ran.FinishedAt.IsZero() {
			keep(finishes, node, &ran.FinishedAt.Time)
		}
	}
	if len(starts)+len(finishes) == commands && len(admitted) == len(recorded) {
		return nil
	}
	patch := ctrlclient.MergeFrom(wf.DeepCopy())
	times := map[string]any{
		startedAnnotation:  starts,
		finishedAnnotation: finishes,
		admittedAnnotation: admitted,
	}
	for annotation, times := range times {
		raw, _ := json.Marshal(times)
		metav1.SetMetaDataAnnotation(&wf.ObjectMeta, annotation, string(raw))
	}
	return c.Patch(ctx, wf, patch)
}

// TimesUnrecorded reports whether a step got capacity, or Argo runs it, and the
// batch does not keep when yet.
func TimesUnrecorded(wf *wfv1.Workflow, workloads []kueue.Workload) bool {
	admitted, err := recordedAdmissions(wf)
	if err != nil {
		return true
	}
	for i := range workloads {
		owner := metav1.GetControllerOf(&workloads[i])
		if _, ok := AdmittedAt(&workloads[i]); !ok || owner == nil {
			continue
		}
		if _, recorded := admitted[owner.UID]; !recorded {
			return true
		}
	}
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
