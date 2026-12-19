package gateway

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/authorization"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const delegationMCPAllowlist = `has(mcp.%[1]s) && mcp.%[1]s.target == %[2]q && mcp.%[1]s.name in [%[3]s]`

//go:embed guardrail_evaluation_response.cel
var guardrailEvaluationResponse string

func (s *Service) delegationReady(ctx context.Context, selection, namespace, gateway, name, guardrailRevision string) error {
	conditionsReady := func(conditions []metav1.Condition, generation int64, names ...string) bool {
		for _, name := range names {
			condition := meta.FindStatusCondition(conditions, name)
			unreadyCondition := condition == nil ||
				condition.Status != metav1.ConditionTrue ||
				condition.ObservedGeneration != generation
			if unreadyCondition {
				return false
			}
		}
		return true
	}
	// Every request checks readiness and only reads these watched objects, so
	// it shares them with the cache instead of deep copying each one.
	key := ctrlclient.ObjectKey{Namespace: namespace, Name: name}
	route := &gwv1.HTTPRoute{}
	if err := s.kube.client.Get(ctx, key, route, ctrlclient.UnsafeDisableDeepCopy); err != nil {
		return err
	}
	currentRoute := route.Annotations["agentz.accuknox.com/selection"] == selection
	if !route.DeletionTimestamp.IsZero() || !currentRoute {
		return errors.New("route selection is not current")
	}
	ready := false
	for _, parent := range route.Status.Parents {
		foreignParent := parent.ParentRef.Name != gwv1.ObjectName(gateway) ||
			parent.ControllerName != "agentgateway.dev/agentgateway"
		if foreignParent {
			continue
		}
		accepted, resolved := string(gwv1.RouteConditionAccepted), string(gwv1.RouteConditionResolvedRefs)
		ready = conditionsReady(parent.Conditions, route.Generation, accepted, resolved)
		if ready {
			break
		}
	}
	if !ready {
		return errors.New("route is not accepted")
	}
	backend := &agw.AgentgatewayBackend{}
	if err := s.kube.client.Get(ctx, key, backend, ctrlclient.UnsafeDisableDeepCopy); err != nil {
		return err
	}
	currentSelection := backend.Annotations["agentz.accuknox.com/selection"] == selection
	if !backend.DeletionTimestamp.IsZero() || !currentSelection {
		return errors.New("backend selection is not current")
	}
	if !conditionsReady(backend.Status.Conditions, backend.Generation, "Accepted") {
		return errors.New("backend is not accepted")
	}

	var policyNames []string
	switch gateway {
	case inference.GatewayName:
		policyNames = append(policyNames, name+"-telemetry")
	case mcp.GatewayName:
		policyNames = append(policyNames, name+"-auth", name+"-telemetry")
	}
	tracingPolicy := gateway + "-delegation-tracing"
	if len(policyNames) > 0 {
		policyNames = append(policyNames, tracingPolicy)
	}
	for _, policyName := range policyNames {
		policy := &agw.AgentgatewayPolicy{}
		key.Name = policyName
		if err := s.kube.client.Get(ctx, key, policy, ctrlclient.UnsafeDisableDeepCopy); err != nil {
			return err
		}
		if gateway == inference.GatewayName && policyName != tracingPolicy {
			backend := policy.Spec.Backend
			guarded := backend != nil && backend.AI != nil && backend.AI.PromptGuard != nil
			pending := guarded != (guardrailRevision != "")
			pending = pending || policy.Annotations["agentz.accuknox.com/guardrail-revision"] != guardrailRevision
			if pending {
				return errors.New("guardrail rollout is pending")
			}
		}
		staleSelection := policyName != tracingPolicy && policy.Annotations["agentz.accuknox.com/selection"] != selection
		if !policy.DeletionTimestamp.IsZero() || staleSelection {
			return errors.New("delegated policy selection is not current")
		}
		ready = false
		for _, ancestor := range policy.Status.Ancestors {
			matchingGateway := ancestor.AncestorRef.Name == gwv1.ObjectName(gateway) &&
				ancestor.ControllerName == "agentgateway.dev/agentgateway"
			if !matchingGateway {
				continue
			}
			ready = conditionsReady(ancestor.Conditions, policy.Generation, "Accepted", "Attached")
			if ready {
				break
			}
		}
		if !ready {
			return errors.New("delegated policy is not attached")
		}
	}
	return nil
}

// delegationRepair bounds how long a missed wake or a deleted projected
// object can go unrepaired.
const delegationRepair = 30 * time.Second

// appliedAnnotation holds the hash of the last applied object, so unchanged
// projections cost no API server writes.
const appliedAnnotation = "agentz.accuknox.com/applied"

type projectedKey struct {
	kind            reflect.Type
	namespace, name string
}

func projectedKeyOf(object ctrlclient.Object) projectedKey {
	return projectedKey{
		kind:      reflect.TypeOf(object),
		namespace: object.GetNamespace(),
		name:      object.GetName(),
	}
}

// wakeDelegations reprojects as soon as a projected input changes. Grant
// changes arrive through the external agent notifications.
func (s *Service) wakeDelegations(ctx context.Context, informers ctrlcache.Informers) error {
	wake := toolscache.ResourceEventHandlerFuncs{
		AddFunc: func(any) { nudge(s.delegation.wake) },
		UpdateFunc: func(oldObj, newObj any) {
			old, next := oldObj.(ctrlclient.Object), newObj.(ctrlclient.Object)
			same := old.GetUID() == next.GetUID() && old.GetGeneration() == next.GetGeneration()
			if !same || !old.GetDeletionTimestamp().Equal(next.GetDeletionTimestamp()) {
				nudge(s.delegation.wake)
			}
		},
		DeleteFunc: func(any) { nudge(s.delegation.wake) },
	}
	inputs := []ctrlclient.Object{
		&agentzv1alpha1.Tenant{}, &agentzv1alpha1.Workspace{},
		&agentzv1alpha1.InferenceProvider{}, &agentzv1alpha1.MCPConnection{},
		&agentzv1alpha1.GuardrailPolicy{}, &agentzv1alpha1.GuardrailConnection{},
	}
	for _, object := range inputs {
		informer, err := informers.GetInformer(ctx, object)
		if err != nil {
			return err
		}
		if _, err := informer.AddEventHandler(wake); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) runDelegationRuntime(ctx context.Context) {
	ticker := time.NewTicker(delegationRepair)
	defer ticker.Stop()
	for {
		if err := s.reconcileDelegations(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "reconcile delegation runtime", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.delegation.wake:
		}
	}
}

func (s *Service) reconcileDelegations(ctx context.Context) error {
	// One replica owns the snapshot, projection and cleanup cycle. Otherwise
	// an older snapshot can delete routes another replica just created.
	ctx, queries, release, err := gatewayLocks(ctx, s.db.locks)
	if err != nil {
		return err
	}
	defer release()
	locked, err := queries.GatewayTryLockResource(ctx, "delegation-runtime")
	if err != nil || !locked {
		return err
	}
	grants, err := queries.GatewayListDelegationGrants(ctx)
	if err != nil {
		return err
	}
	projected, err := s.listProjected(ctx, grants)
	if err != nil {
		return err
	}
	for _, grant := range grants {
		current := projected[grant.DelegationGrant.ID]
		if err := s.reconcileGrant(ctx, grant, current); err != nil {
			slog.ErrorContext(ctx, "project delegation", slog.String("grant", grant.DelegationGrant.ID), slog.Any("error", err))
		}
	}
	if err := s.db.queries.GatewayPruneDelegationSessions(ctx); err != nil {
		return err
	}
	return s.db.queries.GatewayPruneDelegationTransactions(ctx)
}

func (s *Service) reconcileGrant(ctx context.Context, grant gatewaydb.GatewayListDelegationGrantsRow, current map[projectedKey]ctrlclient.Object) error {
	var selection gatewayapi.DelegationCatalog
	if err := json.Unmarshal(grant.DelegationGrant.Selection, &selection); err != nil {
		return errors.Join(err, s.deleteProjected(ctx, current))
	}
	resources, err := s.resolveDelegation(ctx, grant.DelegationGrant, selection)
	if err != nil {
		if delegationUnavailable(err) {
			return err
		}
		return s.deleteProjected(ctx, current)
	}
	return s.projectDelegation(ctx, grant, selection, resources, current)
}

func (s *Service) deleteProjection(ctx context.Context, obj ctrlclient.Object) error {
	version := obj.GetResourceVersion()
	err := s.kube.client.Delete(ctx, obj, ctrlclient.Preconditions{ResourceVersion: &version})
	return ctrlclient.IgnoreNotFound(err)
}

func (s *Service) deleteProjected(ctx context.Context, objects map[projectedKey]ctrlclient.Object) error {
	for _, obj := range objects {
		if err := s.deleteProjection(ctx, obj); err != nil {
			return err
		}
	}
	return nil
}

// listProjected deletes objects of inactive grants and returns the rest by
// grant ID.
func (s *Service) listProjected(ctx context.Context, grants []gatewaydb.GatewayListDelegationGrantsRow) (map[string]map[projectedKey]ctrlclient.Object, error) {
	projected := make(map[string]map[projectedKey]ctrlclient.Object, len(grants))
	for _, grant := range grants {
		projected[grant.DelegationGrant.ID] = map[projectedKey]ctrlclient.Object{}
	}
	// Grant routes are written by the gateway, never by external applications.
	lists := []ctrlclient.ObjectList{
		&gwv1.HTTPRouteList{},
		&agw.AgentgatewayBackendList{},
		&agw.AgentgatewayPolicyList{},
		&ciliumv2.CiliumNetworkPolicyList{},
	}
	for _, list := range lists {
		err := s.kube.authorityReader().List(ctx, list, ctrlclient.HasLabels{authorization.DelegationLabel})
		if err != nil {
			return nil, err
		}
		objects, err := meta.ExtractList(list)
		if err != nil {
			return nil, err
		}
		for _, item := range objects {
			object := item.(ctrlclient.Object)
			current, active := projected[object.GetLabels()[authorization.DelegationLabel]]
			if active {
				current[projectedKeyOf(object)] = object
				continue
			}
			if err := s.deleteProjection(ctx, object); err != nil {
				return nil, err
			}
		}
	}
	return projected, nil
}

// projectDelegation applies a grant's desired objects and deletes the rest of
// its current objects, which it receives keyed by projectedKeyOf.
func (s *Service) projectDelegation(ctx context.Context, projected gatewaydb.GatewayListDelegationGrantsRow, selection gatewayapi.DelegationCatalog, resources *delegationResources, current map[projectedKey]ctrlclient.Object) error {
	grant := projected.DelegationGrant
	var objects []ctrlclient.Object
	ownerEgress := make(map[ctrlclient.ObjectKey][]networkpolicy.Target)
	var aggregationEgress []ciliumapi.EgressRule
	for index, selected := range selection.Models {
		provider := resources.providers[selected.Id]
		owner := ctrlclient.ObjectKey{Namespace: provider.Namespace, Name: inference.GatewayName}

		bundle, err := s.resolveClientGuardrails(ctx, resources.reader, grant.OrganizationID.String, selected.WorkspaceId, grant.ClientID)
		if err != nil {
			if delegationUnavailable(err) {
				return err
			}
			return errors.Join(err, s.deleteProjected(ctx, current))
		}
		bundle.Rebind(provider.Namespace)
		guardrailTargets, err := bundle.ProjectConnections(ctx, s.kube.client, provider.Namespace, "agentz-inference")
		if err != nil {
			return err
		}
		ownerEgress[owner] = append(ownerEgress[owner], guardrailTargets...)
		target, err := inference.RenderProviderTarget(provider, selected.Model)
		if err != nil {
			return err
		}
		// Plaintext HTTP/2 must not dictate the external provider's protocol.
		target.Policies.HTTP = &agw.BackendHTTP{Version: new(agw.HTTPVersion1)}
		// Set this after AgentGateway conversion so Messages input cannot create
		// stored Responses in the provider owner's account.
		stateless := provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindOpenAI ||
			provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindAzure ||
			provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindOpenAICodex
		if stateless {
			target.Policies.AI.FinalTransformations = []agw.FieldTransformation{{Field: "store", Expression: `false`}}
		}
		name := fmt.Sprintf("d-%s-model-%d", grant.ID, index)
		prefix := fmt.Sprintf("/delegations/%s/models/%d", grant.ID, index)
		extAuth := delegatedExtAuth(selected.Id, provider, "inference")
		extAuth.GRPC.ContextExtensions["agentz.route"] = prefix
		extAuth.GRPC.ContextExtensions["agentz.model"] = selected.Model
		ownerEgress[owner] = append(ownerEgress[owner], networkpolicy.Target{
			Host: target.LLM.Host,
			Port: target.LLM.Port,
		})
		for _, host := range target.AdditionalHosts {
			ownerEgress[owner] = append(ownerEgress[owner], networkpolicy.Target{
				Host: host,
				Port: 443,
			})
		}
		backend := &agw.AgentgatewayBackend{
			TypeMeta: metav1.TypeMeta{
				APIVersion: agw.GroupVersion.String(),
				Kind:       "AgentgatewayBackend",
			},
			ObjectMeta: metav1.ObjectMeta{Namespace: provider.Namespace, Name: name},
			Spec: agw.AgentgatewayBackendSpec{
				AI: &agw.AIBackend{LLM: &target.LLM},
				Policies: &agw.BackendFull{
					BackendSimple:  target.Policies.BackendSimple,
					AI:             target.Policies.AI,
					Transformation: target.Policies.Transformation,
					ExtAuth:        extAuth,
				},
			},
		}
		route := delegationRoute(provider.Namespace, inference.GatewayName, name, prefix, gwv1.PathMatchPathPrefix)
		if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindBedrock {
			// Bedrock runtime paths have no API version.
			native := *route.Spec.Rules[0].DeepCopy()
			*native.Matches[0].Path.Value += "/model"
			native.Filters[0].URLRewrite.Path.ReplacePrefixMatch = new("/model")
			route.Spec.Rules = append(route.Spec.Rules, native)
		}
		telemetry := delegationTelemetry(projected, route, selected.WorkspaceId, "inference", provider.Name, string(provider.UID), selected.Id)
		bundle.Apply(telemetry)
		objects = append(objects, backend, route, telemetry)
	}
	if len(selection.Mcp) > 0 {
		name := "d-" + grant.ID + "-mcp"
		outer := &agw.AgentgatewayBackend{
			TypeMeta: metav1.TypeMeta{
				APIVersion: agw.GroupVersion.String(),
				Kind:       "AgentgatewayBackend",
			},
			ObjectMeta: metav1.ObjectMeta{Namespace: s.cfg.DelegationNamespace, Name: name},
			Spec: agw.AgentgatewayBackendSpec{
				MCP: &agw.MCPBackend{
					PrefixMode:     agw.PrefixAlways,
					SessionRouting: agw.Stateful,
					FailureMode:    agw.FailClosed,
				},
			},
		}
		for index, selected := range selection.Mcp {
			connection := resources.mcp[selected.Id]
			target, err := mcp.ParseTarget(connection)
			if err != nil {
				return err
			}
			owner := ctrlclient.ObjectKey{Namespace: connection.Namespace, Name: mcp.GatewayName}
			ownerEgress[owner] = append(ownerEgress[owner], networkpolicy.Target{
				Host: target.Host,
				Port: target.Port,
			})
			aggregationEgress = append(aggregationEgress, networkpolicy.ServiceEgress(connection.Namespace, mcp.GatewayName, 8080)...)
			transport := &agw.BackendSimple{
				TLS:  &agw.BackendTLS{Sni: &target.Host},
				HTTP: &agw.BackendHTTP{Version: new(agw.HTTPVersion1)},
			}
			if connection.Spec.Endpoint.Timeout != nil {
				transport.HTTP.RequestTimeout = &agw.Duration{Duration: connection.Spec.Endpoint.Timeout.Duration}
			}
			innerName := fmt.Sprintf("d-%s-mcp-%d", grant.ID, index)
			section := gwv1.SectionName(selected.Id)
			expressions, err := delegationMCPExpressions(selected)
			if err != nil {
				return err
			}
			inner := &agw.AgentgatewayBackend{
				TypeMeta: metav1.TypeMeta{
					APIVersion: agw.GroupVersion.String(),
					Kind:       "AgentgatewayBackend",
				},
				ObjectMeta: metav1.ObjectMeta{Namespace: connection.Namespace, Name: innerName},
				Spec: agw.AgentgatewayBackendSpec{
					MCP: &agw.MCPBackend{
						PrefixMode:     agw.PrefixConditional,
						SessionRouting: agw.Stateful,
						FailureMode:    agw.FailClosed,
						Targets: []agw.McpTargetSelector{{
							Name: section,
							Static: &agw.McpTarget{
								Host:     &target.Host,
								Port:     target.Port,
								Path:     target.Path,
								Protocol: target.Protocol,
								Policies: transport,
							},
						}},
					},
					Policies: &agw.BackendFull{
						MCP: &agw.BackendMCP{
							Authorization: &agw.Authorization{
								Action: agw.AuthorizationPolicyActionAllow,
								Policy: agw.AuthorizationPolicy{MatchExpressions: expressions},
							},
						},
					},
				},
			}
			policy := &agw.AgentgatewayPolicy{
				TypeMeta: metav1.TypeMeta{
					APIVersion: agw.GroupVersion.String(),
					Kind:       "AgentgatewayPolicy",
				},
				ObjectMeta: metav1.ObjectMeta{Namespace: connection.Namespace, Name: innerName + "-auth"},
				Spec: agw.AgentgatewayPolicySpec{
					TargetRefs: []agw.LocalPolicyTargetReferenceWithSectionName{{
						LocalPolicyTargetReference: agw.LocalPolicyTargetReference{
							Group: "agentgateway.dev",
							Kind:  "AgentgatewayBackend",
							Name:  gwv1.ObjectName(innerName),
						},
						SectionName: &section,
					}},
					Backend: &agw.BackendFull{ExtAuth: delegatedExtAuth(selected.Id, connection, "mcp")},
				},
			}
			path := "/delegations/" + grant.ID + "/mcp/" + selected.Id
			route := delegationRoute(connection.Namespace, mcp.GatewayName, innerName, path, gwv1.PathMatchExact)
			telemetry := delegationTelemetry(projected, route, selected.WorkspaceId, "mcp", connection.Name, string(connection.UID), selected.Id)
			objects = append(objects, inner, policy, route, telemetry)
			host := mcp.GatewayName + "." + connection.Namespace + ".svc.cluster.local"
			outer.Spec.MCP.Targets = append(outer.Spec.MCP.Targets, agw.McpTargetSelector{
				Name: section,
				Static: &agw.McpTarget{
					Host:     &host,
					Port:     8080,
					Path:     &path,
					Protocol: new(agw.MCPProtocolStreamableHTTP),
				},
			})
		}
		route := delegationRoute(s.cfg.DelegationNamespace, "delegations", name, "/delegations/"+grant.ID+"/mcp", gwv1.PathMatchExact)
		objects = append(objects, outer, route)
	}
	if len(aggregationEgress) > 0 {
		objects = append(objects, &ciliumv2.CiliumNetworkPolicy{
			TypeMeta:   metav1.TypeMeta{APIVersion: "cilium.io/v2", Kind: "CiliumNetworkPolicy"},
			ObjectMeta: metav1.ObjectMeta{Name: "d-" + grant.ID, Namespace: s.cfg.DelegationNamespace},
			Spec: &ciliumapi.Rule{
				EndpointSelector: networkpolicy.GatewayPods("delegations"),
				Egress:           aggregationEgress,
			},
		})
	}

	for owner, targets := range ownerEgress {
		name := "d-" + grant.ID
		source := ciliumapi.NewESFromLabels(
			ciliumlabels.NewLabel("io.cilium.k8s.policy.serviceaccount", s.cfg.GatewayServiceAccountName, ciliumlabels.LabelSourceK8s),
			ciliumlabels.NewLabel("io.kubernetes.pod.namespace", s.cfg.GatewayServiceAccountNamespace, ciliumlabels.LabelSourceK8s),
		)
		if owner.Name == mcp.GatewayName {
			name += "-mcp"
			source = ciliumapi.NewESFromLabels(
				ciliumlabels.NewLabel("gateway.networking.k8s.io/gateway-name", "delegations", ciliumlabels.LabelSourceK8s),
				ciliumlabels.NewLabel("io.cilium.k8s.policy.serviceaccount", "delegations", ciliumlabels.LabelSourceK8s),
				ciliumlabels.NewLabel("io.kubernetes.pod.namespace", s.cfg.DelegationNamespace, ciliumlabels.LabelSourceK8s),
			)
		}
		egress := networkpolicy.TenantEgress(targets)
		egress = append(egress, networkpolicy.ServiceEgress(owner.Namespace, mcp.ExtAuthServiceName, 18084)...)
		egress = append(egress, networkpolicy.ServiceEgress("agentgateway-system", "agentgateway", 9978)...)
		objects = append(objects, &ciliumv2.CiliumNetworkPolicy{
			TypeMeta:   metav1.TypeMeta{APIVersion: "cilium.io/v2", Kind: "CiliumNetworkPolicy"},
			ObjectMeta: metav1.ObjectMeta{Namespace: owner.Namespace, Name: name},
			Spec: &ciliumapi.Rule{
				EndpointSelector: networkpolicy.GatewayPods(owner.Name),
				Egress:           egress,
				EgressDeny:       networkpolicy.MetadataEgressDeny(),
				Ingress:          []ciliumapi.IngressRule{networkpolicy.TCPIngress([]ciliumapi.EndpointSelector{source}, "8080")},
			},
		})
	}
	selectionHash := fmt.Sprintf("%x", sha256.Sum256(grant.Selection))
	for _, object := range objects {
		object.SetLabels(map[string]string{authorization.DelegationLabel: grant.ID})
		annotations := maps.Clone(object.GetAnnotations())
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations["agentz.accuknox.com/selection"] = selectionHash
		object.SetAnnotations(annotations)
		data, err := json.Marshal(object)
		if err != nil {
			return err
		}
		key := projectedKeyOf(object)
		existing := current[key]
		delete(current, key)
		// Generation catches out-of-band spec edits even if the annotation
		// survives. A spec update may need one metadata-only follow-up.
		generation := int64(1)
		if existing != nil {
			generation = max(generation, existing.GetGeneration())
			object.SetResourceVersion(existing.GetResourceVersion())
		}
		applied := fmt.Sprintf("%d-%x", generation, sha256.Sum256(data))
		unchanged := existing != nil && existing.GetAnnotations()[appliedAnnotation] == applied
		if unchanged && annotationsMatch(existing, annotations) {
			continue
		}
		annotations[appliedAnnotation] = applied
		object.SetAnnotations(annotations)
		if data, err = json.Marshal(object); err != nil {
			return err
		}
		patch := ctrlclient.RawPatch(types.ApplyPatchType, data)
		err = s.kube.client.Patch(ctx, object, patch, ctrlclient.FieldOwner("agentz-delegation"), ctrlclient.ForceOwnership)
		if err != nil {
			return err
		}
	}
	return s.deleteProjected(ctx, current)
}

func annotationsMatch(object ctrlclient.Object, desired map[string]string) bool {
	for k, v := range desired {
		if object.GetAnnotations()[k] != v {
			return false
		}
	}
	return true
}

// delegationMCPExpressions splits exact capability allowlists to fit the native
// 16 KiB CEL limit. Allow expressions are ORed by Agentgateway. The selection's
// 256 KiB total limit and 32-target limit also bound the result below 256 rules.
func delegationMCPExpressions(selected gatewayapi.DelegationMCP) ([]agw.CELExpression, error) {
	expressions := make([]agw.CELExpression, 0, 3)
	capabilityKinds := []string{"tool", "prompt", "resource"}
	for _, kind := range capabilityKinds {
		values := selected.Tools
		switch kind {
		case "prompt":
			values = selected.Prompts
		case "resource":
			values = selected.Resources
		}
		if len(values) == 0 {
			continue
		}
		// Reserve the policy's syntax before filling each value chunk.
		limit := 16384 - len(fmt.Sprintf(delegationMCPAllowlist, kind, selected.Id, ""))
		chunk := []string{}
		size := 0
		for _, value := range values {
			encoded := strconv.Quote(value)
			if len(value) > 2500 {
				return nil, errors.New("MCP capability exceeds the native authorization expression limit")
			}
			if size+len(encoded)+1 > limit {
				allowlist := fmt.Sprintf(delegationMCPAllowlist, kind, selected.Id, strings.Join(chunk, ","))
				expressions = append(expressions, agw.CELExpression(allowlist))
				chunk = nil
				size = 0
			}
			chunk = append(chunk, encoded)
			size += len(encoded) + 1
		}
		allowlist := fmt.Sprintf(delegationMCPAllowlist, kind, selected.Id, strings.Join(chunk, ","))
		expressions = append(expressions, agw.CELExpression(allowlist))
	}
	return expressions, nil
}

func delegatedExtAuth(target string, owner ctrlclient.Object, operation string) *agw.ExtAuth {
	return &agw.ExtAuth{
		BackendRef: &gwv1.BackendObjectReference{
			Group: new(gwv1.Group("agentgateway.dev")),
			Kind:  new(gwv1.Kind("AgentgatewayBackend")),
			Name:  "delegation-extauth",
		},
		FailureMode: agw.FailClosed,
		GRPC: &agw.AgentExtAuthGRPC{
			ContextExtensions: map[string]string{
				"agentz.target":     target,
				"agentz.uid":        string(owner.GetUID()),
				"agentz.namespace":  owner.GetNamespace(),
				"agentz.name":       owner.GetName(),
				"agentz.generation": strconv.FormatInt(owner.GetGeneration(), 10),
				"agentz.operation":  operation,
			},
		},
	}
}

func delegationRoute(namespace, gateway, name, path string, matchType gwv1.PathMatchType) *gwv1.HTTPRoute {
	filters := []gwv1.HTTPRouteFilter{{
		Type: gwv1.HTTPRouteFilterURLRewrite,
		URLRewrite: &gwv1.HTTPURLRewriteFilter{
			Path: &gwv1.HTTPPathModifier{
				Type:               gwv1.PrefixMatchHTTPPathModifier,
				ReplacePrefixMatch: new("/v1"),
			},
		},
	}}
	if matchType == gwv1.PathMatchExact {
		filters = nil
	}
	return &gwv1.HTTPRoute{
		TypeMeta:   metav1.TypeMeta{APIVersion: gwv1.GroupVersion.String(), Kind: "HTTPRoute"},
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: gwv1.HTTPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{{
					Name:        gwv1.ObjectName(gateway),
					SectionName: new(gwv1.SectionName("delegation")),
				}},
			},
			Rules: []gwv1.HTTPRouteRule{{
				Matches: []gwv1.HTTPRouteMatch{{
					Path: &gwv1.HTTPPathMatch{Type: &matchType, Value: &path},
				}},
				Filters: filters,
				BackendRefs: []gwv1.HTTPBackendRef{{
					BackendRef: gwv1.BackendRef{
						BackendObjectReference: gwv1.BackendObjectReference{
							Group: new(gwv1.Group("agentgateway.dev")),
							Kind:  new(gwv1.Kind("AgentgatewayBackend")),
							Name:  gwv1.ObjectName(name),
						},
					},
				}},
			}},
		},
	}
}

func delegationTelemetry(projected gatewaydb.GatewayListDelegationGrantsRow, route *gwv1.HTTPRoute, workspaceID, kind, resourceName, uid, targetID string) *agw.AgentgatewayPolicy {
	grant := projected.DelegationGrant
	identity := map[string]string{
		"client_id":          grant.ClientID,
		"app_name":           projected.AppName,
		"agent_kind":         projected.AgentKind,
		"grant_id":           grant.ID,
		"api_key_id":         projected.ApiKeyID,
		"user_id":            grant.UserID,
		"organization_id":    grant.OrganizationID.String,
		"workspace_id":       workspaceID,
		"resource_kind":      kind,
		"resource_namespace": route.Namespace,
		"tenant_namespace":   agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, workspaceID),
		"resource_name":      resourceName,
		"resource_uid":       uid,
		"target_id":          targetID,
	}
	data, _ := json.Marshal(identity)
	return &agw.AgentgatewayPolicy{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agw.GroupVersion.String(),
			Kind:       "AgentgatewayPolicy",
		},
		ObjectMeta: metav1.ObjectMeta{Namespace: route.Namespace, Name: route.Name + "-telemetry"},
		Spec: agw.AgentgatewayPolicySpec{
			TargetRefs: []agw.LocalPolicyTargetReferenceWithSectionName{{
				LocalPolicyTargetReference: agw.LocalPolicyTargetReference{
					Group: "gateway.networking.k8s.io",
					Kind:  "HTTPRoute",
					Name:  gwv1.ObjectName(route.Name),
				},
			}},
			Traffic: &agw.Traffic{
				Transformation: &agw.TransformationOrConditional{
					Request: &agw.Transform{
						Metadata: map[string]agw.CELExpression{"agentz_observability": agw.CELExpression(data)},
					},
				},
			},
		},
	}
}

func (s *Service) runCopilotStudioRuntime(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		// Each replica authenticates callbacks even when another owns projection.
		tenants, err := s.db.queries.GatewayCopilotStudioTenants(ctx)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "load Copilot Studio tenants", "error", err)
		}
		for _, tenant := range tenants {
			if err := s.copilot.ensure(ctx, tenant); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "initialize Microsoft signing keys", "tenant", tenant, "error", err)
			}
		}
		if err := s.projectCopilotStudioRuntime(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "reconcile Copilot Studio guardrails", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) projectCopilotStudioRuntime(ctx context.Context) error {
	ctx, queries, release, err := gatewayLocks(ctx, s.db.locks)
	if err != nil {
		return err
	}
	defer release()
	locked, err := queries.GatewayTryLockResource(ctx, "copilot-studio-runtime")
	if err != nil || !locked {
		return err
	}
	subjects, err := s.db.queries.GatewayCopilotStudioRuntimeSubjects(ctx)
	if err != nil {
		return err
	}
	evaluated := make(map[string]bool)
	active := make(map[projectedKey]bool)
	messages := make(map[string]string)
	for _, subject := range subjects {
		if _, exists := messages[subject.ID]; !exists {
			messages[subject.ID] = ""
		}
		namespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, subject.WorkspaceID)
		assignment := agentzv1alpha1.GuardrailAssignment{Policies: subject.Policies}
		bundle, resolveErr := guardrails.Resolve(ctx, s.kube.client, namespace, assignment)
		if resolveErr == nil {
			resolveErr = copilotStudioPolicyCompatibility(bundle)
		}
		if resolveErr != nil {
			messages[subject.ID] = resolveErr.Error()
			continue
		}
		if len(bundle.Checks) == 0 {
			continue
		}
		if evaluated[bundle.Revision] {
			continue
		}
		projected, projectErr := s.projectGuardrailEvaluation(ctx, bundle)
		if projectErr != nil {
			messages[subject.ID] = "Policies could not be applied. Contact your administrator."
			slog.ErrorContext(ctx, "project Copilot Studio guardrails", "integration", subject.ID, "error", projectErr)
			continue
		}
		evaluated[bundle.Revision] = true
		for _, object := range projected {
			active[projectedKeyOf(object)] = true
		}
	}
	for id, message := range messages {
		err = s.db.queries.GatewayUpdateCopilotStudioRuntime(ctx, gatewaydb.GatewayUpdateCopilotStudioRuntimeParams{
			ID:           id,
			RuntimeError: message,
		})
		if err != nil {
			return err
		}
	}
	lists := []ctrlclient.ObjectList{
		&gwv1.HTTPRouteList{},
		&agw.AgentgatewayBackendList{},
		&agw.AgentgatewayPolicyList{},
		&ciliumv2.CiliumNetworkPolicyList{},
	}
	for _, list := range lists {
		err = s.kube.client.List(
			ctx,
			list,
			ctrlclient.InNamespace(s.cfg.DelegationNamespace),
			ctrlclient.HasLabels{"agentz.accuknox.com/guardrail-evaluation"},
		)
		if err != nil {
			return err
		}
		objects, extractErr := meta.ExtractList(list)
		if extractErr != nil {
			return extractErr
		}
		for _, object := range objects {
			resource := object.(ctrlclient.Object)
			if active[projectedKeyOf(resource)] {
				continue
			}
			if err = ctrlclient.IgnoreNotFound(s.kube.client.Delete(ctx, resource)); err != nil {
				return err
			}
		}
	}
	return nil
}

// guardrailEvaluation names the projection that evaluates one revision.
func guardrailEvaluation(revision string) string {
	return "guard-" + revision[:24]
}

// guardrailEvaluationRoute names the route of one part of an evaluation.
func guardrailEvaluationRoute(revision string, part int) string {
	return guardrailEvaluation(revision) + "-" + strconv.Itoa(part)
}

// guardrailEvaluationParts splits request checks into routes that run
// concurrently, since AgentGateway runs the checks of one route in sequence.
// Each detector gets its own route so slow detectors overlap, while
// consecutive regex checks are local and fast, so they share one.
func guardrailEvaluationParts(guard *agw.AIPromptGuard) [][]agw.PromptguardRequest {
	var parts [][]agw.PromptguardRequest
	start := 0
	for i, request := range guard.Request {
		next := i + 1
		if request.Regex != nil && next < len(guard.Request) && guard.Request[next].Regex != nil {
			continue
		}
		parts = append(parts, guard.Request[start:next])
		start = next
	}
	return parts
}

// projectGuardrailEvaluation applies one route per evaluation part and returns
// the projected objects.
func (s *Service) projectGuardrailEvaluation(ctx context.Context, bundle *guardrails.Bundle) ([]ctrlclient.Object, error) {
	namespace := s.cfg.DelegationNamespace
	target, err := networkpolicy.URLTarget(s.cfg.GuardrailStubURL)
	if err != nil {
		return nil, err
	}
	stub, err := url.Parse(s.cfg.GuardrailStubURL)
	if err != nil {
		return nil, err
	}
	bundle.Rebind(namespace)
	targets, err := bundle.ProjectConnections(ctx, s.kube.client, namespace, "agentz-inference")
	if err != nil {
		return nil, err
	}
	name := guardrailEvaluation(bundle.Revision)
	egress := append(networkpolicy.TenantEgress(targets), networkpolicy.ExternalEgress([]networkpolicy.Target{target})...)
	objects := []ctrlclient.Object{&ciliumv2.CiliumNetworkPolicy{
		TypeMeta:   metav1.TypeMeta{APIVersion: "cilium.io/v2", Kind: "CiliumNetworkPolicy"},
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: &ciliumapi.Rule{
			EndpointSelector: networkpolicy.GatewayPods("delegations"),
			Egress:           egress,
			EgressDeny:       networkpolicy.MetadataEgressDeny(),
		},
	}}
	for i, requests := range guardrailEvaluationParts(bundle.Guard) {
		guard := *bundle.Guard
		guard.Request = requests
		part := *bundle
		part.Guard = &guard
		route := guardrailEvaluationRoute(bundle.Revision, i)
		backend := &agw.AgentgatewayBackend{
			TypeMeta: metav1.TypeMeta{
				APIVersion: agw.GroupVersion.String(),
				Kind:       "AgentgatewayBackend",
			},
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: route},
			Spec: agw.AgentgatewayBackendSpec{
				AI: &agw.AIBackend{
					LLM: &agw.LLMProvider{
						Host: target.Host,
						Port: target.Port,
						Path: stub.Path,
						Custom: &agw.CustomProvider{
							CustomProviderSettings: agw.CustomProviderSettings{
								Formats: []agw.ProviderFormatConfig{{Type: agw.ProviderFormatCompletions}},
							},
						},
					},
				},
				// Checks arrive over plaintext HTTP/2, which the stub does not serve.
				Policies: &agw.BackendFull{HTTP: &agw.BackendHTTP{Version: new(agw.HTTPVersion1)}},
			},
		}
		policy := &agw.AgentgatewayPolicy{
			TypeMeta: metav1.TypeMeta{
				APIVersion: agw.GroupVersion.String(),
				Kind:       "AgentgatewayPolicy",
			},
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: route},
			Spec: agw.AgentgatewayPolicySpec{
				TargetRefs: []agw.LocalPolicyTargetReferenceWithSectionName{{
					LocalPolicyTargetReference: agw.LocalPolicyTargetReference{
						Group: "gateway.networking.k8s.io",
						Kind:  "HTTPRoute",
						Name:  gwv1.ObjectName(route),
					},
				}},
			},
		}
		part.Apply(policy)
		policy.Spec.Traffic.Transformation.Response = &agw.Transform{
			Body: new(agw.CELExpression(guardrailEvaluationResponse)),
		}
		httpRoute := delegationRoute(namespace, "delegations", route, "/"+route+"/v1", gwv1.PathMatchPathPrefix)
		objects = append(objects, backend, httpRoute, policy)
	}
	for _, object := range objects {
		object.SetLabels(map[string]string{"agentz.accuknox.com/guardrail-evaluation": name})
		data, err := json.Marshal(object)
		if err != nil {
			return nil, err
		}
		patch := ctrlclient.RawPatch(types.ApplyPatchType, data)
		err = s.kube.client.Patch(ctx, object, patch, ctrlclient.FieldOwner("agentz-guardrails"), ctrlclient.ForceOwnership)
		if err != nil {
			return nil, err
		}
	}
	return objects, nil
}
