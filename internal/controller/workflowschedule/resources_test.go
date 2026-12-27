package workflowschedule

import (
	"slices"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// newSchedule returns a reconciler on an empty cluster and a schedule on cron.
func newSchedule(cron string) (*Reconciler, *agentzv1alpha1.WorkflowSchedule) {
	scheme := runtime.NewScheme()
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	r := &Reconciler{
		Scheme: scheme,
		Client: fake.NewClientBuilder().WithScheme(scheme).
			WithStatusSubresource(&agentzv1alpha1.WorkflowSchedule{}, &agentzv1alpha1.WorkflowRun{}).
			WithIndex(&agentzv1alpha1.WorkflowRun{}, WorkflowRunByScheduleIndex, func(obj client.Object) []string {
				return []string{obj.(*agentzv1alpha1.WorkflowRun).Spec.ScheduleRef.Name}
			}).
			Build(),
		ControllerImage: "controller",
	}
	schedule := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: "daily", Namespace: "workspace", UID: "uid"},
	}
	schedule.Spec.Schedule = cron
	return r, schedule
}

// TestScheduleTriggerSecurity runs the trigger as its own restricted, non-root
// service account on every reconcile.
func TestScheduleTriggerSecurity(t *testing.T) {
	r, schedule := newSchedule("0 0 * * *")
	for range 2 {
		job, err := r.reconcileCronJob(t.Context(), schedule, agentzv1alpha1.Placement{})
		if err != nil {
			t.Fatal(err)
		}
		pod := job.Spec.JobTemplate.Spec.Template.Spec
		container := pod.Containers[0]
		if pod.ServiceAccountName != "daily-schedule-runner" {
			t.Fatalf("unexpected schedule trigger: %+v", pod)
		}
		sc := container.SecurityContext
		nonRoot := *sc.RunAsNonRoot && *sc.RunAsUser != 0
		locked := !*sc.AllowPrivilegeEscalation && *sc.ReadOnlyRootFilesystem && slices.Contains(sc.Capabilities.Drop, "ALL")
		seccomp := pod.SecurityContext.SeccompProfile.Type == corev1.SeccompProfileTypeRuntimeDefault
		if !nonRoot || !locked || !seccomp {
			t.Fatalf("unrestricted trigger: %+v", sc)
		}
	}
}

// TestScheduleSkipsMissedSlots keeps an edited or resumed schedule from
// starting a slot that passed before it.
func TestScheduleSkipsMissedSlots(t *testing.T) {
	r, schedule := newSchedule("*/30 * * * *")
	job, err := r.reconcileCronJob(t.Context(), schedule, agentzv1alpha1.Placement{})
	if err != nil {
		t.Fatal(err)
	}
	if deadline := job.Spec.StartingDeadlineSeconds; deadline == nil || *deadline > 60 {
		t.Fatalf("starting deadline = %v, want at most a minute", deadline)
	}
}

func TestAbandonedScheduleIsCollected(t *testing.T) {
	r, schedule := newSchedule("0 0 * * *")
	schedule.Annotations = map[string]string{"agentz.accuknox.com/stage": "operation.digest"}
	schedule.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	if err := r.Create(t.Context(), schedule); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKeyFromObject(schedule)
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(t.Context(), key, schedule); !apierrors.IsNotFound(err) {
		t.Fatalf("get abandoned schedule = %v, want not found", err)
	}
}
