package guardrails

import (
	"testing"

	"github.com/accuknox/agentz/internal/networkpolicy"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestWebhookEndpointMustBePublic(t *testing.T) {
	t.Parallel()
	spec := api.GuardrailConnectionSpec{
		DisplayName: "Detector",
		Provider:    "Webhook",
		Endpoint:    "https://detector.example.com/",
	}
	if err := ValidateConnection(spec, networkpolicy.Destinations{}); err != nil {
		t.Fatalf("public webhook = %v, want nil", err)
	}
	endpoints := []string{"http://169.254.169.254/", "https://kubernetes.default.svc", "https://kubernetes.default"}
	for _, endpoint := range endpoints {
		spec.Endpoint = endpoint
		if err := ValidateConnection(spec, networkpolicy.Destinations{}); err == nil {
			t.Errorf("ValidateConnection(%s) unexpectedly succeeded", endpoint)
		}
	}
}

func TestCustomerClusterAllowsPrivateWebhook(t *testing.T) {
	t.Parallel()
	customer := networkpolicy.Destinations{
		Private:             true,
		ProtectedNamespaces: []string{"openbao"},
	}
	endpoints := map[string]bool{
		"http://detector.policy.svc.cluster.local:8080": true,
		"https://detector.corp.internal":                true,
		"http://10.20.0.8:8080":                         true,
		"https://detector.example.com":                  true,
		"http://detector.example.com":                   false,
		"http://openbao.openbao.svc.cluster.local:8200": false,
		"https://kubernetes.default.svc.cluster.local":  false,
		"http://169.254.169.254":                        false,
		"http://10.20.0.8:99999":                        false,
		"http://user:pass@10.20.0.8":                    false,
	}
	for endpoint, want := range endpoints {
		spec := api.GuardrailConnectionSpec{
			DisplayName: "Detector",
			Provider:    "Webhook",
			Endpoint:    endpoint,
		}
		if err := ValidateConnection(spec, customer); (err == nil) != want {
			t.Errorf("ValidateConnection(%s) = %v, want accepted %v", endpoint, err, want)
		}
	}
}
