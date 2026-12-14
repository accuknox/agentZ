package extauth

import (
	"slices"
	"testing"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/inference"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestPoolMemberDropsClientCredentials keeps the agent's placeholder
// credential away from a Pool member, whose backend auth injects the real one.
// A Chat Completions client's Bearer placeholder otherwise makes an Anthropic
// member authenticate with it instead of its API key.
func TestPoolMemberDropsClientCredentials(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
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
	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "anthropic"},
		Spec:       api.InferenceProviderSpec{Kind: api.InferenceProviderKindAnthropic},
	}
	pool := &api.InferencePool{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "pool"}}
	pool.Spec.Members = []api.InferencePoolMember{{
		Scope:    api.ResourceScopeWorkspace,
		Provider: "anthropic",
		Model:    "claude",
	}}
	sandbox := &api.Sandbox{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sandbox"}}
	sandbox.Spec.Inference.Models = []api.InferenceModelRef{{
		Scope:    api.ResourceScopeWorkspace,
		Provider: api.InferencePoolProvider,
		Model:    "pool",
	}}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespace, workspace, provider, pool, sandbox).Build()
	s := &Service{namespace: ns, kube: kube}
	check := &authv3.AttributeContext{
		Source: &authv3.AttributeContext_Peer{Address: &corev3.Address{
			Address: &corev3.Address_SocketAddress{
				SocketAddress: &corev3.SocketAddress{Address: "10.0.0.1"},
			},
		}},
		Request: &authv3.AttributeContext_Request{Http: &authv3.AttributeContext_HttpRequest{
			Headers: map[string]string{
				inference.SandboxHeader:          sandbox.Name,
				inference.SandboxNamespaceHeader: ns,
			},
		}},
	}
	attrs := requestAttrs{namespace: ns, provider: "anthropic", pool: "pool"}
	decision, _ := s.evaluateInference(t.Context(), check, attrs)
	ok := decision.response.GetOkResponse()
	if ok == nil {
		t.Fatalf("pool member denied: %s", decision.reason)
	}
	for _, header := range []string{"authorization", "x-api-key", "api-key", "x-goog-api-key"} {
		if !slices.Contains(ok.GetHeadersToRemove(), header) {
			t.Errorf("headers to remove = %v, want %q", ok.GetHeadersToRemove(), header)
		}
	}
}
