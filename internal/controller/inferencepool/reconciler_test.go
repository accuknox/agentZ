package inferencepool

import (
	"testing"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestWorkspacePoolUsesOrganizationCodexAuth(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, api.AddToScheme, agw.Install} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, "org")
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "workspace")
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: ns,
		Labels: map[string]string{
			api.WorkspaceNameLabel:        ns,
			api.TenantOrganizationIDLabel: org,
		},
	}}
	workspace := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: ns},
		Spec:       api.WorkspaceSpec{OrganizationID: "org", WorkspaceID: "workspace"},
	}
	workspace.Spec.SelectedOrganizationResources.InferenceProviders = []string{"codex"}
	text := []api.InferenceModelModality{api.InferenceModelModalityText}
	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Namespace: org, Name: "codex"},
		Spec: api.InferenceProviderSpec{
			Kind: api.InferenceProviderKindOpenAICodex,
			Models: []api.InferenceModel{{
				ID:         "gpt-5",
				Modalities: api.InferenceModelModalities{Input: text, Output: text},
			}},
		},
	}
	pool := &api.InferencePool{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "pool", UID: "pool-uid"}}
	pool.Spec.Members = []api.InferencePoolMember{{
		Scope:    api.ResourceScopeOrganisation,
		Provider: provider.Name,
		Model:    "gpt-5",
	}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespace, workspace, provider, pool).Build()
	definition, issues, err := inference.ResolvePool(t.Context(), c, pool)
	if err != nil || len(issues) != 0 {
		t.Fatalf("resolve pool: %v, issues: %v", err, issues)
	}
	r := &Reconciler{Client: c, Scheme: scheme}
	if err := r.reconcileAuthPolicies(t.Context(), pool, definition); err != nil {
		t.Fatal(err)
	}
	policies := &agw.AgentgatewayPolicyList{}
	if err := c.List(t.Context(), policies, client.InNamespace(ns)); err != nil {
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
	if ref == nil || ref.Namespace == nil || string(*ref.Namespace) != org ||
		ref.Name != mcp.ExtAuthServiceName || ref.Port == nil || *ref.Port != mcp.ExtAuthPort {
		t.Errorf("expected organization ext-auth service in %q, got %+v", org, ref)
	}
	if auth.GRPC == nil {
		t.Fatal("missing gRPC auth context")
	}
	extensions := auth.GRPC.ContextExtensions
	if extensions["agentz.namespace"] != org ||
		extensions["agentz.inference_provider"] != provider.Name || extensions["agentz.inference_pool"] != pool.Name {
		t.Errorf("wrong provider or pool context: %v", extensions)
	}
}
