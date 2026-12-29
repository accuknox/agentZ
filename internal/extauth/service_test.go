package extauth

import (
	"context"
	"net/http"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	baoapi "github.com/openbao/openbao/api/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// AgentGateway abandons an ext_authz call after two seconds and answers the
// client with a non-retryable 403.
const agentGatewayExtAuthTimeout = 2 * time.Second

type slowCheckCase struct {
	server     authv3.AuthorizationServer
	attributes *authv3.AttributeContext
}

// TestCheckAnswersRetryablyWhileDependencyIsUnresponsive decides before
// AgentGateway gives up, so a slow dependency surfaces as a retryable 503.
func TestCheckAnswersRetryablyWhileDependencyIsUnresponsive(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "codex", Namespace: "workspace"},
		Spec: agentzv1alpha1.SandboxSpec{
			Inference: agentzv1alpha1.SandboxInference{
				Models: []agentzv1alpha1.InferenceModelRef{{
					Scope:    agentzv1alpha1.ResourceScopeOrganisation,
					Provider: "subscription",
					Model:    "gpt",
				}},
			},
		},
	}
	connection := &agentzv1alpha1.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "tools",
			Namespace:  "workspace",
			UID:        "original",
			Generation: 2,
		},
		Spec: agentzv1alpha1.MCPConnectionSpec{
			Auth: &agentzv1alpha1.MCPConnectionAuth{
				Bearer: &agentzv1alpha1.MCPConnectionBearerAuth{
					SecretRef: &agentzv1alpha1.MCPConnectionSecretRef{Path: "tools", Key: "credentials"},
				},
			},
		},
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(sandbox, connection).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				switch obj.(type) {
				case *corev1.Namespace, *agentzv1alpha1.InferenceProvider:
					<-ctx.Done()
					return ctx.Err()
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).
		Build()
	bao, err := baoapi.NewClient(&baoapi.Config{
		Address: "http://bao.invalid",
		HttpClient: &http.Client{
			Transport: credentialTransport(func(r *http.Request) (*http.Response, error) {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{namespace: "workspace", kube: kube, kv: bao.KVv2("secrets")}
	delegation := &delegationServer{Service: service}
	source := &authv3.AttributeContext_Peer{
		Address: &corev3.Address{
			Address: &corev3.Address_SocketAddress{
				SocketAddress: &corev3.SocketAddress{Address: "10.0.0.1"},
			},
		},
	}
	cases := map[string]slowCheckCase{
		"guardrail admission": {
			server: service,
			attributes: &authv3.AttributeContext{
				ContextExtensions: map[string]string{
					"agentz.guardrail_namespace": "workspace",
					"agentz.guardrail_sandbox":   "codex",
					"agentz.guardrail_revision":  "revision",
				},
			},
		},
		"inference target": {
			server: service,
			attributes: &authv3.AttributeContext{
				Source: source,
				ContextExtensions: map[string]string{
					contextNamespaceKey: "organisation",
					contextProviderKey:  "subscription",
				},
				Request: &authv3.AttributeContext_Request{
					Http: &authv3.AttributeContext_HttpRequest{
						Headers: map[string]string{
							inference.SandboxHeader:          "codex",
							inference.SandboxNamespaceHeader: "workspace",
						},
					},
				},
			},
		},
		"delegated inference with slow Kubernetes": {
			server: delegation,
			attributes: &authv3.AttributeContext{
				ContextExtensions: map[string]string{
					"agentz.operation": "inference",
					"agentz.namespace": "workspace",
					"agentz.name":      "subscription",
					"agentz.target":    "model",
				},
				Request: &authv3.AttributeContext_Request{
					Http: &authv3.AttributeContext_HttpRequest{
						Method:  http.MethodPost,
						Path:    "/v1/chat/completions",
						Headers: map[string]string{inference.DelegatedTargetHeader: "model"},
					},
				},
			},
		},
		"delegated MCP with slow OpenBao": {
			server: delegation,
			attributes: &authv3.AttributeContext{
				ContextExtensions: map[string]string{
					"agentz.operation":  "mcp",
					"agentz.namespace":  "workspace",
					"agentz.name":       "tools",
					"agentz.uid":        "original",
					"agentz.generation": "2",
				},
				Request: &authv3.AttributeContext_Request{Http: &authv3.AttributeContext_HttpRequest{}},
			},
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), agentGatewayExtAuthTimeout)
				defer cancel()
				response, err := test.server.Check(ctx, &authv3.CheckRequest{Attributes: test.attributes})
				if err != nil {
					t.Fatal(err)
				}
				if ctx.Err() != nil {
					t.Fatal("ext auth answered after AgentGateway gave up")
				}
				got := response.GetDeniedResponse().GetStatus().GetCode()
				if got != typev3.StatusCode_ServiceUnavailable {
					t.Fatalf("denied status = %v, want retryable %v", got, typev3.StatusCode_ServiceUnavailable)
				}
			})
		})
	}
}

type dialCase struct {
	host, address    string
	hosted, customer bool
}

// TestDiscoveryStaysOutOfTheCluster resolves tenant hosts to addresses this pod
// could otherwise reach, because its policy admits OpenBao and the API server.
func TestDiscoveryStaysOutOfTheCluster(t *testing.T) {
	t.Parallel()
	hosted := &Service{}
	customer := &Service{
		destinations: networkpolicy.Destinations{
			Private:        true,
			ProtectedAddrs: []netip.Addr{netip.MustParseAddr("10.43.0.1")},
		},
	}
	const private = "mcp.corp.internal"
	cases := []dialCase{
		{
			host:     "mcp.example.com",
			address:  "203.0.113.7:443",
			hosted:   true,
			customer: true,
		},
		{
			host:     "mcp.example.com",
			address:  "[2001:db8::1]:443",
			hosted:   true,
			customer: true,
		},
		{host: private, address: "10.20.0.8:443", customer: true},
		{host: "tools.team.svc.cluster.local", address: "10.43.9.9:443", customer: true},
		{host: private, address: "10.43.0.12:8200"},
		{host: private, address: "10.43.0.1:443"},
		{host: private, address: "169.254.169.254:80"},
		{host: private, address: "127.0.0.1:443"},
		{host: private, address: "[::1]:443"},
	}
	for _, tc := range cases {
		err := hosted.dialer(tc.host).Control("tcp", tc.address, nil)
		if (err == nil) != tc.hosted {
			t.Errorf("Hosted dial %s at %s = %v, want allowed %v", tc.host, tc.address, err, tc.hosted)
		}
		err = customer.dialer(tc.host).Control("tcp", tc.address, nil)
		if (err == nil) != tc.customer {
			t.Errorf("customer dial %s at %s = %v, want allowed %v", tc.host, tc.address, err, tc.customer)
		}
	}
}
