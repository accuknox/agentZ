package extauth

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	baoapi "github.com/openbao/openbao/api/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/inference"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type nativeInferenceCase struct {
	name, owner, pool string
	scope             api.ResourceScope
}

type inferenceCalls struct {
	client.Client
	kube, bao atomic.Int64
}

func (c *inferenceCalls) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.kube.Add(1)
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *inferenceCalls) report(b *testing.B) {
	b.ReportMetric(float64(c.kube.Load())/float64(b.N), "k8s-calls/op")
	b.ReportMetric(float64(c.bao.Load())/float64(b.N), "openbao-calls/op")
}

func benchmarkInferenceService(b *testing.B, ns string, objects ...client.Object) (*Service, *inferenceCalls) {
	b.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		b.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		b.Fatal(err)
	}
	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "codex", Namespace: ns, UID: "original", Generation: 2},
		Spec:       api.InferenceProviderSpec{Kind: api.InferenceProviderKindOpenAICodex},
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider).WithObjects(objects...).Build()
	calls := &inferenceCalls{Client: kube}
	payload := fmt.Sprintf(
		`{"data":{"data":{"kind":%q,"accountId":"account","token":{"access_token":"valid","expiry":"2100-01-01T00:00:00Z"}},"metadata":{"version":1}}}`,
		provider.Spec.Kind,
	)
	httpClient := &http.Client{Transport: credentialTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "bao.invalid" || r.Method != http.MethodGet {
			return nil, fmt.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		calls.bao.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(payload)),
		}, nil
	})}
	bao, err := baoapi.NewClient(&baoapi.Config{Address: "http://bao.invalid", HttpClient: httpClient})
	if err != nil {
		b.Fatal(err)
	}
	return &Service{namespace: ns, kube: calls, kv: bao.KVv2("secrets"), http: httpClient}, calls
}

func BenchmarkNativeInferenceCheck(b *testing.B) {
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
	cases := []nativeInferenceCase{
		{name: "Workspace", owner: ns, scope: api.ResourceScopeWorkspace},
		{name: "Inherited", owner: org, scope: api.ResourceScopeOrganisation},
		{name: "Pool", owner: org, pool: "pool", scope: api.ResourceScopeOrganisation},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			model := api.InferenceModelRef{Scope: tc.scope, Provider: "codex", Model: "model"}
			sandbox := &api.Sandbox{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sandbox"}}
			objects := []client.Object{namespace, workspace, sandbox}
			if tc.pool != "" {
				pool := &api.InferencePool{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: tc.pool}}
				pool.Spec.Members = []api.InferencePoolMember{{
					Scope:    tc.scope,
					Provider: model.Provider,
					Model:    model.Model,
				}}
				objects = append(objects, pool)
				model = api.InferenceModelRef{
					Scope:    api.ResourceScopeWorkspace,
					Provider: api.InferencePoolProvider,
					Model:    tc.pool,
				}
			}
			sandbox.Spec.Inference.Models = []api.InferenceModelRef{model}
			s, calls := benchmarkInferenceService(b, tc.owner, objects...)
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
			attrs := requestAttrs{namespace: tc.owner, provider: "codex", pool: tc.pool}
			ctx := b.Context()
			for b.Loop() {
				decision, _ := s.evaluateInference(ctx, check, attrs)
				if len(decision.response.GetOkResponse().GetHeaders()) != 2 {
					b.Fatalf("inference failed: %s", decision.reason)
				}
			}
			calls.report(b)
		})
	}
}

func BenchmarkDelegationCheck(b *testing.B) {
	for _, size := range []int{64 << 10, 2 << 20} {
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			s, calls := benchmarkInferenceService(b, "owner")
			server := &delegationServer{Service: s}
			const prefix = `{"model":"model","stream":true,"store":false,"input":[{"role":"user","content":"`
			const suffix = `"}]}`
			body := prefix + strings.Repeat("x", size-len(prefix)-len(suffix)) + suffix
			check := &authv3.CheckRequest{Attributes: &authv3.AttributeContext{
				ContextExtensions: map[string]string{
					"agentz.operation":  "inference",
					"agentz.namespace":  s.namespace,
					"agentz.name":       "codex",
					"agentz.uid":        "original",
					"agentz.generation": "2",
					"agentz.target":     "model",
					"agentz.model":      "upstream",
				},
				Request: &authv3.AttributeContext_Request{Http: &authv3.AttributeContext_HttpRequest{
					Method: http.MethodPost,
					Path:   "/v1/responses",
					Headers: map[string]string{
						"content-type":                  "application/json",
						inference.DelegatedTargetHeader: "model",
					},
					Body: body,
				}},
			}}
			ctx := b.Context()
			for b.Loop() {
				response, err := server.Check(ctx, check)
				if err != nil || len(response.GetOkResponse().GetHeaders()) != 2 {
					b.Fatalf("delegation failed: %v, %v", response.GetStatus(), err)
				}
			}
			calls.report(b)
		})
	}
}
