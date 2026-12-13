package agent

import (
	"slices"
	"testing"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestSinjectorAdmitsWorkers keeps authorized egress for the Agent and both
// worker identities, and for no other pod.
func TestSinjectorAdmitsWorkers(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{})
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)
	if err := r.reconcileSinjectorPolicy(t.Context(), agt, []string{"api.example.com"}); err != nil {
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
