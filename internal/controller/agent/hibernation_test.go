package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	idleTimeout = 30 * time.Minute
	expired     = idleTimeout + time.Minute
	// requeueSlack absorbs the wall-clock time a reconcile takes on a loaded
	// machine.
	requeueSlack = 10 * time.Second
)

func TestPodLabels(t *testing.T) {
	t.Parallel()
	agent := &agentzv1alpha1.Agent{}
	for _, pod := range []labels.Set{selectorLabels(agent), sinjectorSelectorLabels(agent)} {
		if !PodLabels.Matches(pod) {
			t.Errorf("missing managed pod %v", pod)
		}
		delete(pod, "agentz.accuknox.com/managed")
		if PodLabels.Matches(pod) {
			t.Errorf("watching unmanaged pod %v", pod)
		}
	}
}

type fakeBao struct {
	provisions atomic.Int32
}

// ProvisionSinjector counts provisions.
func (b *fakeBao) ProvisionSinjector(context.Context, RuntimeConfig, SinjectorOpenBaoOptions) error {
	b.provisions.Add(1)
	return nil
}

// CleanupSinjector does nothing.
func (*fakeBao) CleanupSinjector(context.Context, RuntimeConfig, SinjectorOpenBaoOptions) error {
	return nil
}

// fakeActivity is the gateway's in-flight endpoint.
type fakeActivity struct {
	*httptest.Server
	status   atomic.Int32
	inFlight atomic.Bool
	calls    atomic.Int32
}

type hibernation struct {
	t       *testing.T
	r       *Reconciler
	c       client.WithWatch
	bao     *fakeBao
	agent   *agentzv1alpha1.Agent
	gateway *fakeActivity
}

// activityCase is the state a reconcile finds an awake Agent in, which a
// restarted manager must handle like any other, and what it must do.
type activityCase struct {
	alwaysOn    bool
	age         time.Duration
	inFlight    bool
	gatewayDown bool
	checks      int32
	renews      bool
	replicas    int32
	requeueIn   time.Duration
}

// stoppingCase leaves a slept Agent's last pod able to write to its volume
// with stop, and lets it finish with finish.
type stoppingCase struct {
	stop   func(*hibernation, *appsv1.Deployment)
	finish func(*hibernation, *appsv1.Deployment)
}

// wakeCase is a waking Agent's pods, whether its wake had failed, and the
// Progressing reason they show.
type wakeCase struct {
	pods      []corev1.Pod
	sinjector []corev1.Pod
	failed    bool
	want      string
}

// newHibernation seeds an awake Agent on a tier with the given idle timeout
// and the catalog it uses.
func newHibernation(t *testing.T, idle time.Duration) *hibernation {
	t.Helper()
	tier := tierSpec(5, "10m", "256Mi", "1Gi", "")
	tier.Agents.IdleTimeout = metav1.Duration{Duration: idle}
	agt := testAgent(agentzv1alpha1.AgentSpec{
		SandboxRef: agentzv1alpha1.ResourceReference{
			Scope: agentzv1alpha1.ResourceScopeOrganisation,
			Name:  "sandbox",
		},
	})
	model := agentzv1alpha1.InferenceModelRef{
		Scope:    agentzv1alpha1.ResourceScopeOrganisation,
		Provider: "openai",
		Model:    "gpt",
	}
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierCustom, TierSpec: &tier},
		&agentzv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: tenantName}},
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "openai", Namespace: tenantName},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Kind:   agentzv1alpha1.InferenceProviderKindOpenAI,
				Models: []agentzv1alpha1.InferenceModel{{ID: "gpt"}},
			},
		},
		&agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: tenantName},
			Spec: agentzv1alpha1.SandboxSpec{
				Inference: agentzv1alpha1.SandboxInference{
					Models:       []agentzv1alpha1.InferenceModelRef{model},
					DefaultModel: model,
				},
			},
			Status: environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "", testEnvironment),
		},
		agt,
	)
	gateway := &fakeActivity{}
	gateway.status.Store(http.StatusOK)
	gateway.Server = httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gateway.calls.Add(1)
		authorized := req.Header.Get("Authorization") == "Bearer manager-token"
		if req.URL.Path != "/api/agent/agent/activity" || !authorized {
			t.Errorf("gateway got %s with %q", req.URL.Path, req.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(gateway.status.Load()))
		json.NewEncoder(w).Encode(gatewayapi.AgentActivity{InFlight: gateway.inFlight.Load()})
	}))
	gatewayClient, err := gatewayapi.NewClientWithResponses(gateway.URL, gatewayapi.WithHTTPClient(gateway.Client()))
	if err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("manager-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	bao := &fakeBao{}
	r.Bao = bao
	r.GatewayClient = gatewayClient
	r.TokenPath = token
	return &hibernation{
		t:       t,
		r:       r,
		c:       r.Client.(client.WithWatch),
		bao:     bao,
		agent:   agt,
		gateway: gateway,
	}
}

// step runs the Agent controller once and leaves the cluster as is.
func (h *hibernation) step() ctrl.Result {
	h.t.Helper()
	result, err := h.r.Reconcile(h.t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.agent)})
	if err != nil {
		h.t.Fatal(err)
	}
	return result
}

// reconcile runs the Agent controller once, then lets the cluster catch up:
// the skills Job completes and each Deployment's pods become ready.
func (h *hibernation) reconcile() ctrl.Result {
	h.t.Helper()
	result := h.step()
	job := &batchv1.Job{}
	key := client.ObjectKey{
		Namespace: tenantName,
		Name:      h.agent.Name + skillsJobNameSuffix,
	}
	err := h.c.Get(h.t.Context(), key, job)
	if err == nil {
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
		if err := h.c.Status().Update(h.t.Context(), job); err != nil {
			h.t.Fatal(err)
		}
	}
	for _, name := range []string{h.agent.Name, sinjectorName(h.agent)} {
		h.updateDeployment(name, func(dep *appsv1.Deployment) {
			dep.Status.ObservedGeneration = dep.Generation
			dep.Status.Replicas = *dep.Spec.Replicas
			dep.Status.UpdatedReplicas = *dep.Spec.Replicas
			dep.Status.ReadyReplicas = *dep.Spec.Replicas
		})
	}
	return result
}

// settle reconciles until the controller stops polling for readiness, then
// once more for the Deployment status changes its watch would deliver.
func (h *hibernation) settle() ctrl.Result {
	h.t.Helper()
	for range 5 {
		result := h.reconcile()
		if result.RequeueAfter != 2*time.Second && result.RequeueAfter != wakePoll {
			return h.reconcile()
		}
	}
	h.t.Fatal("Agent did not settle")
	return ctrl.Result{}
}

// sleep settles an Agent, then lets its Lease expire and settles it asleep.
func (h *hibernation) sleep() {
	h.t.Helper()
	h.settle()
	h.renewAgo(expired)
	h.settle()
	h.assertReplicas(0)
}

// updateDeployment changes a Deployment, status included, if it exists.
func (h *hibernation) updateDeployment(name string, apply func(*appsv1.Deployment)) {
	h.t.Helper()
	dep := &appsv1.Deployment{}
	err := h.c.Get(h.t.Context(), client.ObjectKey{Namespace: tenantName, Name: name}, dep)
	if err != nil {
		return
	}
	apply(dep)
	status := dep.Status
	if err := h.c.Update(h.t.Context(), dep); err != nil {
		h.t.Fatal(err)
	}
	dep.Status = status
	if err := h.c.Status().Update(h.t.Context(), dep); err != nil {
		h.t.Fatal(err)
	}
}

func (h *hibernation) deployment(name string) *appsv1.Deployment {
	h.t.Helper()
	dep := &appsv1.Deployment{}
	err := h.c.Get(h.t.Context(), client.ObjectKey{Namespace: tenantName, Name: name}, dep)
	if err != nil {
		h.t.Fatal(err)
	}
	return dep
}

func (h *hibernation) replicas(name string) int32 {
	return *h.deployment(name).Spec.Replicas
}

func (h *hibernation) assertReplicas(want int32) {
	h.t.Helper()
	for _, name := range []string{h.agent.Name, sinjectorName(h.agent)} {
		if got := h.replicas(name); got != want {
			h.t.Errorf("%s replicas = %d, want %d", name, got, want)
		}
	}
}

func (h *hibernation) status() *agentzv1alpha1.AgentStatus {
	h.t.Helper()
	agt := &agentzv1alpha1.Agent{}
	if err := h.c.Get(h.t.Context(), client.ObjectKeyFromObject(h.agent), agt); err != nil {
		h.t.Fatal(err)
	}
	return &agt.Status
}

func (h *hibernation) condition(kind agentzv1alpha1.ConditionType) metav1.Condition {
	h.t.Helper()
	cond := meta.FindStatusCondition(h.status().Conditions, kind.String())
	if cond == nil {
		h.t.Fatalf("no %s condition", kind)
	}
	return *cond
}

func (h *hibernation) assertReady(status metav1.ConditionStatus, reason string) {
	h.t.Helper()
	ready := h.condition(agentzv1alpha1.ConditionTypeReady)
	if ready.Status != status || ready.Reason != reason {
		h.t.Fatalf("Ready condition = %+v, want %s with reason %s", ready, status, reason)
	}
	degraded := h.condition(agentzv1alpha1.ConditionTypeDegraded)
	if degraded.Status == metav1.ConditionTrue {
		h.t.Fatalf("Agent is Degraded: %+v", degraded)
	}
}

func (h *hibernation) lease() *coordinationv1.Lease {
	h.t.Helper()
	lease := &coordinationv1.Lease{}
	if err := h.c.Get(h.t.Context(), activityLeaseKey(h.agent), lease); err != nil {
		h.t.Fatal(err)
	}
	return lease
}

func (h *hibernation) updateLease(apply func(*coordinationv1.Lease)) {
	h.t.Helper()
	lease := h.lease()
	apply(lease)
	if err := h.c.Update(h.t.Context(), lease); err != nil {
		h.t.Fatal(err)
	}
}

// renewAgo stands in for a renewal d ago.
func (h *hibernation) renewAgo(d time.Duration) {
	h.t.Helper()
	h.updateLease(func(lease *coordinationv1.Lease) {
		lease.Spec.RenewTime = &metav1.MicroTime{Time: time.Now().Add(-d)}
	})
}

func (h *hibernation) retryWake(failed string) {
	h.t.Helper()
	h.updateLease(func(lease *coordinationv1.Lease) {
		metav1.SetMetaDataAnnotation(&lease.ObjectMeta, agentzv1alpha1.AgentWakeRetryAnnotation, failed)
	})
}

func (h *hibernation) asleepMarked() bool {
	h.t.Helper()
	_, ok := h.lease().Annotations[agentzv1alpha1.AgentAsleepAnnotation]
	return ok
}

// renewBefore renews the Lease, as the gateway does before it sends work,
// just before the controller's first write that matches. It reports whether
// that renewal found the asleep mark.
func (h *hibernation) renewBefore(matches func(client.Object) bool) *atomic.Bool {
	var renewed, foundMark atomic.Bool
	renew := func(ctx context.Context, c client.WithWatch, obj client.Object) error {
		if !matches(obj) || renewed.Swap(true) {
			return nil
		}
		lease := &coordinationv1.Lease{}
		if err := c.Get(ctx, activityLeaseKey(h.agent), lease); err != nil {
			return err
		}
		_, marked := lease.Annotations[agentzv1alpha1.AgentAsleepAnnotation]
		foundMark.Store(marked)
		lease.Spec.RenewTime = &metav1.MicroTime{Time: time.Now()}
		return c.Update(ctx, lease)
	}
	h.r.Client = interceptor.NewClient(h.c, interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if err := renew(ctx, c, obj); err != nil {
				return err
			}
			return c.Update(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if err := renew(ctx, c, obj); err != nil {
				return err
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
	return &foundMark
}

// TestIdleAgentSleepsAndWakes also keeps a busy user's renewals from
// reconciling an Agent that is already awake.
func TestIdleAgentSleepsAndWakes(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	h.settle()
	h.assertReplicas(1)
	lease := h.lease()
	if got := h.r.agentForWake(t.Context(), lease); len(got) != 0 {
		t.Errorf("awake Agent enqueued %v", got)
	}
	labelled := lease.Labels[agentzv1alpha1.AgentActivityLeaseLabel] == h.agent.Name
	if !metav1.IsControlledBy(lease, h.agent) || !labelled {
		t.Errorf("Lease owner %v and labels %v, want the Agent's", lease.OwnerReferences, lease.Labels)
	}

	h.renewAgo(expired)
	if result := h.settle(); result.RequeueAfter != 0 {
		t.Errorf("asleep RequeueAfter = %s, want none until the Lease moves", result.RequeueAfter)
	}
	h.assertReplicas(0)
	h.assertReady(metav1.ConditionFalse, agentzv1alpha1.ReasonAsleep)
	if got := h.deployment(h.agent.Name).Labels["agentz.accuknox.com/asleep"]; got != "true" {
		t.Errorf("asleep label after sleep = %q, want true", got)
	}
	calls := h.gateway.calls.Load()
	h.settle()
	if h.gateway.calls.Load() != calls {
		t.Error("checked the gateway again for an Agent that is already asleep")
	}
	want := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.agent)}
	if got := h.r.agentForWake(t.Context(), h.lease()); len(got) != 1 || got[0] != want {
		t.Fatalf("sleeping Agent enqueued %v, want %v", got, want)
	}

	h.renewAgo(0)
	h.step()
	h.assertReady(metav1.ConditionFalse, agentzv1alpha1.ReasonWaking)
	h.settle()
	h.assertReplicas(1)
	h.assertReady(metav1.ConditionTrue, agentzv1alpha1.ReasonDeploymentReady)
	if got := h.deployment(h.agent.Name).Labels["agentz.accuknox.com/asleep"]; got != "false" {
		t.Errorf("asleep label after wake = %q, want false", got)
	}
}

// TestActivityDecision derives every decision from the Lease's age, so a
// manager that restarts mid-turn picks up where the last one stopped. Work in
// flight is activity, and an Agent stays up when the gateway cannot confirm
// it is idle.
func TestActivityDecision(t *testing.T) {
	t.Parallel()
	cases := map[string]activityCase{
		"recheck not yet due": {
			age:       20 * time.Second,
			inFlight:  true,
			replicas:  1,
			requeueIn: inFlightRecheck - 20*time.Second,
		},
		"idle mid-timeout": {
			age:       10 * time.Minute,
			checks:    1,
			replicas:  1,
			requeueIn: inFlightRecheck,
		},
		"idle just before expiry": {
			age:       idleTimeout - 10*time.Second,
			checks:    1,
			replicas:  1,
			requeueIn: 10 * time.Second,
		},
		"expired, busy": {
			age:       expired,
			inFlight:  true,
			checks:    1,
			renews:    true,
			replicas:  1,
			requeueIn: inFlightRecheck,
		},
		"expired, gateway down": {
			age:         expired,
			gatewayDown: true,
			checks:      1,
			replicas:    1,
			requeueIn:   inFlightRecheck,
		},
		"expired, idle":   {age: expired, checks: 1},
		"no idle timeout": {alwaysOn: true, age: 30 * 24 * time.Hour, replicas: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			idle := idleTimeout
			if tc.alwaysOn {
				idle = 0
			}
			h := newHibernation(t, idle)
			h.settle()
			h.renewAgo(tc.age)
			h.gateway.inFlight.Store(tc.inFlight)
			if tc.gatewayDown {
				h.gateway.status.Store(http.StatusInternalServerError)
			}

			result := h.step()
			h.assertReplicas(tc.replicas)
			if got := h.gateway.calls.Load(); got != tc.checks {
				t.Errorf("checked the gateway %d times, want %d", got, tc.checks)
			}
			lease := h.lease()
			renewed := time.Since(lease.Spec.RenewTime.Time) < requeueSlack
			if renewed != tc.renews {
				t.Errorf("Lease renewed = %t, want %t", renewed, tc.renews)
			}
			if result.RequeueAfter <= tc.requeueIn-requeueSlack || result.RequeueAfter > tc.requeueIn {
				t.Errorf("RequeueAfter = %s, want %s", result.RequeueAfter, tc.requeueIn)
			}
		})
	}
}

// TestOnlyRunningRunsOfTheAgentKeepItAwake ignores finished runs and other Agents' runs.
func TestOnlyRunningRunsOfTheAgentKeepItAwake(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	h.settle()
	run := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run", Namespace: tenantName},
		Spec:       agentzv1alpha1.WorkflowRunSpec{AgentName: h.agent.Name},
		Status:     agentzv1alpha1.WorkflowRunStatus{Phase: agentzv1alpha1.WorkflowRunPhaseRunning},
	}
	other := run.DeepCopy()
	other.Name, other.Spec.AgentName = "other", "other"
	for _, workflowRun := range []*agentzv1alpha1.WorkflowRun{run, other} {
		if err := h.c.Create(t.Context(), workflowRun); err != nil {
			t.Fatal(err)
		}
	}
	h.renewAgo(expired)
	h.settle()
	h.assertReplicas(1)
	if h.gateway.calls.Load() != 0 {
		t.Error("asked the gateway although a WorkflowRun is Running")
	}

	run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
	if err := h.c.Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	h.renewAgo(expired)
	h.settle()
	h.assertReplicas(0)
}

// TestOpenBaoProvisionedPeriodically keeps frequent idle checks off OpenBao
// while still repairing an Agent's OpenBao objects periodically.
func TestOpenBaoProvisionedPeriodically(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	h.settle()
	for range 3 {
		h.renewAgo(inFlightRecheck)
		h.settle()
	}
	if got := h.bao.provisions.Load(); got != 1 {
		t.Errorf("provisioned OpenBao %d times, want once", got)
	}
	h.r.provisioned.Store(sinjectorOpenBaoOptions(h.agent), time.Now().Add(-sinjectorProvisionInterval))
	h.settle()
	if got := h.bao.provisions.Load(); got != 2 {
		t.Errorf("provisioned OpenBao %d times after the interval, want twice", got)
	}
}

// TestRenewalBeforeSleepKeepsAgentAwake renews an expired Agent's Lease, as
// the gateway does when it admits work, after the controller read it.
func TestRenewalBeforeSleepKeepsAgentAwake(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	h.settle()
	h.renewAgo(expired)
	h.renewBefore(func(obj client.Object) bool {
		_, ok := obj.(*coordinationv1.Lease)
		return ok
	})
	h.reconcile()
	h.assertReplicas(1)
}

// TestRenewalDuringSleepFindsMark renews the Lease after the controller
// decided an expired Agent sleeps but before it scales anything down. The
// renewal finds the mark, so the gateway sends no work to the stopping pod.
// The renewal wakes the Agent, which drops the mark only once the stopped pod
// is gone.
func TestRenewalDuringSleepFindsMark(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	h.settle()
	h.renewAgo(expired)
	foundMark := h.renewBefore(func(obj client.Object) bool {
		dep, ok := obj.(*appsv1.Deployment)
		return ok && *dep.Spec.Replicas == 0
	})
	h.reconcile()
	if !foundMark.Load() {
		t.Fatal("a renewal after the sleep decision did not find the mark")
	}
	h.assertReplicas(0)

	h.updateDeployment(sinjectorName(h.agent), func(dep *appsv1.Deployment) { dep.Status.ReadyReplicas = 1 })
	h.updateDeployment(h.agent.Name, func(dep *appsv1.Deployment) { dep.Status.Replicas = 1 })
	h.step()
	if !h.asleepMarked() {
		t.Fatal("dropped the mark while the stopped pod may still take work")
	}

	h.updateDeployment(h.agent.Name, func(dep *appsv1.Deployment) { dep.Status.Replicas = 0 })
	h.settle()
	h.assertReplicas(1)
	h.assertReady(metav1.ConditionTrue, agentzv1alpha1.ReasonDeploymentReady)
	if h.asleepMarked() {
		t.Fatal("kept the mark after the Agent woke")
	}
}

// TestWakeWaitsForSleepToFinish keeps a woken Agent at zero replicas until
// its old pod can no longer write to the volume.
func TestWakeWaitsForSleepToFinish(t *testing.T) {
	t.Parallel()
	oldPod := func(h *hibernation) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "agent-old",
				Namespace:         tenantName,
				Labels:            selectorLabels(h.agent),
				Finalizers:        []string{"test/terminating"},
				CreationTimestamp: metav1.Now(),
			},
		}
	}
	cases := map[string]stoppingCase{
		"scale-down not yet observed": {
			stop: func(_ *hibernation, dep *appsv1.Deployment) {
				dep.Generation = 2
				dep.Status.ObservedGeneration = 1
			},
			finish: func(_ *hibernation, dep *appsv1.Deployment) { dep.Status.ObservedGeneration = 2 },
		},
		"ReplicaSet still counts a pod": {
			stop:   func(_ *hibernation, dep *appsv1.Deployment) { dep.Status.Replicas = 1 },
			finish: func(_ *hibernation, dep *appsv1.Deployment) { dep.Status.Replicas = 0 },
		},
		"old pod terminating": {
			stop: func(h *hibernation, _ *appsv1.Deployment) {
				pod := oldPod(h)
				if err := h.c.Create(h.t.Context(), pod); err != nil {
					h.t.Fatal(err)
				}
				if err := h.c.Delete(h.t.Context(), pod); err != nil {
					h.t.Fatal(err)
				}
			},
			finish: func(h *hibernation, _ *appsv1.Deployment) {
				pod := oldPod(h)
				if err := h.c.Get(h.t.Context(), client.ObjectKeyFromObject(pod), pod); err != nil {
					h.t.Fatal(err)
				}
				pod.Finalizers = nil
				if err := h.c.Update(h.t.Context(), pod); err != nil {
					h.t.Fatal(err)
				}
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHibernation(t, idleTimeout)
			h.sleep()
			h.updateDeployment(h.agent.Name, func(dep *appsv1.Deployment) { tc.stop(h, dep) })
			h.updateDeployment(sinjectorName(h.agent), func(dep *appsv1.Deployment) { dep.Status.ReadyReplicas = 1 })
			h.renewAgo(0)
			for range 3 {
				if result := h.step(); result.RequeueAfter != wakePoll {
					t.Fatalf("RequeueAfter = %s, want a recheck while the Agent stops", result.RequeueAfter)
				}
			}
			if h.replicas(h.agent.Name) != 0 {
				t.Fatal("scaled the Agent up while its old pod may still write to the volume")
			}
			h.assertReady(metav1.ConditionFalse, agentzv1alpha1.ReasonWaking)

			h.updateDeployment(h.agent.Name, func(dep *appsv1.Deployment) { tc.finish(h, dep) })
			h.settle()
			h.assertReplicas(1)
			h.assertReady(metav1.ConditionTrue, agentzv1alpha1.ReasonDeploymentReady)
		})
	}
}

// TestWakeProgress maps a waking Agent's pods to how far the wake has come,
// fails the wake once a pod stays unable to become ready without help, and
// keeps it failed until that pod is gone.
func TestWakeProgress(t *testing.T) {
	now := time.Now()
	waiting := func(reason string) corev1.ContainerState {
		return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}
	}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	// pod started on a node stuckLimit ago.
	pod := func(agent corev1.ContainerState, conditions ...corev1.PodCondition) corev1.Pod {
		created := metav1.NewTime(now.Add(-stuckLimit))
		return corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: created},
			Spec:       corev1.PodSpec{NodeName: "node"},
			Status: corev1.PodStatus{
				Phase:      corev1.PodPending,
				StartTime:  &created,
				Conditions: conditions,
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "agent", State: agent},
					{Name: "filesystem", State: running},
				},
			},
		}
	}
	started := func(pod corev1.Pod, ago time.Duration) corev1.Pod {
		pod.CreationTimestamp = metav1.NewTime(now.Add(-ago))
		pod.Status.StartTime = &pod.CreationTimestamp
		return pod
	}
	unschedulable := func(since time.Duration) corev1.Pod {
		return corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(now.Add(-since))},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				Conditions: []corev1.PodCondition{{
					Type:               corev1.PodScheduled,
					Status:             corev1.ConditionFalse,
					Reason:             corev1.PodReasonUnschedulable,
					LastTransitionTime: metav1.NewTime(now.Add(-since)),
				}},
			},
		}
	}
	bound := pod(running)
	bound.Status.ContainerStatuses = nil
	terminating := pod(waiting("ImagePullBackOff"))
	terminating.DeletionTimestamp = &metav1.Time{Time: now}
	restarted := pod(running)
	restarted.Status.ContainerStatuses[0].RestartCount = 1
	crashingInit := pod(waiting("PodInitializing"))
	crashingInit.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "home-init", State: waiting("CrashLoopBackOff")}}
	ready := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue}

	cases := map[string]wakeCase{
		"no pod yet": {want: agentzv1alpha1.ReasonScheduling},
		"waiting for a node": {
			pods: []corev1.Pod{unschedulable(time.Minute)},
			want: agentzv1alpha1.ReasonScheduling,
		},
		"no node for too long": {
			pods: []corev1.Pod{unschedulable(resources.UnschedulableLimit)},
			want: agentzv1alpha1.ReasonWakeFailed,
		},
		"just bound": {
			pods: []corev1.Pod{bound},
			want: agentzv1alpha1.ReasonLoading,
		},
		"init containers running": {
			pods: []corev1.Pod{pod(waiting("PodInitializing"))},
			want: agentzv1alpha1.ReasonLoading,
		},
		"running, not ready": {
			pods: []corev1.Pod{pod(running)},
			want: agentzv1alpha1.ReasonStarting,
		},
		"first crash backing off": {
			pods: []corev1.Pod{started(pod(waiting("CrashLoopBackOff")), time.Second)},
			want: agentzv1alpha1.ReasonLoading,
		},
		"image pull backing off": {
			pods: []corev1.Pod{pod(waiting("ImagePullBackOff"))},
			want: agentzv1alpha1.ReasonWakeFailed,
		},
		"init container crash loops": {
			pods: []corev1.Pod{crashingInit},
			want: agentzv1alpha1.ReasonWakeFailed,
		},
		"never ready": {
			pods: []corev1.Pod{started(pod(waiting("ContainerCreating")), wakeLimit)},
			want: agentzv1alpha1.ReasonWakeFailed,
		},
		"failed, running between crashes": {
			pods:   []corev1.Pod{restarted},
			failed: true,
			want:   agentzv1alpha1.ReasonWakeFailed,
		},
		"failed pod on its way out": {
			pods:   []corev1.Pod{terminating},
			failed: true,
			want:   agentzv1alpha1.ReasonScheduling,
		},
		"no node for the sinjector for too long": {
			sinjector: []corev1.Pod{unschedulable(resources.UnschedulableLimit)},
			want:      agentzv1alpha1.ReasonWakeFailed,
		},
		"sinjector ready long before the Agent": {
			pods:      []corev1.Pod{pod(running)},
			sinjector: []corev1.Pod{started(pod(running, ready), wakeLimit)},
			want:      agentzv1alpha1.ReasonStarting,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, _, cause := wakeProgress(tc.pods, tc.sinjector, tc.failed, now)
			if got != tc.want {
				t.Fatalf("wakeProgress() = %s, want %s", got, tc.want)
			}
			if (cause != "") != (got == agentzv1alpha1.ReasonWakeFailed && !tc.failed) {
				t.Errorf("cause = %q for %s", cause, got)
			}
		})
	}
}

// TestRetryFailedWake fails a wake whose Agent or sinjector image cannot be
// pulled, keeps it failed through activity and other retries, restarts it
// like a sleep and a wake once only for a request to retry that failure, and
// lets an unused failed Agent fall asleep.
func TestRetryFailedWake(t *testing.T) {
	t.Parallel()
	for name, sinjector := range map[string]bool{"agent": false, "sinjector": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHibernation(t, idleTimeout)
			h.sleep()
			failing, labels, agentReplicas := sinjectorName(h.agent), sinjectorSelectorLabels(h.agent), int32(0)
			if !sinjector {
				failing, labels, agentReplicas = h.agent.Name, selectorLabels(h.agent), 1
				h.updateDeployment(sinjectorName(h.agent), func(dep *appsv1.Deployment) { dep.Status.ReadyReplicas = 1 })
			}
			started := metav1.NewTime(time.Now().Add(-stuckLimit))
			failingPod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:              failing + "-new",
					Namespace:         tenantName,
					Labels:            labels,
					CreationTimestamp: started,
				},
				Spec: corev1.PodSpec{NodeName: "node"},
				Status: corev1.PodStatus{
					Phase:     corev1.PodPending,
					StartTime: &started,
					ContainerStatuses: []corev1.ContainerStatus{{
						Name: "main",
						State: corev1.ContainerState{
							Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"},
						},
					}},
				},
			}
			fail := func() string {
				t.Helper()
				if err := h.c.Create(t.Context(), failingPod.DeepCopy()); err != nil {
					t.Fatal(err)
				}
				if result := h.step(); result.RequeueAfter == wakePoll {
					t.Error("kept polling an Agent whose wake failed")
				}
				ready := h.condition(agentzv1alpha1.ConditionTypeReady)
				progressing := h.condition(agentzv1alpha1.ConditionTypeProgressing)
				failed := h.status().FailedWake()
				waking := ready.Reason == agentzv1alpha1.ReasonWaking
				stalled := progressing.Status == metav1.ConditionFalse
				if !waking || !stalled || failed == "" {
					t.Fatalf("conditions = %+v, want a failed wake", h.status().Conditions)
				}
				return failed
			}

			h.renewAgo(0)
			h.step()
			if h.replicas(failing) != 1 {
				t.Fatalf("%s did not start waking", failing)
			}
			failed := fail()

			h.renewAgo(0)
			h.retryWake("2006-01-02T15:04:05Z")
			if got := h.r.agentForWake(t.Context(), h.lease()); len(got) != 1 {
				t.Fatal("a Lease change after a failed wake does not reconcile the Agent")
			}
			h.step()
			if h.replicas(failing) != 1 || h.status().FailedWake() != failed {
				t.Fatal("restarted a failed wake on activity or another failure's retry")
			}

			h.retryWake(failed)
			h.step()
			h.assertReplicas(0)
			if err := h.c.Delete(t.Context(), failingPod.DeepCopy()); err != nil {
				t.Fatal(err)
			}
			h.step()
			progressing := h.condition(agentzv1alpha1.ConditionTypeProgressing)
			scheduling := progressing.Reason == agentzv1alpha1.ReasonScheduling
			if progressing.Status != metav1.ConditionTrue || !scheduling {
				t.Fatalf("Progressing = %+v once the failed pod is gone, want a new wake", progressing)
			}
			h.step()
			if h.replicas(sinjectorName(h.agent)) != 1 || h.replicas(h.agent.Name) != agentReplicas {
				t.Fatal("did not start the wake again after the failed pod stopped")
			}

			// The next failure would carry a later time, and the test runs within a second.
			h.retryWake("")
			fail()
			h.step()
			if h.replicas(failing) != 1 {
				t.Fatal("restarted a failure nobody retried")
			}
			h.renewAgo(expired)
			h.step()
			h.assertReady(metav1.ConditionFalse, agentzv1alpha1.ReasonAsleep)
		})
	}
}

// TestShortageExplainsFailedStart gives a new Agent and a waking one the same
// cause when no node takes the pod in time, and keeps it while they stay failed.
func TestShortageExplainsFailedStart(t *testing.T) {
	t.Parallel()
	for name, asleep := range map[string]bool{"new": false, "waking": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHibernation(t, idleTimeout)
			h.settle()
			if asleep {
				h.sleep()
				h.renewAgo(0)
			}
			since := metav1.NewTime(time.Now().Add(-resources.UnschedulableLimit))
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "agent-new",
					Namespace:         tenantName,
					Labels:            selectorLabels(h.agent),
					CreationTimestamp: since,
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name: "main",
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")},
						},
					}},
				},
				Status: corev1.PodStatus{
					Phase: corev1.PodPending,
					Conditions: []corev1.PodCondition{{
						Type:               corev1.PodScheduled,
						Status:             corev1.ConditionFalse,
						Reason:             corev1.PodReasonUnschedulable,
						Message:            "0/3 nodes are available: 3 Insufficient memory.",
						LastTransitionTime: since,
					}},
				},
			}
			h.updateDeployment(h.agent.Name, func(dep *appsv1.Deployment) { dep.Status.ReadyReplicas = 0 })
			h.step()
			if err := h.c.Create(t.Context(), pod); err != nil {
				t.Fatal(err)
			}
			const want = "Insufficient memory to start this agent. Requested 4 GiB. Ask an administrator to add capacity."
			for range 2 {
				h.step()
				degraded := h.condition(agentzv1alpha1.ConditionTypeDegraded)
				failed := degraded.Status == metav1.ConditionTrue && degraded.Reason == agentzv1alpha1.ReasonWakeFailed
				if !failed || degraded.Message != want {
					t.Fatalf("Degraded = %+v, want %q", degraded, want)
				}
			}
		})
	}
}

// TestChatStepsKeepAgentAndProxyAwakeUntilHandoff wakes the Agent and its
// proxy for active chat steps.
func TestChatStepsKeepAgentAndProxyAwakeUntilHandoff(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	run := &agentzv1alpha1.StepRun{
		ObjectMeta: metav1.ObjectMeta{Name: "chat", Namespace: tenantName},
		Spec:       agentzv1alpha1.StepRunSpec{AgentName: h.agent.Name},
	}
	if err := h.c.Create(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	h.sleep()
	h.renewAgo(0)
	h.settle()
	run.Status.Active = true
	if err := h.c.Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	h.renewAgo(expired)
	h.settle()
	h.assertReplicas(1)
	h.gateway.inFlight.Store(true)
	run.Status.Active = false
	if err := h.c.Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	h.renewAgo(expired)
	h.settle()
	h.assertReplicas(1)
	h.gateway.inFlight.Store(false)
	h.renewAgo(expired)
	h.settle()
	h.assertReplicas(0)
}

// TestStagedAgentStaysInert leaves an Agent alone until its creation is
// confirmed, since the control plane may still give up on it.
func TestStagedAgentStaysInert(t *testing.T) {
	h := newHibernation(t, idleTimeout)
	h.agent.Annotations = map[string]string{"agentz.accuknox.com/stage": "operation.digest"}
	if !configuration.Staged(h.agent) {
		t.Fatal("the fixture is not staged")
	}
	if err := h.c.Update(t.Context(), h.agent); err != nil {
		t.Fatal(err)
	}
	if result := h.step(); !result.IsZero() {
		t.Fatalf("reconcile = %v", result)
	}
	lists := []client.ObjectList{
		&corev1.PersistentVolumeClaimList{}, &corev1.ServiceAccountList{},
		&appsv1.DeploymentList{}, &batchv1.JobList{}, &coordinationv1.LeaseList{},
	}
	for _, list := range lists {
		if err := h.c.List(t.Context(), list, client.InNamespace(h.agent.Namespace)); err != nil {
			t.Fatal(err)
		}
		if n := meta.LenList(list); n != 0 {
			t.Errorf("staged agent owns %d objects in %T", n, list)
		}
	}
	if n := h.bao.provisions.Load(); n != 0 {
		t.Errorf("staged agent provisioned OpenBao %d times", n)
	}
}

type outgoingPodCase struct {
	start    func(*testing.T, time.Duration) *hibernation
	outgoing metav1.ConditionStatus
	reason   string
}

type outgoingPodStage struct {
	name   string
	apply  func(*appsv1.Deployment)
	ready  metav1.ConditionStatus
	reason string
}

// TestOutgoingPodIsNotReady keeps an Agent on a customer cluster unready through
// a rollout, while the Deployment still counts the pod it is about to stop. On
// Hosted that pod counts as ready.
func TestOutgoingPodIsNotReady(t *testing.T) {
	t.Parallel()
	tests := map[string]outgoingPodCase{
		"hosted": {newHibernation, metav1.ConditionTrue, agentzv1alpha1.ReasonDeploymentReady},
		"customer cluster": {
			start:    newWorkerHibernation,
			outgoing: metav1.ConditionFalse,
			reason:   agentzv1alpha1.ReasonDeploymentNotReady,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := tc.start(t, idleTimeout)
			h.settle()
			stages := []outgoingPodStage{
				{
					name:   "running",
					apply:  func(*appsv1.Deployment) {},
					ready:  metav1.ConditionTrue,
					reason: agentzv1alpha1.ReasonDeploymentReady,
				},
				{
					name:   "changed",
					apply:  func(dep *appsv1.Deployment) { dep.Generation++ },
					ready:  tc.outgoing,
					reason: tc.reason,
				},
				{
					name: "stopping",
					apply: func(dep *appsv1.Deployment) {
						dep.Status.ObservedGeneration, dep.Status.UpdatedReplicas = dep.Generation, 0
					},
					ready:  tc.outgoing,
					reason: tc.reason,
				},
				{
					name:   "stopped",
					apply:  func(dep *appsv1.Deployment) { dep.Status.ReadyReplicas = 0 },
					ready:  metav1.ConditionFalse,
					reason: agentzv1alpha1.ReasonDeploymentNotReady,
				},
				{
					name:   "replaced",
					apply:  func(dep *appsv1.Deployment) { dep.Status.UpdatedReplicas, dep.Status.ReadyReplicas = 1, 1 },
					ready:  metav1.ConditionTrue,
					reason: agentzv1alpha1.ReasonDeploymentReady,
				},
			}
			for _, stage := range stages {
				h.updateDeployment(h.agent.Name, stage.apply)
				h.step()
				ready := h.condition(agentzv1alpha1.ConditionTypeReady)
				if ready.Status != stage.ready || ready.Reason != stage.reason {
					t.Fatalf("%s: Ready = %+v, want %s %s", stage.name, ready, stage.ready, stage.reason)
				}
			}
		})
	}
}
