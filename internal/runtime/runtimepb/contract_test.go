package runtimepb

import "testing"

// TestEveryServiceHasALabel keeps service names out of what people read.
func TestEveryServiceHasALabel(t *testing.T) {
	for service := range Contracts() {
		if labels[service] == "" {
			t.Errorf("add a display name for %s to labels", service)
		}
	}
}
