package mcpconn

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"text/template"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	baoapi "github.com/openbao/openbao/api/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	sandboxcontroller "github.com/accuknox/agentz/internal/controller/sandbox"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	resourcescope "github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	extAuthLabelName       = "agentz-extauth"
	extAuthTokenPath       = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	extAuthReplicas  int32 = 2
)

//go:embed policies/extauth.hcl
var extAuthPolicyTemplate string

var extAuthPolicy = template.Must(template.New("extauth-policy").Parse(extAuthPolicyTemplate))

type extAuthPolicyData struct {
	DiscoveryPaths        []string
	MCPDataPath           string
	MCPMetadataPath       string
	InferenceDataPath     string
	InferenceMetadataPath string
}

type workspaceAccess struct {
	name      string
	namespace string
	owner     metav1.OwnerReference
	mcp       bool
	inference bool
}

type extAuthScope struct {
	namespace  string
	workspaces []workspaceAccess
	labels     map[string]string
	ownerRefs  []metav1.OwnerReference
	placement  agentzv1alpha1.Placement
}

// ExtAuthRuntimeReconciler owns the one shared ext-auth runtime in each tenant
// namespace that has MCP or subscription-inference consumers.
type ExtAuthRuntimeReconciler struct {
	client.Client
	APIReader               client.Reader
	Bao                     *baoapi.Client
	ControllerImage         string
	OpenBaoAddr             string
	OpenBaoSecretMountPath  string
	OpenBaoK8sAuthMountPath string
	DelegationNamespace     string
	TraceBackend            sandboxcontroller.TraceBackend
	Resources               corev1.ResourceRequirements
	ProxyResources          corev1.ResourceRequirements
	Destinations            networkpolicy.Destinations
	Tiers                   resources.Tiers
}

// The runtime controller deletes obsolete scope-reader RBAC objects explicitly
// because their owner namespace can remain after the runtime is disabled.
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=inferenceproviders;guardrailconnections;guardrailpolicies;tenants,verbs=get;list;watch
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles;clusterrolebindings,verbs=get;list;watch;create;update;patch;delete

// SetupWithManager registers the shared runtime controller.
func (r *ExtAuthRuntimeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Namespace{}).
		Watches(&agentzv1alpha1.MCPConnection{}, handler.EnqueueRequestsFromMapFunc(r.namespaceForObject)).
		Watches(&agentzv1alpha1.InferenceProvider{}, handler.EnqueueRequestsFromMapFunc(r.namespaceForObject)).
		Watches(&agentzv1alpha1.Sandbox{}, handler.EnqueueRequestsFromMapFunc(r.namespaceForObject)).
		Watches(&gwv1.HTTPRoute{}, handler.EnqueueRequestsFromMapFunc(r.namespaceForObject)).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.namespaceForObject)).
		Watches(&agentzv1alpha1.Workspace{}, handler.EnqueueRequestsFromMapFunc(r.namespaceForWorkspace)).
		Watches(
			&agentzv1alpha1.Tenant{},
			handler.EnqueueRequestsFromMapFunc(r.namespacesForTenant),
			builder.WithPredicates(resources.TierChanged),
		).
		Named("extauth-runtime").
		Complete(r)
}

func (r *ExtAuthRuntimeReconciler) namespaceForWorkspace(_ context.Context, obj client.Object) []reconcile.Request {
	workspace := obj.(*agentzv1alpha1.Workspace)
	name := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, workspace.Spec.OrganizationID)
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: name}}}
}

func (r *ExtAuthRuntimeReconciler) namespacesForTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	namespaces, err := resourcescope.TenantNamespaces(ctx, r.Client, obj.GetName())
	if err != nil {
		slog.ErrorContext(ctx, "list namespaces for Tenant", slog.String("tenant", obj.GetName()), slog.Any("err", err))
		return nil
	}
	requests := make([]reconcile.Request, 0, len(namespaces))
	for _, namespace := range namespaces {
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: namespace}})
	}
	return requests
}

func (r *ExtAuthRuntimeReconciler) namespaceForObject(_ context.Context, obj client.Object) []reconcile.Request {
	key := types.NamespacedName{Name: obj.GetNamespace()}
	return []reconcile.Request{{NamespacedName: key}}
}

func (r *ExtAuthRuntimeReconciler) runtimeNeeded(ctx context.Context, ns string) (bool, error) {
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := r.List(ctx, sandboxes, client.InNamespace(ns)); err != nil {
		return false, err
	}
	for _, sandbox := range sandboxes.Items {
		if !configuration.Staged(&sandbox) && sandbox.DeletionTimestamp.IsZero() {
			return true, nil
		}
	}
	connections := &agentzv1alpha1.MCPConnectionList{}
	if err := r.List(ctx, connections, client.InNamespace(ns)); err != nil {
		return false, fmt.Errorf("list mcp connections for ext auth runtime: %w", err)
	}
	for i := range connections.Items {
		if !configuration.Staged(&connections.Items[i]) && connections.Items[i].DeletionTimestamp.IsZero() {
			return true, nil
		}
	}
	providers := &agentzv1alpha1.InferenceProviderList{}
	if err := r.List(ctx, providers, client.InNamespace(ns)); err != nil {
		return false, fmt.Errorf("list inference providers for ext auth runtime: %w", err)
	}
	for i := range providers.Items {
		provider := &providers.Items[i]
		if !configuration.Live(provider) {
			continue
		}
		if inference.Compatible(provider.Spec) != nil || provider.Spec.Kind.IsSubscription() || r.DelegationNamespace != "" {
			return true, nil
		}
	}
	return false, nil
}

// Reconcile creates or removes the namespace-shared ext-auth runtime.
func (r *ExtAuthRuntimeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ns := &corev1.Namespace{}
	if err := r.Get(ctx, client.ObjectKey{Name: req.Name}, ns); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if ns.Labels[agentzv1alpha1.TenantOrganizationIDLabel] == "" {
		return ctrl.Result{}, nil
	}
	tier, err := r.Tiers.ForNamespace(ctx, r.Client, ns.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	needed, err := r.runtimeNeeded(ctx, ns.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !needed {
		if r.DelegationNamespace != "" {
			if err := r.reconcileDelegationRuntime(ctx, ns, tier.Placement); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, r.deleteExtAuthRuntime(ctx, ns.Name)
	}
	return ctrl.Result{}, r.reconcileSpec(ctx, ns, tier.Placement)
}

func (r *ExtAuthRuntimeReconciler) reconcileSpec(ctx context.Context, ns *corev1.Namespace, placement agentzv1alpha1.Placement) error {
	if r.ControllerImage == "" {
		return errors.New("controller image is required for ext auth runtime")
	}
	owner := metav1.NewControllerRef(ns, corev1.SchemeGroupVersion.WithKind("Namespace"))
	ownerRefs := []metav1.OwnerReference{*owner}

	labels := map[string]string{
		"app.kubernetes.io/name":       extAuthLabelName,
		"app.kubernetes.io/managed-by": "agentz-extauth-controller",
		"agentz.accuknox.com/managed":  "true",
	}
	workspaces, err := r.workspaceAccess(ctx, ns)
	if err != nil {
		return err
	}
	scope := extAuthScope{
		namespace:  ns.Name,
		workspaces: workspaces,
		labels:     labels,
		ownerRefs:  ownerRefs,
		placement:  placement,
	}

	if err := networkpolicy.ReconcileRuntimeIsolation(ctx, r.Client, ns); err != nil {
		return err
	}
	if err := r.reconcileExtAuthPolicy(ctx, scope); err != nil {
		return err
	}
	if r.DelegationNamespace != "" {
		if err := r.reconcileDelegationRuntime(ctx, ns, placement); err != nil {
			return err
		}
	}
	if err := r.reconcileExtAuthAccess(ctx, scope); err != nil {
		return err
	}
	if err := r.reconcileExtAuthOpenBao(ctx, ns.Name); err != nil {
		return err
	}
	if err := r.reconcileExtAuthService(ctx, scope); err != nil {
		return err
	}
	return r.reconcileExtAuthDeployment(ctx, scope)
}

func (r *ExtAuthRuntimeReconciler) reconcileExtAuthService(ctx context.Context, scope extAuthScope) error {
	ns, labels, ownerRefs := scope.namespace, scope.labels, scope.ownerRefs
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: mcp.ExtAuthServiceName, Namespace: ns},
	}

	return r.apply(ctx, svc, labels, ownerRefs, func() {
		svc.Spec = corev1.ServiceSpec{
			Selector: maps.Clone(labels),
			Ports: []corev1.ServicePort{
				{
					Name:        "grpc",
					Port:        mcp.ExtAuthPort,
					Protocol:    corev1.ProtocolTCP,
					AppProtocol: new("kubernetes.io/h2c"),
				},
				{
					Name:        "mcp",
					Port:        mcp.ExtAuthMCPPort,
					Protocol:    corev1.ProtocolTCP,
					AppProtocol: new(mcp.AppProtocolMCP),
				},
			},
		}
		if r.DelegationNamespace != "" {
			svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{
				Name:     "delegation",
				Port:     18084,
				Protocol: corev1.ProtocolTCP,
			})
		}
	})
}

func (r *ExtAuthRuntimeReconciler) reconcileExtAuthDeployment(ctx context.Context, scope extAuthScope) error {
	ns := scope.namespace
	labels, ownerRefs := scope.labels, scope.ownerRefs
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: mcp.ExtAuthServiceName, Namespace: ns},
	}

	args := []string{
		"extauth", "serve",
		"--addr", "0.0.0.0:18081",
		"--namespace", ns,
		"--openbao-addr", r.OpenBaoAddr,
		"--openbao-secret-mount-path", r.OpenBaoSecretMountPath,
		"--openbao-k8s-auth-role", mcp.ExtAuthOpenBaoName(ns),
		"--openbao-k8s-auth-mount-path", r.OpenBaoK8sAuthMountPath,
		"--openbao-k8s-auth-token-path", extAuthTokenPath,
	}

	if r.DelegationNamespace != "" {
		args = append(args, "--delegation-enabled")
	}
	if r.Destinations.Private {
		protected, err := networkpolicy.APIServerAddrs(ctx, r.APIReader)
		if err != nil {
			return err
		}
		args = append(args, "--private-destinations")
		for _, addr := range protected {
			args = append(args, "--protected-address", addr.String())
		}
	}
	return r.apply(ctx, deployment, labels, ownerRefs, func() {
		templateAnnotations := maps.Clone(deployment.Spec.Template.Annotations)
		container := corev1.Container{
			Name:            "extauth",
			Image:           r.ControllerImage,
			ImagePullPolicy: corev1.PullIfNotPresent,
			Args:            args,
			Resources:       *r.Resources.DeepCopy(),
			Ports: []corev1.ContainerPort{
				{Name: "grpc", ContainerPort: mcp.ExtAuthPort, Protocol: corev1.ProtocolTCP},
				{Name: "mcp", ContainerPort: mcp.ExtAuthMCPPort, Protocol: corev1.ProtocolTCP},
			},
			ReadinessProbe: &corev1.Probe{
				ProbeHandler:   corev1.ProbeHandler{GRPC: &corev1.GRPCAction{Port: mcp.ExtAuthPort}},
				PeriodSeconds:  2,
				TimeoutSeconds: 1,
			},
		}
		deployment.Spec = ctrlutil.CredentialProxy(mcp.ExtAuthServiceName, labels, labels, extAuthReplicas, scope.placement, container)
		if len(templateAnnotations) > 0 {
			deployment.Spec.Template.Annotations = templateAnnotations
		}
		deployment.Spec.Template.Spec.Affinity = &corev1.Affinity{
			PodAntiAffinity: &corev1.PodAntiAffinity{
				PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{
					Weight: 100,
					PodAffinityTerm: corev1.PodAffinityTerm{
						LabelSelector: &metav1.LabelSelector{
							MatchLabels: map[string]string{"app.kubernetes.io/name": extAuthLabelName},
						},
						TopologyKey: corev1.LabelHostname,
					},
				}},
			},
		}
		if r.DelegationNamespace != "" {
			spec := &deployment.Spec.Template.Spec
			spec.Containers[0].Ports = append(spec.Containers[0].Ports, corev1.ContainerPort{
				Name:          "delegation",
				ContainerPort: 18084,
			})
		}
	})
}

func (r *ExtAuthRuntimeReconciler) reconcileExtAuthPolicy(ctx context.Context, scope extAuthScope) error {
	ns, workspaces := scope.namespace, scope.workspaces
	labels, ownerRefs := scope.labels, scope.ownerRefs
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: mcp.ExtAuthServiceName, Namespace: ns},
	}

	connections := &agentzv1alpha1.MCPConnectionList{}
	err := r.List(ctx, connections, client.InNamespace(ns))
	if err != nil {
		return fmt.Errorf("list ext auth MCP connections: %w", err)
	}
	targets := make([]networkpolicy.Target, 0, len(connections.Items)*2)
	for i := range connections.Items {
		if configuration.Staged(&connections.Items[i]) {
			continue
		}
		target, err := mcp.ParseTarget(&connections.Items[i])
		if err != nil {
			return fmt.Errorf("resolve ext auth MCP target: %w", err)
		}
		targets = append(targets, networkpolicy.Target{Host: target.Host, Port: target.Port})
		auth := connections.Items[i].Spec.Auth
		if auth == nil || auth.OAuth == nil || auth.OAuth.TokenEndpoint == "" {
			continue
		}
		tokenTarget, err := networkpolicy.URLTarget(auth.OAuth.TokenEndpoint)
		if err != nil {
			return fmt.Errorf("resolve ext auth OAuth target: %w", err)
		}
		targets = append(targets, tokenTarget)
	}
	providers := &agentzv1alpha1.InferenceProviderList{}
	if err := r.List(ctx, providers, client.InNamespace(ns)); err != nil {
		return fmt.Errorf("list ext auth inference providers: %w", err)
	}
	for _, provider := range providers.Items {
		if !configuration.Live(&provider) {
			continue
		}
		var endpoint string
		switch provider.Spec.Kind {
		case agentzv1alpha1.InferenceProviderKindOpenAICompatible, agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
			cfg := inference.Compatible(provider.Spec)
			if cfg == nil {
				continue
			}
			endpoint = cfg.BaseURL
		case agentzv1alpha1.InferenceProviderKindOpenAICodex:
			endpoint = inference.OpenAICodexTokenEndpoint
		case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
			endpoint = inference.ClaudeTokenEndpoint
		default:
			continue
		}
		target, err := networkpolicy.URLTarget(endpoint)
		if err != nil {
			return fmt.Errorf("resolve subscription token target: %w", err)
		}
		targets = append(targets, target)
	}
	openBao, err := networkpolicy.URLTarget(r.OpenBaoAddr)
	if err != nil {
		return fmt.Errorf("resolve ext auth OpenBao target: %w", err)
	}

	tenantEgress, err := r.Destinations.Egress(ctx, r.Client, targets)
	if err != nil {
		return fmt.Errorf("resolve ext auth destinations: %w", err)
	}

	return r.apply(ctx, policy, labels, ownerRefs, func() {
		policy.Spec = extAuthPolicySpec(ns, workspaces)
		if r.DelegationNamespace != "" {
			gateways := []ciliumapi.EndpointSelector{
				networkpolicy.NamespacedGateway(ns, mcp.GatewayName),
				networkpolicy.NamespacedGateway(ns, inference.GatewayName),
			}
			policy.Spec.Ingress = append(policy.Spec.Ingress, networkpolicy.TCPIngress(gateways, "18084"))
		}
		policy.Spec.Egress = append(policy.Spec.Egress, tenantEgress...)
		policy.Spec.EgressDeny = networkpolicy.MetadataEgressDeny()
		parts := strings.Split(openBao.Host, ".")
		if len(parts) >= 4 && parts[2] == "svc" {
			policy.Spec.Egress = append(policy.Spec.Egress, networkpolicy.ServiceEgress(parts[1], parts[0], openBao.Port)...)
			return
		}
		policy.Spec.Egress = append(policy.Spec.Egress, networkpolicy.ExternalEgress([]networkpolicy.Target{openBao})...)
	})
}

// apply creates or patches obj, labelled with labels and owned by owners,
// after mutate sets the rest of it.
func (r *ExtAuthRuntimeReconciler) apply(ctx context.Context, obj client.Object, labels map[string]string, owners []metav1.OwnerReference, mutate func()) error {
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, obj, func() error {
		obj.SetLabels(maps.Clone(labels))
		obj.SetOwnerReferences(owners)
		mutate()
		return nil
	})
	if err != nil {
		return fmt.Errorf("create or patch ext auth %T %s: %w", obj, obj.GetName(), err)
	}
	return nil
}

func extAuthPolicySpec(ns string, workspaces []workspaceAccess) *ciliumapi.Rule {
	mcpGateway := func(namespace string) ciliumapi.EndpointSelector {
		return networkpolicy.NamespacedGateway(namespace, mcp.GatewayName, networkpolicy.PodLabel("app.kubernetes.io/name", mcp.GatewayName))
	}
	mcpGateways := []ciliumapi.EndpointSelector{mcpGateway(ns)}
	inferenceGateways := []ciliumapi.EndpointSelector{networkpolicy.NamespacedGateway(ns, inference.GatewayName)}
	for _, workspace := range workspaces {
		if workspace.mcp {
			mcpGateways = append(mcpGateways, mcpGateway(workspace.namespace))
		}
		if workspace.inference {
			inferenceGateways = append(inferenceGateways, networkpolicy.NamespacedGateway(workspace.namespace, inference.GatewayName))
		}
	}
	return &ciliumapi.Rule{
		EndpointSelector: ciliumapi.NewESFromLabels(networkpolicy.PodLabel("app.kubernetes.io/name", extAuthLabelName)),
		Ingress: []ciliumapi.IngressRule{
			networkpolicy.TCPIngress(mcpGateways, "18081", "18082"),
			networkpolicy.TCPIngress(inferenceGateways, "18081"),
			{
				IngressCommonRule: ciliumapi.IngressCommonRule{
					FromEntities: ciliumapi.EntitySlice{ciliumapi.EntityHost},
				},
				ToPorts: ciliumapi.PortRules{{
					Ports: []ciliumapi.PortProtocol{{Port: "18081", Protocol: ciliumapi.ProtoTCP}},
				}},
			},
		},
		Egress: []ciliumapi.EgressRule{
			networkpolicy.NamespaceEgress(),
			{
				EgressCommonRule: ciliumapi.EgressCommonRule{
					ToEntities: ciliumapi.EntitySlice{ciliumapi.EntityKubeAPIServer},
				},
			},
		},
	}
}

func (r *ExtAuthRuntimeReconciler) reconcileExtAuthOpenBao(ctx context.Context, ns string) error {
	name := mcp.ExtAuthOpenBaoName(ns)
	var providers agentzv1alpha1.InferenceProviderList
	if err := r.List(ctx, &providers, client.InNamespace(ns)); err != nil {
		return err
	}
	var paths []string
	for _, p := range providers.Items {
		cfg := inference.Compatible(p.Spec)
		if cfg != nil && cfg.AuthMode == agentzv1alpha1.CompatibleProviderAuthModeAPIKey && p.Spec.CredentialRevision != "" && configuration.Live(&p) {
			paths = append(paths, inference.CredentialPath(ns, p.Name, p.Spec.Kind, p.Spec.CredentialRevision))
		}
	}
	slices.Sort(paths)
	policy, err := renderExtAuthPolicy(r.OpenBaoSecretMountPath, ns, paths)
	if err != nil {
		return err
	}
	if err := r.Bao.Sys().PutPolicyWithContext(ctx, name, policy); err != nil {
		return fmt.Errorf("put ext auth openbao policy: %w", err)
	}

	path := fmt.Sprintf("auth/%s/role/%s", strings.Trim(r.OpenBaoK8sAuthMountPath, "/"), name)
	_, err = r.Bao.Logical().WriteWithContext(ctx, path, map[string]any{
		"bound_service_account_names":      mcp.ExtAuthServiceName,
		"bound_service_account_namespaces": ns,
		"token_policies":                   name,
		"token_period":                     "1h",
		"token_type":                       "service",
	})
	if err != nil {
		return fmt.Errorf("put ext auth openbao kubernetes role: %w", err)
	}

	return nil
}

func renderExtAuthPolicy(mount, namespace string, paths []string) (string, error) {
	mount = strings.Trim(mount, "/")
	mcpPrefix := mcp.SecretPath(namespace, "*")
	inferencePrefix := namespace + "/" + inference.SubscriptionCredentialPathDir + "/*"
	data := extAuthPolicyData{
		MCPDataPath:           mount + "/data/" + mcpPrefix,
		MCPMetadataPath:       mount + "/metadata/" + mcpPrefix,
		InferenceDataPath:     mount + "/data/" + inferencePrefix,
		InferenceMetadataPath: mount + "/metadata/" + inferencePrefix,
	}

	for _, path := range paths {
		data.DiscoveryPaths = append(data.DiscoveryPaths, mount+"/data/"+path)
	}
	var out bytes.Buffer
	err := extAuthPolicy.Execute(&out, data)
	if err != nil {
		return "", fmt.Errorf("render ext auth openbao policy: %w", err)
	}
	return out.String(), nil
}

func (r *MCPConnectionReconciler) extAuthReady(ctx context.Context, ns string) (bool, error) {
	deployment := &appsv1.Deployment{}
	key := types.NamespacedName{Namespace: ns, Name: mcp.ExtAuthServiceName}
	err := r.Get(ctx, key, deployment)
	if err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return deployment.Status.ReadyReplicas > 0, nil
}

func (r *ExtAuthRuntimeReconciler) deleteExtAuthRuntime(ctx context.Context, ns string) error {
	runtimeMeta := metav1.ObjectMeta{Name: mcp.ExtAuthServiceName, Namespace: ns}
	err := ctrlutil.Delete(ctx, r.Client,
		&appsv1.Deployment{ObjectMeta: runtimeMeta},
		&corev1.Service{ObjectMeta: runtimeMeta},
		&ciliumv2.CiliumNetworkPolicy{ObjectMeta: runtimeMeta},
		&rbacv1.RoleBinding{ObjectMeta: runtimeMeta},
		&rbacv1.Role{ObjectMeta: runtimeMeta},
	)
	if err != nil {
		return err
	}

	accessName := mcp.ExtAuthOpenBaoName(ns)
	accessNames := []string{accessName, accessName + "-scope-reader-guardrails"}
	managed := client.MatchingLabels{
		"app.kubernetes.io/managed-by": "agentz-extauth-controller",
	}
	grants := &gwv1.ReferenceGrantList{}
	if err := r.List(ctx, grants, client.InNamespace(ns), managed); err != nil {
		return fmt.Errorf("list workspace ext auth grants: %w", err)
	}
	for i := range grants.Items {
		if err := ctrlutil.Delete(ctx, r.Client, &grants.Items[i]); err != nil {
			return err
		}
	}
	bindings := &rbacv1.RoleBindingList{}
	if err := r.List(ctx, bindings, managed); err != nil {
		return fmt.Errorf("list workspace ext auth role bindings: %w", err)
	}
	for i := range bindings.Items {
		if !slices.Contains(accessNames, bindings.Items[i].Name) {
			continue
		}
		if err := r.Delete(ctx, &bindings.Items[i]); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete workspace ext auth role binding: %w", err)
		}
	}
	roles := &rbacv1.RoleList{}
	if err := r.List(ctx, roles, managed); err != nil {
		return fmt.Errorf("list workspace ext auth roles: %w", err)
	}
	for i := range roles.Items {
		if !slices.Contains(accessNames, roles.Items[i].Name) {
			continue
		}
		if err := r.Delete(ctx, &roles.Items[i]); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete workspace ext auth role: %w", err)
		}
	}

	scopeReader := metav1.ObjectMeta{Name: accessName + "-scope-reader"}
	err = ctrlutil.Delete(ctx, r.Client,
		&rbacv1.ClusterRoleBinding{ObjectMeta: scopeReader},
		&rbacv1.ClusterRole{ObjectMeta: scopeReader},
		&corev1.ServiceAccount{ObjectMeta: runtimeMeta},
	)
	if err != nil {
		return err
	}

	if r.Bao == nil {
		return nil
	}

	path := fmt.Sprintf("auth/%s/role/%s", strings.Trim(r.OpenBaoK8sAuthMountPath, "/"), accessName)
	if _, err := r.Bao.Logical().DeleteWithContext(ctx, path); err != nil {
		return fmt.Errorf("delete ext auth openbao role: %w", err)
	}
	if err := r.Bao.Sys().DeletePolicyWithContext(ctx, accessName); err != nil {
		return fmt.Errorf("delete ext auth openbao policy: %w", err)
	}

	return nil
}
