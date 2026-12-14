package guardrails

import (
	"testing"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestWebhookEndpointMustBePublic(t *testing.T) {
	t.Parallel()
	spec := api.GuardrailConnectionSpec{
		DisplayName: "Detector",
		Provider:    "Webhook",
		Endpoint:    "https://detector.example.com/",
	}
	if err := ValidateConnection(spec); err != nil {
		t.Fatalf("public webhook = %v, want nil", err)
	}
	endpoints := []string{"http://169.254.169.254/", "https://kubernetes.default.svc", "https://kubernetes.default"}
	for _, endpoint := range endpoints {
		spec.Endpoint = endpoint
		if err := ValidateConnection(spec); err == nil {
			t.Errorf("ValidateConnection(%s) unexpectedly succeeded", endpoint)
		}
	}
}
