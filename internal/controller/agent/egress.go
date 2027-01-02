/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package agent

import (
	"context"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	slimv1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/sandboxutil"
	"github.com/accuknox/agentz/internal/sinjector"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (r *Reconciler) reconcileEgressPolicy(ctx context.Context, agt *agentzv1alpha1.Agent, envCfg sandboxConfig) error {
	spec, err := r.buildEgressPolicySpec(ctx, agt, envCfg)
	if err != nil {
		return err
	}
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: agt.Name + egressPolicySuffix, Namespace: agt.Namespace},
	}
	return r.apply(ctx, agt, policy, resourceLabels(agt), func() error {
		if envCfg.WorkspaceType == agentzv1alpha1.WorkspaceTypeGeneral {
			policy.Spec, policy.Specs = nil, agentAndStepRules(spec)
			return nil
		}
		policy.Spec, policy.Specs = spec, nil
		return nil
	})
}

func (r *Reconciler) buildEgressPolicySpec(ctx context.Context, agt *agentzv1alpha1.Agent, envCfg sandboxConfig) (*ciliumapi.Rule, error) {
	hosts, err := sandboxutil.ParseHostList(envCfg.AllowedHosts, r.Config.Destinations)
	if err != nil {
		return nil, err
	}
	traceEndpoint := r.traceEndpoint(agt)
	egressHosts := slices.Concat(hosts, egressHostForEndpoint(traceEndpoint), egressHostForEndpoint(r.Config.GatewayURL))
	dnsHosts := slices.Concat(
		hosts,
		dnsHostForEndpoint(traceEndpoint),
		dnsHostForEndpoint(r.Config.GatewayURL),
		dnsHostForEndpoint(r.proxyAddress(agt)),
		dnsHostForEndpoint(envCfg.MCPURL),
		dnsHostForEndpoint(envCfg.InferenceURL),
	)
	services := []string{r.Config.GatewayURL, traceEndpoint}
	if envCfg.WorkspaceType != agentzv1alpha1.WorkspaceTypeCoding {
		// The policy selects the Agent and its step pods. Both move
		// WorkflowRun files to and from the bucket through presigned URLs.
		bucket := r.Config.SkillStore.Endpoint
		egressHosts = append(egressHosts, egressHostForEndpoint(bucket)...)
		dnsHosts = append(dnsHosts, dnsHostForEndpoint(bucket)...)
		services = append(services, bucket)
	}

	egress := buildHostEgressRules(uniqueHosts(egressHosts), uniqueHosts(dnsHosts))
	private, err := r.privateServiceRules(ctx, hosts)
	if err != nil {
		return nil, err
	}
	egress = append(egress, private...)
	egress = append(egress, serviceEgressRules(services...)...)
	egress = append(egress, serviceEgressRules(envCfg.MCPURL)...)
	egress = append(egress, serviceEgressRules(envCfg.InferenceURL)...)
	egress = append(egress, sinjectorEgressRule(agt))

	return &ciliumapi.Rule{
		EndpointSelector: ciliumapi.NewESFromLabels(ciliumlabels.NewLabel(
			agentzv1alpha1.AgentLabel,
			agt.Name,
			ciliumlabels.LabelSourceK8s,
		)),
		Egress: egress,
		// A public CIDR also selects an apiserver or node outside private space.
		EgressDeny: append(networkpolicy.MetadataEgressDeny(), ciliumapi.EgressDenyRule{
			EgressCommonRule: ciliumapi.EgressCommonRule{
				ToEntities: ciliumapi.EntitySlice{
					ciliumapi.EntityKubeAPIServer, ciliumapi.EntityHost, ciliumapi.EntityRemoteNode,
				},
			},
		}),
	}, nil
}

func agentAndStepRules(agent *ciliumapi.Rule) ciliumapi.Rules {
	const stepUID = ciliumlabels.LabelSourceK8sKeyPrefix + agentzv1alpha1.StepRunUIDLabel
	const instance = ciliumlabels.LabelSourceK8sKeyPrefix + agentzv1alpha1.ArgoInstanceIDLabel
	step := agent.DeepCopy()
	agent.EndpointSelector.AddMatchExpression(stepUID, slimv1.LabelSelectorOpDoesNotExist, nil)
	step.EndpointSelector.AddMatchExpression(stepUID, slimv1.LabelSelectorOpExists, nil)
	step.EndpointSelector.AddMatch(instance, agentzv1alpha1.ArgoInstanceID)

	step.EgressDeny = egressDenyExceptAPI()
	return ciliumapi.Rules{agent, step}
}

func egressDenyExceptAPI() []ciliumapi.EgressDenyRule {
	// The API server can share a host identity. A blanket node deny would
	// override the API allow for Argo's wait container and the sinjector.
	const apiServer = ciliumlabels.LabelSourceReservedKeyPrefix + ciliumlabels.IDNameKubeAPIServer
	nodes := make([]ciliumapi.EndpointSelector, 0, 2)
	for _, name := range []string{ciliumlabels.IDNameHost, ciliumlabels.IDNameRemoteNode} {
		label := ciliumlabels.NewLabel(name, "", ciliumlabels.LabelSourceReserved)
		node := ciliumapi.NewESFromLabels(label)
		node.AddMatchExpression(apiServer, slimv1.LabelSelectorOpDoesNotExist, nil)
		nodes = append(nodes, node)
	}

	// deny all API host ports except TCP 443 and 6443, even with a public CIDR allow.
	blocked := []ciliumapi.PortProtocol{
		{Port: "1", EndPort: 442, Protocol: ciliumapi.ProtoTCP},
		{Port: "444", EndPort: 6442, Protocol: ciliumapi.ProtoTCP},
		{Port: "6444", EndPort: 65535, Protocol: ciliumapi.ProtoTCP},
		{Port: "0", Protocol: ciliumapi.ProtoUDP},
		{Port: "0", Protocol: ciliumapi.ProtoSCTP},
	}
	return append(networkpolicy.MetadataEgressDeny(),
		ciliumapi.EgressDenyRule{
			EgressCommonRule: ciliumapi.EgressCommonRule{ToEndpoints: nodes},
		},
		ciliumapi.EgressDenyRule{
			EgressCommonRule: networkpolicy.KubeAPIServerEgress().EgressCommonRule,
			ToPorts:          ciliumapi.PortDenyRules{{Ports: blocked}},
		})
}

// privateServiceRules opens the in-cluster Services a sandbox names. A Service
// that appears or changes later enqueues its Agents again.
func (r *Reconciler) privateServiceRules(ctx context.Context, hosts []sandboxutil.Host) ([]ciliumapi.EgressRule, error) {
	var rules []ciliumapi.EgressRule
	for _, host := range hosts {
		if host.Kind != sandboxutil.HostKindService {
			continue
		}
		service, err := r.Config.Destinations.ServiceEgress(ctx, r.Client, host.Value, 0)
		if err != nil {
			return nil, err
		}
		rules = append(rules, service...)
	}
	return rules, nil
}

func buildHostEgressRules(hosts, dnsHosts []sandboxutil.Host) []ciliumapi.EgressRule {
	fqdns := ciliumapi.FQDNSelectorSlice{}
	cidrs := ciliumapi.CIDRRuleSlice{}
	for _, host := range hosts {
		switch host.Kind {
		case sandboxutil.HostKindDomain:
			fqdns = append(fqdns, ciliumapi.FQDNSelector{MatchName: host.Value})
		case sandboxutil.HostKindWildcard, sandboxutil.HostKindDeepWildcard:
			fqdns = append(fqdns, ciliumapi.FQDNSelector{MatchPattern: host.Value})
		case sandboxutil.HostKindCIDR:
			cidrs = append(cidrs, networkpolicy.PublicCIDRRule(netip.MustParsePrefix(host.Value)))
		}
	}

	egress := []ciliumapi.EgressRule{}
	if dns := dnsRules(dnsHosts); len(dns) > 0 {
		rule := networkpolicy.DNSEgress()
		rule.ToPorts[0].Rules = &ciliumapi.L7Rules{DNS: dns}
		egress = append(egress, rule)
	}
	if len(fqdns) > 0 {
		egress = append(egress, ciliumapi.EgressRule{ToFQDNs: fqdns})
	}
	if len(cidrs) > 0 {
		egress = append(egress, ciliumapi.EgressRule{
			EgressCommonRule: ciliumapi.EgressCommonRule{ToCIDRSet: cidrs},
		})
	}
	return egress
}

func uniqueHosts[T comparable](hosts []T) []T {
	seen := make(map[T]struct{}, len(hosts))
	out := make([]T, 0, len(hosts))
	for _, host := range hosts {
		if _, ok := seen[host]; ok {
			continue
		}
		seen[host] = struct{}{}
		out = append(out, host)
	}
	return out
}

func dnsRules(hosts []sandboxutil.Host) ciliumapi.PortRulesDNS {
	dns := make(ciliumapi.PortRulesDNS, 0, len(hosts))
	for _, host := range hosts {
		switch host.Kind {
		case sandboxutil.HostKindDomain:
			dns = append(dns, ciliumapi.PortRuleDNS{MatchName: host.Value})
		case sandboxutil.HostKindWildcard, sandboxutil.HostKindDeepWildcard:
			dns = append(dns, ciliumapi.PortRuleDNS{MatchPattern: host.Value})
		case sandboxutil.HostKindCIDR:
			if host.Value == "0.0.0.0/0" || host.Value == "::/0" {
				return ciliumapi.PortRulesDNS{{MatchPattern: "*"}}
			}
		}
	}
	return dns
}

func sinjectorEgressRule(agt *agentzv1alpha1.Agent) ciliumapi.EgressRule {
	ports := []ciliumapi.PortProtocol{{Port: "4096", Protocol: ciliumapi.ProtoTCP}}
	if agt.Spec.Browser.Enabled {
		ports = append(ports, ciliumapi.PortProtocol{
			Port:     strconv.Itoa(sinjector.LoginPort),
			Protocol: ciliumapi.ProtoTCP,
		})
	}
	return ciliumapi.EgressRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToEndpoints: []ciliumapi.EndpointSelector{
				ciliumapi.NewESFromLabels(
					ciliumlabels.NewLabel("io.kubernetes.pod.namespace", agt.Namespace, ciliumlabels.LabelSourceK8s),
					ciliumlabels.NewLabel(sinjectorLabel, agt.Name, ciliumlabels.LabelSourceK8s),
				),
			},
		},
		ToPorts: ciliumapi.PortRules{{Ports: ports}},
	}
}

func (r *Reconciler) agentNoProxyHosts(agt *agentzv1alpha1.Agent, workspace agentzv1alpha1.WorkspaceType) []string {
	rawHosts := []string{
		"127.0.0.1",
		"::1",
		"localhost",
		".cluster.local",
		".svc",
	}
	endpoints := []string{r.Config.GatewayURL}
	// Presigned bucket URLs carry their own authorization. The sinjector
	// proxy has nothing to add to them. Only general Workspaces may reach
	// the bucket.
	if workspace != agentzv1alpha1.WorkspaceTypeCoding {
		endpoints = append(endpoints, r.Config.SkillStore.Endpoint)
	}
	endpoints = append(endpoints, r.traceEndpoint(agt))
	for _, endpoint := range endpoints {
		if host := endpointHost(endpoint); host != "" {
			rawHosts = append(rawHosts, host)
		}
	}
	return uniqueHosts(rawHosts)
}

func egressHostForEndpoint(endpoint string) []sandboxutil.Host {
	if _, ok := parseServiceEgressTarget(endpoint); ok {
		return []sandboxutil.Host{}
	}
	return dnsHostForEndpoint(endpoint)
}

func dnsHostForEndpoint(endpoint string) []sandboxutil.Host {
	host := endpointHost(endpoint)
	if host == "" {
		return []sandboxutil.Host{}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return []sandboxutil.Host{{
			Kind:  sandboxutil.HostKindCIDR,
			Value: netip.PrefixFrom(addr, addr.BitLen()).String(),
		}}
	}
	return []sandboxutil.Host{{Kind: sandboxutil.HostKindDomain, Value: strings.ToLower(host)}}
}

func endpointHost(endpoint string) string {
	parsed, ok := parseEndpointURL(endpoint)
	if !ok {
		return ""
	}
	host := parsed.Hostname()
	if host == "" || host == "localhost" {
		return ""
	}
	return host
}

func parseEndpointURL(endpoint string) (*url.URL, bool) {
	raw := strings.TrimSpace(endpoint)
	if raw == "" {
		return nil, false
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, false
	}
	return parsed, true
}

type serviceEgressTarget struct {
	name      string
	namespace string
	port      string
}

func serviceEgressRules(endpoints ...string) []ciliumapi.EgressRule {
	seen := make(map[serviceEgressTarget]struct{}, len(endpoints))
	rules := make([]ciliumapi.EgressRule, 0, len(endpoints))
	for _, endpoint := range endpoints {
		target, ok := parseServiceEgressTarget(endpoint)
		if !ok {
			continue
		}
		if _, exists := seen[target]; exists {
			continue
		}
		seen[target] = struct{}{}
		rules = append(rules, ciliumapi.EgressRule{
			EgressCommonRule: ciliumapi.EgressCommonRule{
				ToServices: []ciliumapi.Service{{
					K8sService: &ciliumapi.K8sServiceNamespace{
						ServiceName: target.name,
						Namespace:   target.namespace,
					},
				}},
			},
			ToPorts: ciliumapi.PortRules{{
				Ports: []ciliumapi.PortProtocol{{
					Port:     target.port,
					Protocol: ciliumapi.ProtoTCP,
				}},
			}},
		})
	}
	return rules
}

func parseServiceEgressTarget(endpoint string) (serviceEgressTarget, bool) {
	parsed, ok := parseEndpointURL(endpoint)
	if !ok {
		return serviceEgressTarget{}, false
	}

	host := strings.ToLower(parsed.Hostname())
	parts := strings.Split(host, ".")
	if len(parts) != 5 {
		return serviceEgressTarget{}, false
	}
	if parts[2] != "svc" || parts[3] != "cluster" || parts[4] != "local" {
		return serviceEgressTarget{}, false
	}
	if parts[0] == "" || parts[1] == "" {
		return serviceEgressTarget{}, false
	}

	port := parsed.Port()
	if port == "" {
		port = "80"
		if parsed.Scheme == "https" {
			port = "443"
		}
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return serviceEgressTarget{}, false
	}

	return serviceEgressTarget{
		name:      parts[0],
		namespace: parts[1],
		port:      port,
	}, true
}
