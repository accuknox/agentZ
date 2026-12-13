package workflowrun

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestChatStepRetention(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, owner string
		active      bool
		idle        *metav1.Time
	}{
		{"upload", "Agent", false, nil},
		{"settled", "Agent", false, new(metav1.NewTime(time.Now().Add(-time.Hour)))},
		{"active", "Agent", true, nil},
		{"saved", "WorkflowRun", false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := &agentzv1alpha1.StepRun{
				ObjectMeta: metav1.ObjectMeta{Name: "steps", Namespace: "team", UID: "steps-1", CreationTimestamp: metav1.NewTime(time.Now().Add(-48 * time.Hour)),
					OwnerReferences: []metav1.OwnerReference{{Kind: tt.owner, Name: "parent", Controller: new(true)}},
				},
				Status: agentzv1alpha1.StepRunStatus{Active: tt.active, IdleSince: tt.idle},
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(run).Build()
			r := StepRunReconciler{Client: c, Retention: 24 * time.Hour}
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(run)}
			result, err := r.Reconcile(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if (result.RequeueAfter > 0) != (tt.idle != nil) {
				t.Fatalf("requeue = %v", result)
			}
			var retained agentzv1alpha1.StepRunList
			if err := c.List(t.Context(), &retained); err != nil {
				t.Fatal(err)
			}
			if (len(retained.Items) == 0) != (tt.name == "upload") {
				t.Fatalf("retained = %d", len(retained.Items))
			}
		})
	}
}
