package networkpolicy

import (
	"encoding/json"
	"strconv"
	"testing"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	slimv1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const kubeDNS = `{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],` +
	`"toPorts":[{"ports":[{"port":"53","protocol":"UDP"},{"port":"53","protocol":"TCP"}]`

func assertJSON(t *testing.T, got any, want string) {
	t.Helper()
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != want {
		t.Fatalf("policy =\n%s\nwant\n%s", raw, want)
	}
}

func TestURLTarget(t *testing.T) {
	t.Parallel()
	valid := map[string]Target{
		"https://api.example.com/v1":   {Host: "api.example.com", Port: 443},
		"http://api.example.com":       {Host: "api.example.com", Port: 80},
		"https://api.example.com:8443": {Host: "api.example.com", Port: 8443},
		"http://[2001:db8::1]:8080/x":  {Host: "2001:db8::1", Port: 8080},
	}
	for raw, want := range valid {
		got, err := URLTarget(raw)
		if err != nil || got != want {
			t.Errorf("URLTarget(%q) = %+v, %v; want %+v", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"ftp://api.example.com", "https://", "https://api.example.com:0",
		"https://api.example.com:65536", "https://api.example.com:port", "://bad",
	} {
		if got, err := URLTarget(raw); err == nil {
			t.Errorf("URLTarget(%q) = %+v, want an error", raw, got)
		}
	}
}

func TestExternalEgressAdmitsOnlyExactDestinations(t *testing.T) {
	t.Parallel()
	rules := ExternalEgress([]Target{
		{Host: "api.example.com", Port: 443},
		{Host: "10.0.0.1", Port: 8080},
		{Host: "2001:db8::1", Port: 443},
		{Host: "svc.ns.svc.cluster.local", Port: 80},
		{Host: "api.example.com", Port: 443},
	})
	assertJSON(t, rules, `[`+
		`{"toCIDRSet":[{"cidr":"10.0.0.1/32"}],"toPorts":[{"ports":[{"port":"8080","protocol":"TCP"}]}]},`+
		`{"toCIDRSet":[{"cidr":"2001:db8::1/128"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]},`+
		`{"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}],"toFQDNs":[{"matchName":"api.example.com"}]},`+
		`{"toServices":[{"k8sService":{"serviceName":"svc","namespace":"ns"}}],"toPorts":[{"ports":[{"port":"80","protocol":"TCP"}]}]},`+
		kubeDNS+`,"rules":{"dns":[{"matchName":"svc.ns.svc.cluster.local"}]}}]},`+
		kubeDNS+`,"rules":{"dns":[{"matchName":"api.example.com"}]}}]}`+
		`]`)
}

func TestExternalEgressWithoutNamesAllowsNoDNS(t *testing.T) {
	t.Parallel()
	assertJSON(t, ExternalEgress([]Target{{Host: "192.0.2.10", Port: 443}}),
		`[{"toCIDRSet":[{"cidr":"192.0.2.10/32"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}]`)
	assertJSON(t, ExternalEgress(nil), `[]`)
}

func TestServiceEgress(t *testing.T) {
	t.Parallel()
	assertJSON(t, ServiceEgress("agentz", "gateway", 8080, 8443), `[`+
		`{"toServices":[{"k8sService":{"serviceName":"gateway","namespace":"agentz"}}],`+
		`"toPorts":[{"ports":[{"port":"8080","protocol":"TCP"},{"port":"8443","protocol":"TCP"}]}]},`+
		kubeDNS+`,"rules":{"dns":[{"matchName":"gateway.agentz.svc.cluster.local"}]}}]}`+
		`]`)
}

func TestReconcileRuntimeIsolation(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := ciliumv2.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ws-1", UID: "namespace-uid"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespace).Build()

	for range 2 {
		if err := ReconcileRuntimeIsolation(t.Context(), c, namespace); err != nil {
			t.Fatal(err)
		}
	}

	policy := &ciliumv2.CiliumNetworkPolicy{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "ws-1", Name: "runtime-isolation"}, policy); err != nil {
		t.Fatal(err)
	}
	owner := metav1.GetControllerOf(policy)
	if owner == nil || owner.Kind != "Namespace" || owner.UID != namespace.UID {
		t.Fatalf("controller = %+v, want the Namespace so pod teardown cannot remove isolation", owner)
	}
	if policy.Specs != nil {
		t.Fatalf("specs = %+v, want only the isolation spec", policy.Specs)
	}
	assertJSON(t, policy.Spec, `{`+
		`"endpointSelector":{"matchExpressions":[{"key":"k8s:io.cilium.k8s.policy.serviceaccount","operator":"In","values":["inference","mcp","extauth"]}]},`+
		`"ingress":[{"fromEntities":["host"],"toPorts":[{"ports":[{"port":"15021","protocol":"TCP"}]}]}],`+
		`"egress":[{"toEntities":["none"]}],`+
		`"enableDefaultDeny":{"ingress":true,"egress":true}}`)
}

func TestWorkloadSelectors(t *testing.T) {
	t.Parallel()
	assertJSON(t, GatewayPods("gateway"),
		`{"matchLabels":{"k8s:gateway.networking.k8s.io/gateway-name":"gateway","k8s:io.cilium.k8s.policy.serviceaccount":"gateway"}}`)
	assertJSON(t, NamespacedGateway("agentz", "gateway"),
		`{"matchLabels":{"k8s:gateway.networking.k8s.io/gateway-name":"gateway","k8s:io.cilium.k8s.policy.serviceaccount":"gateway","k8s:io.kubernetes.pod.namespace":"agentz"}}`)
	assertJSON(t, AgentPods("ws-1", "coder", "coder"+agentzv1alpha1.StepWorkerSuffix),
		`{"matchLabels":{"k8s:`+agentzv1alpha1.AgentLabel+`":"coder","k8s:io.cilium.k8s.policy.serviceaccount":"coder`+agentzv1alpha1.StepWorkerSuffix+`","k8s:io.kubernetes.pod.namespace":"ws-1"}}`)
}

func TestInfrastructureExcludesIsolatedAccounts(t *testing.T) {
	t.Parallel()
	rule := Infrastructure("infra", ciliumapi.IngressRule{}, "extra.example/runner")
	assertJSON(t, rule.EndpointSelector, `{"matchExpressions":[`+
		`{"key":"k8s:`+agentzv1alpha1.AgentSkillsJobLabel+`","operator":"DoesNotExist"},`+
		`{"key":"k8s:extra.example/runner","operator":"DoesNotExist"},`+
		`{"key":"k8s:io.cilium.k8s.policy.serviceaccount","operator":"NotIn","values":["inference","mcp","extauth"]}]}`)
	if got := rule.Egress[len(rule.Egress)-1]; got.ToPorts[0].Rules != nil {
		t.Fatalf("infrastructure DNS egress = %+v, want plain kube-dns lookups", got)
	}
}

func TestAgentIngressConfinesAgentPorts(t *testing.T) {
	t.Parallel()
	peers := []ciliumapi.EndpointSelector{ciliumapi.NewESFromK8sLabelSelector("k8s:", &slimv1.LabelSelector{})}
	infrastructure := &ciliumapi.Rule{
		EndpointSelector: ciliumapi.NewESFromK8sLabelSelector("k8s:", &slimv1.LabelSelector{}),
		Ingress: []ciliumapi.IngressRule{
			{IngressCommonRule: ciliumapi.IngressCommonRule{FromEndpoints: peers}},
			TCPIngress(peers, "9090"),
		},
		Egress: []ciliumapi.EgressRule{{EgressCommonRule: ciliumapi.EgressCommonRule{ToEndpoints: peers}}, DNSEgress()},
	}

	agent := AgentIngress(infrastructure, "agentz", "gateway")

	assertJSON(t, agent.Egress, `[{"toEndpoints":[{}]}]`)
	if len(infrastructure.Egress) != 2 {
		t.Fatalf("infrastructure egress = %+v, want peers and DNS", infrastructure.Egress)
	}

	assertJSON(t, infrastructure.EndpointSelector,
		`{"matchExpressions":[{"key":"k8s:`+agentzv1alpha1.AgentLabel+`","operator":"DoesNotExist"}]}`)
	assertJSON(t, agent.EndpointSelector,
		`{"matchExpressions":[{"key":"k8s:`+agentzv1alpha1.AgentLabel+`","operator":"Exists"}]}`)
	assertJSON(t, agent.Ingress[0].ToPorts, `[{"ports":[{"port":"4096","protocol":"TCP"},{"port":"4097","protocol":"TCP"}]}]`)
	assertJSON(t, agent.Ingress[1].ToPorts, `[{"ports":[{"port":"9090","protocol":"TCP"}]}]`)
	assertJSON(t, agent.Ingress[2], `{"fromEndpoints":[{"matchLabels":{`+
		`"k8s:io.cilium.k8s.policy.serviceaccount":"gateway","k8s:io.kubernetes.pod.namespace":"agentz"}}],`+
		`"toPorts":[{"ports":[{"port":"`+strconv.Itoa(int(agentzv1alpha1.BrowserPort))+`","protocol":"TCP"}]}]}`)

	if got := AgentIngress(infrastructure.DeepCopy(), "", "gateway"); len(got.Ingress) != 2 {
		t.Fatalf("ingress without a gateway identity = %d rules, want no browser rule", len(got.Ingress))
	}
}
