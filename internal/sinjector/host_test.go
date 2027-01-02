package sinjector

import (
	"testing"

	"github.com/accuknox/agentz/internal/networkpolicy"
)

// TestSecretHostsReachTheProxy admits private hosts on a customer cluster, but
// not Services, whose requests never pass through the proxy that adds the secret.
func TestSecretHostsReachTheProxy(t *testing.T) {
	t.Parallel()
	hosts := map[string][2]bool{ // Hosted, customer cluster
		"api.example.com":            {true, true},
		"llm.corp.example":           {false, true},
		"10.20.0.5":                  {false, true},
		"10.20.0.0/16":               {false, true},
		"api.team.svc.cluster.local": {false, false},
		"0.0.0.0/0":                  {false, false},
	}
	for host, want := range hosts {
		for i, allowed := range []networkpolicy.Destinations{{}, {Private: true}} {
			if _, err := ParseSecretHosts([]string{host}, allowed); (err == nil) != want[i] {
				t.Errorf("ParseSecretHosts(%q, private %v) = %v, want admitted %v", host, allowed.Private, err, want[i])
			}
		}
	}
}
