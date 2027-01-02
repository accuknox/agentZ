package inferencepool

import (
	"context"
	"errors"
	"testing"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	externalsecretsv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func workspacePool(t *testing.T, models ...string) (*Reconciler, *api.Workspace, *api.InferencePool) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, api.AddToScheme, agw.Install, externalsecretsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, "org")
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "workspace")
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: ns,
			Labels: map[string]string{
				api.WorkspaceNameLabel:        ns,
				api.TenantOrganizationIDLabel: org,
			},
		},
	}
	workspace := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: ns},
		Spec:       api.WorkspaceSpec{OrganizationID: "org", WorkspaceID: "workspace"},
	}
	workspace.Spec.SelectedOrganizationResources.InferenceProviders = []string{"codex"}
	text := []api.InferenceModelModality{api.InferenceModelModalityText}
	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Namespace: org, Name: "codex"},
		Spec:       api.InferenceProviderSpec{Kind: api.InferenceProviderKindOpenAICodex},
	}
	pool := &api.InferencePool{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "pool", UID: "pool-uid"},
	}
	for _, id := range models {
		provider.Spec.Models = append(provider.Spec.Models, api.InferenceModel{
			ID:         id,
			Modalities: api.InferenceModelModalities{Input: text, Output: text},
		})
		pool.Spec.Members = append(pool.Spec.Members, api.InferencePoolMember{
			Scope:    api.ResourceScopeOrganisation,
			Provider: provider.Name,
			Model:    id,
		})
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespace, workspace, provider, pool).WithStatusSubresource(pool).Build()
	return &Reconciler{Client: c, Scheme: scheme}, workspace, pool
}

// TestWorkspacePoolUsesOrganizationCodexAuth checks the service and identity used for a cross-namespace member.
func TestWorkspacePoolUsesOrganizationCodexAuth(t *testing.T) {
	t.Parallel()
	r, workspace, pool := workspacePool(t, "gpt-5")
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, workspace.Spec.OrganizationID)
	definition, issues, err := inference.ResolvePool(t.Context(), r.Client, pool)
	if err != nil || len(issues) != 0 {
		t.Fatalf("resolve pool: %v, issues: %v", err, issues)
	}

	if err := r.reconcileAuthPolicies(t.Context(), pool, definition); err != nil {
		t.Fatal(err)
	}
	policies := &agw.AgentgatewayPolicyList{}
	if err := r.List(t.Context(), policies, client.InNamespace(pool.Namespace)); err != nil {
		t.Fatal(err)
	}
	if len(policies.Items) != 1 {
		t.Fatalf("got %d workspace policies, want 1", len(policies.Items))
	}
	policy := policies.Items[0].Spec
	if len(policy.TargetRefs) != 1 || policy.Backend == nil || policy.Backend.ExtAuth == nil {
		t.Fatalf("expected one pool member with backend ext-auth, got %+v", policy)
	}
	target := policy.TargetRefs[0]
	if string(target.Name) != pool.Name || target.SectionName == nil || *target.SectionName != definition.Members[0].Section {
		t.Fatalf("wrong pool member target: %+v", target)
	}
	auth := policy.Backend.ExtAuth
	ref := auth.BackendRef
	if ref == nil {
		t.Fatal("missing ext-auth backend reference")
	}
	inOrg := ref.Namespace != nil && string(*ref.Namespace) == org
	if !inOrg || ref.Name != mcp.ExtAuthServiceName || ref.Port == nil || *ref.Port != mcp.ExtAuthPort {
		t.Errorf("expected organization ext-auth service in %q, got %+v", org, ref)
	}
	if auth.GRPC == nil {
		t.Fatal("missing gRPC auth context")
	}
	extensions := auth.GRPC.ContextExtensions
	scoped := extensions["agentz.namespace"] == org
	attributed := extensions["agentz.inference_provider"] == "codex" && extensions["agentz.inference_pool"] == pool.Name
	if !scoped || !attributed {
		t.Errorf("wrong provider or pool context: %v", extensions)
	}
}

// TestWorkspacePoolScopeChanges distinguishes a transient read failure from a revoked selection.
func TestWorkspacePoolScopeChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, ws, pool := workspacePool(t, "gpt-5", "gpt-5-mini", "gpt-5-nano")
	var lostRead error
	var namespaces, workspaces int
	r.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			switch obj.(type) {
			case *corev1.Namespace:
				namespaces++
			case *api.Workspace:
				workspaces++
				if lostRead != nil {
					return lostRead
				}
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	key := client.ObjectKeyFromObject(pool)
	reconcile := func() error {
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		return err
	}
	if err := reconcile(); err != nil {
		t.Fatal(err)
	}
	if namespaces != 1 || workspaces != 1 {
		t.Fatalf("three members required %d Namespace and %d Workspace reads, want one each", namespaces, workspaces)
	}
	backend := &agw.AgentgatewayBackend{}
	if err := r.Get(ctx, key, backend); err != nil {
		t.Fatal(err)
	}
	version := backend.ResourceVersion
	lostRead = context.DeadlineExceeded
	if err := reconcile(); !errors.Is(err, lostRead) {
		t.Fatalf("lost Workspace read: %v, want deadline exceeded", err)
	}
	if err := r.Get(ctx, key, backend); err != nil || backend.ResourceVersion != version {
		t.Fatalf("transient error changed backend: %v, version %s -> %s", err, version, backend.ResourceVersion)
	}
	lostRead = nil
	ws.Spec.SelectedOrganizationResources.InferenceProviders = nil
	if err := r.Update(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if err := reconcile(); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(ctx, key, backend); !apierrors.IsNotFound(err) {
		t.Fatalf("deselection: backend lookup = %v, want NotFound", err)
	}
	policies := &agw.AgentgatewayPolicyList{}
	if err := r.List(ctx, policies, client.InNamespace(pool.Namespace)); err != nil {
		t.Fatal(err)
	}
	if len(policies.Items) != 0 {
		t.Fatalf("%d pool auth policies survived deselection", len(policies.Items))
	}
}

func TestWorkspacePoolProjectsCurrentProviderRevision(t *testing.T) {
	ctx := t.Context()
	r, workspace, pool := workspacePool(t, "model")
	r.StoreName, r.RefreshInterval = "local", time.Minute
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, workspace.Spec.OrganizationID)
	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "private", Namespace: org, UID: "provider-uid"},
		Spec: api.InferenceProviderSpec{
			Kind:               api.InferenceProviderKindOpenAI,
			OpenAI:             &api.OpenAIProviderConfig{},
			CredentialRevision: "current",
		},
	}
	source, err := inference.RenderRuntime(provider, r.StoreName, r.RefreshInterval)
	if err != nil {
		t.Fatal(err)
	}
	source.ExternalSecret.UID = "source-uid"
	source.ExternalSecret.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(
		provider, api.SchemeGroupVersion.WithKind("InferenceProvider"),
	)}
	source.ExternalSecret.Spec.Data[0].RemoteRef.Key = "obsolete"
	if err := r.Create(ctx, source.ExternalSecret); err != nil {
		t.Fatal(err)
	}
	def := inference.PoolDefinition{
		Members: []inference.ResolvedPoolMember{{
			Ref: api.InferencePoolMember{
				Provider: provider.Name,
				Scope:    api.ResourceScopeOrganisation,
			},
			Provider: provider,
		}},
	}
	if err := r.reconcileCredentialProjections(ctx, pool, def); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKey{
		Namespace: pool.Namespace,
		Name:      inference.PoolProviderSecretName(pool.Name, provider.Name),
	}
	projection := &externalsecretsv1.ExternalSecret{}
	if err := r.Get(ctx, key, projection); err != nil {
		t.Fatal(err)
	}
	want := inference.CredentialPath(provider.Namespace, provider.Name, provider.Spec.Kind, "current")
	if !metav1.IsControlledBy(projection, pool) || projection.Spec.Data[0].RemoteRef.Key != want {
		t.Fatal("projection was not bound to the current organization provider revision")
	}
	provider.UID = "recreated-provider"
	if err := r.reconcileCredentialProjections(ctx, pool, def); err == nil {
		t.Fatal("accepted a credential source owned by the replaced provider")
	}
}
