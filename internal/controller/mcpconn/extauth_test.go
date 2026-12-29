package mcpconn

import (
	"errors"
	"slices"
	"strings"
	"testing"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	slimv1 "github.com/cilium/cilium/pkg/k8s/slim/k8s/apis/meta/v1"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	"github.com/google/uuid"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/authorization"
	sandboxcontroller "github.com/accuknox/agentz/internal/controller/sandbox"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/custody/custodytest"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestExtAuthAccessIsLimitedToOrganizationWorkspaces grants the ext-auth
// runtime access only to its own organization's workspaces, and removes that
// access with the runtime.
func TestExtAuthAccessIsLimitedToOrganizationWorkspaces(t *testing.T) {
	t.Parallel()

	const organizationID = "organization-a"
	org := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
	allowed := workspaceForExtAuth("workspace-a", organizationID)
	allowed.Spec.SelectedOrganizationResources.MCPConnections = []string{"mcp-a"}
	foreign := workspaceForExtAuth("workspace-b", "organization-b")
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:        org,
			Labels:      map[string]string{agentzv1alpha1.TenantNameLabel: org},
			Annotations: map[string]string{agentzv1alpha1.TenantOrganizationIDAnnotation: organizationID},
		},
	}

	scheme := runtime.NewScheme()
	adders := []func(*runtime.Scheme) error{
		corev1.AddToScheme,
		appsv1.AddToScheme,
		rbacv1.AddToScheme,
		gwv1.Install,
		agentzv1alpha1.AddToScheme,
		ciliumv2.AddToScheme,
	}
	for _, add := range adders {
		if err := add(scheme); err != nil {
			t.Fatalf("add scheme: %v", err)
		}
	}
	policy := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: mcp.ExtAuthServiceName, Namespace: ns.Name},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ns, allowed, foreign, policy).Build()
	r := &ExtAuthRuntimeReconciler{Client: c}
	access, err := r.workspaceAccess(t.Context(), ns)
	if err != nil {
		t.Fatalf("workspaceAccess() error = %v", err)
	}
	if len(access) != 1 || access[0].namespace != allowed.Name {
		t.Fatalf("workspaceAccess() = %#v, want only %q", access, allowed.Name)
	}

	labels := map[string]string{
		"app.kubernetes.io/name":       extAuthLabelName,
		"app.kubernetes.io/managed-by": "agentz-extauth-controller",
	}
	ownerRefs := []metav1.OwnerReference{{APIVersion: "v1", Kind: "Namespace", Name: org}}
	scope := extAuthScope{
		namespace:  org,
		workspaces: access,
		labels:     labels,
		ownerRefs:  ownerRefs,
	}
	if err := r.reconcileExtAuthScopeReader(t.Context(), scope); err != nil {
		t.Fatalf("reconcileExtAuthScopeReader() error = %v", err)
	}
	if err := r.reconcileExtAuthWorkspaceAccess(t.Context(), scope); err != nil {
		t.Fatalf("reconcileExtAuthWorkspaceAccess() error = %v", err)
	}

	role := &rbacv1.ClusterRole{}
	name := mcp.ExtAuthOpenBaoName(org) + "-scope-reader"
	if err := c.Get(t.Context(), client.ObjectKey{Name: name}, role); err != nil {
		t.Fatalf("get scope reader ClusterRole: %v", err)
	}
	for _, rule := range role.Rules {
		if slices.Contains(rule.Resources, "pods") || slices.Contains(rule.Resources, "agents") {
			t.Fatalf("scope reader grants cluster-wide workload access: %#v", rule)
		}
	}

	workspaceRole := &rbacv1.Role{}
	key := client.ObjectKey{Namespace: allowed.Name, Name: mcp.ExtAuthOpenBaoName(org)}
	if err := c.Get(t.Context(), key, workspaceRole); err != nil {
		t.Fatalf("get allowed workspace Role: %v", err)
	}
	key.Namespace = foreign.Name
	err = c.Get(t.Context(), key, &rbacv1.Role{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("foreign workspace Role unexpectedly exists: %v", err)
	}
	guardrailKey := client.ObjectKey{Namespace: org, Name: name + "-guardrails"}
	guardrailRole := &rbacv1.Role{}
	if err := c.Get(t.Context(), guardrailKey, guardrailRole); err != nil {
		t.Fatal(err)
	}
	if len(guardrailRole.OwnerReferences) != 1 || guardrailRole.OwnerReferences[0].Name != org {
		t.Fatal("guardrail access must follow the runtime namespace lifecycle")
	}
	grantKey := client.ObjectKey{
		Namespace: org,
		Name:      mcp.ExtAuthServiceName + "-" + allowed.Name,
	}
	if err := c.Get(t.Context(), grantKey, &gwv1.ReferenceGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := r.deleteExtAuthRuntime(t.Context(), org); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), grantKey, &gwv1.ReferenceGrant{}); !apierrors.IsNotFound(err) {
		t.Fatalf("disabled runtime retained its workspace grant: %v", err)
	}
	objects := []client.Object{&rbacv1.Role{}, &rbacv1.RoleBinding{}}
	for _, object := range objects {
		if err := c.Get(t.Context(), guardrailKey, object); !apierrors.IsNotFound(err) {
			t.Fatalf("disabled runtime retained guardrail access %T: %v", object, err)
		}
	}
	err = c.Get(t.Context(), client.ObjectKeyFromObject(policy), &ciliumv2.CiliumNetworkPolicy{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("disabled runtime retained its egress policy: %v", err)
	}
}

func TestCodexOnlyWorkspaceExtAuthGrant(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{rbacv1.AddToScheme, gwv1.Install} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &ExtAuthRuntimeReconciler{Client: c}
	scope := extAuthScope{
		namespace:  "org",
		workspaces: []workspaceAccess{{name: "workspace", namespace: "workspace", inference: true}},
	}
	if err := r.reconcileExtAuthWorkspaceAccess(t.Context(), scope); err != nil {
		t.Fatal(err)
	}
	grants := &gwv1.ReferenceGrantList{}
	if err := c.List(t.Context(), grants, client.InNamespace(scope.namespace)); err != nil {
		t.Fatal(err)
	}
	if len(grants.Items) != 1 {
		t.Fatalf("got %d organization grants, want 1", len(grants.Items))
	}
	grant := &grants.Items[0]
	want := gwv1.ReferenceGrantSpec{
		From: []gwv1.ReferenceGrantFrom{{Group: "agentgateway.dev", Kind: "AgentgatewayPolicy", Namespace: "workspace"}},
		To:   []gwv1.ReferenceGrantTo{{Kind: "Service", Name: new(gwv1.ObjectName(mcp.ExtAuthServiceName))}},
	}
	if !equality.Semantic.DeepEqual(grant.Spec, want) {
		t.Fatalf("unexpected ext-auth grant: %+v", grant.Spec)
	}
	scope.workspaces[0].inference = false
	if err := r.reconcileExtAuthWorkspaceAccess(t.Context(), scope); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(grant), grant); !apierrors.IsNotFound(err) {
		t.Fatalf("expected grant removal after deselection, got %v", err)
	}
}

func workspaceForExtAuth(id, organizationID string) *agentzv1alpha1.Workspace {
	name := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, id)
	return &agentzv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)},
		Spec:       agentzv1alpha1.WorkspaceSpec{WorkspaceID: id, OrganizationID: organizationID},
	}
}

type extAuthCallerCase struct {
	name, namespace, account, gateway string
	ordinary, delegated, helper       bool
}

// admits reports whether any ingress rule admits a caller with identity on port.
func admits(rules []ciliumapi.IngressRule, identity labels.Set, port string) (bool, error) {
	for _, rule := range rules {
		for _, source := range rule.FromEndpoints {
			selector, err := slimv1.LabelSelectorAsSelector(source.LabelSelector)
			if err != nil {
				return false, err
			}
			if !selector.Matches(identity) {
				continue
			}
			for _, ports := range rule.ToPorts {
				for _, destination := range ports.Ports {
					if destination.Port == port {
						return true, nil
					}
				}
			}
		}
	}
	return false, nil
}

// TestExtAuthCallerIdentities admits only the gateways of the owning and
// related namespaces to credential ports, and only owning gateways to the
// delegation port.
func TestExtAuthCallerIdentities(t *testing.T) {
	scheme := runtime.NewScheme()
	registrations := []func(*runtime.Scheme) error{agentzv1alpha1.AddToScheme, ciliumv2.AddToScheme}
	for _, add := range registrations {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &ExtAuthRuntimeReconciler{
		Client:              c,
		DelegationNamespace: "private",
		OpenBaoAddr:         "http://openbao.bao.svc.cluster.local:8200",
	}
	scope := extAuthScope{
		namespace:  "owner",
		workspaces: []workspaceAccess{{namespace: "related", mcp: true, inference: true}},
	}
	if err := r.reconcileExtAuthPolicy(t.Context(), scope); err != nil {
		t.Fatal(err)
	}
	policy := &ciliumv2.CiliumNetworkPolicy{}
	key := client.ObjectKey{Namespace: "owner", Name: mcp.ExtAuthServiceName}
	if err := c.Get(t.Context(), key, policy); err != nil {
		t.Fatal(err)
	}
	if err := policy.Spec.Sanitize(); err != nil {
		t.Fatal(err)
	}
	cases := []extAuthCallerCase{
		{
			name:      "local inference",
			namespace: "owner",
			account:   "inference",
			gateway:   "inference",
			ordinary:  true,
			delegated: true,
		},
		{
			name:      "local MCP",
			namespace: "owner",
			account:   "mcp",
			gateway:   "mcp",
			ordinary:  true,
			delegated: true,
			helper:    true,
		},
		{
			name:      "related inference",
			namespace: "related",
			account:   "inference",
			gateway:   "inference",
			ordinary:  true,
		},
		{
			name:      "related MCP",
			namespace: "related",
			account:   "mcp",
			gateway:   "mcp",
			ordinary:  true,
			helper:    true,
		},
		{
			name:      "unrelated inference",
			namespace: "foreign",
			account:   "inference",
			gateway:   "inference",
		},
		{
			name:      "forged local gateway labels",
			namespace: "owner",
			account:   "untrusted",
			gateway:   "inference",
		},
		{
			name:      "forged related gateway labels",
			namespace: "related",
			account:   "untrusted",
			gateway:   "mcp",
		},
		{
			name:      "aggregator",
			namespace: "private",
			account:   "delegations",
			gateway:   "delegations",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			identity := labels.Set{
				"k8s.io.kubernetes.pod.namespace":            test.namespace,
				"k8s.io.cilium.k8s.policy.serviceaccount":    test.account,
				"k8s.gateway.networking.k8s.io/gateway-name": test.gateway,
				"k8s.app.kubernetes.io/name":                 test.gateway,
			}
			expected := map[string]bool{
				"18081": test.ordinary,
				"18084": test.delegated,
				"18082": test.helper,
			}
			for port, want := range expected {
				admitted, err := admits(policy.Spec.Ingress, identity, port)
				if err != nil {
					t.Fatal(err)
				}
				if admitted != want {
					t.Fatalf("credential admission on %s = %v, want %v", port, admitted, want)
				}
			}
		})
	}
}

// TestDelegationPreservesAgentGatewayParameters restores the operator's proxy
// settings, including changes made meanwhile, once the last delegation goes.
func TestDelegationPreservesAgentGatewayParameters(t *testing.T) {
	scheme := runtime.NewScheme()
	adders := []func(*runtime.Scheme) error{
		corev1.AddToScheme,
		gwv1.Install,
		agw.Install,
		ciliumv2.AddToScheme,
	}
	for _, add := range adders {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "telemetry-test", UID: "namespace-uid"},
	}
	normal := &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace.Name, Name: "agent-route"},
		Spec: gwv1.HTTPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{{Name: gwv1.ObjectName(inference.GatewayName)}},
			},
		},
	}
	delegated := normal.DeepCopy()
	delegated.Name = "app-route"
	delegated.Labels = map[string]string{authorization.DelegationLabel: "grant"}
	gateway := inference.Gateway(namespace.Name)
	originalImage := &agw.Image{
		Registry:   new("registry.example.test"),
		Repository: new("gateway"),
		Tag:        new("operator"),
	}
	parameters := &agw.AgentgatewayParameters{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace.Name,
			Name:      gateway.Spec.Infrastructure.ParametersRef.Name,
		},
		Spec: agw.AgentgatewayParametersSpec{
			Image: originalImage,
			Env: []corev1.EnvVar{
				{Name: "OPERATOR_VARIABLE", Value: "keep"},
				{Name: batchSizeEnv, Value: "32"},
				{Name: "ADMIN_ADDR", Value: "off"},
			},
		},
	}
	originalEnv := slices.Clone(parameters.Spec.Env)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespace, normal, delegated, parameters).Build()
	r := &ExtAuthRuntimeReconciler{
		Client: c,
		TraceBackend: sandboxcontroller.TraceBackend{
			Mode: sandboxcontroller.TraceBackendModeStatic,
			Host: "192.0.2.10",
			Port: 4317,
		},
	}
	err := r.reconcileDelegationRuntime(t.Context(), namespace, agentzv1alpha1.Placement{})
	if err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKeyFromObject(parameters)
	if err := c.Get(t.Context(), key, parameters); err != nil {
		t.Fatal(err)
	}
	if !equality.Semantic.DeepEqual(parameters.Spec.Image, originalImage) {
		t.Fatal("delegation changed the operator's image")
	}
	wantEnv := slices.Clone(originalEnv)
	wantEnv[1].Value = "1"
	if !slices.Equal(parameters.Spec.Env, wantEnv) {
		t.Fatalf("delegation env = %+v, want %+v", parameters.Spec.Env, wantEnv)
	}
	// Operator changes during delegation must survive revocation.
	parameters.Spec.Image.Tag = new("updated")
	if err := c.Update(t.Context(), parameters); err != nil {
		t.Fatal(err)
	}
	originalImage.Tag = new("updated")
	if err := c.Delete(t.Context(), delegated); err != nil {
		t.Fatal(err)
	}
	err = r.reconcileDelegationRuntime(t.Context(), namespace, agentzv1alpha1.Placement{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), key, parameters); err != nil {
		t.Fatal(err)
	}
	restored := equality.Semantic.DeepEqual(parameters.Spec.Image, originalImage) &&
		slices.Equal(parameters.Spec.Env, originalEnv)
	if !restored {
		t.Fatalf("final app removal changed Agent settings: %+v", parameters.Spec)
	}
	if _, ok := parameters.Annotations[delegationParametersAnnotation]; ok {
		t.Fatal("obsolete delegation settings snapshot retained")
	}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(gateway), gateway); err != nil {
		t.Fatal(err)
	}
	for _, listener := range gateway.Spec.Listeners {
		if listener.Name == "delegation" {
			t.Fatal("delegation listener retained after final grant removal")
		}
	}
	if len(gateway.Spec.Listeners) == 0 {
		t.Fatal("Agent listener was removed")
	}
	policy := &agw.AgentgatewayPolicy{}
	key = client.ObjectKey{
		Namespace: namespace.Name,
		Name:      inference.GatewayName + "-delegation-tracing",
	}
	err = c.Get(t.Context(), key, policy)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("delegation tracing retained: %v", err)
	}
}

// TestPruneAuthPoliciesRespectsConnectionScope never lets a same-named
// connection in another scope prune the policies an inherited connection owns.
func TestPruneAuthPoliciesRespectsConnectionScope(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agw.Install(scheme); err != nil {
		t.Fatal(err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	conn := &agentzv1alpha1.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: "org"},
	}
	conn.Spec.Endpoint.Headers = map[string]string{"X-Provider": "value"}
	sandbox := agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: "workspace"},
	}
	conn.UID = "original"
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&sandbox, renderedBackend(&sandbox, conn)).Build()
	r := &MCPConnectionReconciler{Client: c, Scheme: scheme}
	for range 2 {
		_, err := r.reconcileConnectionPolicies(t.Context(), conn, []agentzv1alpha1.Sandbox{sandbox})
		if err != nil {
			t.Fatal(err)
		}
	}
	local := conn.DeepCopy()
	local.Namespace = sandbox.Namespace
	if err := r.pruneAuthPolicies(t.Context(), local, nil); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKey{
		Namespace: sandbox.Namespace,
		Name:      mcp.SandboxAuthPolicyName(sandbox.Name, conn.Name),
	}
	if err := r.Get(t.Context(), key, &agw.AgentgatewayPolicy{}); err != nil {
		t.Fatalf("workspace cleanup removed inherited policy: %v", err)
	}
	if err := r.pruneAuthPolicies(t.Context(), conn, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(t.Context(), key, &agw.AgentgatewayPolicy{}); !apierrors.IsNotFound(err) {
		t.Fatalf("owner cleanup left stale policy: %v", err)
	}
}

func renderedBackend(sandbox *agentzv1alpha1.Sandbox, conn *agentzv1alpha1.MCPConnection) *agw.AgentgatewayBackend {
	return &agw.AgentgatewayBackend{
		ObjectMeta: metav1.ObjectMeta{
			Name:        mcp.SandboxBackendName(sandbox.Name),
			Namespace:   sandbox.Namespace,
			Annotations: map[string]string{mcp.BackendConnectionsAnnotation: string(conn.UID)},
		},
	}
}

// TestReplacedConnectionWaitsForItsBackend recreates a connection under the
// same name while the sandbox's backend still names the deleted one's server.
// The new credential must not be offered to that server.
func TestReplacedConnectionWaitsForItsBackend(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := errors.Join(agw.Install(scheme), agentzv1alpha1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	original := &agentzv1alpha1.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "tracker", Namespace: "workspace", UID: "original"},
		Spec: agentzv1alpha1.MCPConnectionSpec{
			Auth: &agentzv1alpha1.MCPConnectionAuth{
				Bearer: &agentzv1alpha1.MCPConnectionBearerAuth{},
			},
		},
	}
	sandbox := agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: "workspace"},
	}
	backend := renderedBackend(&sandbox, original)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&sandbox, backend).Build()
	r := &MCPConnectionReconciler{Client: c, Scheme: scheme}
	policy := &agw.AgentgatewayPolicy{}
	key := client.ObjectKey{
		Namespace: "workspace",
		Name:      mcp.SandboxAuthPolicyName("sandbox", "tracker"),
	}
	reconcile := func(conn *agentzv1alpha1.MCPConnection) error {
		t.Helper()
		_, err := r.reconcileConnectionPolicies(t.Context(), conn, []agentzv1alpha1.Sandbox{sandbox})
		if err != nil {
			t.Fatal(err)
		}
		return r.Get(t.Context(), key, policy)
	}

	if err := reconcile(original); err != nil {
		t.Fatalf("rendered connection has no policy: %v", err)
	}
	replacement := original.DeepCopy()
	replacement.UID = "replacement"
	if err := reconcile(replacement); !apierrors.IsNotFound(err) {
		t.Fatalf("policy for a backend that names the old server = %v, want none", err)
	}
	backend.Annotations[mcp.BackendConnectionsAnnotation] = "replacement"
	if err := r.Update(t.Context(), backend); err != nil {
		t.Fatal(err)
	}
	if err := reconcile(replacement); err != nil {
		t.Fatalf("rerendered connection has no policy: %v", err)
	}
	uid := policy.Spec.Backend.ExtAuth.GRPC.ContextExtensions["agentz.mcp_connection_uid"]
	if uid != "replacement" {
		t.Fatalf("policy names connection %q", uid)
	}
}

type retirementCase struct {
	name    string
	healthy metav1.ConditionStatus
	// observed is the generation discovery last checked.
	observed int64
	retired  bool
}

// TestReplacedCredentialOutlivesDiscovery keeps the previous credential until
// the server has accepted the current one.
func TestReplacedCredentialOutlivesDiscovery(t *testing.T) {
	t.Parallel()
	cases := []retirementCase{
		{name: "not checked", healthy: metav1.ConditionUnknown, observed: 2},
		{name: "rejected", healthy: metav1.ConditionFalse, observed: 2},
		{
			name:     "only the previous one was checked",
			healthy:  metav1.ConditionTrue,
			observed: 1,
		},
		{name: "accepted", healthy: metav1.ConditionTrue, observed: 2, retired: true},
	}
	previous, current := uuid.NewString(), uuid.NewString()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scheme := runtime.NewScheme()
			if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			bao, kv := custodytest.New(t)
			conn := &agentzv1alpha1.MCPConnection{
				ObjectMeta: metav1.ObjectMeta{Name: "tracker", Namespace: "workspace", Generation: 2},
				Spec: agentzv1alpha1.MCPConnectionSpec{
					Auth: &agentzv1alpha1.MCPConnectionAuth{
						Bearer: &agentzv1alpha1.MCPConnectionBearerAuth{},
					},
				},
			}
			for _, revision := range []string{previous, current} {
				mcp.UseRevision(conn, revision)
				_, err := kv.Put(t.Context(), mcp.RevisionPath(conn, revision), map[string]any{"value": revision})
				if err != nil {
					t.Fatal(err)
				}
			}
			conn.Status.SetCondition(metav1.Condition{
				Type:               mcp.ConditionProbeHealthy,
				Status:             tc.healthy,
				Reason:             "Checked",
				ObservedGeneration: tc.observed,
			})
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(conn).Build()
			r := &MCPConnectionReconciler{
				Client:                 c,
				Bao:                    bao.Client(t),
				OpenBaoSecretMountPath: custodytest.Mount,
			}
			if err := r.Get(t.Context(), client.ObjectKeyFromObject(conn), conn); err != nil {
				t.Fatal(err)
			}
			if err := r.retireSuperseded(t.Context(), conn); err != nil {
				t.Fatal(err)
			}
			if stored := strings.Contains(bao.Dump(), previous); stored == tc.retired {
				t.Fatalf("previous credential stored = %v, want retired %v", stored, tc.retired)
			}
			if !strings.Contains(bao.Dump(), current) {
				t.Fatal("the credential in use was removed")
			}
			if left := len(custody.Superseded(conn)); (left == 0) != tc.retired {
				t.Fatalf("%d superseded revisions recorded, want retired %v", left, tc.retired)
			}
		})
	}
}

// TestReconcileExtAuthDeploymentAvailabilityAndRollout keeps a replica
// available during rollouts and keeps a restart someone requested.
func TestReconcileExtAuthDeploymentAvailabilityAndRollout(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &ExtAuthRuntimeReconciler{
		Client:                  c,
		ControllerImage:         "agentz:test",
		OpenBaoAddr:             "http://openbao.openbao.svc.cluster.local:8200",
		OpenBaoSecretMountPath:  "kv",
		OpenBaoK8sAuthMountPath: "kubernetes",
	}
	scope := extAuthScope{
		namespace: "org-a",
		labels: map[string]string{
			"app.kubernetes.io/name":       extAuthLabelName,
			"app.kubernetes.io/managed-by": "agentz-extauth-controller",
		},
	}
	if err := r.reconcileExtAuthDeployment(t.Context(), scope); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKey{Namespace: scope.namespace, Name: mcp.ExtAuthServiceName}
	dep := &appsv1.Deployment{}
	if err := c.Get(t.Context(), key, dep); err != nil {
		t.Fatal(err)
	}
	rolling := dep.Spec.Strategy.RollingUpdate
	if rolling == nil || rolling.MaxUnavailable.IntVal != 0 {
		t.Fatalf("strategy = %+v, want maxUnavailable 0", dep.Spec.Strategy)
	}

	const restartedAt = "2026-12-14T06:10:26Z"
	dep.Spec.Template.Annotations = map[string]string{"kubectl.kubernetes.io/restartedAt": restartedAt}
	if err := c.Update(t.Context(), dep); err != nil {
		t.Fatal(err)
	}
	if err := r.reconcileExtAuthDeployment(t.Context(), scope); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), key, dep); err != nil {
		t.Fatal(err)
	}
	got := dep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"]
	if got != restartedAt {
		t.Fatalf("restartedAt = %q, want %q", got, restartedAt)
	}
}
