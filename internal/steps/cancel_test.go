package steps

import (
	"cmp"
	"errors"
	"testing"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// TestReleaseRacesCancel gives each side a copy read before the other wrote.
func TestReleaseRacesCancel(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (client.Client, *wfv1.Workflow, *wfv1.Workflow) {
		t.Helper()
		scheme := runtime.NewScheme()
		if err := wfv1.AddToScheme(scheme); err != nil {
			t.Fatal(err)
		}
		c := fake.NewClientBuilder().WithScheme(scheme).Build()
		wf := compile(batch(script("a", "collect")))
		wf.UID = "batch-uid"
		if err := c.Create(t.Context(), wf); err != nil {
			t.Fatal(err)
		}
		return c, wf, wf.DeepCopy()
	}
	t.Run("cancel wins", func(t *testing.T) {
		t.Parallel()
		c, current, stale := setup(t)
		if err := Cancel(t.Context(), c, current); err != nil || !Settled(current) {
			t.Fatalf("cancel a held batch: %v, settled %v", err, Settled(current))
		}
		if err := Release(t.Context(), c, stale); !errors.Is(err, ErrCanceled) {
			t.Fatalf("stale release = %v", err)
		}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(current), current); err != nil {
			t.Fatal(err)
		}
		instance := current.Labels["workflows.argoproj.io/controller-instanceid"]
		if len(instance) != 0 || !*current.Spec.Suspend {
			t.Fatalf("canceled batch can run: %v", current.Labels)
		}
	})
	t.Run("release wins", func(t *testing.T) {
		t.Parallel()
		c, current, stale := setup(t)
		for range 2 {
			if err := Release(t.Context(), c, current); err != nil {
				t.Fatal(err)
			}
		}
		instance := current.Labels["workflows.argoproj.io/controller-instanceid"]
		if instance != "agentz" || current.Spec.Suspend != nil {
			t.Fatalf("released batch cannot run: %v", current.Labels)
		}
		if err := Cancel(t.Context(), c, stale); err != nil {
			t.Fatal(err)
		}
		if !Canceling(stale) || stale.Spec.Shutdown != wfv1.ShutdownStrategyStop {
			t.Fatalf("a released batch settled without cleanup: %v", stale.Annotations)
		}
	})
	t.Run("replacement after release", func(t *testing.T) {
		t.Parallel()
		c, current, _ := setup(t)
		if err := Release(t.Context(), c, current); err != nil {
			t.Fatal(err)
		}
		stale := current.DeepCopy()
		if err := c.Delete(t.Context(), current); err != nil {
			t.Fatal(err)
		}
		replacement := current.DeepCopy()
		replacement.UID = "replacement"
		replacement.ResourceVersion = ""
		if err := c.Create(t.Context(), replacement); err != nil {
			t.Fatal(err)
		}
		if err := Cancel(t.Context(), c, stale); !apierrors.IsNotFound(err) {
			t.Fatalf("cancel against replacement: %v", err)
		}
		err := c.Get(t.Context(), client.ObjectKeyFromObject(replacement), replacement)
		if err != nil {
			t.Fatal(err)
		}
		if Canceling(replacement) || replacement.Spec.Shutdown != "" {
			t.Fatal("stopped a same-name replacement")
		}
	})
}

type resultPendingCase struct {
	requested string
	pod       corev1.PodPhase
	node      wfv1.NodePhase
	batch     wfv1.WorkflowPhase
	want      bool
}

func TestResultPending(t *testing.T) {
	t.Parallel()
	ago := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }
	cases := map[string]resultPendingCase{
		"succeeded":         {requested: ago(5 * time.Second), pod: corev1.PodSucceeded, want: true},
		"failed":            {requested: ago(5 * time.Second), pod: corev1.PodFailed, want: true},
		"grace over":        {requested: ago(resultGrace), pod: corev1.PodSucceeded},
		"still running":     {requested: ago(5 * time.Second), pod: corev1.PodRunning},
		"waiting for quota": {requested: ago(5 * time.Second), pod: corev1.PodPending},
		"recorded": {
			requested: ago(5 * time.Second),
			pod:       corev1.PodSucceeded,
			node:      wfv1.NodeSucceeded,
		},
		"batch complete": {
			requested: ago(5 * time.Second),
			pod:       corev1.PodSucceeded,
			batch:     wfv1.WorkflowFailed,
		},
		"requested in future": {requested: ago(-time.Hour), pod: corev1.PodSucceeded},
		"invalid time":        {requested: "yesterday", pod: corev1.PodSucceeded},
		"missing time":        {pod: corev1.PodSucceeded},
	}
	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wf := &wfv1.Workflow{}
			if tt.requested != "" {
				metav1.SetMetaDataAnnotation(&wf.ObjectMeta, cancelRequestedAnnotation, tt.requested)
			}
			wf.Status.Phase = cmp.Or(tt.batch, wfv1.WorkflowRunning)
			wf.Status.Nodes = wfv1.Nodes{
				"a": {ID: "a", Type: wfv1.NodeTypePod, Phase: cmp.Or(tt.node, wfv1.NodeRunning)},
			}
			pod := &corev1.Pod{Status: corev1.PodStatus{Phase: tt.pod}}
			metav1.SetMetaDataAnnotation(&pod.ObjectMeta, "workflows.argoproj.io/node-id", "a")
			if got := ResultPending(wf, pod); got != tt.want {
				t.Fatalf("ResultPending() = %v, want %v", got, tt.want)
			}
		})
	}
}
