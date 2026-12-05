package steps

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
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
	// startedAnnotation maps the node IDs of a batch's deleted pods to when
	// they started, as JSON.
	startedAnnotation = "agentz.accuknox.com/started-at"
)

// Cancel persists the intent to cancel a batch and stops its Workflow, so no
// step starts afterwards. Repeating it changes nothing.
func Cancel(ctx context.Context, c ctrlclient.Client, wf *wfv1.Workflow) error {
	if _, ok := cancelRequested(wf); ok && wf.Spec.Shutdown == wfv1.ShutdownStrategyStop {
		return nil
	}
	patch := ctrlclient.MergeFrom(wf.DeepCopy())
	if _, ok := cancelRequested(wf); !ok {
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

// RecordStarts keeps on the batch when each of its steps' commands started,
// so its steps still report their start once the pods are deleted. Repeating
// it changes nothing.
func RecordStarts(ctx context.Context, c ctrlclient.Client, wf *wfv1.Workflow, pods []corev1.Pod) error {
	starts, err := recordedStarts(wf)
	if err != nil {
		return err
	}
	recorded := len(starts)
	for _, pod := range pods {
		node := pod.Annotations[agentzv1alpha1.ArgoNodeIDAnnotation]
		if _, ok := starts[node]; !ok && node != "" {
			if at := startedAt(containerState(&pod, mainContainer)); at != nil {
				starts[node] = *at
			}
		}
	}
	if len(starts) == recorded {
		return nil
	}
	raw, err := json.Marshal(starts)
	if err != nil {
		return err
	}
	patch := ctrlclient.MergeFrom(wf.DeepCopy())
	if wf.Annotations == nil {
		wf.Annotations = map[string]string{}
	}
	wf.Annotations[startedAnnotation] = string(raw)
	return c.Patch(ctx, wf, patch)
}

func recordedStarts(wf *wfv1.Workflow) (map[string]time.Time, error) {
	starts := map[string]time.Time{}
	if raw, ok := wf.Annotations[startedAnnotation]; ok {
		if err := json.Unmarshal([]byte(raw), &starts); err != nil {
			return nil, fmt.Errorf("read step starts of batch %s: %w", wf.Name, err)
		}
	}
	return starts, nil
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
	if wf.Annotations == nil {
		wf.Annotations = map[string]string{}
	}
	wf.Annotations[annotation] = time.Now().UTC().Format(time.RFC3339)
}
