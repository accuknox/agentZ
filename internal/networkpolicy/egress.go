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

// Package networkpolicy builds Cilium isolation and controlled egress policies.
package networkpolicy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	slimv1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// AgentRuntimePolicyName identifies the policy separating Agent pod ingress
// from the rest of its namespace.
const AgentRuntimePolicyName = "agent-runtime"

// Target is one admitted TCP destination.
type Target struct {
	Host string
	Port int32
}

// URLTarget resolves the exact TCP destination represented by an HTTP URL.
func URLTarget(raw string) (Target, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Target{}, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return Target{}, errors.New("url scheme must be http or https")
	}
	if u.Hostname() == "" {
		return Target{}, errors.New("url has no hostname")
	}
	port := int32(443)
	if u.Scheme == "http" {
		port = 80
	}
	if u.Port() != "" {
		value, err := strconv.ParseInt(u.Port(), 10, 32)
		if err != nil {
			return Target{}, err
		}
		if value < 1 || value > 65535 {
			return Target{}, errors.New("url port must be between 1 and 65535")
		}
		port = int32(value)
	}
	return Target{Host: u.Hostname(), Port: port}, nil
}

// ServiceEgress permits DNS resolution and exact Kubernetes Service TCP ports.
func ServiceEgress(namespace, name string, port int32, morePorts ...int32) []ciliumapi.EgressRule {
	ports := make([]ciliumapi.PortProtocol, 0, len(morePorts)+1)
	for _, port := range append([]int32{port}, morePorts...) {
		ports = append(ports, ciliumapi.PortProtocol{
			Port:     strconv.FormatInt(int64(port), 10),
			Protocol: ciliumapi.ProtoTCP,
		})
	}
	service := ciliumapi.EgressRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToServices: []ciliumapi.Service{{
				K8sService: &ciliumapi.K8sServiceNamespace{ServiceName: name, Namespace: namespace},
			}},
		},
		ToPorts: ciliumapi.PortRules{{Ports: ports}},
	}
	dns := ciliumapi.EgressRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToEndpoints: []ciliumapi.EndpointSelector{dnsEndpointSelector()},
		},
		ToPorts: ciliumapi.PortRules{{
			Ports: dnsPorts(),
			Rules: &ciliumapi.L7Rules{
				DNS: ciliumapi.PortRulesDNS{
					{MatchName: name + "." + namespace + ".svc.cluster.local"},
				},
			},
		}},
	}
	return []ciliumapi.EgressRule{service, dns}
}

// ExternalEgress permits only the supplied operator-configured FQDN, IP or
// in-cluster Service destinations and their ports. Use TenantEgress for
// destinations a tenant chose.
func ExternalEgress(targets []Target) []ciliumapi.EgressRule {
	slices.SortFunc(targets, func(a, b Target) int {
		return cmp.Or(strings.Compare(a.Host, b.Host), cmp.Compare(a.Port, b.Port))
	})
	return externalEgress(slices.Compact(targets), true)
}

func externalEgress(targets []Target, services bool) []ciliumapi.EgressRule {
	rules := make([]ciliumapi.EgressRule, 0, len(targets)+1)
	dns := ciliumapi.PortRulesDNS{}
	for _, target := range targets {
		service := strings.TrimSuffix(target.Host, ".")
		if prefix, ok := strings.CutSuffix(service, ".svc.cluster.local"); ok && services {
			name, namespace, found := strings.Cut(prefix, ".")
			if found && name != "" && namespace != "" && !strings.Contains(namespace, ".") {
				rules = append(rules, ServiceEgress(namespace, name, target.Port)...)
				continue
			}
		}
		port := ciliumapi.PortRules{{
			Ports: []ciliumapi.PortProtocol{{
				Port:     strconv.FormatInt(int64(target.Port), 10),
				Protocol: ciliumapi.ProtoTCP,
			}},
		}}
		addr, err := netip.ParseAddr(target.Host)
		if err == nil {
			rules = append(rules, ciliumapi.EgressRule{
				EgressCommonRule: ciliumapi.EgressCommonRule{
					ToCIDRSet: ciliumapi.CIDRRuleSlice{{
						Cidr: ciliumapi.CIDR(netip.PrefixFrom(addr, addr.BitLen()).String()),
					}},
				},
				ToPorts: port,
			})
			continue
		}
		rules = append(rules, ciliumapi.EgressRule{
			ToFQDNs: ciliumapi.FQDNSelectorSlice{{MatchName: target.Host}},
			ToPorts: port,
		})
		dns = append(dns, ciliumapi.PortRuleDNS{MatchName: target.Host})
	}
	if len(dns) == 0 {
		return rules
	}
	return append(rules, ciliumapi.EgressRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToEndpoints: []ciliumapi.EndpointSelector{dnsEndpointSelector()},
		},
		ToPorts: ciliumapi.PortRules{{Ports: dnsPorts(), Rules: &ciliumapi.L7Rules{DNS: dns}}},
	})
}

// KubeAPIServerEgress permits the Kubernetes API server.
func KubeAPIServerEgress() ciliumapi.EgressRule {
	return ciliumapi.EgressRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToEntities: ciliumapi.EntitySlice{ciliumapi.EntityKubeAPIServer},
		},
		ToPorts: ciliumapi.PortRules{{
			Ports: []ciliumapi.PortProtocol{
				{Port: "443", Protocol: ciliumapi.ProtoTCP},
				{Port: "6443", Protocol: ciliumapi.ProtoTCP},
			},
		}},
	}
}

// DNSEgress permits lookups through the cluster DNS.
func DNSEgress() ciliumapi.EgressRule {
	return ciliumapi.EgressRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToEndpoints: []ciliumapi.EndpointSelector{dnsEndpointSelector()},
		},
		ToPorts: ciliumapi.PortRules{{Ports: dnsPorts()}},
	}
}

func dnsEndpointSelector() ciliumapi.EndpointSelector {
	return ciliumapi.EndpointSelector{
		LabelSelector: &slimv1.LabelSelector{
			MatchLabels: map[string]string{
				"k8s:io.kubernetes.pod.namespace": "kube-system",
				"k8s:k8s-app":                     "kube-dns",
			},
		},
	}
}

func dnsPorts() []ciliumapi.PortProtocol {
	return []ciliumapi.PortProtocol{
		{Port: "53", Protocol: ciliumapi.ProtoUDP},
		{Port: "53", Protocol: ciliumapi.ProtoTCP},
	}
}

// ReconcileRuntimeIsolation keeps private runtime traffic denied independently of
// grants and Sandboxes. Namespace ownership keeps it in place during pod teardown.
func ReconcileRuntimeIsolation(ctx context.Context, c client.Client, namespace *corev1.Namespace) error {
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "runtime-isolation", Namespace: namespace.Name},
	}
	_, err := ctrlutil.CreateOrPatch(ctx, c, policy, func() error {
		policy.OwnerReferences = []metav1.OwnerReference{
			*metav1.NewControllerRef(namespace, corev1.SchemeGroupVersion.WithKind("Namespace")),
		}
		policy.Spec = (&ciliumapi.Rule{
			EndpointSelector: ciliumapi.EndpointSelector{
				LabelSelector: &slimv1.LabelSelector{
					MatchExpressions: []slimv1.LabelSelectorRequirement{{
						Key:      "k8s:io.cilium.k8s.policy.serviceaccount",
						Operator: slimv1.LabelSelectorOpIn,
						Values:   []string{"inference", "mcp", "extauth"},
					}},
				},
			},
			Ingress: []ciliumapi.IngressRule{{
				IngressCommonRule: ciliumapi.IngressCommonRule{
					FromEntities: ciliumapi.EntitySlice{ciliumapi.EntityHost},
				},
				ToPorts: ciliumapi.PortRules{{
					Ports: []ciliumapi.PortProtocol{{Port: "15021", Protocol: ciliumapi.ProtoTCP}},
				}},
			}},
			Egress: []ciliumapi.EgressRule{{
				EgressCommonRule: ciliumapi.EgressCommonRule{ToEntities: ciliumapi.EntitySlice{ciliumapi.EntityNone}},
			}},
		}).WithEnableDefaultDeny(true, true)
		policy.Specs = nil
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile runtime isolation: %w", err)
	}
	return nil
}

// NamespaceEgress selects all local endpoints in a namespaced Cilium policy.
func NamespaceEgress() ciliumapi.EgressRule {
	everyEndpoint := ciliumapi.NewESFromK8sLabelSelector(ciliumlabels.LabelSourceK8sKeyPrefix, &slimv1.LabelSelector{})
	return ciliumapi.EgressRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToEndpoints: []ciliumapi.EndpointSelector{everyEndpoint},
		},
	}
}

// PodLabel binds a selector label to the Kubernetes source.
func PodLabel(key, value string) ciliumlabels.Label {
	return ciliumlabels.NewLabel(key, value, ciliumlabels.LabelSourceK8s)
}

// GatewayPods binds a gateway label to its Kubernetes service account.
func GatewayPods(name string) ciliumapi.EndpointSelector {
	return ciliumapi.NewESFromLabels(
		ciliumlabels.NewLabel("io.cilium.k8s.policy.serviceaccount", name, ciliumlabels.LabelSourceK8s),
		ciliumlabels.NewLabel("gateway.networking.k8s.io/gateway-name", name, ciliumlabels.LabelSourceK8s),
	)
}

// AgentPods selects the pods of an Agent that run under serviceAccount: the
// Agent's own, or its step pods' worker account.
func AgentPods(namespace, agent, serviceAccount string) ciliumapi.EndpointSelector {
	return ciliumapi.NewESFromLabels(
		ciliumlabels.NewLabel("io.kubernetes.pod.namespace", namespace, ciliumlabels.LabelSourceK8s),
		ciliumlabels.NewLabel("io.cilium.k8s.policy.serviceaccount", serviceAccount, ciliumlabels.LabelSourceK8s),
		ciliumlabels.NewLabel(agentzv1alpha1.AgentLabel, agent, ciliumlabels.LabelSourceK8s),
	)
}

// AgentIngress separates Agent runtime ingress from broad infrastructure grants.
// It excludes Agent endpoints from infrastructure and returns their runtime rule.
// The browser control port is reachable only by the configured gateway identity.
// The rule grants no DNS: each Agent's egress policy admits only the names its
// pods resolve.
func AgentIngress(infrastructure *ciliumapi.Rule, gatewayNamespace, gatewayAccount string) *ciliumapi.Rule {
	const agentLabel = ciliumlabels.LabelSourceK8sKeyPrefix + agentzv1alpha1.AgentLabel
	agent := infrastructure.DeepCopy()
	infrastructure.EndpointSelector.AddMatchExpression(agentLabel, slimv1.LabelSelectorOpDoesNotExist, nil)
	agent.EndpointSelector.AddMatchExpression(agentLabel, slimv1.LabelSelectorOpExists, nil)
	dns := DNSEgress()
	agent.Egress = slices.DeleteFunc(agent.Egress, func(rule ciliumapi.EgressRule) bool {
		return rule.DeepEqual(&dns)
	})
	for i := range agent.Ingress {
		if len(agent.Ingress[i].ToPorts) != 0 {
			continue
		}
		agent.Ingress[i].ToPorts = ciliumapi.PortRules{{
			Ports: []ciliumapi.PortProtocol{
				{Port: "4096", Protocol: ciliumapi.ProtoTCP},
				{Port: "4097", Protocol: ciliumapi.ProtoTCP},
			},
		}}
	}
	if gatewayNamespace == "" || gatewayAccount == "" {
		return agent
	}
	gateway := ciliumapi.NewESFromK8sLabelSelector(ciliumlabels.LabelSourceK8sKeyPrefix, &slimv1.LabelSelector{
		MatchLabels: map[string]string{
			"io.kubernetes.pod.namespace":         gatewayNamespace,
			"io.cilium.k8s.policy.serviceaccount": gatewayAccount,
		},
	})
	agent.Ingress = append(agent.Ingress, ciliumapi.IngressRule{
		IngressCommonRule: ciliumapi.IngressCommonRule{
			FromEndpoints: []ciliumapi.EndpointSelector{gateway},
		},
		ToPorts: ciliumapi.PortRules{{
			Ports: []ciliumapi.PortProtocol{{
				Port:     strconv.Itoa(int(agentzv1alpha1.BrowserPort)),
				Protocol: ciliumapi.ProtoTCP,
			}},
		}},
	})
	return agent
}

// Infrastructure excludes gateways, skill jobs and any separately isolated runners.
func Infrastructure(description string, extraIngress ciliumapi.IngressRule, excluded ...string) *ciliumapi.Rule {
	missing := func(key string) slimv1.LabelSelectorRequirement {
		return slimv1.LabelSelectorRequirement{Key: key, Operator: slimv1.LabelSelectorOpDoesNotExist}
	}
	exclusions := make([]slimv1.LabelSelectorRequirement, 1, 1+len(excluded))
	exclusions[0] = missing(agentzv1alpha1.AgentSkillsJobLabel)
	for _, key := range excluded {
		exclusions = append(exclusions, missing(key))
	}
	selector := func(extra slimv1.LabelSelectorRequirement) ciliumapi.EndpointSelector {
		labels := &slimv1.LabelSelector{MatchExpressions: append(slices.Clone(exclusions), extra)}
		return ciliumapi.NewESFromK8sLabelSelector(ciliumlabels.LabelSourceK8sKeyPrefix, labels)
	}
	peers := []ciliumapi.EndpointSelector{selector(missing(agentzv1alpha1.AgentLabel))}
	isolatedAccounts := slimv1.LabelSelectorRequirement{
		Key:      "io.cilium.k8s.policy.serviceaccount",
		Operator: slimv1.LabelSelectorOpNotIn,
		Values:   []string{"inference", "mcp", "extauth"},
	}
	return &ciliumapi.Rule{
		Description:      description,
		EndpointSelector: selector(isolatedAccounts),
		Ingress: []ciliumapi.IngressRule{
			{IngressCommonRule: ciliumapi.IngressCommonRule{FromEndpoints: peers}},
			extraIngress,
		},
		Egress: []ciliumapi.EgressRule{
			{EgressCommonRule: ciliumapi.EgressCommonRule{ToEndpoints: peers}},
			DNSEgress(),
		},
	}
}

// TCPIngress permits only the named ports from the selected endpoints.
func TCPIngress(from []ciliumapi.EndpointSelector, port string, more ...string) ciliumapi.IngressRule {
	ports := make([]ciliumapi.PortProtocol, 1, 1+len(more))
	ports[0] = ciliumapi.PortProtocol{Port: port, Protocol: ciliumapi.ProtoTCP}
	for _, p := range more {
		ports = append(ports, ciliumapi.PortProtocol{Port: p, Protocol: ciliumapi.ProtoTCP})
	}
	return ciliumapi.IngressRule{
		IngressCommonRule: ciliumapi.IngressCommonRule{FromEndpoints: from},
		ToPorts:           ciliumapi.PortRules{{Ports: ports}},
	}
}

// SandboxIngress admits an Agent, and its step pods that run as the worker
// accounts named by workerSuffixes, to the Agent's own routes.
func SandboxIngress(agent *agentzv1alpha1.Agent, routes ciliumapi.PortRulesHTTP, workerSuffixes ...string) ciliumapi.IngressRule {
	sources := make([]ciliumapi.EndpointSelector, 1, 1+len(workerSuffixes))
	sources[0] = ciliumapi.NewESFromLabels(
		PodLabel("io.kubernetes.pod.namespace", agent.Namespace), PodLabel("app.kubernetes.io/name", agentzv1alpha1.AgentAppName),
		PodLabel("app.kubernetes.io/instance", agent.Name), PodLabel(agentzv1alpha1.AgentLabel, agent.Name),
		PodLabel("agentz.accuknox.com/managed", "true"),
	)
	for _, suffix := range workerSuffixes {
		sources = append(sources, AgentPods(agent.Namespace, agent.Name, agent.Name+suffix))
	}
	rule := TCPIngress(sources, "80")
	rule.ToPorts[0].Rules = &ciliumapi.L7Rules{HTTP: routes}
	return rule
}

// NamespacedGateway selects the service account and gateway together.
func NamespacedGateway(namespace, name string, extra ...ciliumlabels.Label) ciliumapi.EndpointSelector {
	return ciliumapi.NewESFromLabels(append(
		extra,
		ciliumlabels.NewLabel("io.kubernetes.pod.namespace", namespace, ciliumlabels.LabelSourceK8s),
		ciliumlabels.NewLabel("io.cilium.k8s.policy.serviceaccount", name, ciliumlabels.LabelSourceK8s),
		ciliumlabels.NewLabel("gateway.networking.k8s.io/gateway-name", name, ciliumlabels.LabelSourceK8s),
	)...)
}
