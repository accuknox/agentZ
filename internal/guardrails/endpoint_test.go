package guardrails

import (
	"testing"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestWebhookEndpointMustBePublic(t *testing.T) {
	t.Parallel()
	spec := api.GuardrailConnectionSpec{DisplayName: "Detector", Provider: "Webhook", Endpoint: "https://detector.example.com/"}
	if err := ValidateConnection(spec); err != nil {
		t.Fatalf("public webhook = %v, want nil", err)
	}
	for _, endpoint := range []string{
		"http://169.254.169.254/", "https://kubernetes.default.svc", "http://openbao.openbao.svc.cluster.local:8200",
		"http://localhost:8080", "http://[fe80::1]/", "http://10.0.0.9:8080/", "http://10.43.0.1/", "http://172.18.0.2/",
		"https://kubernetes.default", "http://metadata.google.internal/", "http://168.63.129.16/",
	} {
		spec.Endpoint = endpoint
		if err := ValidateConnection(spec); err == nil {
			t.Errorf("ValidateConnection(%s) unexpectedly succeeded", endpoint)
		}
	}
}
