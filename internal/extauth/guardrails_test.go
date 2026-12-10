package extauth

import (
	"testing"

	authv3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	"google.golang.org/grpc/codes"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/inference"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type admissionCase struct {
	name, contentType, body string
	upload                  bool
	want                    codes.Code
}

func TestSandboxAdmissionChecksFormModels(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, agentzv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	sandbox := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Name: "debug", Namespace: "workspace"},
	}
	organization := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, "organization")
	workspace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "workspace", Labels: map[string]string{
		agentzv1alpha1.WorkspaceNameLabel:        "workspace",
		agentzv1alpha1.TenantOrganizationIDLabel: organization,
	}}}
	identity := &agentzv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "workspace"},
		Spec:       agentzv1alpha1.WorkspaceSpec{OrganizationID: "organization"},
	}
	tenant := &agentzv1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: organization}}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(sandbox, workspace, identity, tenant).Build()
	bundle, err := guardrails.Resolve(t.Context(), kube, "workspace", sandbox.Spec.Guardrails)
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{namespace: "workspace", kube: kube}

	const form = "multipart/form-data; boundary=b"
	model := "--b\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\na\r\n"
	file := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.wav\"\r\n\r\nRIFF�\r\n"
	other := "--b\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nforbidden\r\n"
	cases := []admissionCase{
		{
			name:        "allowed model",
			contentType: form,
			body:        model + file + "--b--\r\n",
			upload:      true,
			want:        codes.OK,
		},
		{
			name:        "other model",
			contentType: form,
			body:        file + other + "--b--\r\n",
			upload:      true,
			want:        codes.PermissionDenied,
		},
		{
			name:        "duplicate model",
			contentType: form,
			body:        model + file + other + "--b--\r\n",
			upload:      true,
			want:        codes.InvalidArgument,
		},
		{
			name:        "truncated",
			contentType: form,
			body:        model + file,
			upload:      true,
			want:        codes.InvalidArgument,
		},
		{name: "empty", contentType: form, upload: true, want: codes.InvalidArgument},
		{
			name:        "JSON left to the allowlist",
			contentType: "application/json",
			body:        `{"model":"forbidden"}`,
			upload:      true,
			want:        codes.OK,
		},
		{name: "not an upload", contentType: form, want: codes.OK},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			extensions := map[string]string{
				"agentz.guardrail_namespace": "workspace",
				"agentz.guardrail_sandbox":   "debug",
				"agentz.guardrail_revision":  bundle.Revision,
			}
			if test.upload {
				extensions[inference.FormModelsExtension] = `["z","a"]`
			}
			response, err := service.Check(t.Context(), &authv3.CheckRequest{
				Attributes: &authv3.AttributeContext{
					ContextExtensions: extensions,
					Request: &authv3.AttributeContext_Request{
						Http: &authv3.AttributeContext_HttpRequest{
							Method:  "POST",
							Path:    "/agents/workspace/billy/sandboxes/debug/providers/openai/v1/audio/transcriptions",
							Headers: map[string]string{"content-type": test.contentType},
							Body:    test.body,
						},
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := codes.Code(response.GetStatus().GetCode()); got != test.want {
				t.Fatalf("status %v, want %v", response.GetStatus(), test.want)
			}
		})
	}
}
