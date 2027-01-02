package secret

import (
	"testing"

	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestValidateRejectsPlatformEnvKeys(t *testing.T) {
	t.Parallel()
	secret := &agentzv1alpha1.Secret{
		Spec: agentzv1alpha1.SecretSpec{
			AgentRef: agentzv1alpha1.SecretAgentRef{Name: "agent"},
			Type:     agentzv1alpha1.SecretTypeStatic,
			Hosts:    []string{"api.example.com"},
		},
	}
	for _, key := range []string{"GITHUB_TOKEN", "OPENAI_API_KEY"} {
		secret.Spec.Key = key
		if err := Validate(secret, networkpolicy.Destinations{}); err != nil {
			t.Errorf("Validate(%s) = %v, want nil", key, err)
		}
	}
	reserved := []string{
		"PATH",
		"HOME",
		"HTTPS_PROXY",
		"https_proxy",
		"NO_PROXY",
		"HTTP_PROXY",
		"XDG_DATA_HOME",
		"OPENCODE_PASSWORD",
		"AGENTZ_GATEWAY_URL",
		"SSL_CERT_FILE",
	}
	for _, key := range reserved {
		secret.Spec.Key = key
		if err := Validate(secret, networkpolicy.Destinations{}); err == nil {
			t.Errorf("Validate(%s) = nil, want the key rejected", key)
		}
	}
}

func TestValidateUpdateLetsStoredSecretsDrainFinalizers(t *testing.T) {
	t.Parallel()
	stored := &agentzv1alpha1.Secret{
		Spec: agentzv1alpha1.SecretSpec{
			AgentRef: agentzv1alpha1.SecretAgentRef{Name: "agent"},
			Key:      "PATH",
			Type:     agentzv1alpha1.SecretTypeStatic,
		},
	}
	updated := stored.DeepCopy()
	updated.Finalizers = nil
	if _, err := (&Validator{}).ValidateUpdate(t.Context(), stored, updated); err != nil {
		t.Fatalf("metadata-only update = %v, want nil", err)
	}
}

func TestValidateAppliesSandboxHostRules(t *testing.T) {
	t.Parallel()
	secret := &agentzv1alpha1.Secret{
		Spec: agentzv1alpha1.SecretSpec{
			AgentRef: agentzv1alpha1.SecretAgentRef{Name: "agent"},
			Key:      "TOKEN",
			Type:     agentzv1alpha1.SecretTypeStatic,
		},
	}
	allowed := []string{"api.example.com", "*.example.com", "**.example.com", "203.0.113.7", "203.0.113.0/24"}
	for _, host := range allowed {
		secret.Spec.Hosts = []string{host}
		if err := Validate(secret, networkpolicy.Destinations{}); err != nil {
			t.Errorf("Validate(%s) = %v, want nil", host, err)
		}
	}
	rejected := []string{
		"0.0.0.0/0",
		"*.com",
		"**.co.uk",
		"localhost",
		"kubernetes.default.svc",
		"169.254.169.254",
		"127.0.0.1",
		"git.corp.internal",
		"10.0.0.0/8",
		"192.168.1.10",
		"0.0.0.0/1",
	}
	for _, host := range rejected {
		secret.Spec.Hosts = []string{host}
		if err := Validate(secret, networkpolicy.Destinations{}); err == nil {
			t.Errorf("Validate(%s) = nil, want the host rejected", host)
		}
	}
}

// TestValidateLoginRequiresExactHosts keeps a website login off wildcard hosts,
// networks and other ports.
func TestValidateLoginRequiresExactHosts(t *testing.T) {
	t.Parallel()
	secret := &agentzv1alpha1.Secret{
		Spec: agentzv1alpha1.SecretSpec{
			AgentRef: agentzv1alpha1.SecretAgentRef{Name: "agent"},
			Key:      "GITHUB",
			Type:     agentzv1alpha1.SecretTypeLogin,
		},
	}
	hosts := map[string]bool{
		"github.com":      true,
		"203.0.113.7":     true,
		"*.github.com":    false,
		"**.github.com":   false,
		"203.0.113.0/24":  false,
		"github.com:8443": false,
	}
	for host, valid := range hosts {
		secret.Spec.Hosts = []string{host}
		if err := Validate(secret, networkpolicy.Destinations{}); (err == nil) != valid {
			t.Errorf("Validate(%s) = %v, want valid %t", host, err, valid)
		}
	}
}
