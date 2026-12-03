package workflowschedule

import (
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestTriggerUsesConfiguredResources(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	want := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("5m"),
			corev1.ResourceMemory: resource.MustParse("16Mi"),
		},
		Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
	}
	r := &Reconciler{Client: c, Scheme: scheme, TriggerResources: want}
	schedule := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "workspace", UID: "schedule-uid"},
		Spec: agentzv1alpha1.WorkflowScheduleSpec{
			AgentName:    "agent",
			WorkflowName: "report",
			Schedule:     "0 2 * * *",
		},
	}
	if _, err := r.reconcileCronJob(t.Context(), schedule); err != nil {
		t.Fatal(err)
	}
	cronJob := &batchv1.CronJob{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(schedule), cronJob); err != nil {
		t.Fatal(err)
	}
	got := cronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Resources
	if !equality.Semantic.DeepEqual(got, want) {
		t.Fatalf("trigger resources = %+v, want %+v", got, want)
	}
}
