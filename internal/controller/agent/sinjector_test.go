package agent

import (
	"slices"
	"testing"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/sandboxutil"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestSinjectorAdmitsWorkers keeps authorized egress for the Agent and both
// worker identities, and for no other pod.
func TestSinjectorAdmitsWorkers(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{})
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)
	hosts := []sandboxutil.Host{{Kind: sandboxutil.HostKindDomain, Value: "api.example.com"}}
	if err := r.reconcileSinjectorPolicy(t.Context(), agt, hosts); err != nil {
		t.Fatal(err)
	}
	policy := &ciliumv2.CiliumNetworkPolicy{}
	if err := r.Get(t.Context(), client.ObjectKey{Namespace: agt.Namespace, Name: sinjectorName(agt)}, policy); err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, ingress := range policy.Spec.Ingress {
		for _, from := range ingress.FromEndpoints {
			sources = append(sources, from.String())
		}
	}
	for _, account := range []string{agt.Name, agt.Name + agentzv1alpha1.StepWorkerSuffix, agt.Name + agentzv1alpha1.ChatWorkerSuffix} {
		want := networkpolicy.AgentPods(agt.Namespace, agt.Name, account).String()
		if !slices.Contains(sources, want) {
			t.Fatalf("sinjector sources = %v, want %s", sources, account)
		}
	}
	if len(sources) != 3 {
		t.Fatalf("sinjector sources = %v, want only the Agent and its workers", sources)
	}
}

// TestSinjectorTunnelsOnlyToAllowedHosts hands the sinjector the canonical
// Sandbox hosts its proxy may reach.
func TestSinjectorTunnelsOnlyToAllowedHosts(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{})
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)
	hosts, err := sandboxutil.ParseHostList([]string{"*.Example.com", "203.0.113.0/24", "api.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	args := r.buildSinjectorDeployment(agt, agentzv1alpha1.TierSpec{}, 1, hosts).Spec.Template.Spec.Containers[0].Args
	want := []string{"--allowed-host", "*.example.com", "--allowed-host", "203.0.113.0/24", "--allowed-host", "api.example.com"}
	if !slices.Equal(args[len(args)-len(want):], want) {
		t.Fatalf("sinjector args = %v, want them to end with %v", args, want)
	}
}

func TestSinjectorRolloutAnnotationSurvivesReconcile(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{})
	agt.Annotations = map[string]string{"agent.example/keep": "yes"}
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)
	if err := r.reconcileSinjectorDeployment(t.Context(), agt, agentzv1alpha1.TierSpec{}, 1, nil); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKey{Namespace: agt.Namespace, Name: sinjectorName(agt)}
	dep := &appsv1.Deployment{}
	if err := r.Get(t.Context(), key, dep); err != nil {
		t.Fatal(err)
	}
	probe := dep.Spec.Template.Spec.Containers[0].ReadinessProbe
	if probe == nil || probe.TCPSocket == nil || probe.TCPSocket.Port.IntVal != 4096 {
		t.Fatalf("readiness probe = %+v, want TCP on 4096", probe)
	}
	const restartedAt = "2026-12-14T06:10:36Z"
	dep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] = restartedAt
	if err := r.Update(t.Context(), dep); err != nil {
		t.Fatal(err)
	}
	if err := r.reconcileSinjectorDeployment(t.Context(), agt, agentzv1alpha1.TierSpec{}, 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(t.Context(), key, dep); err != nil {
		t.Fatal(err)
	}
	if got := dep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"]; got != restartedAt {
		t.Fatalf("restartedAt = %q, want %q", got, restartedAt)
	}
	if got := dep.Spec.Template.Annotations["agent.example/keep"]; got != "yes" {
		t.Fatalf("agent annotation = %q, want yes", got)
	}
	if _, mutated := agt.Annotations["kubectl.kubernetes.io/restartedAt"]; mutated {
		t.Fatal("reconcile mutated Agent annotations")
	}
}
