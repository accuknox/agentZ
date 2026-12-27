package agent

import (
	"context"
	"net/http"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// newWorkerHibernation is newHibernation on a customer cluster.
func newWorkerHibernation(t *testing.T, idle time.Duration) *hibernation {
	t.Helper()
	h := newHibernation(t, idle)
	h.r.CustomerCluster = true
	return h
}

// upgrade replaces the manager with one from another release.
func (h *hibernation) upgrade(image string) {
	h.r.Config.AgentDefaultImage = image
	h.r.Config.ControllerImage = image
}

func (h *hibernation) assertImage(want string) {
	h.t.Helper()
	for _, name := range []string{h.agent.Name, sinjectorName(h.agent)} {
		pod := h.deployment(name).Spec.Template.Spec
		for _, container := range append(pod.InitContainers, pod.Containers...) {
			if container.Image != want {
				h.t.Errorf("%s/%s runs %s, want %s", name, container.Name, container.Image, want)
			}
		}
	}
}

func TestReleaseWaitsForWorkInFlight(t *testing.T) {
	t.Parallel()
	for name, idle := range map[string]time.Duration{"idle timeout": idleTimeout, "always awake": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newWorkerHibernation(t, idle)
			h.upgrade("old")
			h.settle()
			h.assertImage("old")
			before := h.deployment(h.agent.Name).Spec.Template

			// Work was admitted after the updater found the cluster idle.
			h.gateway.inFlight.Store(true)
			h.upgrade("new")
			for range 3 {
				h.renewAgo(2 * inFlightRecheck)
				h.reconcile()
				h.assertReplicas(1)
				h.assertImage("old")
			}
			after := h.deployment(h.agent.Name).Spec.Template
			if before.Annotations["agentz.accuknox.com/config-hash"] != after.Annotations["agentz.accuknox.com/config-hash"] {
				t.Error("the release restarted a busy agent")
			}

			h.gateway.inFlight.Store(false)
			h.renewAgo(2 * inFlightRecheck)
			h.reconcile()
			h.assertReplicas(0)
			if !h.asleepMarked() {
				t.Error("stopped without ordering the sleep with new work")
			}
			h.settle()
			h.assertReplicas(1)
			h.assertImage("new")
		})
	}
}

// TestHeldAgentIsNotAskedWhileItRestarts keeps the pod events of a restart
// from each asking an Agent that cannot answer.
func TestHeldAgentIsNotAskedWhileItRestarts(t *testing.T) {
	t.Parallel()
	h := newWorkerHibernation(t, idleTimeout)
	h.upgrade("old")
	h.settle()
	h.upgrade("new")
	h.reconcile()
	h.renewAgo(2 * inFlightRecheck)
	h.step()
	h.assertReplicas(0)
	asked := h.gateway.calls.Load()

	h.gateway.status.Store(http.StatusInternalServerError)
	for range 3 {
		h.step()
	}
	if h.replicas(h.agent.Name) != 0 {
		t.Fatal("started the new pod beside the old one")
	}
	stopped := func(dep *appsv1.Deployment) { dep.Status.Replicas, dep.Status.ReadyReplicas = 0, 0 }
	h.updateDeployment(h.agent.Name, stopped)
	for range 3 {
		h.step()
	}
	h.assertReplicas(1)
	h.assertImage("new")
	if got := h.gateway.calls.Load() - asked; got != 0 {
		t.Errorf("asked a restarting agent whether it is idle %d times", got)
	}

	h.gateway.status.Store(http.StatusOK)
	h.gateway.inFlight.Store(true)
	h.settle()
	h.renewAgo(2 * inFlightRecheck)
	h.step()
	if h.gateway.calls.Load() == asked {
		t.Error("stopped asking once the agent was ready")
	}
	h.assertReplicas(1)
}

// TestUnreadyAgentStaysUpInDoubt keeps an Agent whose readiness fails mid-turn.
func TestUnreadyAgentStaysUpInDoubt(t *testing.T) {
	t.Parallel()
	h := newWorkerHibernation(t, idleTimeout)
	h.settle()
	h.gateway.status.Store(http.StatusInternalServerError)
	h.updateDeployment(h.agent.Name, func(dep *appsv1.Deployment) { dep.Status.ReadyReplicas = 0 })
	h.step()
	for _, age := range []time.Duration{2 * inFlightRecheck, expired} {
		h.renewAgo(age)
		h.step()
		h.assertReplicas(1)
		if h.asleepMarked() {
			t.Errorf("marked asleep %s after its last activity without an answer", age)
		}
	}
	if h.gateway.calls.Load() != 1 {
		t.Errorf("asked %d times, want only before it could stop", h.gateway.calls.Load())
	}
}

func TestWorkAdmittedAsReleaseRestartsAgent(t *testing.T) {
	t.Parallel()
	h := newWorkerHibernation(t, idleTimeout)
	h.upgrade("old")
	h.settle()
	h.upgrade("new")
	h.reconcile()
	h.renewAgo(2 * inFlightRecheck)
	h.renewBefore(func(obj client.Object) bool {
		_, ok := obj.(*coordinationv1.Lease)
		return ok
	})
	h.step()
	h.assertReplicas(1)
	h.assertImage("old")
}

func TestHeldImagesKeepOtherChanges(t *testing.T) {
	t.Parallel()
	h := newWorkerHibernation(t, idleTimeout)
	h.upgrade("old")
	h.settle()
	h.gateway.inFlight.Store(true)
	h.upgrade("new")
	h.reconcile()

	tenant := &agentzv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: tenantName}}
	if err := h.c.Get(t.Context(), client.ObjectKeyFromObject(tenant), tenant); err != nil {
		t.Fatal(err)
	}
	tenant.Spec.TierSpec.Agents.Limit.Memory = resource.MustParse("3Gi")
	if err := h.c.Update(t.Context(), tenant); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	h.assertImage("old")
	got := h.deployment(h.agent.Name).Spec.Template.Spec.Resources.Limits.Memory().String()
	if got != "3Gi" {
		t.Errorf("memory limit = %s, want the new one", got)
	}
}

func TestStuckAgentTakesNewImage(t *testing.T) {
	t.Parallel()
	h := newWorkerHibernation(t, idleTimeout)
	h.upgrade("broken")
	h.settle()
	h.gateway.inFlight.Store(true)
	unready := func(dep *appsv1.Deployment) { dep.Status.ReadyReplicas = 0 }
	h.updateDeployment(h.agent.Name, unready)
	h.updateDeployment(sinjectorName(h.agent), unready)
	h.upgrade("fixed")
	h.step()
	h.updateDeployment(sinjectorName(h.agent), func(dep *appsv1.Deployment) { dep.Status.ReadyReplicas = 1 })
	h.step()
	h.assertReplicas(1)
	h.assertImage("fixed")
}

// TestHostedTakesNewImagesAtOnce keeps releases and environments on Hosted from
// waiting for work in flight.
func TestHostedTakesNewImagesAtOnce(t *testing.T) {
	t.Parallel()
	for name, idle := range map[string]time.Duration{"idle timeout": idleTimeout, "always awake": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHibernation(t, idle)
			h.upgrade("old")
			h.settle()
			h.gateway.inFlight.Store(true)

			const environment = "registry.test/environment:new"
			sandbox := &agentzv1alpha1.Sandbox{}
			err := h.c.Get(t.Context(), client.ObjectKey{Namespace: tenantName, Name: "sandbox"}, sandbox)
			if err != nil {
				t.Fatal(err)
			}
			sandbox.Status = environmentStatus(agentzv1alpha1.SandboxReasonEnvironmentBuilt, "", environment)
			if err := h.c.Update(t.Context(), sandbox); err != nil {
				t.Fatal(err)
			}
			h.upgrade("new")
			h.step()
			h.assertReplicas(1)
			h.assertImage("new")
			if got := mountedEnvironmentImage(h.deployment(h.agent.Name)); got != environment {
				t.Errorf("environment = %s, want %s", got, environment)
			}
			for _, name := range []string{h.agent.Name, sinjectorName(h.agent)} {
				if h.deployment(name).Annotations[imagesHeldAnnotation] != "" {
					t.Errorf("%s holds its images", name)
				}
			}
		})
	}
}

// TestHostedActivityReadsNoDeployment keeps image holds from adding reads to
// the idle checks of an Agent on Hosted.
func TestHostedActivityReadsNoDeployment(t *testing.T) {
	t.Parallel()
	h := newHibernation(t, idleTimeout)
	h.settle()
	h.renewAgo(2 * inFlightRecheck)
	reads := 0
	h.r.Client = interceptor.NewClient(h.c, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*appsv1.Deployment); ok {
				reads++
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	for _, idle := range []time.Duration{idleTimeout, 0} {
		replicas, _, err := h.r.reconcileActivity(t.Context(), h.agent, idle)
		if err != nil || replicas != 1 {
			t.Fatalf("reconcileActivity(%s) = %d, %v", idle, replicas, err)
		}
	}
	if reads != 0 {
		t.Errorf("read %d Deployments before the idle timeout", reads)
	}
}
