package agent

import (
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
	spec, err := r.buildEgressPolicySpec(agt, sandboxConfig{
		WorkspaceType: agentzv1alpha1.WorkspaceTypeCoding,
		AllowedHosts:  []string{"api.example.com", "*.github.com", "203.0.113.0/24"},
		InferenceURL:  "http://inference.ws-1.svc.cluster.local",
		MCPURL:        "http://mcp.ws-1.svc.cluster.local/mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, rule := range spec.Egress {
		for _, port := range rule.ToPorts {
			if port.Rules == nil {
				continue
			}
			for _, dns := range port.Rules.DNS {
				names = append(names, dns.MatchName+dns.MatchPattern)
			}
		}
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
		EgressCommonRule: ciliumapi.EgressCommonRule{ToEntities: ciliumapi.EntitySlice{
			ciliumapi.EntityKubeAPIServer, ciliumapi.EntityHost, ciliumapi.EntityRemoteNode,
		}},
	})
	denied := slices.EqualFunc(spec.EgressDeny, wantDeny, func(a, b ciliumapi.EgressDenyRule) bool {
		return a.DeepEqual(&b)
	})
	if !denied {
		t.Fatalf("egress deny = %+v, want metadata and cluster nodes denied", spec.EgressDeny)
	}

	open, err := r.buildEgressPolicySpec(agt, sandboxConfig{AllowedHosts: []string{"0.0.0.0/0"}})
	if err != nil {
		t.Fatal(err)
	}
	var cidrs ciliumapi.CIDRRuleSlice
	for _, rule := range open.Egress {
		cidrs = append(cidrs, rule.ToCIDRSet...)
	}
	excepted := len(cidrs) == 1
	for _, reserved := range []ciliumapi.CIDR{"10.0.0.0/8", "169.254.0.0/16", "127.0.0.0/8"} {
		excepted = excepted && slices.Contains(cidrs[0].ExceptCIDRs, reserved)
	}
	if !excepted {
		t.Fatalf("cidr rules = %+v, want 0.0.0.0/0 except private and reserved ranges", cidrs)
	}

	metadata := sandboxConfig{AllowedHosts: []string{"169.254.169.254/32"}}
	if _, err := r.buildEgressPolicySpec(agt, metadata); err == nil {
		t.Fatal("a metadata CIDR produced an egress policy")
	}
}

// TestStepEgress checks that only Argo steps can reach the API on a cluster node.
func TestStepEgress(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: "ws-1"},
	}
	spec, err := (&Reconciler{}).buildEgressPolicySpec(agt, sandboxConfig{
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

	var denied []labels.Selector
	for _, deny := range rules[1].EgressDeny {
		if len(deny.ToEntities) != 0 && len(deny.ToPorts) == 0 {
			t.Fatalf("blanket entity deny overrides step egress: %v", deny.ToEntities)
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
			t.Errorf("step can reach non-API node %s", key)
		}
	}
}
