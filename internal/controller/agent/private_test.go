package agent

import (
	"net/netip"
	"slices"
	"testing"

	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestPrivateDestinationsReachOnlyTheirSandbox opens the named Service and
// network for the agent on a customer cluster, and rejects both on Hosted.
func TestPrivateDestinationsReachOnlyTheirSandbox(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "team"},
			Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(9376)}},
			},
		},
	).Build()
	agt := testAgent(agentzv1alpha1.AgentSpec{})
	allowed := sandboxConfig{
		AllowedHosts: []string{"api.team.svc.cluster.local", "10.20.0.0/16", "llm.corp.internal"},
	}

	if _, err := (&Reconciler{Client: kube}).buildEgressPolicySpec(t.Context(), agt, allowed); err == nil {
		t.Fatal("Hosted built a policy for private destinations")
	}

	worker := &Reconciler{
		Client: kube,
		Config: RuntimeConfig{Destinations: networkpolicy.Destinations{Private: true}},
	}
	open := func(cfg sandboxConfig) (services []string, cidrs []ciliumapi.CIDR, names []string) {
		t.Helper()
		spec, err := worker.buildEgressPolicySpec(t.Context(), agt, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := spec.DeepCopy().Sanitize(); err != nil {
			t.Fatal(err)
		}
		for _, rule := range spec.Egress {
			for _, service := range rule.ToServices {
				services = append(
					services,
					service.K8sService.Namespace+"/"+service.K8sService.ServiceName+":"+rule.ToPorts[0].Ports[0].Port,
				)
			}
			for _, cidr := range rule.ToCIDRSet {
				cidrs = append(cidrs, cidr.Cidr)
			}
			for _, name := range rule.ToFQDNs {
				names = append(names, name.MatchName)
			}
		}
		return services, cidrs, names
	}
	services, cidrs, names := open(allowed)
	unexpected := !slices.Equal(services, []string{"team/api:9376"}) || !slices.Equal(cidrs, []ciliumapi.CIDR{"10.20.0.0/16"}) ||
		!slices.Equal(names, []string{"llm.corp.internal"})
	if unexpected {
		t.Fatalf("opened Services %v, networks %v and names %v", services, cidrs, names)
	}
	if services, cidrs, names := open(sandboxConfig{}); len(services)+len(cidrs)+len(names) != 0 {
		t.Fatalf("a withdrawn grant left Services %v, networks %v and names %v", services, cidrs, names)
	}

	private := networkpolicy.Destinations{
		Private:        true,
		ProtectedAddrs: []netip.Addr{netip.MustParseAddr("10.96.0.1")},
	}
	args := worker.buildSinjectorDeployment(agt, agentzv1alpha1.TierSpec{}, 1, nil, private).Spec.Template.Spec.Containers[0].Args
	tail := args[len(args)-3:]
	if !slices.Equal(tail, []string{"--private-destinations", "--protected-address", "10.96.0.1"}) {
		t.Fatalf("sinjector args end in %v", tail)
	}
}
