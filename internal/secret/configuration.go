package secret

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/oauth"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Configuration is the public part of an encrypted Agent secret.
type Configuration struct {
	Agent    string    `json:"agent"`
	AgentUID types.UID `json:"agent_uid"`
	Key      string    `json:"key"`
	Hosts    []string  `json:"hosts"`
	// OAuth is set when a provider sign-in supplies the value.
	OAuth *OAuthConfiguration `json:"oauth,omitempty"`
	// Login is set when the value is a website login.
	Login bool `json:"login,omitempty"`
}

// OAuthConfiguration describes the sign-in behind an OAuth secret.
type OAuthConfiguration struct {
	Provider string `json:"provider,omitempty"`
	// EndpointURL is the service whose authorization server is used.
	EndpointURL string `json:"endpoint_url"`
	oauth.Settings
}

// Spec returns the public settings kept in the cluster.
func (c OAuthConfiguration) Spec() *agentzv1alpha1.SecretOAuthSpec {
	return &agentzv1alpha1.SecretOAuthSpec{
		Provider:              c.Provider,
		Issuer:                c.Issuer,
		AuthorizationEndpoint: c.AuthorizationEndpoint,
		TokenEndpoint:         c.TokenEndpoint,
		RegistrationEndpoint:  c.RegistrationEndpoint,
		Resource:              c.Resource,
		Scopes:                c.Scopes,
	}
}

// ParseConfiguration strictly decodes a descriptor's configuration.
func ParseConfiguration(raw jsontext.Value) (Configuration, error) {
	var c Configuration
	if err := jsonv2.Unmarshal(raw, &c, jsonv2.RejectUnknownMembers(true)); err != nil {
		return c, fmt.Errorf("decode agent secret configuration: %w", err)
	}
	if c.Agent == "" || c.AgentUID == "" || c.Key == "" {
		return c, fmt.Errorf("agent secret configuration is incomplete")
	}
	return c, nil
}

// StaticCredential is the encrypted part of a static Agent secret.
type StaticCredential struct {
	Value string `json:"value"`
}

// LoginCredential is the encrypted part of a website login.
type LoginCredential struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Validate limits both parts to what one form field can hold. Its errors never
// repeat a value.
func (l LoginCredential) Validate() error {
	if strings.TrimSpace(l.Username) == "" || l.Password == "" {
		return errors.New("username and password are required")
	}
	if len(l.Username) > 1024 || len(l.Password) > 4096 || strings.ContainsAny(l.Username+l.Password, "\r\n\x00") {
		return errors.New("username and password must be single lines of at most 1024 and 4096 bytes")
	}
	return nil
}

// ObjectName is the only name a key can have on one Agent, which makes the
// API server reject a second secret with the same key.
func ObjectName(agentUID types.UID, key string) string {
	return "secret-" + uuid.NewSHA1(uuid.NameSpaceOID, []byte(string(agentUID)+"/"+strings.ToLower(key))).String()
}
