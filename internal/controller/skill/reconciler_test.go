package skill

import (
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestAbandonedStageIsCollected removes a skill whose creation never finished,
// and keeps a live one of the same age.
func TestAbandonedStageIsCollected(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	item := func(name string, age time.Duration, staged bool) *agentzv1alpha1.Skill {
		skill := &agentzv1alpha1.Skill{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				Namespace:         "ws-1",
				CreationTimestamp: metav1.NewTime(time.Now().Add(-age)),
			},
		}
		if staged {
			skill.Annotations = map[string]string{"agentz.accuknox.com/stage": "operation.digest"}
		}
		return skill
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		item("uploading", time.Minute, true), item("abandoned", time.Hour, true), item("live", time.Hour, false),
	).Build()
	r := &Reconciler{Client: kube, Reader: kube}
	reconcile := func(name string) (ctrl.Result, *agentzv1alpha1.Skill) {
		t.Helper()
		key := client.ObjectKey{Namespace: "ws-1", Name: name}
		result, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
		if err != nil {
			t.Fatal(err)
		}
		skill := &agentzv1alpha1.Skill{}
		if err := kube.Get(t.Context(), key, skill); err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		return result, skill
	}
	result, skill := reconcile("uploading")
	if result.RequeueAfter <= 0 || !skill.DeletionTimestamp.IsZero() || len(skill.Finalizers) != 1 {
		t.Fatalf("a stage in progress = %+v, %+v", result, skill.ObjectMeta)
	}
	// The finalizer still has to remove what the stage stored.
	if _, skill := reconcile("abandoned"); skill.DeletionTimestamp.IsZero() || len(skill.Finalizers) != 1 {
		t.Fatalf("an abandoned stage = %+v", skill.ObjectMeta)
	}
	if result, skill := reconcile("live"); result.RequeueAfter != 0 || !skill.DeletionTimestamp.IsZero() || len(skill.Finalizers) != 1 {
		t.Fatalf("a live skill = %+v, %+v", result, skill.ObjectMeta)
	}
}
