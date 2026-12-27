package preflight

import (
	"testing"

	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func TestDelegationGatewayOwnership(t *testing.T) {
	r := runner{
		cfg: Config{
			ReleaseName:      "agentz",
			ReleaseNamespace: "agentz-system",
			Namespace:        "checks",
		},
	}
	var gateway gwv1.Gateway
	gateway.Name = "delegations"
	gateway.Namespace = "agentz-gateway-delegations"
	if r.ownsGateway(&gateway, nil) {
		t.Fatal("accepted an unowned gateway with the expected name")
	}
	gateway.Annotations = map[string]string{
		"meta.helm.sh/release-name":      "agentz",
		"meta.helm.sh/release-namespace": "agentz-system",
	}
	if !r.ownsGateway(&gateway, nil) {
		t.Fatal("rejected the release's own gateway")
	}
	gateway.Annotations["meta.helm.sh/release-namespace"] = "other"
	if r.ownsGateway(&gateway, nil) {
		t.Fatal("accepted a different release with the same name")
	}
}
