package agent

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/labels"
	slimv1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestAgentDNSAdmitsOnlyItsNames resolves the platform services and sandbox
// hosts an Agent uses and nothing else, and never reaches metadata.
func TestAgentDNSAdmitsOnlyItsNames(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "ws-1"},
	}
	r := &Reconciler{
		Config: RuntimeConfig{GatewayURL: "http://gateway.agentz-system.svc.cluster.local:8090"},
	}
	spec, err := r.buildEgressPolicySpec(t.Context(), agt, sandboxConfig{
		WorkspaceType: agentzv1alpha1.WorkspaceTypeCoding,
		AllowedHosts:  []string{"api.example.com", "*.github.com", "203.0.113.0/24"},
		InferenceURL:  "http://inference.ws-1.svc.cluster.local",
		MCPURL:        "http://mcp.ws-1.svc.cluster.local/mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	dns := policyDNS(spec)
	names := make([]string, len(dns))
	for i, rule := range dns {
		names[i] = rule.MatchName + rule.MatchPattern
	}
	slices.Sort(names)
	want := []string{
		"*.github.com", "api.example.com", "gateway.agentz-system.svc.cluster.local",
		"helper-sinjector.ws-1.svc.cluster.local", "inference.ws-1.svc.cluster.local", "mcp.ws-1.svc.cluster.local",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("DNS names = %v, want %v", names, want)
	}
	wantDeny := append(networkpolicy.MetadataEgressDeny(), ciliumapi.EgressDenyRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToEntities: ciliumapi.EntitySlice{
				ciliumapi.EntityKubeAPIServer, ciliumapi.EntityHost, ciliumapi.EntityRemoteNode,
			},
		},
	})
	denied := slices.EqualFunc(spec.EgressDeny, wantDeny, func(a, b ciliumapi.EgressDenyRule) bool {
		return a.DeepEqual(&b)
	})
	if !denied {
		t.Fatalf("egress deny = %+v, want metadata and cluster nodes denied", spec.EgressDeny)
	}

	metadata := sandboxConfig{AllowedHosts: []string{"169.254.169.254/32"}}
	if _, err := r.buildEgressPolicySpec(t.Context(), agt, metadata); err == nil {
		t.Fatal("a metadata CIDR produced an egress policy")
	}
}

func TestDefaultRouteAllowsAllDNSLookupsWithoutGrantingAllFQDNs(t *testing.T) {
	t.Parallel()
	agt := testAgent(agentzv1alpha1.AgentSpec{})
	for _, cidr := range []string{"0.0.0.0/0", "::/0"} {
		spec, err := (&Reconciler{}).buildEgressPolicySpec(t.Context(), agt, sandboxConfig{
			AllowedHosts: []string{cidr, "api.example.com"},
		})
		if err != nil {
			t.Fatal(err)
		}
		assertPublicEgress(t, spec, cidr, ciliumapi.FQDNSelector{MatchName: "api.example.com"})
	}
}

func policyDNS(spec *ciliumapi.Rule) ciliumapi.PortRulesDNS {
	var dns ciliumapi.PortRulesDNS
	for _, rule := range spec.Egress {
		for _, port := range rule.ToPorts {
			if port.Rules != nil {
				dns = append(dns, port.Rules.DNS...)
			}
		}
	}
	return dns
}

func assertPublicEgress(t *testing.T, spec *ciliumapi.Rule, cidr string, wantFQDNs ...ciliumapi.FQDNSelector) {
	t.Helper()
	var cidrs ciliumapi.CIDRRuleSlice
	var fqdns ciliumapi.FQDNSelectorSlice
	for _, rule := range spec.Egress {
		cidrs = append(cidrs, rule.ToCIDRSet...)
		fqdns = append(fqdns, rule.ToFQDNs...)
	}
	want := networkpolicy.PublicCIDRRule(netip.MustParsePrefix(cidr))
	if len(cidrs) != 1 || !cidrs[0].DeepEqual(&want) {
		t.Errorf("CIDR rules = %v, want only %v", cidrs, want)
	}
	dns := policyDNS(spec)
	if !slices.Equal(dns, ciliumapi.PortRulesDNS{{MatchPattern: "*"}}) {
		t.Errorf("%s DNS rules = %v, want all lookups", cidr, dns)
	}
	if !slices.Equal(fqdns, wantFQDNs) {
		t.Errorf("%s FQDNs = %v, want only explicitly allowed names", cidr, fqdns)
	}
}

// TestStepEgress checks that only Argo steps can reach the API on a cluster node.
func TestStepEgress(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "ws-1"},
	}
	spec, err := (&Reconciler{}).buildEgressPolicySpec(t.Context(), agt, sandboxConfig{
		WorkspaceType: agentzv1alpha1.WorkspaceTypeGeneral,
		AllowedHosts:  []string{"0.0.0.0/0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := agentAndStepRules(spec)
	const k8s = ciliumlabels.LabelSourceK8sKeyPrefix
	agent := labels.Set{k8s + agentzv1alpha1.AgentLabel: agt.Name}
	step := labels.Set{
		k8s + agentzv1alpha1.AgentLabel:          agt.Name,
		k8s + agentzv1alpha1.StepRunUIDLabel:     "run",
		k8s + agentzv1alpha1.ArgoInstanceIDLabel: agentzv1alpha1.ArgoInstanceID,
	}
	for i, rule := range rules {
		if err := rule.DeepCopy().Sanitize(); err != nil {
			t.Fatal(err)
		}
		selector, err := slimv1.LabelSelectorAsSelector(rule.EndpointSelector.LabelSelector)
		if err != nil {
			t.Fatal(err)
		}
		if selector.Matches(agent) != (i == 0) || selector.Matches(step) != (i == 1) {
			t.Fatalf("unexpected policy selector %s", selector)
		}
	}

	assertPublicEgress(t, rules[1], "0.0.0.0/0")
	assertNodesDeniedExceptAPI(t, rules[1])
}

func assertNodesDeniedExceptAPI(t *testing.T, rule *ciliumapi.Rule) {
	t.Helper()
	var denied []labels.Selector
	for _, deny := range rule.EgressDeny {
		if len(deny.ToEntities) != 0 && len(deny.ToPorts) == 0 {
			t.Fatalf("blanket entity deny overrides API egress: %v", deny.ToEntities)
		}
		for _, node := range deny.ToEndpoints {
			selector, err := slimv1.LabelSelectorAsSelector(node.LabelSelector)
			if err != nil {
				t.Fatal(err)
			}
			denied = append(denied, selector)
		}
	}
	for _, key := range []string{"reserved.host", "reserved.remote-node"} {
		node := labels.Set{key: ""}
		apiServer := labels.Set{key: "", "reserved.kube-apiserver": ""}
		blocked := false
		for _, selector := range denied {
			if selector.Matches(node) {
				blocked = true
			}
			if selector.Matches(apiServer) {
				t.Errorf("%s blocks API on %s", selector, key)
			}
		}
		if !blocked {
			t.Errorf("can reach non-API node %s", key)
		}
	}
}
