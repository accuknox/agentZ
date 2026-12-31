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

package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (r *Reconciler) reconcileGateway(ctx context.Context, reader client.Reader, namespace string) error {
	owners, err := gatewayOwners(ctx, reader, namespace)
	if err != nil {
		return err
	}
	delegated, err := r.delegated(ctx, namespace, mcp.GatewayName)
	if err != nil {
		return err
	}
	if len(owners) == 0 {
		if delegated {
			return nil
		}
		gateway := metav1.ObjectMeta{Name: mcp.GatewayName, Namespace: namespace}
		return ctrlutil.Delete(ctx, r.Client,
			&agentgatewayv1alpha1.AgentgatewayPolicy{
				ObjectMeta: metav1.ObjectMeta{Name: tracePolicyName, Namespace: namespace},
			},
			&agentgatewayv1alpha1.AgentgatewayBackend{
				ObjectMeta: metav1.ObjectMeta{Name: traceBackendName, Namespace: namespace},
			},
			&ciliumv2.CiliumNetworkPolicy{ObjectMeta: gateway},
			&gwv1.Gateway{ObjectMeta: gateway},
			&agentgatewayv1alpha1.AgentgatewayParameters{
				ObjectMeta: metav1.ObjectMeta{Name: mcp.AgentgatewayParametersName, Namespace: namespace},
			},
		)
	}

	if err := r.applyGateway(ctx, mcp.Gateway(namespace), owners, delegated); err != nil {
		return err
	}
	if err := r.reconcileGatewayNetworkPolicy(ctx, reader, namespace, owners); err != nil {
		return err
	}
	if err := r.reconcileTracePolicy(ctx, namespace, owners); err != nil {
		return err
	}
	return r.ensureAgentgatewayParameters(ctx, namespace, mcp.AgentgatewayParametersName)
}

func validatedMCPRefs(sandbox *agentzv1alpha1.Sandbox, conns []agentzv1alpha1.MCPConnection) (map[string][]agentzv1alpha1.SandboxMCPTool, error) {
	refsByName := make(map[string][]agentzv1alpha1.SandboxMCPTool, len(sandbox.Spec.MCPConnectionRefs))
	for _, ref := range sandbox.Spec.MCPConnectionRefs {
		name := strings.TrimSpace(ref.Name)
		if name == "" {
			return nil, fmt.Errorf("sandbox %q has an mcp connection ref with an empty name", sandbox.Name)
		}
		if _, ok := refsByName[name]; ok {
			return nil, fmt.Errorf("sandbox %q references mcp connection %q more than once", sandbox.Name, name)
		}
		tools := make([]agentzv1alpha1.SandboxMCPTool, 0, len(ref.Tools))
		seenTools := make(map[string]struct{}, len(ref.Tools))
		for _, rawTool := range ref.Tools {
			toolName := strings.TrimSpace(rawTool.Name)
			if toolName == "" {
				return nil, fmt.Errorf("sandbox %q mcp connection %q has an empty tool name", sandbox.Name, name)
			}
			if _, ok := seenTools[toolName]; ok {
				return nil, fmt.Errorf("sandbox %q mcp connection %q enables tool %q more than once", sandbox.Name, name, toolName)
			}
			seenTools[toolName] = struct{}{}
			tools = append(tools, agentzv1alpha1.SandboxMCPTool{
				Name:           toolName,
				RequireConsent: rawTool.RequireConsent,
			})
		}
		refsByName[name] = tools
	}

	connsByName := make(map[string]*agentzv1alpha1.MCPConnection, len(conns))
	for i := range conns {
		connsByName[conns[i].Name] = &conns[i]
	}
	for name, tools := range refsByName {
		conn, ok := connsByName[name]
		if !ok {
			return nil, fmt.Errorf("sandbox %q references missing mcp connection %q", sandbox.Name, name)
		}
		if !conn.Status.ToolCatalogReady {
			return nil, fmt.Errorf("sandbox %q mcp connection %q tool catalog is not ready", sandbox.Name, name)
		}
		if len(tools) == 0 {
			return nil, fmt.Errorf("sandbox %q mcp connection %q has no enabled tools, so patch or recreate the Sandbox", sandbox.Name, name)
		}

		toolNames := make(map[string]struct{}, len(conn.Status.Tools))
		for _, tool := range conn.Status.Tools {
			toolNames[tool.Name] = struct{}{}
		}
		for _, tool := range tools {
			if _, ok := toolNames[tool.Name]; !ok {
				return nil, fmt.Errorf("sandbox %q mcp connection %q enables unknown tool %q", sandbox.Name, name, tool.Name)
			}
		}
	}

	return refsByName, nil
}

func (r *Reconciler) reconcileBackend(ctx context.Context, sandbox *agentzv1alpha1.Sandbox, conns []agentzv1alpha1.MCPConnection) error {
	refsByName, err := validatedMCPRefs(sandbox, conns)
	if err != nil {
		return err
	}
	targets := make([]agentgatewayv1alpha1.McpTargetSelector, 0, len(conns)+1)
	uids := make([]string, 0, len(conns))
	matchExpressions := make([]agentgatewayv1alpha1.CELExpression, 0, len(sandbox.Spec.MCPConnectionRefs))
	for _, conn := range conns {
		target, err := mcp.ParseTarget(&conn)
		if err != nil {
			return fmt.Errorf("resolve target for %q: %w", conn.Name, err)
		}
		policies := &agentgatewayv1alpha1.BackendSimple{}
		if target.Secure {
			policies.TLS = &agentgatewayv1alpha1.BackendTLS{
				Sni: &target.Host,
			}
			if conn.Spec.Endpoint.InsecureSkipVerify {
				mode := agentgatewayv1alpha1.InsecureTLSModeAll
				policies.TLS.InsecureSkipVerify = &mode
			}
		}
		if conn.Spec.Endpoint.Timeout != nil {
			policies.HTTP = &agentgatewayv1alpha1.BackendHTTP{
				RequestTimeout: &agentgatewayv1alpha1.Duration{
					Duration: conn.Spec.Endpoint.Timeout.Duration,
				},
			}
		}
		if policies.TLS == nil && policies.HTTP == nil {
			policies = nil
		}

		uids = append(uids, string(conn.UID))
		targets = append(targets, agentgatewayv1alpha1.McpTargetSelector{
			Name: gwv1.SectionName(conn.Name),
			Static: &agentgatewayv1alpha1.McpTarget{
				Host:     &target.Host,
				Port:     target.Port,
				Path:     target.Path,
				Protocol: target.Protocol,
				Policies: policies,
			},
		})

		tools, ok := refsByName[conn.Name]
		if !ok {
			return fmt.Errorf("mcp connection ref %q is missing from sandbox spec", conn.Name)
		}
		for _, tool := range tools {
			expression := fmt.Sprintf(`mcp.tool.target == %q && mcp.tool.name == %q`, conn.Name, tool.Name)
			matchExpressions = append(matchExpressions, agentgatewayv1alpha1.CELExpression(expression))
		}
	}
	if len(conns) == 1 {
		host := mcp.ExtAuthServiceName + "." + conns[0].Namespace + ".svc.cluster.local"
		path := agentgatewayv1alpha1.LongString(mcp.ExtAuthMCPPath)
		protocol := agentgatewayv1alpha1.MCPProtocolStreamableHTTP
		targets = append(targets, agentgatewayv1alpha1.McpTargetSelector{
			Name: gwv1.SectionName(mcp.MCPHelperTargetName),
			Static: &agentgatewayv1alpha1.McpTarget{
				Host:     &host,
				Port:     mcp.ExtAuthMCPPort,
				Path:     &path,
				Protocol: &protocol,
			},
		})
	}

	backend := &agentgatewayv1alpha1.AgentgatewayBackend{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mcp.SandboxBackendName(sandbox.Name),
			Namespace: sandbox.Namespace,
		},
	}
	_, err = controllerutil.CreateOrPatch(ctx, r.Client, backend, func() error {
		metav1.SetMetaDataAnnotation(&backend.ObjectMeta, mcp.BackendConnectionsAnnotation, strings.Join(uids, ","))
		backend.Spec = agentgatewayv1alpha1.AgentgatewayBackendSpec{
			MCP: &agentgatewayv1alpha1.MCPBackend{
				Targets:        targets,
				SessionRouting: agentgatewayv1alpha1.Stateful,
				// One unhealthy MCP target must not make healthy targets unreachable.
				// Agentgateway still fails requests when every target is unavailable.
				FailureMode: agentgatewayv1alpha1.FailOpen,
			},
			Policies: &agentgatewayv1alpha1.BackendFull{
				MCP: &agentgatewayv1alpha1.BackendMCP{
					Authorization: &agentgatewayv1alpha1.Authorization{
						Action: agentgatewayv1alpha1.AuthorizationPolicyActionAllow,
						Policy: agentgatewayv1alpha1.AuthorizationPolicy{
							MatchExpressions: matchExpressions,
						},
					},
				},
			},
		}
		return ctrl.SetControllerReference(sandbox, backend, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("reconcile backend: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileRoute(ctx context.Context, reader client.Reader, sandbox *agentzv1alpha1.Sandbox) error {
	route := &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mcp.SandboxRouteName(sandbox.Name),
			Namespace: sandbox.Namespace,
		},
	}
	agents, err := referencingAgents(ctx, reader, sandbox)
	if err != nil {
		return fmt.Errorf("find sandbox agents: %w", err)
	}
	// HTTPRoute permits 64 matches per rule and 128 per route. Removing an
	// unrepresentable route keeps a previously valid route from failing open.
	if len(agents) == 0 || len(agents) > 128 {
		err := r.Delete(ctx, route)
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete route without valid matches: %w", err)
		}
		if len(agents) > 128 {
			return fmt.Errorf("route has %d agent matches, but the maximum is 128", len(agents))
		}
		return nil
	}

	_, err = controllerutil.CreateOrPatch(ctx, r.Client, route, func() error {
		group := gwv1.Group("agentgateway.dev")
		kind := gwv1.Kind("AgentgatewayBackend")
		pathType := gwv1.PathMatchPathPrefix
		matches := make([]gwv1.HTTPRouteMatch, 0, len(agents))
		for i := range agents {
			path := mcp.AgentRoutePath(sandbox.Name, agents[i].Namespace, agents[i].Name)
			matches = append(matches, gwv1.HTTPRouteMatch{
				Path: &gwv1.HTTPPathMatch{
					Type:  &pathType,
					Value: &path,
				},
			})
		}
		backendRefs := []gwv1.HTTPBackendRef{{
			BackendRef: gwv1.BackendRef{
				BackendObjectReference: gwv1.BackendObjectReference{
					Group: &group,
					Kind:  &kind,
					Name:  gwv1.ObjectName(mcp.SandboxBackendName(sandbox.Name)),
				},
			},
		}}
		rules := make([]gwv1.HTTPRouteRule, 0, (len(matches)+63)/64)
		for len(matches) > 0 {
			n := min(len(matches), 64)
			rules = append(rules, gwv1.HTTPRouteRule{
				Matches:     matches[:n],
				BackendRefs: backendRefs,
			})
			matches = matches[n:]
		}
		route.Spec = gwv1.HTTPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{{
					Name:        gwv1.ObjectName(mcp.GatewayName),
					SectionName: new(gwv1.SectionName("http")),
				}},
			},
			Rules: rules,
		}
		return ctrl.SetControllerReference(sandbox, route, r.Scheme)
	})
	if err != nil {
		return fmt.Errorf("reconcile route: %w", err)
	}
	return nil
}

func (r *Reconciler) cleanupSandboxRuntime(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) error {
	return ctrlutil.Delete(ctx, r.Client,
		&gwv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{
				Name:      mcp.SandboxRouteName(sandbox.Name),
				Namespace: sandbox.Namespace,
			},
		},
		&agentgatewayv1alpha1.AgentgatewayBackend{
			ObjectMeta: metav1.ObjectMeta{
				Name:      mcp.SandboxBackendName(sandbox.Name),
				Namespace: sandbox.Namespace,
			},
		},
	)
}

// delegated reports whether a delegation route attaches to the named Gateway,
// which then outlives its Sandboxes.
func (r *Reconciler) delegated(ctx context.Context, namespace, gateway string) (bool, error) {
	routes := &gwv1.HTTPRouteList{}
	err := r.List(ctx, routes, client.InNamespace(namespace), client.HasLabels{authorization.DelegationLabel})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(routes.Items, func(route gwv1.HTTPRoute) bool {
		return slices.ContainsFunc(route.Spec.ParentRefs, func(parent gwv1.ParentReference) bool {
			return parent.Name == gwv1.ObjectName(gateway)
		})
	}), nil
}

// applyGateway moves the Gateway to desired, keeping the listener the
// delegation runtime adds. A delegated Gateway keeps its owners.
func (r *Reconciler) applyGateway(ctx context.Context, desired *gwv1.Gateway, owners []agentzv1alpha1.Sandbox, delegated bool) error {
	gateway := &gwv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{Name: desired.Name, Namespace: desired.Namespace},
	}
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, gateway, func() error {
		for _, listener := range gateway.Spec.Listeners {
			if listener.Name == "delegation" {
				desired.Spec.Listeners = append(desired.Spec.Listeners, listener)
			}
		}
		gateway.Spec = desired.Spec
		if !delegated {
			gateway.OwnerReferences = sandboxOwnerReferences(owners)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile gateway %s: %w", desired.Name, err)
	}
	return nil
}

func gatewayOwners(ctx context.Context, reader client.Reader, namespace string) ([]agentzv1alpha1.Sandbox, error) {
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := reader.List(ctx, sandboxes, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list sandboxes: %w", err)
	}

	owners := make([]agentzv1alpha1.Sandbox, 0, len(sandboxes.Items))
	for _, sandbox := range sandboxes.Items {
		if !configuration.Live(&sandbox) {
			continue
		}
		conns, err := mcp.LoadConnections(ctx, reader, &sandbox)
		if err != nil {
			return nil, err
		}
		if len(conns) == 0 {
			continue
		}
		owners = append(owners, sandbox)
	}
	slices.SortFunc(owners, func(a, b agentzv1alpha1.Sandbox) int {
		return strings.Compare(a.Name, b.Name)
	})
	return owners, nil
}

func sandboxOwnerReferences(owners []agentzv1alpha1.Sandbox) []metav1.OwnerReference {
	refs := make([]metav1.OwnerReference, 0, len(owners))
	for _, sandbox := range owners {
		refs = append(refs, metav1.OwnerReference{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "Sandbox",
			Name:       sandbox.Name,
			UID:        sandbox.UID,
		})
	}
	return refs
}

func (r *Reconciler) reconcileTracePolicy(ctx context.Context, namespace string, owners []agentzv1alpha1.Sandbox) error {
	if err := r.reconcileTraceBackend(ctx, namespace, traceBackendName, owners); err != nil {
		return err
	}

	backendRef := r.TraceBackend.BackendRef(traceBackendName)
	randomSampling := agentgatewayv1alpha1.CELExpression(`true`)
	attrs := &agentgatewayv1alpha1.LogTracingAttributes{
		Add: []agentgatewayv1alpha1.AttributeAdd{
			{
				Name:       "agentz.tenant_namespace",
				Expression: `request.path.split("/")[3]`,
			},
			{
				Name:       "agentz.agent_name",
				Expression: `request.path.split("/")[4]`,
			},
			{
				Name:       "session.id",
				Expression: `mcp.sessionId`,
			},
			{
				Name:       "mcp.connection.name",
				Expression: `mcp.tool.target`,
			},
			{
				Name:       "mcp.tool.name",
				Expression: `mcp.tool.name`,
			},
			{
				Name:       "tool.name",
				Expression: `mcp.tool.name`,
			},
			{
				Name:       "tool.parameters",
				Expression: `mcp.tool.arguments`,
			},
			{
				Name:       "output.value",
				Expression: `mcp.tool.result`,
			},
			{
				Name:       "tool.error",
				Expression: `mcp.tool.error`,
			},
		},
	}
	resources := []agentgatewayv1alpha1.ResourceAdd{
		{
			Name:       "service.name",
			Expression: agentgatewayv1alpha1.CELExpression(strconv.Quote("agentz-mcp-gateway")),
		},
		{
			Name:       "service.namespace",
			Expression: agentgatewayv1alpha1.CELExpression(strconv.Quote(namespace)),
		},
	}

	policy := &agentgatewayv1alpha1.AgentgatewayPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: tracePolicyName, Namespace: namespace},
	}
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, policy, func() error {
		policy.OwnerReferences = sandboxOwnerReferences(owners)
		policy.Spec = agentgatewayv1alpha1.AgentgatewayPolicySpec{
			TargetRefs: ctrlutil.GatewayTarget(mcp.GatewayName, nil),
			Frontend: &agentgatewayv1alpha1.Frontend{
				Tracing: &agentgatewayv1alpha1.Tracing{
					PolicyBackendEndpoint: agentgatewayv1alpha1.PolicyBackendEndpoint{
						BackendRef: backendRef,
					},
					Protocol:       agentgatewayv1alpha1.OTLPProtocolGrpc,
					Attributes:     attrs,
					Resources:      resources,
					RandomSampling: &randomSampling,
				},
			},
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile trace policy: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileTraceBackend(ctx context.Context, namespace, name string, owners []agentzv1alpha1.Sandbox) error {
	backend := &agentgatewayv1alpha1.AgentgatewayBackend{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
	}
	if r.TraceBackend.Mode == TraceBackendModeService {
		return ctrlutil.Delete(ctx, r.Client, backend)
	}
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, backend, func() error {
		backend.OwnerReferences = sandboxOwnerReferences(owners)
		backend.Spec = agentgatewayv1alpha1.AgentgatewayBackendSpec{
			Static: &agentgatewayv1alpha1.StaticBackend{
				Host: r.TraceBackend.Host,
				Port: r.TraceBackend.Port,
			},
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile trace backend: %w", err)
	}
	return nil
}

func (r *Reconciler) reconcileGatewayNetworkPolicy(ctx context.Context, reader client.Reader, namespace string, owners []agentzv1alpha1.Sandbox) error {
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mcp.GatewayName,
			Namespace: namespace,
		},
	}

	_, err := controllerutil.CreateOrPatch(ctx, r.Client, policy, func() error {
		ingress := make([]ciliumapi.IngressRule, 0, len(owners))
		targets := []networkpolicy.Target{}
		extAuthNamespaces := []string{}
		for i := range owners {
			connections, err := mcp.LoadConnections(ctx, reader, &owners[i])
			if err != nil {
				return fmt.Errorf("load sandbox connections: %w", err)
			}
			for j := range connections {
				target, err := mcp.ParseTarget(&connections[j])
				if err != nil {
					return fmt.Errorf("resolve MCP target: %w", err)
				}
				targets = append(targets, networkpolicy.Target{
					Host: target.Host,
					Port: target.Port,
				})
				extAuthNamespaces = append(extAuthNamespaces, connections[j].Namespace)
			}
			agents, err := referencingAgents(ctx, reader, &owners[i])
			if err != nil {
				return fmt.Errorf("find sandbox agents: %w", err)
			}
			for j := range agents {
				agt := &agents[j]
				routePath := mcp.AgentRoutePath(owners[i].Name, agt.Namespace, agt.Name)
				// Cilium matches the path and query string. OpenCode adds ?codemode=false.
				path := "^" + regexp.QuoteMeta(routePath) + "([/?].*)?$"
				routes := ciliumapi.PortRulesHTTP{
					{Method: "GET", Path: path},
					{Method: "POST", Path: path},
					{Method: "DELETE", Path: path},
				}
				// Chat workers never reach MCP. Their parent calls connectors under chat consent.
				ingress = append(ingress, networkpolicy.SandboxIngress(agt, routes, agentzv1alpha1.StepWorkerSuffix))
			}
		}
		policy.OwnerReferences = sandboxOwnerReferences(owners)
		policy.Spec = gatewayNetworkPolicySpec(namespace, mcp.GatewayName, r.TraceBackend)
		policy.Spec.Ingress = ingress
		tenantEgress, err := r.Destinations.Egress(ctx, reader, targets)
		if err != nil {
			return fmt.Errorf("resolve MCP destinations: %w", err)
		}
		policy.Spec.Egress = append(policy.Spec.Egress, tenantEgress...)
		policy.Spec.EgressDeny = r.Destinations.EgressDeny()
		slices.Sort(extAuthNamespaces)
		for _, authNamespace := range slices.Compact(extAuthNamespaces) {
			egress := networkpolicy.ServiceEgress(authNamespace, mcp.ExtAuthServiceName, mcp.ExtAuthPort, mcp.ExtAuthMCPPort)
			policy.Spec.Egress = append(policy.Spec.Egress, egress...)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile gateway network policy: %w", err)
	}
	return nil
}

func gatewayNetworkPolicySpec(namespace, gatewayName string, traceBackend TraceBackend) *ciliumapi.Rule {
	rule := &ciliumapi.Rule{
		EndpointSelector: networkpolicy.NamespacedGateway(namespace, gatewayName,
			networkpolicy.PodLabel("app.kubernetes.io/name", gatewayName),
			networkpolicy.PodLabel("app.kubernetes.io/instance", gatewayName),
		),
		Egress: []ciliumapi.EgressRule{networkpolicy.NamespaceEgress()},
	}
	rule.Egress = append(rule.Egress, networkpolicy.ServiceEgress(
		agentGatewayControlPlaneNamespace,
		agentGatewayControlPlaneName,
		agentGatewayControlPlanePort,
	)...)
	rule.Egress = append(rule.Egress, traceBackend.Egress()...)
	return rule
}

func (r *Reconciler) ensureAgentgatewayParameters(ctx context.Context, namespace, name string) error {
	tier, err := r.Tiers.ForNamespace(ctx, r.Client, namespace)
	if err != nil {
		return err
	}
	deployment, err := ProxyDeployment(tier.Placement)
	if err != nil {
		return err
	}
	parameters := &agentgatewayv1alpha1.AgentgatewayParameters{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
	}
	_, err = controllerutil.CreateOrPatch(ctx, r.Client, parameters, func() error {
		parameters.Spec.Service = &agentgatewayv1alpha1.KubernetesResourceOverlay{
			Spec: &apiextensionsv1.JSON{Raw: []byte(`{"type":"ClusterIP"}`)},
		}
		parameters.Spec.Resources = r.ProxyResources.DeepCopy()
		parameters.Spec.Deployment = deployment
		// A tenant backend name may resolve to loopback, which Cilium cannot
		// see. Without the admin listener, such a backend cannot reconfigure
		// or stop the proxy.
		ctrlutil.SetGatewayEnv(parameters, corev1.EnvVar{Name: "ADMIN_ADDR", Value: "off"})
		return nil
	})
	return err
}

// ProxyDeployment is the AgentgatewayParameters Deployment overlay that pins
// a proxy to the nodes placement selects, or nil when placement is empty.
// Marshalling through maps sorts keys the way the API server stores the
// overlay, so an unchanged overlay compares equal.
func ProxyDeployment(placement agentzv1alpha1.Placement) (*agentgatewayv1alpha1.KubernetesResourceOverlay, error) {
	podSpec, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&placement)
	if err != nil {
		return nil, fmt.Errorf("convert placement: %w", err)
	}
	if len(podSpec) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(map[string]any{"template": map[string]any{"spec": podSpec}})
	if err != nil {
		return nil, fmt.Errorf("marshal proxy deployment overlay: %w", err)
	}
	return &agentgatewayv1alpha1.KubernetesResourceOverlay{
		Spec: &apiextensionsv1.JSON{Raw: raw},
	}, nil
}
