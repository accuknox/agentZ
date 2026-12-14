package workflowschedule

import (
	"slices"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestScheduleTriggerSecurity(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{Scheme: scheme, Client: fake.NewClientBuilder().WithScheme(scheme).Build(), ControllerImage: "controller"}
	schedule := &api.WorkflowSchedule{ObjectMeta: metav1.ObjectMeta{Name: "daily", Namespace: "workspace", UID: "uid"}}
	schedule.Spec.Schedule = "0 0 * * *"
	for range 2 {
		job, err := r.reconcileCronJob(t.Context(), schedule, api.Placement{})
		if err != nil {
			t.Fatal(err)
		}
		pod := job.Spec.JobTemplate.Spec.Template.Spec
		container := pod.Containers[0]
		if pod.ServiceAccountName != "daily-schedule-runner" || container.Args[1] != "run-schedule" {
			t.Fatalf("unexpected schedule trigger: %+v", pod)
		}
		sc := container.SecurityContext
		if !*sc.RunAsNonRoot || *sc.RunAsUser == 0 || *sc.AllowPrivilegeEscalation || !*sc.ReadOnlyRootFilesystem ||
			!slices.Contains(sc.Capabilities.Drop, "ALL") || pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
			t.Fatalf("unrestricted trigger: %+v", sc)
		}
	}
}

// An edited or resumed schedule must not start a slot that passed before it.
func TestScheduleSkipsMissedSlots(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{Scheme: scheme, Client: fake.NewClientBuilder().WithScheme(scheme).Build(), ControllerImage: "controller"}
	schedule := &api.WorkflowSchedule{ObjectMeta: metav1.ObjectMeta{Name: "daily", Namespace: "workspace", UID: "uid"}}
	schedule.Spec.Schedule = "*/30 * * * *"
	job, err := r.reconcileCronJob(t.Context(), schedule, api.Placement{})
	if err != nil {
		t.Fatal(err)
	}
	if deadline := job.Spec.StartingDeadlineSeconds; deadline == nil || *deadline > 60 {
		t.Fatalf("starting deadline = %v, want at most a minute", deadline)
	}
}
