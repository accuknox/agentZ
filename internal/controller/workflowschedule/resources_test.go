package workflowschedule

import (
	"slices"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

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
	if _, err := r.reconcileCronJob(t.Context(), schedule, agentzv1alpha1.Placement{}); err != nil {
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

func TestTriggerFollowsTierPlacement(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &Reconciler{Client: c, Scheme: scheme}
	schedule := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "workspace", UID: "schedule-uid"},
		Spec:       agentzv1alpha1.WorkflowScheduleSpec{Schedule: "0 2 * * *"},
	}
	placement := agentzv1alpha1.Placement{
		NodeSelector: map[string]string{"pool": "acme"},
		Tolerations: []corev1.Toleration{{
			Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "acme", Effect: corev1.TaintEffectNoSchedule,
		}},
	}
	for _, want := range []agentzv1alpha1.Placement{placement, {}} {
		if _, err := r.reconcileCronJob(t.Context(), schedule, want); err != nil {
			t.Fatal(err)
		}
		cronJob := &batchv1.CronJob{}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(schedule), cronJob); err != nil {
			t.Fatal(err)
		}
		pod := cronJob.Spec.JobTemplate.Spec.Template.Spec
		if !equality.Semantic.DeepEqual(pod.NodeSelector, want.NodeSelector) || !equality.Semantic.DeepEqual(pod.Tolerations, want.Tolerations) {
			t.Fatalf("trigger placement = %v %v, want %+v", pod.NodeSelector, pod.Tolerations, want)
		}
	}
}

func TestTierChangeEnqueuesTenantSchedules(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	namespace := func(name, tenant string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{agentzv1alpha1.TenantOrganizationIDLabel: tenant},
		}}
	}
	schedule := func(namespace string) *agentzv1alpha1.WorkflowSchedule {
		return &agentzv1alpha1.WorkflowSchedule{ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: namespace}}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		namespace("ws-a", "org-a"), namespace("ws-b", "org-b"), schedule("ws-a"), schedule("ws-b"),
	).Build()
	r := &Reconciler{Client: c}
	got := r.schedulesForTenant(t.Context(), &agentzv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "org-a"}})
	want := []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: "ws-a", Name: "nightly"}}}
	if !slices.Equal(got, want) {
		t.Fatalf("schedulesForTenant() = %v, want %v", got, want)
	}
}
