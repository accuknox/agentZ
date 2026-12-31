package sandbox

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const sandboxNamespaceLabel = "agentz.accuknox.com/sandbox-namespace"

// poolProviderKeys resolves the selected provider of each pool member. A pool is
// one backend, so its route and egress must reflect selection changes even
// before the pool controller updates its status.
func poolProviderKeys(ctx context.Context, reader client.Reader, pool *agentzv1alpha1.InferencePool) ([]client.ObjectKey, error) {
	keys := make([]client.ObjectKey, 0, len(pool.Spec.Members))
	for _, member := range pool.Spec.Members {
		key, err := inference.SelectedProviderKey(ctx, reader, pool.Namespace, agentzv1alpha1.InferenceModelRef(member))
		if err != nil {
			return nil, fmt.Errorf("resolve inference pool %q member scope: %w", pool.Name, err)
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func (r *Reconciler) reconcileInference(ctx context.Context, sandbox *agentzv1alpha1.Sandbox) (bool, error) {
	reader := scope.Snapshot(r.Client)
	// Revoke stale access before rendering the remaining dependencies. A failed
	// provider read or gateway update must not keep an unrelated grant alive.
	desired := make(map[string]struct{})
	desiredGrants := make(map[client.ObjectKey]struct{})
	keep := func(name, namespace string) {
		desired[inference.SandboxProviderRuntimeName(sandbox.Name, name)] = struct{}{}
		if namespace != sandbox.Namespace {
			desiredGrants[grantKey(sandbox, name, namespace)] = struct{}{}
		}
	}
	var poolErr error
	models := make(map[client.ObjectKey][]string)
	targets := []inference.SandboxTarget{}
	ready := len(sandbox.Spec.Inference.Models) > 0
	for _, ref := range sandbox.Spec.Inference.Models {
		if ref.Provider == agentzv1alpha1.InferencePoolProvider {
			ns, err := scope.Namespace(ctx, reader, sandbox.Namespace, ref.Scope)
			if err != nil {
				return false, fmt.Errorf("resolve inference reference scope: %w", err)
			}
			pool := &agentzv1alpha1.InferencePool{}
			key := client.ObjectKey{Namespace: ns, Name: ref.Model}
			name := "pool-" + ref.Model
			if err := reader.Get(ctx, key, pool); err != nil {
				if !apierrors.IsNotFound(err) {
					keep(name, ns)
				}
				poolErr = fmt.Errorf("get inference pool %q: %w", ref.Model, err)
				continue
			}
			_, err = poolProviderKeys(ctx, reader, pool)
			if errors.Is(err, scope.ErrNotSelected) {
				ready = false
				continue
			}
			if err != nil {
				return false, err
			}
			keep(name, ns)
			if !configuration.Live(pool) {
				poolErr = fmt.Errorf("inference pool %q is not active", ref.Model)
				continue
			}
			switch pool.Status.State {
			case agentzv1alpha1.InferencePoolStateReady,
				agentzv1alpha1.InferencePoolStatePartiallyDegraded:
			default:
				ready = false
			}
			targets = append(targets, inference.SandboxTarget{
				Name:             name,
				Backend:          pool.Name,
				BackendNamespace: pool.Namespace,
				Path:             inference.SandboxPoolPath(sandbox.Name, pool.Name),
				Models:           []string{pool.Name},
				Labels:           map[string]string{inference.PoolLabel: pool.Name},
				ExtAuth:          true,
			})
			if pool.Spec.AutomaticFailover {
				targets[len(targets)-1].Retries = len(pool.Spec.Members) - 1
			}
			continue
		}
		key, err := inference.SelectedProviderKey(ctx, reader, sandbox.Namespace, ref)
		if errors.Is(err, scope.ErrNotSelected) {
			ready = false
			continue
		}
		if err != nil {
			return false, fmt.Errorf("resolve inference provider scope: %w", err)
		}
		keep(key.Name, key.Namespace)
		models[key] = append(models[key], ref.Model)
	}
	var agents []agentzv1alpha1.Agent
	var agentErr error
	if len(desired) != 0 {
		agents, agentErr = referencingAgents(ctx, reader, sandbox)
		if agentErr == nil && (len(agents) == 0 || len(agents) > 128) {
			clear(desired)
			clear(desiredGrants)
		}
	}
	if err := r.deleteStaleInferenceRuntime(ctx, sandbox, desired, desiredGrants); err != nil {
		return false, err
	}
	if agentErr != nil {
		return false, fmt.Errorf("find inference sandbox agents: %w", agentErr)
	}
	if len(agents) > 128 {
		return false, fmt.Errorf("inference route has %d agent matches, but the maximum is 128", len(agents))
	}
	if err := r.reconcileInferenceGateway(ctx, reader, sandbox.Namespace); err != nil {
		return false, err
	}
	if poolErr != nil || len(models)+len(targets) == 0 {
		return false, poolErr
	}
	bundle, err := guardrails.Resolve(ctx, reader, sandbox.Namespace, sandbox.Spec.Guardrails)
	if err != nil {
		return false, fmt.Errorf("resolve guardrails: %w", err)
	}
	for key, ids := range models {
		provider := &agentzv1alpha1.InferenceProvider{}
		if err := reader.Get(ctx, key, provider); err != nil {
			return false, fmt.Errorf("get inference provider %q: %w", key.Name, err)
		}
		if !configuration.Live(provider) {
			return false, fmt.Errorf("inference provider %q is not active", key.Name)
		}
		ready = ready && provider.Status.State == agentzv1alpha1.InferenceProviderStateReady
		if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
			return false, errors.New("claude subscriptions are only available to external Claude agents")
		}
		for _, id := range ids {
			enabled := slices.ContainsFunc(provider.Spec.Models, func(model agentzv1alpha1.InferenceModel) bool {
				return model.ID == id
			})
			if !enabled {
				return false, fmt.Errorf("inference provider %q does not enable model %q", key.Name, id)
			}
		}
		targets = append(targets, inference.SandboxTarget{
			Name:             provider.Name,
			Backend:          provider.Name,
			BackendNamespace: provider.Namespace,
			Path:             inference.SandboxProviderPath(sandbox.Name, provider.Name),
			Models:           ids,
			Labels:           map[string]string{inference.ProviderLabel: provider.Name},
			ExtAuth:          providerExtAuth(provider),
			VertexAI:         provider.Spec.VertexAI,
		})
	}
	slices.SortFunc(targets, func(a, b inference.SandboxTarget) int {
		return strings.Compare(a.Name, b.Name)
	})
	gateway := &gwv1.Gateway{}
	key := client.ObjectKey{Namespace: sandbox.Namespace, Name: inference.GatewayName}
	if err := r.Get(ctx, key, gateway); err != nil {
		return false, fmt.Errorf("get inference gateway status: %w", err)
	}
	ready = ready && meta.IsStatusConditionTrue(gateway.Status.Conditions, string(gwv1.GatewayConditionProgrammed))
	tracePolicy := &agentgatewayv1alpha1.AgentgatewayPolicy{}
	key.Name = inferenceTracePolicyName
	if err := r.Get(ctx, key, tracePolicy); err != nil {
		return false, fmt.Errorf("get inference trace policy status: %w", err)
	}
	ready = ready && inferencePolicyReady(tracePolicy)
	if len(agents) == 0 {
		return ready, nil
	}
	enforced := true
	for _, target := range targets {
		runtime := inference.RenderSandboxTarget(sandbox.Namespace, sandbox.Name, target, agents, agentgatewayv1alpha1.ExtAuth{
			PolicyBackendEndpoint: agentgatewayv1alpha1.PolicyBackendEndpoint{
				BackendRef: &gwv1.BackendObjectReference{
					Name: gwv1.ObjectName(mcp.ExtAuthServiceName),
					Port: new(mcp.ExtAuthPort),
				},
			},
			GRPC: &agentgatewayv1alpha1.AgentExtAuthGRPC{
				ContextExtensions: map[string]string{
					"agentz.guardrail_namespace": sandbox.Namespace,
					"agentz.guardrail_sandbox":   sandbox.Name,
					"agentz.guardrail_revision":  bundle.Revision,
				},
			},
		})
		bundle.Apply(runtime.Policy)

		if target.BackendNamespace != "" && target.BackendNamespace != sandbox.Namespace {
			key := grantKey(sandbox, target.Name, target.BackendNamespace)
			grant := &gwv1.ReferenceGrant{
				ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			}
			_, err := controllerutil.CreateOrPatch(ctx, r.Client, grant, func() error {
				backend := gwv1.ObjectName(target.Backend)
				grant.Labels = map[string]string{
					inference.SandboxLabel: sandbox.Name,
					sandboxNamespaceLabel:  sandbox.Namespace,
				}
				grant.Spec = gwv1.ReferenceGrantSpec{
					From: []gwv1.ReferenceGrantFrom{{
						Group:     "gateway.networking.k8s.io",
						Kind:      "HTTPRoute",
						Namespace: gwv1.Namespace(sandbox.Namespace),
					}},
					To: []gwv1.ReferenceGrantTo{{
						Group: "agentgateway.dev",
						Kind:  "AgentgatewayBackend",
						Name:  &backend,
					}},
				}
				return nil
			})
			if err != nil {
				return false, fmt.Errorf("reconcile inference backend reference grant: %w", err)
			}
		}
		currentRoute := &gwv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{
				Name:      runtime.Route.Name,
				Namespace: runtime.Route.Namespace,
			},
		}
		_, err := controllerutil.CreateOrPatch(ctx, r.Client, currentRoute, func() error {
			if currentRoute.UID != "" && !metav1.IsControlledBy(currentRoute, sandbox) {
				return errors.New("inference route name is already in use")
			}
			currentRoute.Labels = runtime.Route.Labels
			currentRoute.Spec = runtime.Route.Spec
			return ctrl.SetControllerReference(sandbox, currentRoute, r.Scheme)
		})
		if err != nil {
			return false, fmt.Errorf("reconcile inference route: %w", err)
		}
		ready = ready && inferenceRouteReady(currentRoute)
		currentPolicy := &agentgatewayv1alpha1.AgentgatewayPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      runtime.Policy.Name,
				Namespace: runtime.Policy.Namespace,
			},
		}
		_, err = controllerutil.CreateOrPatch(ctx, r.Client, currentPolicy, func() error {
			if currentPolicy.UID != "" && !metav1.IsControlledBy(currentPolicy, sandbox) {
				return errors.New("inference policy name is already in use")
			}
			currentPolicy.Labels = runtime.Policy.Labels
			currentPolicy.Spec = runtime.Policy.Spec
			return ctrl.SetControllerReference(sandbox, currentPolicy, r.Scheme)
		})
		if err != nil {
			return false, fmt.Errorf("reconcile inference authorization: %w", err)
		}
		policyReady := inferencePolicyReady(currentPolicy)
		enforced = enforced && policyReady
		ready = ready && policyReady
	}
	if enforced {
		sandbox.Status.GuardrailRevision = bundle.Revision
	}
	return ready, nil
}

func grantKey(sandbox *agentzv1alpha1.Sandbox, name, namespace string) client.ObjectKey {
	return client.ObjectKey{
		Name:      inference.SandboxProviderRuntimeName(sandbox.Namespace+"-"+sandbox.Name, name),
		Namespace: namespace,
	}
}

// providerExtAuth reports whether ext-auth injects the provider's credential.
// Sandbox routes and inference gateway egress must agree on it.
func providerExtAuth(provider *agentzv1alpha1.InferenceProvider) bool {
	return provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindOpenAICodex
}

func (r *Reconciler) deleteStaleGrants(ctx context.Context, sandbox *agentzv1alpha1.Sandbox, desiredGrants map[client.ObjectKey]struct{}) error {
	grants := &gwv1.ReferenceGrantList{}
	grantLabels := client.MatchingLabels{
		inference.SandboxLabel: sandbox.Name,
		sandboxNamespaceLabel:  sandbox.Namespace,
	}
	if err := r.List(ctx, grants, grantLabels); err != nil {
		return fmt.Errorf("list inference backend reference grants: %w", err)
	}
	for i := range grants.Items {
		if _, ok := desiredGrants[client.ObjectKeyFromObject(&grants.Items[i])]; ok {
			continue
		}
		if err := r.Delete(ctx, &grants.Items[i]); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale inference backend reference grant: %w", err)
		}
	}
	return nil
}

func inferenceRouteReady(route *gwv1.HTTPRoute) bool {
	for _, parent := range route.Status.Parents {
		accepted := conditionCurrent(parent.Conditions, string(gwv1.RouteConditionAccepted), route.Generation)
		resolved := conditionCurrent(parent.Conditions, string(gwv1.RouteConditionResolvedRefs), route.Generation)
		if accepted && resolved {
			return true
		}
	}
	return false
}

// conditionCurrent reports whether a condition holds for the object's
// current generation.
func conditionCurrent(conditions []metav1.Condition, kind string, generation int64) bool {
	condition := meta.FindStatusCondition(conditions, kind)
	return condition != nil && condition.Status == metav1.ConditionTrue && condition.ObservedGeneration == generation
}

func inferencePolicyReady(policy *agentgatewayv1alpha1.AgentgatewayPolicy) bool {
	for _, ancestor := range policy.Status.Ancestors {
		accepted := conditionCurrent(ancestor.Conditions, "Accepted", policy.Generation)
		attached := conditionCurrent(ancestor.Conditions, "Attached", policy.Generation)
		if accepted && attached {
			return true
		}
	}
	return false
}

func (r *Reconciler) reconcileInferenceGateway(ctx context.Context, reader client.Reader, namespace string) error {
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := r.List(ctx, sandboxes, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("list inference gateway owners: %w", err)
	}
	owners := make([]agentzv1alpha1.Sandbox, 0, len(sandboxes.Items))
	for _, sandbox := range sandboxes.Items {
		if configuration.Live(&sandbox) && len(sandbox.Spec.Inference.Models) > 0 {
			owners = append(owners, sandbox)
		}
	}
	slices.SortFunc(owners, func(a, b agentzv1alpha1.Sandbox) int {
		return strings.Compare(a.Name, b.Name)
	})
	delegated, err := r.delegated(ctx, namespace, inference.GatewayName)
	if err != nil {
		return err
	}
	if len(owners) == 0 {
		if delegated {
			return nil
		}
		gateway := metav1.ObjectMeta{Name: inference.GatewayName, Namespace: namespace}
		return ctrlutil.Delete(ctx, r.Client,
			&gwv1.Gateway{ObjectMeta: gateway},
			&ciliumv2.CiliumNetworkPolicy{ObjectMeta: gateway},
			&agentgatewayv1alpha1.AgentgatewayBackend{
				ObjectMeta: metav1.ObjectMeta{Name: inferenceTraceBackendName, Namespace: namespace},
			},
			&agentgatewayv1alpha1.AgentgatewayPolicy{
				ObjectMeta: metav1.ObjectMeta{Name: inferenceTracePolicyName, Namespace: namespace},
			},
			&agentgatewayv1alpha1.AgentgatewayParameters{
				ObjectMeta: metav1.ObjectMeta{Name: inference.ParametersName, Namespace: namespace},
			},
		)
	}
	err = r.reconcileTraceBackend(ctx, namespace, inferenceTraceBackendName, owners)
	if err != nil {
		return err
	}
	tracePolicy := &agentgatewayv1alpha1.AgentgatewayPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: inferenceTracePolicyName, Namespace: namespace},
	}
	_, err = controllerutil.CreateOrPatch(ctx, r.Client, tracePolicy, func() error {
		tracePolicy.OwnerReferences = sandboxOwnerReferences(owners)
		tracePolicy.Spec = agentgatewayv1alpha1.AgentgatewayPolicySpec{
			TargetRefs: ctrlutil.GatewayTarget(inference.GatewayName, nil),
			Frontend: &agentgatewayv1alpha1.Frontend{
				// CEL model authorization buffers the body before the LLM
				// backend can apply its larger default buffer limit.
				HTTP: &agentgatewayv1alpha1.FrontendHTTP{
					MaxBufferSize: r.InferenceMaxBufferSize,
				},
				Tracing: r.inferenceTracing(namespace),
			},
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile inference trace policy: %w", err)
	}
	if err := r.applyGateway(ctx, inference.Gateway(namespace), owners, delegated); err != nil {
		return err
	}
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: inference.GatewayName, Namespace: namespace},
	}
	providerKeys := map[client.ObjectKey]struct{}{}
	poolKeys := map[client.ObjectKey]struct{}{}
	for i := range owners {
		for _, model := range owners[i].Spec.Inference.Models {
			if model.Provider != agentzv1alpha1.InferencePoolProvider {
				key, err := inference.SelectedProviderKey(ctx, reader, namespace, model)
				if errors.Is(err, scope.ErrNotSelected) {
					continue
				}
				if err != nil {
					return fmt.Errorf("resolve inference policy provider scope: %w", err)
				}
				providerKeys[key] = struct{}{}
				continue
			}
			ns, err := scope.Namespace(ctx, reader, namespace, model.Scope)
			if err != nil {
				return fmt.Errorf("resolve inference policy reference scope: %w", err)
			}
			key := client.ObjectKey{Namespace: ns, Name: model.Model}
			if _, ok := poolKeys[key]; ok {
				continue
			}
			poolKeys[key] = struct{}{}
			pool := &agentzv1alpha1.InferencePool{}
			err = reader.Get(ctx, key, pool)
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("get inference policy pool: %w", err)
			}
			keys, err := poolProviderKeys(ctx, reader, pool)
			if errors.Is(err, scope.ErrNotSelected) {
				continue
			}
			if err != nil {
				return err
			}
			for _, k := range keys {
				providerKeys[k] = struct{}{}
			}
		}
	}
	egressTargets := make([]networkpolicy.Target, 0, len(providerKeys)+1)
	for i := range owners {
		bundle, err := guardrails.Resolve(ctx, reader, namespace, owners[i].Spec.Guardrails)
		if err != nil {
			return err
		}
		targets, err := bundle.ProjectConnections(ctx, r.Client, namespace, r.GuardrailStoreName)
		if err != nil {
			return err
		}
		egressTargets = append(egressTargets, targets...)
	}
	extAuthNamespaces := []string{namespace}
	for key := range providerKeys {
		provider := &agentzv1alpha1.InferenceProvider{}
		err := reader.Get(ctx, key, provider)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("get inference policy provider: %w", err)
		}
		issues := inference.ValidateProviderEndpoint(provider.Spec, r.Destinations)
		if len(issues) != 0 {
			continue
		}
		if providerExtAuth(provider) && provider.Namespace != namespace {
			extAuthNamespaces = append(extAuthNamespaces, provider.Namespace)
		}
		target, err := inference.RenderProviderTarget(provider, "")
		if err != nil {
			return fmt.Errorf("render inference policy provider: %w", err)
		}
		egressTargets = append(egressTargets, networkpolicy.Target{
			Host: target.LLM.Host,
			Port: target.LLM.Port,
		})
		for _, host := range target.AdditionalHosts {
			egressTargets = append(egressTargets, networkpolicy.Target{
				Host: host,
				Port: target.LLM.Port,
			})
		}
	}
	slices.Sort(extAuthNamespaces)
	extAuthNamespaces = slices.Compact(extAuthNamespaces)
	tenantEgress, err := r.Destinations.Egress(ctx, r.Client, egressTargets)
	if err != nil {
		return fmt.Errorf("resolve inference gateway egress: %w", err)
	}
	_, err = controllerutil.CreateOrPatch(ctx, r.Client, policy, func() error {
		ingress := make([]ciliumapi.IngressRule, 0, len(owners))
		for i := range owners {
			agents, err := referencingAgents(ctx, reader, &owners[i])
			if err != nil {
				return fmt.Errorf("find inference sandbox agents: %w", err)
			}
			sandboxName := regexp.QuoteMeta(owners[i].Name)
			for j := range agents {
				agt := &agents[j]
				route := func(path string) ciliumapi.PortRuleHTTP {
					path = inference.AgentRoutePath(regexp.QuoteMeta(agt.Namespace), regexp.QuoteMeta(agt.Name), path)
					return ciliumapi.PortRuleHTTP{Path: "^" + path + "/.*$"}
				}
				routes := ciliumapi.PortRulesHTTP{
					route(inference.SandboxProviderPath(sandboxName, "[^/]+")),
					route(inference.SandboxPoolPath(sandboxName, "[^/]+")),
				}
				rule := networkpolicy.SandboxIngress(agt, routes, agentzv1alpha1.StepWorkerSuffix, agentzv1alpha1.ChatWorkerSuffix)
				ingress = append(ingress, rule)
			}
		}
		policy.OwnerReferences = sandboxOwnerReferences(owners)
		policy.Spec = gatewayNetworkPolicySpec(namespace, inference.GatewayName, r.TraceBackend)
		policy.Spec.Ingress = ingress
		policy.Spec.Egress = append(policy.Spec.Egress, tenantEgress...)
		policy.Spec.EgressDeny = r.Destinations.InferenceEgressDeny()
		for _, authNamespace := range extAuthNamespaces {
			egress := networkpolicy.ServiceEgress(authNamespace, mcp.ExtAuthServiceName, mcp.ExtAuthPort)
			policy.Spec.Egress = append(policy.Spec.Egress, egress...)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconcile inference gateway network policy: %w", err)
	}
	return r.ensureAgentgatewayParameters(ctx, namespace, inference.ParametersName)
}

func (r *Reconciler) inferenceTracing(namespace string) *agentgatewayv1alpha1.Tracing {
	randomSampling := agentgatewayv1alpha1.CELExpression("true")
	// Requests a policy rejects before the route rewrites them keep their path.
	callerPath := fmt.Sprintf("default(metadata.%s, request.path)", inference.RequestPathMetadata)
	return &agentgatewayv1alpha1.Tracing{
		PolicyBackendEndpoint: agentgatewayv1alpha1.PolicyBackendEndpoint{
			BackendRef: r.TraceBackend.BackendRef(inferenceTraceBackendName),
		},
		Protocol:         agentgatewayv1alpha1.OTLPProtocolGrpc,
		RandomSampling:   &randomSampling,
		ClientSampling:   &randomSampling,
		ParentNotSampled: &randomSampling,
		Attributes: &agentgatewayv1alpha1.LogTracingAttributes{
			Add: []agentgatewayv1alpha1.AttributeAdd{
				{
					Name:       "agentz.guardrails",
					Expression: "toJson(guardrails)",
				},
				{
					Name:       "agentz.guardrail_request",
					Expression: guardrails.RequestCaptureExpression,
				},
				{
					Name:       "agentz.guardrail_revision",
					Expression: `default(metadata.agentz_guardrail_revision, "")`,
				},
				{
					Name:       "session.id",
					Expression: `default(request.headers["x-session-id"], "")`,
				},
				{
					Name:       "agentz.tenant_namespace",
					Expression: agentgatewayv1alpha1.CELExpression(callerPath + `.split("/")[2]`),
				},
				{
					Name:       "agentz.sandbox_name",
					Expression: agentgatewayv1alpha1.CELExpression(callerPath + `.split("/")[5]`),
				},
				{
					Name:       "agentz.agent_name",
					Expression: agentgatewayv1alpha1.CELExpression(callerPath + `.split("/")[3]`),
				},
				{
					Name:       "gen_ai.request.model",
					Expression: `llm.requestModel`,
				},
			},
		},
		Resources: []agentgatewayv1alpha1.ResourceAdd{
			{
				Name:       "service.name",
				Expression: agentgatewayv1alpha1.CELExpression(strconv.Quote("agentz-inference-gateway")),
			},
			{
				Name:       "service.namespace",
				Expression: agentgatewayv1alpha1.CELExpression(strconv.Quote(namespace)),
			},
		},
	}
}

func (r *Reconciler) deleteStaleInferenceRuntime(ctx context.Context, sandbox *agentzv1alpha1.Sandbox, desired map[string]struct{}, desiredGrants map[client.ObjectKey]struct{}) error {
	if err := r.deleteStaleGrants(ctx, sandbox, desiredGrants); err != nil {
		return err
	}
	routes := &gwv1.HTTPRouteList{}
	err := r.List(ctx, routes, client.InNamespace(sandbox.Namespace), client.MatchingLabels{inference.SandboxLabel: sandbox.Name})
	if err != nil {
		return fmt.Errorf("list inference routes: %w", err)
	}
	for i := range routes.Items {
		if _, exists := desired[routes.Items[i].Name]; exists {
			continue
		}
		if !metav1.IsControlledBy(&routes.Items[i], sandbox) {
			continue
		}
		if err := r.Delete(ctx, &routes.Items[i]); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale inference route: %w", err)
		}
	}
	policies := &agentgatewayv1alpha1.AgentgatewayPolicyList{}
	err = r.List(ctx, policies, client.InNamespace(sandbox.Namespace), client.MatchingLabels{inference.SandboxLabel: sandbox.Name})
	if err != nil {
		return fmt.Errorf("list inference policies: %w", err)
	}
	for i := range policies.Items {
		if _, exists := desired[policies.Items[i].Name]; exists {
			continue
		}
		if !metav1.IsControlledBy(&policies.Items[i], sandbox) {
			continue
		}
		if err := r.Delete(ctx, &policies.Items[i]); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale inference policy: %w", err)
		}
	}
	return nil
}
