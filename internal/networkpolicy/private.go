package networkpolicy

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	serviceSuffix = ".svc.cluster.local"
	openBaoPort   = 8200
)

var errProtectedService = errors.New("must not be a service used by the worker or the Kubernetes control plane")

// Destinations decides which hosts a tenant may name. The zero value admits
// public hosts only, as Hosted requires.
type Destinations struct {
	// Private admits private networks and in-cluster Services. Set it only on a
	// cluster that serves a single organization.
	Private bool
	// ProtectedNamespaces hold AgentZ and the services it depends on.
	ProtectedNamespaces []string
	// ProtectedAddrs reach the Kubernetes API server.
	ProtectedAddrs []netip.Addr
}

// ServiceHost splits name.namespace.svc.cluster.local.
func ServiceHost(host string) (namespace, name string, ok bool) {
	prefix, found := strings.CutSuffix(canonicalHost(host), serviceSuffix)
	name, namespace, split := strings.Cut(prefix, ".")
	ok = found && split && name != "" && namespace != "" && !strings.Contains(namespace, ".")
	return namespace, name, ok
}

// CheckHost decides from the host alone. CheckDial covers what it resolves to.
func (d Destinations) CheckHost(host string) error {
	if namespace, name, ok := ServiceHost(host); ok && d.Private {
		return d.checkService(namespace, name)
	}
	if err := CheckHost(host); err != nil {
		return err
	}
	if !d.Private && IsPrivateHost(host) {
		return errors.New("must be public")
	}
	return nil
}

func (d Destinations) checkService(namespace, name string) error {
	protected := strings.HasPrefix(namespace, "kube-") ||
		namespace == corev1.NamespaceDefault && name == "kubernetes" ||
		slices.Contains(d.ProtectedNamespaces, namespace)
	if protected {
		return errProtectedService
	}
	return nil
}

// CheckDial checks the resolved address against protected destinations.
// Excluding all pods and nodes also requires an egress policy. The worker
// runtime does not install one.
func (d Destinations) CheckDial(host string, target netip.AddrPort) error {
	addr := target.Addr().WithZone("")
	if IsPublicAddr(addr) {
		return nil
	}
	if !d.Private {
		return fmt.Errorf("destination %s is not public", addr)
	}
	if err := CheckCIDR(netip.PrefixFrom(addr, addr.BitLen())); err != nil {
		return fmt.Errorf("destination %s %w", addr, err)
	}
	_, _, service := ServiceHost(host)
	if slices.Contains(d.ProtectedAddrs, addr) || target.Port() == openBaoPort && !service {
		return fmt.Errorf("destination %s is reserved for the cluster", target)
	}
	return nil
}

// Egress permits tenant-supplied destinations, including the in-cluster Services
// d admits. A Service that is missing or not admitted opens nothing.
func (d Destinations) Egress(ctx context.Context, c client.Reader, targets []Target) ([]ciliumapi.EgressRule, error) {
	rules := TenantEgress(targets)
	if !d.Private {
		return rules, nil
	}
	for _, target := range targets {
		service, err := d.ServiceEgress(ctx, c, target.Host, target.Port)
		if err != nil {
			return nil, err
		}
		rules = append(rules, service...)
	}
	return rules, nil
}

// ServiceEgress opens one port of an admitted Service, or all of them when port
// is zero. Cilium matches the backend's port, not the Service's.
func (d Destinations) ServiceEgress(ctx context.Context, c client.Reader, host string, port int32) ([]ciliumapi.EgressRule, error) {
	namespace, name, ok := ServiceHost(host)
	if !ok || !d.Private || d.checkService(namespace, name) != nil {
		return nil, nil
	}
	var ns corev1.Namespace
	err := c.Get(ctx, client.ObjectKey{Name: namespace}, &ns)
	tenant := err == nil && ns.Labels[agentzv1alpha1.TenantOrganizationIDLabel] != ""
	if apierrors.IsNotFound(err) || tenant {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get namespace of Service %s: %w", host, err)
	}
	var service corev1.Service
	err = c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &service)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get Service %s: %w", host, err)
	}

	var ports []ciliumapi.PortProtocol
	for _, item := range service.Spec.Ports {
		tcp := item.Protocol == "" || item.Protocol == corev1.ProtocolTCP
		if port != 0 && item.Port != port || !tcp {
			continue
		}
		backend := item.TargetPort.String()
		if item.TargetPort == (intstr.IntOrString{}) {
			backend = strconv.FormatInt(int64(item.Port), 10)
		}
		ports = append(ports, ciliumapi.PortProtocol{Port: backend, Protocol: ciliumapi.ProtoTCP})
	}
	if len(ports) == 0 {
		return nil, nil
	}
	dns := DNSEgress()
	dns.ToPorts[0].Rules = &ciliumapi.L7Rules{DNS: ciliumapi.PortRulesDNS{{MatchName: canonicalHost(host)}}}
	return []ciliumapi.EgressRule{{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToServices: []ciliumapi.Service{{
				K8sService: &ciliumapi.K8sServiceNamespace{ServiceName: name, Namespace: namespace},
			}},
		},
		ToPorts: ciliumapi.PortRules{{Ports: ports}},
	}, dns}, nil
}

// EgressDeny is MetadataEgressDeny plus, on a customer cluster, the Kubernetes
// API. A managed cluster can serve it from outside, where an address or name
// rule selects it. Do not use it for pods that call the API themselves.
func (d Destinations) EgressDeny() []ciliumapi.EgressDenyRule {
	rules := MetadataEgressDeny()
	if !d.Private {
		return rules
	}
	return append(rules, ciliumapi.EgressDenyRule{
		EgressCommonRule: ciliumapi.EgressCommonRule{
			ToEntities: ciliumapi.EntitySlice{ciliumapi.EntityKubeAPIServer},
		},
	})
}

// InferenceEgressDeny blocks private addresses on hosted gateways even when
// a public provider hostname resolves to one after admission.
func (d Destinations) InferenceEgressDeny() []ciliumapi.EgressDenyRule {
	if d.Private {
		return d.EgressDeny()
	}
	return denyCIDRs(hostedInferenceDenyPrefixes)
}

// Args passes d to a sinjector or extauth container. It reads the API server
// addresses on every call so a moved endpoint stays protected.
func (d Destinations) Args(ctx context.Context, c client.Reader) ([]string, error) {
	if !d.Private {
		return nil, nil
	}
	addrs, err := APIServerAddrs(ctx, c)
	if err != nil {
		return nil, err
	}
	args := []string{"--private-destinations"}
	for _, addr := range addrs {
		args = append(args, "--protected-address", addr.String())
	}
	return args, nil
}

// APIServerAddrs lists every address that reaches the Kubernetes API server.
func APIServerAddrs(ctx context.Context, c client.Reader) ([]netip.Addr, error) {
	const name = "kubernetes"
	var service corev1.Service
	err := c.Get(ctx, client.ObjectKey{Namespace: corev1.NamespaceDefault, Name: name}, &service)
	if err != nil {
		return nil, fmt.Errorf("get Kubernetes API Service: %w", err)
	}
	var slicesList discoveryv1.EndpointSliceList
	err = c.List(ctx, &slicesList, client.InNamespace(corev1.NamespaceDefault), client.MatchingLabels{discoveryv1.LabelServiceName: name})
	if err != nil {
		return nil, fmt.Errorf("list Kubernetes API endpoints: %w", err)
	}
	raw := slices.Clone(service.Spec.ClusterIPs)
	for _, slice := range slicesList.Items {
		for _, endpoint := range slice.Endpoints {
			raw = append(raw, endpoint.Addresses...)
		}
	}
	addrs := make([]netip.Addr, 0, len(raw))
	for _, value := range raw {
		addr, err := netip.ParseAddr(value)
		if err != nil {
			return nil, fmt.Errorf("parse Kubernetes API address: %w", err)
		}
		addrs = append(addrs, addr)
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	return slices.Compact(addrs), nil
}

// InfrastructureNamespaces returns the namespaces no tenant may name a Service
// in: the release's own, those serving its endpoints, and the dependencies the
// installation guide deploys.
func InfrastructureNamespaces(release string, endpoints ...string) []string {
	namespaces := []string{
		release, "agentgateway-system", "argo", "cert-manager", "cilium-secrets", "cnpg-system",
		"external-secrets", "kueue-system", "openbao", "rustfs", "spire", "zot",
	}
	for _, endpoint := range endpoints {
		if !strings.Contains(endpoint, "://") {
			endpoint = "http://" + endpoint
		}
		target, err := URLTarget(endpoint)
		if err != nil {
			continue
		}
		// A Service may be named without its cluster domain, as in openbao.openbao.svc.
		labels := strings.Split(canonicalHost(target.Host), ".")
		if len(labels) == 2 && IsPrivateHost(target.Host) || len(labels) > 2 && labels[2] == "svc" {
			namespaces = append(namespaces, labels[1])
		}
	}
	slices.Sort(namespaces)
	return slices.Compact(namespaces)
}
