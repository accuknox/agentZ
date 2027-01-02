package workflowrun

import (
	"testing"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// gatedBatch submits a running one-step batch for the harness run with a pod and
// Kueue workload per given task, as Argo and Kueue would.
func (h *harness) gatedBatch(key string, tasks ...string) client.ObjectKey {
	h.t.Helper()
	run := &agentzv1alpha1.WorkflowRun{}
	if err := h.r.Get(h.t.Context(), h.key, run); err != nil {
		h.t.Fatal(err)
	}
	return h.gatedStepBatch(h.stepRun(run), "collect", key, tasks...)
}

func (h *harness) gatedStepBatch(owner *agentzv1alpha1.StepRun, node, key string, tasks ...string) client.ObjectKey {
	h.t.Helper()
	ctx := h.t.Context()
	b := steps.Batch{Key: key, Rationale: key}
	for _, task := range tasks {
		b.Steps = append(b.Steps, scriptStep(task, node))
	}
	wf := steps.Compile(owner, "acme", b, scriptTemplate, "")
	wf.Status.Phase = wfv1.WorkflowRunning
	if err := h.r.Create(ctx, wf); err != nil {
		h.t.Fatal(err)
	}
	if err := steps.Release(ctx, h.r.Client, wf); err != nil {
		h.t.Fatal(err)
	}
	for _, task := range tasks {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      wf.Name + "-script-" + task,
				Namespace: testNamespace,
				UID:       types.UID(wf.Name + task),
				Labels: map[string]string{
					agentzv1alpha1.ArgoWorkflowLabel: wf.Name,
					agentzv1alpha1.StepRunUIDLabel:   string(owner.UID),
					agentzv1alpha1.StepKindTaintKey:  string(agentzv1alpha1.StepKindScript),
					agentzv1alpha1.TenantNameLabel:   "acme",
				},
			},
			Spec: corev1.PodSpec{
				SchedulingGates: []corev1.PodSchedulingGate{{Name: "kueue.x-k8s.io/admission"}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodPending},
		}
		workload := &kueue.Workload{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "pod-" + pod.Name,
				Namespace: testNamespace,
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "v1",
					Kind:       "Pod",
					Name:       pod.Name,
					UID:        pod.UID,
					Controller: new(true),
				}},
			},
		}
		for _, obj := range []client.Object{pod, workload} {
			if err := h.r.Create(ctx, obj); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	return client.ObjectKeyFromObject(wf)
}

func scriptStep(name, node string) steps.Step {
	return steps.Step{
		Name:    name,
		Node:    node,
		Kind:    agentzv1alpha1.StepKindScript,
		Timeout: 60,
		Script:  gatewayapi.StepScript{Interpreter: "bash", Source: "true"},
	}
}

// argoAndKueue finish a stopped batch. Its workloads go with its pods and
// Argo fails the Workflow.
func (h *harness) argoAndKueue(key client.ObjectKey) {
	h.t.Helper()
	ctx := h.t.Context()
	err := h.r.DeleteAllOf(ctx, &kueue.Workload{}, client.InNamespace(testNamespace))
	if err != nil {
		h.t.Fatal(err)
	}
	wf := &wfv1.Workflow{}
	if err := h.r.Get(ctx, key, wf); err != nil {
		h.t.Fatal(err)
	}
	wf.Status.Phase = wfv1.WorkflowFailed
	if err := h.r.Update(ctx, wf); err != nil {
		h.t.Fatal(err)
	}
}

// queuedSince has Argo start a gated step's node and create its pod at since.
func (h *harness) queuedSince(key client.ObjectKey, task string, since metav1.Time) {
	h.t.Helper()
	ctx := h.t.Context()
	wf, id := &wfv1.Workflow{}, key.Name+"-"+task
	if err := h.r.Get(ctx, key, wf); err != nil {
		h.t.Fatal(err)
	}
	if wf.Status.Nodes == nil {
		wf.Status.Nodes = wfv1.Nodes{}
	}
	wf.CreationTimestamp = since
	wf.Status.Nodes[id] = wfv1.NodeStatus{
		ID:        id,
		Name:      key.Name + "." + task,
		Type:      wfv1.NodeTypePod,
		Phase:     wfv1.NodePending,
		StartedAt: since,
	}
	if err := h.r.Update(ctx, wf); err != nil {
		h.t.Fatal(err)
	}
	pod := &corev1.Pod{}
	podKey := client.ObjectKey{Namespace: key.Namespace, Name: key.Name + "-script-" + task}
	if err := h.r.Get(ctx, podKey, pod); err != nil {
		h.t.Fatal(err)
	}
	pod.CreationTimestamp = since
	pod.Annotations = map[string]string{agentzv1alpha1.ArgoNodeIDAnnotation: id}
	if err := h.r.Update(ctx, pod); err != nil {
		h.t.Fatal(err)
	}
}

// admit has Kueue give a gated step capacity at the given time.
func (h *harness) admit(key client.ObjectKey, task string, at metav1.Time) {
	h.t.Helper()
	ctx := h.t.Context()
	pod, workload := &corev1.Pod{}, &kueue.Workload{}
	podKey := client.ObjectKey{Namespace: key.Namespace, Name: key.Name + "-script-" + task}
	if err := h.r.Get(ctx, podKey, pod); err != nil {
		h.t.Fatal(err)
	}
	pod.Spec.SchedulingGates = nil
	workloadKey := client.ObjectKey{Namespace: key.Namespace, Name: "pod-" + pod.Name}
	if err := h.r.Get(ctx, workloadKey, workload); err != nil {
		h.t.Fatal(err)
	}
	workload.Status.Conditions = []metav1.Condition{{
		Type:               kueue.WorkloadAdmitted,
		Status:             metav1.ConditionTrue,
		Reason:             "Admitted",
		LastTransitionTime: at,
	}}
	for _, obj := range []client.Object{pod, workload} {
		if err := h.r.Update(ctx, obj); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (h *harness) reconcileBatch(key client.ObjectKey) (ctrl.Result, *wfv1.Workflow) {
	h.t.Helper()
	batches := &BatchReconciler{Client: h.r.Client, APIReader: h.r.Client}
	result, err := batches.Reconcile(h.t.Context(), ctrl.Request{NamespacedName: key})
	if err != nil {
		h.t.Fatal(err)
	}
	wf := &wfv1.Workflow{}
	if err := h.r.Get(h.t.Context(), key, wf); err != nil {
		h.t.Fatal(err)
	}
	return result, wf
}

func (h *harness) pods() []corev1.Pod {
	h.t.Helper()
	pods := &corev1.PodList{}
	if err := h.r.List(h.t.Context(), pods, client.InNamespace(testNamespace)); err != nil {
		h.t.Fatal(err)
	}
	return pods.Items
}

// TestRunningRunKeepsItsBatches leaves the batches of a live run running.
func TestRunningRunKeepsItsBatches(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()
	key := h.gatedBatch("fetch", "a")
	if _, wf := h.reconcileBatch(key); wf.Spec.Shutdown != "" || len(h.pods()) != 1 {
		t.Fatalf("a running run's batch was stopped: %q, %d pods", wf.Spec.Shutdown, len(h.pods()))
	}
}

// TestChatBatchFollowsItsStepRun keeps a conversation's batch while its
// StepRun lives and stops it once the StepRun is gone or replaced, even by one
// of the same name.
func TestChatBatchFollowsItsStepRun(t *testing.T) {
	t.Parallel()
	chat := func(uid types.UID) *agentzv1alpha1.StepRun {
		return &agentzv1alpha1.StepRun{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "chat",
				Namespace: testNamespace,
				UID:       uid,
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
					Kind:       "Agent",
					Name:       "agent",
					UID:        "agent-uid",
					Controller: new(true),
				}},
			},
			Spec: agentzv1alpha1.StepRunSpec{
				AgentName:  "agent",
				SessionID:  "ses_chat",
				Generation: 1,
			},
		}
	}
	for _, name := range []string{"deleted", "recreated"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
			run := chat("chat-uid-1")
			if err := h.r.Create(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			key := h.gatedStepBatch(run, "", "fetch", "a")
			if _, wf := h.reconcileBatch(key); wf.Spec.Shutdown != "" || len(h.pods()) != 1 {
				t.Fatalf("a live conversation's batch was stopped: %q, %d pods", wf.Spec.Shutdown, len(h.pods()))
			}
			if err := h.r.Delete(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			if name == "recreated" {
				if err := h.r.Create(t.Context(), chat("chat-uid-2")); err != nil {
					t.Fatal(err)
				}
			}
			if _, wf := h.reconcileBatch(key); !steps.Canceling(wf) || len(h.pods()) != 0 {
				t.Fatalf("batch of a %s StepRun kept running: %v, %d pods", name, wf.Annotations, len(h.pods()))
			}
		})
	}
}

// TestEndedRunCancelsBatches cascades cancellation from a run that ended for
// any reason, here a person cancelling it.
func TestEndedRunCancelsBatches(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	key := h.gatedBatch("fetch", "a", "b")
	done := h.gatedBatch("done", "c")
	finished := &wfv1.Workflow{}
	if err := h.r.Get(t.Context(), done, finished); err != nil {
		t.Fatal(err)
	}
	finished.Status.Phase = wfv1.WorkflowSucceeded
	if err := h.r.Update(t.Context(), finished); err != nil {
		t.Fatal(err)
	}

	run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseFailed
	run.Status.Message = "Canceled by someone"
	if err := h.r.Status().Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	result, wf := h.reconcileBatch(key)
	if wf.Spec.Shutdown != wfv1.ShutdownStrategyStop || !steps.Canceling(wf) || result.RequeueAfter == 0 {
		t.Fatalf("batch of an ended run: shutdown %q, annotations %v, %+v", wf.Spec.Shutdown, wf.Annotations, result)
	}
	pods := h.pods()
	if len(pods) != 1 || pods[0].Labels[agentzv1alpha1.ArgoWorkflowLabel] != done.Name {
		t.Fatalf("pods left: %+v", pods)
	}
	h.argoAndKueue(key)
	if result, wf := h.reconcileBatch(key); result.RequeueAfter != 0 || !steps.Canceled(wf) {
		t.Fatalf("cleaned batch not confirmed: %+v %v", result, wf.Annotations)
	}
	if _, wf := h.reconcileBatch(done); wf.Spec.Shutdown != "" {
		t.Fatal("a batch that had already finished was stopped")
	}
}

// TestDeletedRunWaitsForBatchCleanup keeps a deleted run until every batch is
// cleaned up.
func TestDeletedRunWaitsForBatchCleanup(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	key := h.gatedBatch("fetch", "a")
	if err := h.r.Delete(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reconcile(); err != nil {
		t.Fatalf("run gone before its batch was cancelled: %v", err)
	}
	h.reconcileBatch(key)
	if _, err := h.reconcile(); err != nil {
		t.Fatalf("run gone before its batch was cleaned up: %v", err)
	}
	h.argoAndKueue(key)
	h.reconcileBatch(key)
	if _, err := h.reconcile(); err == nil {
		t.Fatal("deleted run kept after its batches were cleaned up")
	}
}

// TestBatchCleanupWaitsForItsWorkloads confirms a cancellation only once the
// workloads of the batch's deleted pods are gone too, whatever workloads of
// other batches are left.
func TestBatchCleanupWaitsForItsWorkloads(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	key := h.gatedBatch("fetch", "a")
	h.gatedBatch("other", "b")
	run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseFailed
	if err := h.r.Status().Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	h.reconcileBatch(key)
	wf := &wfv1.Workflow{}
	if err := h.r.Get(t.Context(), key, wf); err != nil {
		t.Fatal(err)
	}
	wf.Status.Phase = wfv1.WorkflowFailed
	if err := h.r.Update(t.Context(), wf); err != nil {
		t.Fatal(err)
	}
	if result, wf := h.reconcileBatch(key); result.RequeueAfter == 0 || steps.Canceled(wf) {
		t.Fatalf("confirmed while a workload of the batch was left: %+v %v", result, wf.Annotations)
	}
	workload := &kueue.Workload{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod-" + key.Name + "-script-a",
			Namespace: testNamespace,
		},
	}
	if err := h.r.Delete(t.Context(), workload); err != nil {
		t.Fatal(err)
	}
	if result, wf := h.reconcileBatch(key); result.RequeueAfter != 0 || !steps.Canceled(wf) {
		t.Fatalf("cleaned batch not confirmed: %+v %v", result, wf.Annotations)
	}
}

type finishedStepCase struct {
	reported bool
	want     gatewayapi.StepStatus
}

// TestCanceledBatchWithFinishedStep cancels a batch after a step's pod
// succeeded and before Argo noticed. Argo never records the step while its pod
// exists if the step could not finish reporting its result.
func TestCanceledBatchWithFinishedStep(t *testing.T) {
	t.Parallel()
	cases := map[string]finishedStepCase{
		"reported":      {reported: true, want: gatewayapi.StepStatusSucceeded},
		"never reports": {want: gatewayapi.StepStatusCanceled},
	}
	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
			run := h.start()
			key := h.gatedBatch("fetch", "done", "queued")
			ctx := t.Context()
			finished := metav1.NewTime(time.Now().Add(-7 * time.Second).Truncate(time.Second))
			h.queuedSince(key, "done", metav1.NewTime(finished.Add(-time.Minute)))
			pod := &corev1.Pod{}
			podKey := client.ObjectKey{Namespace: key.Namespace, Name: key.Name + "-script-done"}
			if err := h.r.Get(ctx, podKey, pod); err != nil {
				t.Fatal(err)
			}
			pod.Status = corev1.PodStatus{
				Phase: corev1.PodSucceeded,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "main",
					State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{
							StartedAt:  metav1.NewTime(finished.Add(-20 * time.Second)),
							FinishedAt: finished,
						},
					},
				}},
			}
			if err := h.r.Status().Update(ctx, pod); err != nil {
				t.Fatal(err)
			}
			run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
			if err := h.r.Status().Update(ctx, run); err != nil {
				t.Fatal(err)
			}
			result, wf := h.reconcileBatch(key)
			pods := h.pods()
			if len(pods) != 1 || pods[0].Name != podKey.Name || result.RequeueAfter == 0 {
				t.Fatalf("pods left for Argo: %d, %+v", len(pods), result)
			}

			node := wf.Status.Nodes[key.Name+"-done"]
			node.Phase, node.FinishedAt = wfv1.NodeSucceeded, finished
			if !tt.reported {
				wf.Annotations["agentz.accuknox.com/cancel-requested-at"] = time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)
				if err := h.r.Update(ctx, wf); err != nil {
					t.Fatal(err)
				}
				// Neither another request nor a restarted controller waits again.
				if err := steps.Cancel(ctx, h.r.Client, wf); err != nil {
					t.Fatal(err)
				}
				if _, wf = h.reconcileBatch(key); len(h.pods()) != 0 {
					t.Fatal("a step Argo cannot record holds up the cancellation")
				}
				node.Phase, node.FinishedAt = wfv1.NodeError, metav1.Now()
			}
			wf.Status.Nodes[node.ID] = node
			if err := h.r.Update(ctx, wf); err != nil {
				t.Fatal(err)
			}
			h.argoAndKueue(key)
			h.reconcileBatch(key)
			if _, wf = h.reconcileBatch(key); !steps.Canceled(wf) || len(h.pods()) != 0 {
				t.Fatalf("batch not cleaned up: %v, %d pods", wf.Annotations, len(h.pods()))
			}
			status, err := steps.Status([]wfv1.Workflow{*wf}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := []gatewayapi.StepStatus{status.Steps[0].Status, status.Steps[1].Status}
			if got[0] != tt.want || got[1] != gatewayapi.StepStatusCanceled {
				t.Fatalf("finished and queued steps = %v, want %s and Canceled", got, tt.want)
			}
		})
	}
}

// TestInadmissibleStepFails fails a step Kueue can never admit and leaves one
// that waits for quota.
func TestInadmissibleStepFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()
	key := h.gatedBatch("fetch", "big", "waiting")
	condition := func(task, reason, message string) {
		workload := &kueue.Workload{}
		name := "pod-" + key.Name + "-script-" + task
		err := h.r.Get(t.Context(), client.ObjectKey{Namespace: testNamespace, Name: name}, workload)
		if err != nil {
			t.Fatal(err)
		}
		workload.Status.Conditions = []metav1.Condition{{
			Type:    kueue.WorkloadQuotaReserved,
			Status:  metav1.ConditionFalse,
			Reason:  reason,
			Message: message,
		}}
		if err := h.r.Update(t.Context(), workload); err != nil {
			t.Fatal(err)
		}
	}
	exceeds := "insufficient quota for cpu in flavor agentz-step, request > maximum capacity"
	condition("big", kueue.WorkloadQuotaReservedReasonExceedsMaxQuota, exceeds)
	waiting := "insufficient unused quota for cpu in flavor agentz-step"
	condition("waiting", kueue.WorkloadQuotaReservedReasonWaitingForQuota, waiting)
	quota := func(flavor kueue.ResourceFlavorReference, name corev1.ResourceName, limit string) kueue.ResourceGroup {
		return kueue.ResourceGroup{
			Flavors: []kueue.FlavorQuotas{{
				Name:      flavor,
				Resources: []kueue.ResourceQuota{{Name: name, NominalQuota: resource.MustParse(limit)}},
			}},
		}
	}
	queue := &kueue.ClusterQueue{ObjectMeta: metav1.ObjectMeta{Name: "acme"}}
	queue.Spec.ResourceGroups = []kueue.ResourceGroup{
		quota(agentzv1alpha1.StepComputeFlavor, corev1.ResourceCPU, "8"),
		quota(agentzv1alpha1.StepFlavorPrefix+"script", corev1.ResourcePods, "2"),
	}
	if err := h.r.Create(t.Context(), queue); err != nil {
		t.Fatal(err)
	}
	for _, pod := range h.pods() {
		pod.Spec.Containers = []corev1.Container{{
			Name: "main",
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("24")},
			},
		}}
		if err := h.r.Update(t.Context(), &pod); err != nil {
			t.Fatal(err)
		}
	}
	h.reconcileBatch(key)
	for _, pod := range h.pods() {
		switch pod.Name {
		case key.Name + "-script-big":
			want := "Insufficient CPU to start this step. Requested 24 CPU. All steps together can use 8 CPU. Ask an administrator to raise the limit."
			failed := pod.Status.Phase == corev1.PodFailed && pod.Status.Reason == steps.InadmissibleReason
			if !failed || pod.Status.Message != want {
				t.Fatalf("inadmissible pod = %s %s %q", pod.Status.Phase, pod.Status.Reason, pod.Status.Message)
			}
		default:
			if pod.Status.Phase != corev1.PodPending {
				t.Fatalf("a step waiting for quota was failed: %s", pod.Status.Message)
			}
		}
	}
}

// TestUnschedulableStepReturnsItsCapacity fails an admitted step no node took in
// time and explains what it requested.
func TestUnschedulableStepReturnsItsCapacity(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()
	key := h.gatedBatch("fetch", "late", "recent")
	h.queuedSince(key, "late", metav1.NewTime(time.Now().Add(-time.Hour)))
	h.queuedSince(key, "recent", metav1.NewTime(time.Now().Add(-time.Hour)))
	h.admit(key, "late", metav1.NewTime(time.Now().Add(-resources.UnschedulableLimit)))
	h.admit(key, "recent", metav1.Now())
	for _, pod := range h.pods() {
		pod.Spec.Containers = []corev1.Container{{
			Name: "main",
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")},
			},
		}}
		pod.Status.Conditions = []corev1.PodCondition{{
			Type:    corev1.PodScheduled,
			Status:  corev1.ConditionFalse,
			Reason:  corev1.PodReasonUnschedulable,
			Message: "0/3 nodes are available: 3 Insufficient memory.",
		}}
		status := pod.Status
		if err := h.r.Update(t.Context(), &pod); err != nil {
			t.Fatal(err)
		}
		pod.Status = status
		if err := h.r.Status().Update(t.Context(), &pod); err != nil {
			t.Fatal(err)
		}
	}
	h.reconcileBatch(key)
	const cause = "Insufficient memory to start this step. Requested 4 GiB. Ask an administrator to add capacity."
	for _, pod := range h.pods() {
		late := pod.Name == key.Name+"-script-late"
		if late != (pod.Status.Phase == corev1.PodFailed) || late != (pod.Status.Message == cause) {
			t.Fatalf("%s = %s %q", pod.Name, pod.Status.Phase, pod.Status.Message)
		}
	}
}

// TestDeletedPodKeepsItsStepTimes keeps when a step's command ran once its
// pod is gone, whether someone deleted the running pod or cancellation did.
func TestDeletedPodKeepsItsStepTimes(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	key := h.gatedBatch("fetch", "a")
	ctx := t.Context()
	started := metav1.Date(2026, 12, 13, 17, 56, 14, 0, time.UTC)
	finished := metav1.Date(2026, 12, 13, 17, 56, 18, 0, time.UTC)
	pod := h.pods()[0]
	pod.Annotations = map[string]string{agentzv1alpha1.ArgoNodeIDAnnotation: "node-a"}
	if err := h.r.Update(ctx, &pod); err != nil {
		t.Fatal(err)
	}
	main := func(state corev1.ContainerState) {
		t.Helper()
		pod.Status = corev1.PodStatus{
			Phase:             corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{Name: "main", State: state}},
		}
		if err := h.r.Status().Update(ctx, &pod); err != nil {
			t.Fatal(err)
		}
	}
	node := func(phase wfv1.NodePhase) *wfv1.Workflow {
		t.Helper()
		wf := &wfv1.Workflow{}
		if err := h.r.Get(ctx, key, wf); err != nil {
			t.Fatal(err)
		}
		wf.Status.Nodes = wfv1.Nodes{
			"node-a": {
				ID:    "node-a",
				Name:  wf.Name + ".a",
				Type:  wfv1.NodeTypePod,
				Phase: phase,
			},
		}
		if err := h.r.Update(ctx, wf); err != nil {
			t.Fatal(err)
		}
		return wf
	}
	running := corev1.ContainerState{
		Running: &corev1.ContainerStateRunning{StartedAt: started},
	}
	step := func(wf *wfv1.Workflow) gatewayapi.RunStep {
		t.Helper()
		status, err := steps.Status([]wfv1.Workflow{*wf}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return status.Steps[0]
	}

	main(running)
	node(wfv1.NodeRunning)
	h.reconcileBatch(key)
	if err := h.r.Delete(ctx, &pod); err != nil {
		t.Fatal(err)
	}
	got := step(node(wfv1.NodeError))
	if got.StartedAt == nil || !got.StartedAt.Equal(started.Time) {
		t.Fatalf("deleted pod's step started at %v, want %v", got.StartedAt, started)
	}

	key = h.gatedBatch("cancel", "a")
	pod = h.pods()[0]
	pod.Annotations = map[string]string{agentzv1alpha1.ArgoNodeIDAnnotation: "node-a"}
	// A deleted pod stays until its containers stop.
	pod.Finalizers = []string{"test/terminating"}
	if err := h.r.Update(ctx, &pod); err != nil {
		t.Fatal(err)
	}
	main(running)
	node(wfv1.NodeRunning)
	run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseFailed
	if err := h.r.Status().Update(ctx, run); err != nil {
		t.Fatal(err)
	}
	h.reconcileBatch(key)
	err := h.r.Get(ctx, client.ObjectKeyFromObject(&pod), &pod)
	if err != nil || pod.DeletionTimestamp == nil {
		t.Fatalf("cancellation did not delete the pod: %v", err)
	}
	main(corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{
			ExitCode:   143,
			StartedAt:  started,
			FinishedAt: finished,
		},
	})
	h.reconcileBatch(key)
	got = step(node(wfv1.NodeFailed))
	if got.CompletedAt == nil || !got.CompletedAt.Equal(finished.Time) {
		t.Fatalf("canceled step completed at %v, want %v", got.CompletedAt, finished)
	}
}

type heldBatchCase struct {
	registered bool
	ended      bool
	age        time.Duration
	released   bool
	canceled   bool
}

// TestHeldBatchRecovery restarts the manager between a batch's creation and its
// release. Only a batch its run registered while Running ever starts.
func TestHeldBatchRecovery(t *testing.T) {
	t.Parallel()
	cases := map[string]heldBatchCase{
		"registered before the crash":    {registered: true, released: true},
		"submission still in flight":     {},
		"abandoned before registration":  {age: time.Hour, canceled: true},
		"registered on a run that ended": {registered: true, ended: true, canceled: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
			h.start()
			run := &agentzv1alpha1.WorkflowRun{}
			if err := h.r.Get(t.Context(), h.key, run); err != nil {
				t.Fatal(err)
			}
			b := steps.Batch{Key: "fetch", Steps: []steps.Step{scriptStep("a", "collect")}}
			wf := steps.Compile(h.stepRun(run), "acme", b, scriptTemplate, "")
			wf.UID, wf.CreationTimestamp = "batch-uid", metav1.NewTime(time.Now().Add(-tc.age))
			if err := h.r.Create(t.Context(), wf); err != nil {
				t.Fatal(err)
			}
			if tc.registered {
				run.Status.Batches = []types.UID{wf.UID}
			}
			if tc.ended {
				run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseCanceled
			}
			if err := h.r.Status().Update(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				_, wf = h.reconcileBatch(client.ObjectKeyFromObject(wf))
			}
			released := !steps.Held(wf) && !steps.Canceled(wf)
			if released != tc.released || steps.Settled(wf) != tc.canceled {
				t.Fatalf("released=%v canceled=%v, want %v %v", released, steps.Settled(wf), tc.released, tc.canceled)
			}
			if !released && wf.Labels[agentzv1alpha1.ArgoInstanceIDLabel] != "" {
				t.Fatal("Argo can run a batch that was never released")
			}
		})
	}
}
