package mcpconn

import (
	"testing"

	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type secretRefCase struct {
	path  string
	valid bool
}

// TestValidateSecretRef accepts only a revision of the connection's own
// credential path.
func TestValidateSecretRef(t *testing.T) {
	t.Parallel()
	cases := []secretRefCase{
		{
			path:  "org-a/mcp-connections/slack/4f9c2d1e-8b7a-4c3d-9e2f-1a2b3c4d5e6f",
			valid: true,
		},
		{path: "org-a/mcp-connections/slack"},
		{path: "org-a/mcp-connections/slack/latest"},
		{path: "org-a/mcp-connections/github/4f9c2d1e-8b7a-4c3d-9e2f-1a2b3c4d5e6f"},
		{path: "org-b/mcp-connections/slack/4f9c2d1e-8b7a-4c3d-9e2f-1a2b3c4d5e6f"},
	}
	for _, tc := range cases {
		ref := &agentzv1alpha1.MCPConnectionSecretRef{Path: tc.path, Key: "credentials"}
		errs := validateSecretRef("org-a", "slack", ref, field.NewPath("secretRef"))
		if valid := len(errs) == 0; valid != tc.valid {
			t.Fatalf("%s: valid = %v, want %v: %v", tc.path, valid, tc.valid, errs)
		}
	}
}

func TestValidateEndpointRequiresPublicHostAndSafeHeaders(t *testing.T) {
	t.Parallel()
	hosted := &Validator{}
	valid := agentzv1alpha1.MCPConnectionEndpoint{
		URL:     "https://mcp.example.com/mcp",
		Headers: map[string]string{"X-Team": "core"},
	}
	if errs := hosted.validateEndpoint(valid, field.NewPath("endpoint")); len(errs) > 0 {
		t.Fatalf("validateEndpoint(%+v) = %v", valid, errs)
	}
	rejected := []agentzv1alpha1.MCPConnectionEndpoint{
		{URL: "https://openbao.openbao.svc.cluster.local:8200"},
		{URL: "https://kubernetes.default.svc/mcp"},
		{URL: "https://10.43.26.20:8200/mcp"},
		{URL: "https://169.254.169.254/mcp"},
		{URL: "https://localhost/mcp"},
		{URL: "https://mcp.corp.internal/mcp"},
		{
			URL:     "https://mcp.example.com/mcp",
			Headers: map[string]string{"X-Test": "a\r\nInjected: b"},
		},
		{URL: "https://mcp.example.com/mcp", Headers: map[string]string{"X Test": "a"}},
	}
	for _, endpoint := range rejected {
		if errs := hosted.validateEndpoint(endpoint, field.NewPath("endpoint")); len(errs) == 0 {
			t.Errorf("validateEndpoint(%+v) unexpectedly succeeded", endpoint)
		}
	}
}

func TestValidateUpdateLetsStoredConnectionsDrainFinalizers(t *testing.T) {
	t.Parallel()
	stored := &agentzv1alpha1.MCPConnection{
		Spec: agentzv1alpha1.MCPConnectionSpec{
			Endpoint: agentzv1alpha1.MCPConnectionEndpoint{
				URL: "https://openbao.openbao.svc.cluster.local:8200",
			},
		},
	}
	updated := stored.DeepCopy()
	updated.Finalizers = nil
	if _, err := (&Validator{}).ValidateUpdate(t.Context(), stored, updated); err != nil {
		t.Fatalf("metadata-only update = %v, want nil", err)
	}
}

// TestCustomerClusterAdmitsPrivateServers keeps the cluster's own services out
// of reach of a connection that may name private hosts.
func TestCustomerClusterAdmitsPrivateServers(t *testing.T) {
	t.Parallel()
	worker := &Validator{
		destinations: networkpolicy.Destinations{
			Private:             true,
			ProtectedNamespaces: []string{"agentz-system", "openbao"},
		},
	}
	admitted := map[string]bool{
		"https://mcp.corp.internal/mcp":                       true,
		"https://10.20.0.8:8443/mcp":                          true,
		"https://tools.team.svc.cluster.local/mcp":            true,
		"https://mcp.example.com/mcp":                         true,
		"http://mcp.corp.internal/mcp":                        false,
		"https://tools.team.svc/mcp":                          false,
		"https://openbao.openbao.svc.cluster.local:8200":      false,
		"https://kubernetes.default.svc.cluster.local":        false,
		"https://runtime.agentz-system.svc.cluster.local/mcp": false,
		"https://169.254.169.254/mcp":                         false,
		"https://127.0.0.1/mcp":                               false,
	}
	for url, want := range admitted {
		errs := worker.validateEndpoint(agentzv1alpha1.MCPConnectionEndpoint{URL: url}, field.NewPath("endpoint"))
		if got := len(errs) == 0; got != want {
			t.Errorf("%s: admitted = %v, want %v: %v", url, got, want, errs)
		}
	}
}
