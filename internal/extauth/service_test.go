package extauth

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/inference"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// AgentGateway abandons an ext_authz call after two seconds and answers the
// client with a non-retryable 403.
const agentGatewayExtAuthTimeout = 2 * time.Second

// TestCheckAnswersRetryablyWhileKubernetesIsUnresponsive decides before
// AgentGateway gives up, so a slow dependency surfaces as a retryable 503.
func TestCheckAnswersRetryablyWhileKubernetesIsUnresponsive(t *testing.T) {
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
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(sandbox).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*corev1.Namespace); ok {
					<-ctx.Done()
					return ctx.Err()
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).
		Build()
	service := &Service{namespace: "workspace", kube: kube}
	source := &authv3.AttributeContext_Peer{
		Address: &corev3.Address{
			Address: &corev3.Address_SocketAddress{
				SocketAddress: &corev3.SocketAddress{Address: "10.0.0.1"},
			},
		},
	}
	requests := map[string]*authv3.AttributeContext{
		"guardrail admission": {
			ContextExtensions: map[string]string{
				"agentz.guardrail_namespace": "workspace",
				"agentz.guardrail_sandbox":   "codex",
				"agentz.guardrail_revision":  "revision",
			},
		},
		"inference target": {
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
	}
	for name, attributes := range requests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), agentGatewayExtAuthTimeout)
				defer cancel()
				response, err := service.Check(ctx, &authv3.CheckRequest{Attributes: attributes})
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

func TestProbeDialsOnlyPublicAddresses(t *testing.T) {
	t.Parallel()
	addresses := map[string]bool{
		"203.0.113.7:443":    true,
		"[2001:db8::1]:443":  true,
		"10.43.0.12:8200":    false,
		"169.254.169.254:80": false,
		"127.0.0.1:443":      false,
		"[::1]:443":          false,
	}
	for address, public := range addresses {
		if err := dialPublicOnly("tcp", address, nil); (err == nil) != public {
			t.Errorf("dialPublicOnly(%s) = %v, want public %v", address, err, public)
		}
	}
}
