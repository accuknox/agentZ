package inferenceprovider

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestReservedNames keeps providers off the names of AgentZ's own Secrets
// and pools: a provider's credential Secret takes the provider's name.
func TestReservedNames(t *testing.T) {
	t.Parallel()
	for name, reserved := range map[string]bool{
		"agentz-immutable-skills-bucket":     true,
		agentzv1alpha1.InferencePoolProvider: true,
		"ip-0d5c7e3b":                        false,
		"openai":                             false,
	} {
		provider := &agentzv1alpha1.InferenceProvider{ObjectMeta: metav1.ObjectMeta{Name: name}}
		_, err := (&Validator{}).ValidateCreate(t.Context(), provider)
		if got := err != nil && strings.Contains(err.Error(), "metadata.name"); got != reserved {
			t.Errorf("%s: name rejected = %v, want %v (%v)", name, got, reserved, err)
		}
	}
}
