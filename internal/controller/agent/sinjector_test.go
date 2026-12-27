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

func TestSinjectorPolicy(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{})
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)
	hosts := []sandboxutil.Host{{Kind: sandboxutil.HostKindCIDR, Value: "0.0.0.0/0"}}
	if err := r.reconcileSinjectorPolicy(t.Context(), agt, hosts); err != nil {
		t.Fatal(err)
	}
	policy := &ciliumv2.CiliumNetworkPolicy{}
	key := client.ObjectKey{Namespace: agt.Namespace, Name: sinjectorName(agt)}
	if err := r.Get(t.Context(), key, policy); err != nil {
		t.Fatal(err)
	}
	if err := policy.Spec.Sanitize(); err != nil {
		t.Fatal(err)
	}
	assertPublicEgress(t, policy.Spec, "0.0.0.0/0")
	assertNodesDeniedExceptAPI(t, policy.Spec)

	var sources []string
	for _, ingress := range policy.Spec.Ingress {
		for _, from := range ingress.FromEndpoints {
			sources = append(sources, from.String())
		}
	}
	accounts := []string{agt.Name, agt.Name + agentzv1alpha1.StepWorkerSuffix, agt.Name + agentzv1alpha1.ChatWorkerSuffix}
	for _, account := range accounts {
		want := networkpolicy.AgentPods(agt.Namespace, agt.Name, account).String()
		if !slices.Contains(sources, want) {
			t.Fatalf("sinjector sources = %v, want %s", sources, account)
		}
	}
	if len(sources) != 3 {
		t.Fatalf("sinjector sources = %v, want only the Agent and its workers", sources)
	}
}

// TestSinjectorRolloutAnnotationSurvivesReconcile keeps a manual rollout restart across reconciles.
func TestSinjectorRolloutAnnotationSurvivesReconcile(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{})
	agt.Annotations = map[string]string{"agent.example/keep": "yes"}
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)
	tier := agentzv1alpha1.TierSpec{}
	err := r.reconcileSinjectorDeployment(t.Context(), agt, tier, 1, nil, networkpolicy.Destinations{})
	if err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKey{Namespace: agt.Namespace, Name: sinjectorName(agt)}
	dep := &appsv1.Deployment{}
	if err := r.Get(t.Context(), key, dep); err != nil {
		t.Fatal(err)
	}
	const restartedAt = "2026-12-14T06:10:36Z"
	dep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] = restartedAt
	if err := r.Update(t.Context(), dep); err != nil {
		t.Fatal(err)
	}
	if err := r.reconcileSinjectorDeployment(t.Context(), agt, tier, 1, nil, networkpolicy.Destinations{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(t.Context(), key, dep); err != nil {
		t.Fatal(err)
	}
	got := dep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"]
	if got != restartedAt {
		t.Fatalf("restartedAt = %q, want %q", got, restartedAt)
	}
	if _, mutated := agt.Annotations["kubectl.kubernetes.io/restartedAt"]; mutated {
		t.Fatal("reconcile mutated Agent annotations")
	}
}
