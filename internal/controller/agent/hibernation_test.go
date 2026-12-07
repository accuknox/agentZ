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

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	idleTimeout = 30 * time.Minute
	// requeueSlack absorbs the wall-clock time a reconcile takes on a loaded
	// machine.
	requeueSlack = 10 * time.Second
)

type fakeBao struct{}

// restartCase is the state a restarted manager finds an awake Agent in, and
// what its first reconcile must do.
type restartCase struct {
	age       time.Duration
	inFlight  bool
	checks    int32
	replicas  int32
	requeueIn time.Duration
}

// stoppingCase leaves a slept Agent's last pod able to write to its volume
// with stop, and lets it finish with finish.
type stoppingCase struct {
	stop   func(*hibernation, *appsv1.Deployment)
	finish func(*hibernation, *appsv1.Deployment)
}

func (fakeBao) ProvisionSinjector(context.Context, RuntimeConfig, SinjectorOpenBaoOptions) error {
	return nil
}

func (fakeBao) CleanupSinjector(context.Context, RuntimeConfig, SinjectorOpenBaoOptions) error {
	return nil
}

// fakeActivity is the gateway's in-flight endpoint.
type fakeActivity struct {
	*httptest.Server
	status   atomic.Int32
	inFlight atomic.Bool
	calls    atomic.Int32
	// admit runs while a check is in flight, like a user call it races.
	admit atomic.Pointer[func()]
}

func newFakeActivity(t *testing.T) *fakeActivity {
	t.Helper()
	gateway := &fakeActivity{}
	gateway.status.Store(http.StatusOK)
	gateway.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateway.calls.Add(1)
		if r.URL.Path != "/api/agent/agent/activity" || r.Header.Get("Authorization") != "Bearer manager-token" {
			t.Errorf("gateway got %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if admit := gateway.admit.Load(); admit != nil {
			(*admit)()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(gateway.status.Load()))
		json.NewEncoder(w).Encode(gatewayapi.AgentActivity{InFlight: gateway.inFlight.Load()})
	}))
	t.Cleanup(gateway.Close)
	return gateway
}

type hibernation struct {
	t       *testing.T
	r       *Reconciler
	c       client.Client
	agent   *agentzv1alpha1.Agent
	gateway *fakeActivity
}

// newHibernation seeds a Tenant on a tier with the given idle timeout, the
// catalog its Agent uses, and the Agent, whose Lease was renewed at renewed.
func newHibernation(t *testing.T, idle time.Duration, renewed time.Time) *hibernation {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(appsv1.AddToScheme(scheme))
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(rbacv1.AddToScheme(scheme))
	utilruntime.Must(coordinationv1.AddToScheme(scheme))
	utilruntime.Must(ciliumv2.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	tier := tierSpec(5, "10m", "256Mi", "1Gi", "")
	tier.Agents.IdleTimeout = metav1.Duration{Duration: idle}
	agt := sizingAgent(agentzv1alpha1.AgentSpec{SandboxRef: agentzv1alpha1.ResourceReference{
		Scope: agentzv1alpha1.ResourceScopeOrganisation,
		Name:  "sandbox",
	}})
	model := agentzv1alpha1.InferenceModelRef{Scope: agentzv1alpha1.ResourceScopeOrganisation, Provider: "openai", Model: "gpt"}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&agentzv1alpha1.Agent{}).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name: tenantName,
			Labels: map[string]string{
				agentzv1alpha1.TenantNameLabel:           tenantName,
				agentzv1alpha1.TenantOrganizationIDLabel: tenantName,
			},
		}},
		&agentzv1alpha1.Tenant{
			ObjectMeta: metav1.ObjectMeta{Name: tenantName},
			Spec:       agentzv1alpha1.TenantSpec{Tier: agentzv1alpha1.TierCustom, TierSpec: &tier},
		},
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
			Spec: agentzv1alpha1.SandboxSpec{Inference: agentzv1alpha1.SandboxInference{
				Models:       []agentzv1alpha1.InferenceModelRef{model},
				DefaultModel: model,
			}},
		},
		agt,
		&coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{Name: agt.Name + agentzv1alpha1.AgentActivityLeaseSuffix, Namespace: tenantName},
			Spec:       coordinationv1.LeaseSpec{RenewTime: &metav1.MicroTime{Time: renewed}},
		},
	).Build()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("manager-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	gateway := newFakeActivity(t)
	gatewayClient, err := gatewayapi.NewClientWithResponses(gateway.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &hibernation{
		t: t,
		r: &Reconciler{
			Client:    c,
			APIReader: c,
			Scheme:    scheme,
			Bao:       fakeBao{},
			Config: RuntimeConfig{
				AgentDefaultImage: "agent:test",
				ControllerImage:   "controller:test",
				TenantPods:        tenantPods,
				Tiers:             tiers,
				SkillStore: skill.Config{
					Endpoint:        "https://s3.test",
					Region:          "test",
					Bucket:          "skills",
					AccessKeyID:     "id",
					SecretAccessKey: "secret",
				},
			},
			GatewayClient: gatewayClient,
			TokenPath:     token,
		},
		c:       c,
		agent:   agt,
		gateway: gateway,
	}
}

// reconcile runs the Agent controller once, then lets the cluster catch up:
// the package Job completes and each Deployment's pods become ready.
func (h *hibernation) reconcile() ctrl.Result {
	h.t.Helper()
	result, err := h.r.Reconcile(h.t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.agent)})
	if err != nil {
		h.t.Fatal(err)
	}
	job := &batchv1.Job{}
	if err := h.c.Get(h.t.Context(), client.ObjectKey{Namespace: tenantName, Name: packageJobName(h.agent)}, job); err == nil {
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
		if err := h.c.Status().Update(h.t.Context(), job); err != nil {
			h.t.Fatal(err)
		}
	}
	for _, name := range []string{h.agent.Name, sinjectorName(h.agent)} {
		dep := &appsv1.Deployment{}
		if err := h.c.Get(h.t.Context(), client.ObjectKey{Namespace: tenantName, Name: name}, dep); err != nil {
			continue
		}
		dep.Status.ObservedGeneration = dep.Generation
		dep.Status.Replicas = *dep.Spec.Replicas
		dep.Status.ReadyReplicas = *dep.Spec.Replicas
		if err := h.c.Status().Update(h.t.Context(), dep); err != nil {
			h.t.Fatal(err)
		}
	}
	return result
}

// settle reconciles until the controller stops polling for readiness, then
// once more for the Deployment status changes its watch would deliver.
func (h *hibernation) settle() ctrl.Result {
	h.t.Helper()
	for range 5 {
		if result := h.reconcile(); result.RequeueAfter != 2*time.Second && result.RequeueAfter != wakePoll {
			return h.reconcile()
		}
	}
	h.t.Fatal("Agent did not settle")
	return ctrl.Result{}
}

func (h *hibernation) assertReplicas(want int32) {
	h.t.Helper()
	for _, name := range []string{h.agent.Name, sinjectorName(h.agent)} {
		dep := &appsv1.Deployment{}
		if err := h.c.Get(h.t.Context(), client.ObjectKey{Namespace: tenantName, Name: name}, dep); err != nil {
			h.t.Fatal(err)
		}
		if *dep.Spec.Replicas != want {
			h.t.Errorf("%s replicas = %d, want %d", name, *dep.Spec.Replicas, want)
		}
	}
}

func (h *hibernation) assertReady(status metav1.ConditionStatus, reason string) {
	h.t.Helper()
	agt := &agentzv1alpha1.Agent{}
	if err := h.c.Get(h.t.Context(), client.ObjectKeyFromObject(h.agent), agt); err != nil {
		h.t.Fatal(err)
	}
	ready := meta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeReady.String())
	if ready == nil || ready.Status != status || ready.Reason != reason {
		h.t.Fatalf("Ready condition = %+v, want %s with reason %s", ready, status, reason)
	}
	if meta.IsStatusConditionTrue(agt.Status.Conditions, agentzv1alpha1.ConditionTypeDegraded.String()) {
		h.t.Fatalf("Agent is Degraded: %+v", agt.Status.Conditions)
	}
}

func (h *hibernation) renewed() time.Time {
	h.t.Helper()
	lease := &coordinationv1.Lease{}
	key := client.ObjectKey{Namespace: tenantName, Name: h.agent.Name + agentzv1alpha1.AgentActivityLeaseSuffix}
	if err := h.c.Get(h.t.Context(), key, lease); err != nil {
		h.t.Fatal(err)
	}
	return lease.Spec.RenewTime.Time
}

// renewAgo stands in for a renewal d ago.
func (h *hibernation) renewAgo(d time.Duration) {
	h.t.Helper()
	lease := &coordinationv1.Lease{}
	key := client.ObjectKey{Namespace: tenantName, Name: h.agent.Name + agentzv1alpha1.AgentActivityLeaseSuffix}
	if err := h.c.Get(h.t.Context(), key, lease); err != nil {
		h.t.Fatal(err)
	}
	lease.Spec.RenewTime = &metav1.MicroTime{Time: time.Now().Add(-d)}
	if err := h.c.Update(h.t.Context(), lease); err != nil {
		h.t.Fatal(err)
	}
}

func TestNewAgentGetsRenewedLease(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout, time.Now())
	lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{
		Name:      h.agent.Name + agentzv1alpha1.AgentActivityLeaseSuffix,
		Namespace: tenantName,
	}}
	if err := h.c.Delete(t.Context(), lease); err != nil {
		t.Fatal(err)
	}
	h.settle()
	h.assertReplicas(1)
	if err := h.c.Get(t.Context(), client.ObjectKeyFromObject(lease), lease); err != nil {
		t.Fatal(err)
	}
	if !metav1.IsControlledBy(lease, h.agent) || lease.Labels[agentzv1alpha1.AgentActivityLeaseLabel] != h.agent.Name {
		t.Errorf("Lease owner %v and labels %v, want the Agent's", lease.OwnerReferences, lease.Labels)
	}
	if time.Since(lease.Spec.RenewTime.Time) > time.Minute {
		t.Errorf("new Lease renewed at %s, want now", lease.Spec.RenewTime)
	}
}

func TestIdleAgentSleepsAndWakes(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout, time.Now())
	h.settle()
	h.renewAgo(idleTimeout + time.Minute)

	if result := h.settle(); result.RequeueAfter != 0 {
		t.Errorf("asleep RequeueAfter = %s, want none until the Lease moves", result.RequeueAfter)
	}
	h.assertReplicas(0)
	h.assertReady(metav1.ConditionFalse, agentzv1alpha1.ReasonAsleep)
	calls := h.gateway.calls.Load()
	h.settle()
	if h.gateway.calls.Load() != calls {
		t.Error("checked the gateway again for an Agent that is already asleep")
	}

	h.renewAgo(0)
	if _, err := h.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.agent)}); err != nil {
		t.Fatal(err)
	}
	h.assertReady(metav1.ConditionFalse, agentzv1alpha1.ReasonWaking)
	h.settle()
	h.assertReplicas(1)
	h.assertReady(metav1.ConditionTrue, agentzv1alpha1.ReasonDeploymentReady)
}

// TestLongTurnRenewsEveryRecheck keeps an Agent awake through a turn its
// user started, long past the idle timeout, renewing the Lease each recheck.
func TestLongTurnRenewsEveryRecheck(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout, time.Now())
	h.settle()
	h.gateway.inFlight.Store(true)

	for range 3 {
		h.renewAgo(inFlightRecheck)
		calls := h.gateway.calls.Load()
		result := h.settle()
		h.assertReplicas(1)
		h.assertReady(metav1.ConditionTrue, agentzv1alpha1.ReasonDeploymentReady)
		if time.Since(h.renewed()) > requeueSlack {
			t.Fatalf("Lease renewed at %s, want now: in-flight work is activity", h.renewed())
		}
		if result.RequeueAfter <= inFlightRecheck-requeueSlack || result.RequeueAfter > inFlightRecheck {
			t.Errorf("RequeueAfter = %s, want %s", result.RequeueAfter, inFlightRecheck)
		}
		if got := h.gateway.calls.Load() - calls; got != 1 {
			t.Errorf("checked the gateway %d times, want once per recheck", got)
		}
	}
}

// TestAgentStaysUpAfterWorkEnds keeps an Agent awake a full idle timeout
// after the last check that saw its work.
func TestAgentStaysUpAfterWorkEnds(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout, time.Now())
	h.settle()
	h.gateway.inFlight.Store(true)
	h.renewAgo(idleTimeout + time.Minute)
	h.settle()
	h.gateway.inFlight.Store(false)

	for _, age := range []time.Duration{inFlightRecheck, idleTimeout - 30*time.Second} {
		h.renewAgo(age)
		busy := h.renewed()
		result := h.settle()
		h.assertReplicas(1)
		if !h.renewed().Equal(busy) {
			t.Errorf("Lease renewed at %s, want the last busy renewal at %s kept", h.renewed(), busy)
		}
		if want := min(inFlightRecheck, idleTimeout-age); result.RequeueAfter <= want-requeueSlack || result.RequeueAfter > want {
			t.Errorf("Lease %s old: RequeueAfter = %s, want %s", age, result.RequeueAfter, want)
		}
	}

	h.renewAgo(idleTimeout + time.Minute)
	h.settle()
	h.assertReplicas(0)
}

// TestRestartResumesRechecks derives every decision from the Lease's age, so
// a manager that restarts mid-turn picks up where the last one stopped, and a
// user-started turn is rechecked like any other.
func TestRestartResumesRechecks(t *testing.T) {
	t.Parallel()
	cases := map[string]restartCase{
		"recheck not yet due":      {age: 20 * time.Second, inFlight: true, replicas: 1, requeueIn: inFlightRecheck - 20*time.Second},
		"busy before expiry":       {age: idleTimeout - 10*time.Second, inFlight: true, checks: 1, replicas: 1, requeueIn: inFlightRecheck},
		"idle before expiry":       {age: idleTimeout - 10*time.Second, checks: 1, replicas: 1, requeueIn: 10 * time.Second},
		"expired while down, busy": {age: idleTimeout + time.Minute, inFlight: true, checks: 1, replicas: 1, requeueIn: inFlightRecheck},
		"expired while down, idle": {age: idleTimeout + time.Minute, checks: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHibernation(t, idleTimeout, time.Now())
			h.settle()
			h.renewAgo(tc.age)
			h.gateway.inFlight.Store(tc.inFlight)

			result, err := h.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.agent)})
			if err != nil {
				t.Fatal(err)
			}
			h.assertReplicas(tc.replicas)
			if got := h.gateway.calls.Load(); got != tc.checks {
				t.Errorf("checked the gateway %d times, want %d", got, tc.checks)
			}
			if renewed := time.Since(h.renewed()) < requeueSlack; renewed != (tc.checks == 1 && tc.inFlight) {
				t.Errorf("Lease renewed = %t, want it renewed only for work in flight", renewed)
			}
			if result.RequeueAfter <= tc.requeueIn-requeueSlack || result.RequeueAfter > tc.requeueIn {
				t.Errorf("RequeueAfter = %s, want %s", result.RequeueAfter, tc.requeueIn)
			}
		})
	}
}

func TestRunningWorkflowRunKeepsAgentAwake(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout, time.Now())
	h.settle()
	run := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run", Namespace: tenantName},
		Spec:       agentzv1alpha1.WorkflowRunSpec{AgentName: h.agent.Name},
		Status:     agentzv1alpha1.WorkflowRunStatus{Phase: agentzv1alpha1.WorkflowRunPhaseRunning},
	}
	if err := h.c.Create(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	h.renewAgo(idleTimeout + time.Minute)

	h.settle()
	h.assertReplicas(1)
	if time.Since(h.renewed()) > time.Minute {
		t.Errorf("Lease renewed at %s, want now", h.renewed())
	}
	if h.gateway.calls.Load() != 0 {
		t.Error("asked the gateway although a WorkflowRun is Running")
	}
}

// TestWorkAdmittedDuringCheckKeepsAgentAwake keeps an expired Agent awake when
// the gateway admits work, renewing the Lease, after reporting nothing in flight.
func TestWorkAdmittedDuringCheckKeepsAgentAwake(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout, time.Now())
	h.settle()
	h.renewAgo(idleTimeout + time.Minute)
	admit := func() {
		lease := &coordinationv1.Lease{}
		key := client.ObjectKey{Namespace: tenantName, Name: h.agent.Name + agentzv1alpha1.AgentActivityLeaseSuffix}
		if err := h.c.Get(t.Context(), key, lease); err != nil {
			t.Error(err)
			return
		}
		lease.Spec.RenewTime = &metav1.MicroTime{Time: time.Now()}
		if err := h.c.Update(t.Context(), lease); err != nil {
			t.Error(err)
		}
	}
	h.gateway.admit.Store(&admit)

	h.reconcile()
	h.assertReplicas(1)
}

func TestFailedInFlightCheckKeepsAgentAwake(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout, time.Now())
	h.settle()
	h.renewAgo(idleTimeout + time.Minute)
	expired := h.renewed()
	h.gateway.status.Store(http.StatusInternalServerError)

	result := h.settle()
	h.assertReplicas(1)
	h.assertReady(metav1.ConditionTrue, agentzv1alpha1.ReasonDeploymentReady)
	if result.RequeueAfter != inFlightRecheck {
		t.Errorf("RequeueAfter = %s, want %s", result.RequeueAfter, inFlightRecheck)
	}
	if !h.renewed().Equal(expired) {
		t.Error("renewed the Lease without knowing whether anything is in flight")
	}

	h.gateway.status.Store(http.StatusOK)
	h.settle()
	h.assertReplicas(0)
}

func TestEmptyIdleTimeoutNeverSleeps(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, 0, time.Now().Add(-30*24*time.Hour))
	if result := h.settle(); result.RequeueAfter != 0 {
		t.Errorf("RequeueAfter = %s, want none", result.RequeueAfter)
	}
	h.assertReplicas(1)
	if h.gateway.calls.Load() != 0 {
		t.Error("checked the gateway for an always-on Agent")
	}
}

// TestWakeWaitsForSleepToFinish keeps a woken Agent at zero replicas until
// its old pod can no longer write to the volume.
func TestWakeWaitsForSleepToFinish(t *testing.T) {
	t.Parallel()
	oldPod := func(h *hibernation) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name:              "agent-old",
			Namespace:         tenantName,
			Labels:            selectorLabels(h.agent),
			Finalizers:        []string{"test/terminating"},
			CreationTimestamp: metav1.Now(),
		}}
	}
	cases := map[string]stoppingCase{
		"scale-down not yet observed": {
			stop: func(h *hibernation, dep *appsv1.Deployment) {
				dep.Generation = 2
				dep.Status.ObservedGeneration = 1
			},
			finish: func(h *hibernation, dep *appsv1.Deployment) {
				dep.Status.ObservedGeneration = 2
			},
		},
		"ReplicaSet still counts a pod": {
			stop: func(h *hibernation, dep *appsv1.Deployment) {
				dep.Status.Replicas = 1
			},
			finish: func(h *hibernation, dep *appsv1.Deployment) {
				dep.Status.Replicas = 0
			},
		},
		"old pod not yet deleted": {
			stop: func(h *hibernation, _ *appsv1.Deployment) {
				if err := h.c.Create(h.t.Context(), oldPod(h)); err != nil {
					h.t.Fatal(err)
				}
			},
			finish: func(h *hibernation, _ *appsv1.Deployment) {
				pod := oldPod(h)
				if err := h.c.Get(h.t.Context(), client.ObjectKeyFromObject(pod), pod); err != nil {
					h.t.Fatal(err)
				}
				pod.Status.Phase = corev1.PodFailed
				if err := h.c.Status().Update(h.t.Context(), pod); err != nil {
					h.t.Fatal(err)
				}
			},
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
			h := newHibernation(t, idleTimeout, time.Now())
			h.settle()
			h.renewAgo(idleTimeout + time.Minute)
			h.settle()
			h.assertReplicas(0)

			change := func(apply func(*hibernation, *appsv1.Deployment)) {
				dep := &appsv1.Deployment{}
				if err := h.c.Get(t.Context(), client.ObjectKeyFromObject(h.agent), dep); err != nil {
					t.Fatal(err)
				}
				apply(h, dep)
				status := dep.Status
				if err := h.c.Update(t.Context(), dep); err != nil {
					t.Fatal(err)
				}
				dep.Status = status
				if err := h.c.Status().Update(t.Context(), dep); err != nil {
					t.Fatal(err)
				}
			}
			change(tc.stop)
			sinjector := &appsv1.Deployment{}
			if err := h.c.Get(t.Context(), client.ObjectKey{Namespace: tenantName, Name: sinjectorName(h.agent)}, sinjector); err != nil {
				t.Fatal(err)
			}
			sinjector.Status.ReadyReplicas = 1
			if err := h.c.Status().Update(t.Context(), sinjector); err != nil {
				t.Fatal(err)
			}
			h.renewAgo(0)
			for range 3 {
				result, err := h.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.agent)})
				if err != nil {
					t.Fatal(err)
				}
				if result.RequeueAfter != wakePoll {
					t.Fatalf("RequeueAfter = %s, want a recheck while the Agent stops", result.RequeueAfter)
				}
			}
			dep := &appsv1.Deployment{}
			if err := h.c.Get(t.Context(), client.ObjectKeyFromObject(h.agent), dep); err != nil {
				t.Fatal(err)
			}
			if *dep.Spec.Replicas != 0 {
				t.Fatal("scaled the Agent up while its old pod may still write to the volume")
			}
			h.assertReady(metav1.ConditionFalse, agentzv1alpha1.ReasonWaking)

			change(tc.finish)
			h.settle()
			h.assertReplicas(1)
			h.assertReady(metav1.ConditionTrue, agentzv1alpha1.ReasonDeploymentReady)
		})
	}
}

// TestOnlySleepingAgentsReconcileOnRenewal keeps a busy user's renewals from
// reconciling an Agent that is already awake.
func TestOnlySleepingAgentsReconcileOnRenewal(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout, time.Now())
	h.settle()
	lease := &coordinationv1.Lease{}
	key := client.ObjectKey{Namespace: tenantName, Name: h.agent.Name + agentzv1alpha1.AgentActivityLeaseSuffix}
	if err := h.c.Get(t.Context(), key, lease); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.SetControllerReference(h.agent, lease, h.r.Scheme); err != nil {
		t.Fatal(err)
	}
	if got := h.r.agentForWake(t.Context(), lease); len(got) != 0 {
		t.Fatalf("awake Agent enqueued %v", got)
	}

	h.renewAgo(idleTimeout + time.Minute)
	h.settle()
	h.assertReplicas(0)
	want := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.agent)}
	if got := h.r.agentForWake(t.Context(), lease); len(got) != 1 || got[0] != want {
		t.Fatalf("sleeping Agent enqueued %v, want %v", got, want)
	}
}

// wakeCase is a waking Agent's pods, whether its wake had failed, and the
// Progressing reason they show.
type wakeCase struct {
	pods      []corev1.Pod
	sinjector []corev1.Pod
	failed    bool
	want      string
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
	pod := func(node string, init, containers []corev1.ContainerStatus, conditions ...corev1.PodCondition) corev1.Pod {
		pod := corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(now.Add(-stuckLimit))},
			Spec:       corev1.PodSpec{NodeName: node},
			Status: corev1.PodStatus{
				Phase:                 corev1.PodPending,
				InitContainerStatuses: init,
				ContainerStatuses:     containers,
				Conditions:            conditions,
			},
		}
		if node != "" {
			pod.Status.StartTime = &pod.CreationTimestamp
		}
		return pod
	}
	unschedulable := func(since time.Duration) corev1.PodCondition {
		return corev1.PodCondition{
			Type:               corev1.PodScheduled,
			Status:             corev1.ConditionFalse,
			Reason:             corev1.PodReasonUnschedulable,
			LastTransitionTime: metav1.NewTime(now.Add(-since)),
		}
	}
	agent := func(state corev1.ContainerState) []corev1.ContainerStatus {
		return []corev1.ContainerStatus{{Name: "agent", State: state}, {Name: "filesystem", State: running}}
	}
	started := func(pod corev1.Pod, ago time.Duration) corev1.Pod {
		pod.CreationTimestamp = metav1.NewTime(now.Add(-ago))
		pod.Status.StartTime = &pod.CreationTimestamp
		return pod
	}
	terminating := pod("node", nil, agent(waiting("ImagePullBackOff")))
	terminating.DeletionTimestamp = &metav1.Time{Time: now}
	restarted := pod("node", nil, agent(running))
	restarted.Status.ContainerStatuses[0].RestartCount = 1
	initialized := pod("node", []corev1.ContainerStatus{{
		Name:  "nix-store-init",
		Ready: true,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
	}}, agent(running))
	initialized.Status.InitContainerStatuses[0].RestartCount = 1

	crashingInit := []corev1.ContainerStatus{{Name: "home-init", State: waiting("CrashLoopBackOff")}}

	cases := map[string]wakeCase{
		"no pod yet": {want: agentzv1alpha1.ReasonScheduling},
		"waiting for a node": {
			pods: []corev1.Pod{pod("", nil, nil, unschedulable(time.Minute))},
			want: agentzv1alpha1.ReasonScheduling,
		},
		"no node for too long": {
			pods: []corev1.Pod{pod("", nil, nil, unschedulable(unschedulableLimit))},
			want: agentzv1alpha1.ReasonWakeFailed,
		},
		"just bound": {
			pods: []corev1.Pod{pod("node", nil, nil)},
			want: agentzv1alpha1.ReasonLoading,
		},
		"init containers running": {
			pods: []corev1.Pod{pod("node", nil, agent(waiting("PodInitializing")))},
			want: agentzv1alpha1.ReasonLoading,
		},
		"pulling the image": {
			pods: []corev1.Pod{pod("node", nil, agent(waiting("ContainerCreating")))},
			want: agentzv1alpha1.ReasonLoading,
		},
		"running, not ready": {
			pods: []corev1.Pod{pod("node", nil, agent(running))},
			want: agentzv1alpha1.ReasonStarting,
		},
		"init container retried once": {
			pods: []corev1.Pod{initialized},
			want: agentzv1alpha1.ReasonStarting,
		},
		"running again after a crash": {
			pods: []corev1.Pod{restarted},
			want: agentzv1alpha1.ReasonStarting,
		},
		"image pull failed once": {
			pods: []corev1.Pod{started(pod("node", nil, agent(waiting("ErrImagePull"))), time.Second)},
			want: agentzv1alpha1.ReasonLoading,
		},
		"first crash backing off": {
			pods: []corev1.Pod{started(pod("node", nil, agent(waiting("CrashLoopBackOff"))), time.Second)},
			want: agentzv1alpha1.ReasonLoading,
		},
		"image cannot be pulled": {
			pods: []corev1.Pod{pod("node", nil, agent(waiting("ErrImagePull")))},
			want: agentzv1alpha1.ReasonWakeFailed,
		},
		"image pull backing off": {
			pods: []corev1.Pod{pod("node", nil, agent(waiting("ImagePullBackOff")))},
			want: agentzv1alpha1.ReasonWakeFailed,
		},
		"secret missing": {
			pods: []corev1.Pod{pod("node", nil, agent(waiting("CreateContainerConfigError")))},
			want: agentzv1alpha1.ReasonWakeFailed,
		},
		"crash loops": {
			pods: []corev1.Pod{pod("node", nil, agent(waiting("CrashLoopBackOff")))},
			want: agentzv1alpha1.ReasonWakeFailed,
		},
		"init container crash loops": {
			pods: []corev1.Pod{pod("node", crashingInit, agent(waiting("PodInitializing")))},
			want: agentzv1alpha1.ReasonWakeFailed,
		},
		"never ready": {
			pods: []corev1.Pod{started(pod("node", nil, agent(waiting("ContainerCreating"))), wakeLimit)},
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
		"replacement beside a leaving pod": {
			pods: []corev1.Pod{terminating, pod("node", nil, agent(running))},
			want: agentzv1alpha1.ReasonStarting,
		},
		"sinjector waiting for a node": {
			sinjector: []corev1.Pod{pod("", nil, nil, unschedulable(time.Minute))},
			want:      agentzv1alpha1.ReasonScheduling,
		},
		"no node for the sinjector for too long": {
			sinjector: []corev1.Pod{pod("", nil, nil, unschedulable(unschedulableLimit))},
			want:      agentzv1alpha1.ReasonWakeFailed,
		},
		"sinjector ready long before the Agent": {
			pods:      []corev1.Pod{pod("node", nil, agent(running))},
			sinjector: []corev1.Pod{started(pod("node", nil, nil, corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue}), wakeLimit)},
			want:      agentzv1alpha1.ReasonStarting,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, cause := wakeProgress(tc.pods, tc.sinjector, tc.failed, now)
			if got != tc.want {
				t.Fatalf("wakeProgress() = %s, want %s", got, tc.want)
			}
			if (cause != "") != (got == agentzv1alpha1.ReasonWakeFailed && !tc.failed) {
				t.Errorf("cause = %q for %s", cause, got)
			}
		})
	}
}

// TestTryAgainRestartsFailedWake fails a wake whose image cannot be pulled,
// keeps it failed through activity and a crash loop's running moments,
// restarts it like a sleep and a wake once only for a request to retry that
// failure, and lets an unused failed Agent fall asleep.
func TestTryAgainRestartsFailedWake(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout, time.Now())
	h.settle()
	h.renewAgo(idleTimeout + time.Minute)
	h.settle()
	sinjector := &appsv1.Deployment{}
	if err := h.c.Get(t.Context(), client.ObjectKey{Namespace: tenantName, Name: sinjectorName(h.agent)}, sinjector); err != nil {
		t.Fatal(err)
	}
	sinjector.Status.ReadyReplicas = 1
	if err := h.c.Status().Update(t.Context(), sinjector); err != nil {
		t.Fatal(err)
	}
	reconcile := func() ctrl.Result {
		t.Helper()
		result, err := h.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.agent)})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	agentReplicas := func() int32 {
		t.Helper()
		dep := &appsv1.Deployment{}
		if err := h.c.Get(t.Context(), client.ObjectKeyFromObject(h.agent), dep); err != nil {
			t.Fatal(err)
		}
		return *dep.Spec.Replicas
	}
	agent := func() *agentzv1alpha1.Agent {
		t.Helper()
		agt := &agentzv1alpha1.Agent{}
		if err := h.c.Get(t.Context(), client.ObjectKeyFromObject(h.agent), agt); err != nil {
			t.Fatal(err)
		}
		return agt
	}
	conditions := func() (ready, progressing, degraded *metav1.Condition) {
		t.Helper()
		agt := agent()
		return meta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeReady.String()),
			meta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeProgressing.String()),
			meta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeDegraded.String())
	}
	assertFailed := func() {
		t.Helper()
		ready, progressing, degraded := conditions()
		wakeFailed := degraded.Status == metav1.ConditionTrue && degraded.Reason == agentzv1alpha1.ReasonWakeFailed
		if ready.Reason != agentzv1alpha1.ReasonWaking || progressing.Status != metav1.ConditionFalse || !wakeFailed {
			t.Fatalf("conditions = %+v %+v %+v, want a failed wake", ready, progressing, degraded)
		}
	}
	lease := func() *coordinationv1.Lease {
		t.Helper()
		lease := &coordinationv1.Lease{}
		key := client.ObjectKey{Namespace: tenantName, Name: h.agent.Name + agentzv1alpha1.AgentActivityLeaseSuffix}
		if err := h.c.Get(t.Context(), key, lease); err != nil {
			t.Fatal(err)
		}
		return lease
	}
	retry := func(failedWake string) {
		t.Helper()
		l := lease()
		metav1.SetMetaDataAnnotation(&l.ObjectMeta, agentzv1alpha1.AgentWakeRetryAnnotation, failedWake)
		if err := h.c.Update(t.Context(), l); err != nil {
			t.Fatal(err)
		}
	}
	started := metav1.NewTime(time.Now().Add(-stuckLimit))
	failingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "agent-new",
			Namespace:         tenantName,
			Labels:            selectorLabels(h.agent),
			CreationTimestamp: started,
		},
		Spec: corev1.PodSpec{NodeName: "node"},
		Status: corev1.PodStatus{
			Phase:     corev1.PodPending,
			StartTime: &started,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "agent",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
			}},
		},
	}

	h.renewAgo(0)
	if result := reconcile(); result.RequeueAfter != wakePoll || agentReplicas() != 1 {
		t.Fatalf("waking Agent has %d replicas and rechecks in %s", agentReplicas(), result.RequeueAfter)
	}
	if err := h.c.Create(t.Context(), failingPod.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	if result := reconcile(); result.RequeueAfter == wakePoll {
		t.Error("kept polling an Agent whose wake failed")
	}
	assertFailed()
	failedWake := agent().Status.FailedWake()

	pod := &corev1.Pod{}
	if err := h.c.Get(t.Context(), client.ObjectKeyFromObject(failingPod), pod); err != nil {
		t.Fatal(err)
	}
	pod.Status.ContainerStatuses[0].State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	if err := h.c.Status().Update(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	h.renewAgo(0)
	retry("2006-01-02T15:04:05Z")
	l := lease()
	if err := ctrl.SetControllerReference(h.agent, l, h.r.Scheme); err != nil {
		t.Fatal(err)
	}
	if got := h.r.agentForWake(t.Context(), l); len(got) != 1 {
		t.Fatal("a Lease change after a failed wake does not reconcile the Agent")
	}
	reconcile()
	if agentReplicas() != 1 {
		t.Fatal("restarted a failed wake on activity or another failure's retry")
	}
	assertFailed()

	retry(failedWake)
	reconcile()
	if agentReplicas() != 0 {
		t.Fatal("did not stop the failed pod when asked to try again")
	}
	if err := h.c.Delete(t.Context(), failingPod.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	reconcile()
	_, progressing, _ := conditions()
	if progressing.Status != metav1.ConditionTrue || progressing.Reason != agentzv1alpha1.ReasonScheduling {
		t.Fatalf("Progressing = %+v once the failed pod is gone, want a new wake", progressing)
	}
	reconcile()
	if agentReplicas() != 1 {
		t.Fatal("did not start the Agent again after its failed pod stopped")
	}

	// The next failure would carry a later time; the test runs within a second.
	retry("")
	if err := h.c.Create(t.Context(), failingPod.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	reconcile()
	assertFailed()
	h.renewAgo(idleTimeout + time.Minute)
	reconcile()
	h.assertReady(metav1.ConditionFalse, agentzv1alpha1.ReasonAsleep)
}
