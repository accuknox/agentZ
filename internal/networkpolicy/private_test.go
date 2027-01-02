package networkpolicy

import (
	"net/netip"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func worker() Destinations {
	return Destinations{
		Private:             true,
		ProtectedNamespaces: []string{"openbao", "agentz-system"},
		ProtectedAddrs: []netip.Addr{
			netip.MustParseAddr("10.96.0.1"),
			netip.MustParseAddr("172.18.0.4"),
		},
	}
}

// TestDestinationsCheckHost admits private hosts on a customer cluster only,
// and never the infrastructure that runs it.
func TestDestinationsCheckHost(t *testing.T) {
	t.Parallel()
	hosts := map[string][2]bool{ // Hosted, customer cluster
		"api.example.com":                         {true, true},
		"llm.corp.internal":                       {false, true},
		"10.20.0.5":                               {false, true},
		"api.team.svc.cluster.local":              {false, true},
		"API.Team.svc.cluster.local.":             {false, true},
		"api.team.svc":                            {false, false},
		"team.svc.cluster.local":                  {false, false},
		"pod.api.team.svc.cluster.local":          {false, false},
		"openbao.openbao.svc.cluster.local":       {false, false},
		"gateway.agentz-system.svc.cluster.local": {false, false},
		"kube-dns.kube-system.svc.cluster.local":  {false, false},
		"kubernetes.default.svc.cluster.local":    {false, false},
		"app.default.svc.cluster.local":           {false, true},
		"169.254.169.254":                         {false, false},
		"127.0.0.1":                               {false, false},
		"localhost":                               {false, false},
		"intranet":                                {false, false},
	}
	for host, want := range hosts {
		if got := (Destinations{}).CheckHost(host) == nil; got != want[0] {
			t.Errorf("Hosted CheckHost(%q) admitted = %v, want %v", host, got, want[0])
		}
		if got := worker().CheckHost(host) == nil; got != want[1] {
			t.Errorf("customer CheckHost(%q) admitted = %v, want %v", host, got, want[1])
		}
	}
}

type privateDial struct {
	host, addr       string
	hosted, customer bool
}

// TestDestinationsCheckDial covers names that resolve to infrastructure after
// they were admitted.
func TestDestinationsCheckDial(t *testing.T) {
	t.Parallel()
	dials := []privateDial{
		{"api.example.com", "203.0.113.7:443", true, true},
		{"llm.corp.internal", "10.20.0.5:443", false, true},
		{"api.team.svc.cluster.local", "10.96.3.4:8200", false, true},
		{"rebind.example.com", "10.244.1.9:8200", false, false},
		{"rebind.example.com", "10.96.0.1:443", false, false},
		{"rebind.example.com", "172.18.0.4:6443", false, false},
		{"api.team.svc.cluster.local", "10.96.0.1:443", false, false},
		{"rebind.example.com", "[::ffff:10.96.0.1]:443", false, false},
		{"rebind.example.com", "169.254.169.254:80", false, false},
		{"rebind.example.com", "127.0.0.1:4096", false, false},
	}
	for _, tt := range dials {
		addr := netip.MustParseAddrPort(tt.addr)
		if got := (Destinations{}).CheckDial(tt.host, addr) == nil; got != tt.hosted {
			t.Errorf("Hosted dial %s at %s admitted = %v, want %v", tt.host, tt.addr, got, tt.hosted)
		}
		if got := worker().CheckDial(tt.host, addr) == nil; got != tt.customer {
			t.Errorf("customer dial %s at %s admitted = %v, want %v", tt.host, tt.addr, got, tt.customer)
		}
	}
}

func clusterReader(t *testing.T, objects ...client.Object) client.Reader {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, discoveryv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
}

func service(namespace, name string, ports ...corev1.ServicePort) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": name}, Ports: ports},
	}
}

// TestDestinationsEgressOpensAdmittedServices matches the backend port, which is
// what Cilium sees, and refuses namespaces AgentZ manages for any tenant.
func TestDestinationsEgressOpensAdmittedServices(t *testing.T) {
	t.Parallel()
	reader := clusterReader(t,
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "team",
				Labels: map[string]string{"app.kubernetes.io/managed-by": "Helm"},
			},
		},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "ws-other",
				Labels: map[string]string{agentzv1alpha1.TenantOrganizationIDLabel: "org-other"},
			},
		},
		service("team", "api",
			corev1.ServicePort{Name: "http", Port: 80, TargetPort: intstr.FromString("web")},
			corev1.ServicePort{
				Name:       "admin",
				Port:       9000,
				TargetPort: intstr.FromInt32(9001),
			}),
		service("ws-other", "agent", corev1.ServicePort{Port: 80, TargetPort: intstr.FromInt32(80)}),
	)
	const dns = `{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],` +
		`"toPorts":[{"ports":[{"port":"53","protocol":"UDP"},{"port":"53","protocol":"TCP"}],` +
		`"rules":{"dns":[{"matchName":"api.team.svc.cluster.local"}]}}]}`
	const toAPI = `{"toServices":[{"k8sService":{"serviceName":"api","namespace":"team"}}],"toPorts":[{"ports":`

	rules, err := worker().Egress(t.Context(), reader, []Target{
		{Host: "api.team.svc.cluster.local", Port: 80},
		{Host: "10.20.0.5", Port: 443},
		{Host: "agent.ws-other.svc.cluster.local", Port: 80},
		{Host: "openbao.openbao.svc.cluster.local", Port: 8200},
		{Host: "missing.team.svc.cluster.local", Port: 80},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, rules, `[{"toCIDRSet":[{"cidr":"10.20.0.5/32"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]},`+
		toAPI+`[{"port":"web","protocol":"TCP"}]}]},`+dns+`]`)

	rules, err = worker().ServiceEgress(t.Context(), reader, "api.team.svc.cluster.local", 0)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, rules, `[`+toAPI+`[{"port":"web","protocol":"TCP"},{"port":"9001","protocol":"TCP"}]}]},`+dns+`]`)

	rules, err = (Destinations{}).Egress(t.Context(), reader, []Target{{Host: "api.team.svc.cluster.local", Port: 80}})
	if err != nil || len(rules) != 0 {
		t.Fatalf("Hosted opened a Service: %v, %v", rules, err)
	}
}

// TestAPIServerAddrs covers both the Service address and the hosts behind it.
func TestAPIServerAddrs(t *testing.T) {
	t.Parallel()
	kubernetes := service("default", "kubernetes")
	kubernetes.Spec.ClusterIPs = []string{"10.96.0.1"}
	addrs, err := APIServerAddrs(t.Context(), clusterReader(t, kubernetes, &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "kubernetes",
			Labels:    map[string]string{discoveryv1.LabelServiceName: "kubernetes"},
		},
		Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"172.18.0.4"}}, {Addresses: []string{"172.18.0.3"}}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, addrs, `["10.96.0.1","172.18.0.3","172.18.0.4"]`)
}
