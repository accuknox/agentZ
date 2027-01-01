package agent

import (
	"errors"
	"slices"
	"testing"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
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

// TestLoginPortAdmitsOnlyTheBrowsersPod keeps step and chat workers, which use
// the same proxy, away from website logins.
func TestLoginPortAdmitsOnlyTheBrowsersPod(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		agt := testAgent(agentzv1alpha1.AgentSpec{
			Browser: agentzv1alpha1.BrowserConfig{Enabled: enabled},
		})
		r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)
		if err := r.reconcileSinjectorPolicy(t.Context(), agt, nil); err != nil {
			t.Fatal(err)
		}
		if err := r.reconcileSinjectorService(t.Context(), agt); err != nil {
			t.Fatal(err)
		}
		key := client.ObjectKey{Namespace: agt.Namespace, Name: sinjectorName(agt)}
		policy := &ciliumv2.CiliumNetworkPolicy{}
		service := &corev1.Service{}
		err := errors.Join(r.Get(t.Context(), key, policy), r.Get(t.Context(), key, service))
		if err != nil {
			t.Fatal(err)
		}
		isLogin := func(port ciliumapi.PortProtocol) bool { return port.Port == "4097" }
		var sources []string
		for _, ingress := range policy.Spec.Ingress {
			for _, ports := range ingress.ToPorts {
				if !slices.ContainsFunc(ports.Ports, isLogin) {
					continue
				}
				if len(ingress.FromEntities) > 0 {
					t.Errorf("entities %v reach logins", ingress.FromEntities)
				}
				for _, from := range ingress.FromEndpoints {
					sources = append(sources, from.String())
				}
			}
		}
		var want []string
		if enabled {
			want = []string{networkpolicy.AgentPods(agt.Namespace, agt.Name, agt.Name).String()}
		}
		if !slices.Equal(sources, want) {
			t.Errorf("browser %t: login sources = %v, want %v", enabled, sources, want)
		}
		exposed := slices.ContainsFunc(service.Spec.Ports, func(port corev1.ServicePort) bool { return port.Port == 4097 })
		reachable := slices.ContainsFunc(sinjectorEgressRule(agt).ToPorts[0].Ports, isLogin)
		if exposed != enabled || reachable != enabled {
			t.Errorf("browser %t: service port = %t, agent egress = %t", enabled, exposed, reachable)
		}
	}
}

// TestSinjectorRolloutAnnotationSurvivesReconcile keeps a manual rollout restart across reconciles.
func TestSinjectorRolloutAnnotationSurvivesReconcile(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{})
	agt.Annotations = map[string]string{"agent.example/keep": "yes"}
	r := newTestReconciler(t, agentzv1alpha1.TenantSpec{}, agt)
	tier := agentzv1alpha1.TierSpec{}
	err := r.reconcileSinjectorDeployment(t.Context(), agt, tier, 1, nil, nil)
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
	err = r.reconcileSinjectorDeployment(t.Context(), agt, tier, 1, nil, nil)
	if err != nil {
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
