package mcp

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/accuknox/agentz/internal/oauth"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Configuration is the public part of an encrypted MCP credential: where the
// credential will be sent. The browser compares it with the form.
type Configuration struct {
	Name               string                                    `json:"name"`
	URL                string                                    `json:"url"`
	Headers            map[string]string                         `json:"headers,omitempty"`
	Timeout            string                                    `json:"timeout,omitempty"`
	InsecureSkipVerify bool                                      `json:"insecure_skip_verify,omitempty"`
	Location           *agentzv1alpha1.MCPConnectionAuthLocation `json:"location,omitempty"`
	// OAuth is set when a provider sign-in replaces the bearer token.
	OAuth *oauth.Settings `json:"oauth,omitempty"`
}

// Spec returns the connection c describes, without a credential.
func (c Configuration) Spec() (agentzv1alpha1.MCPConnectionSpec, error) {
	spec := agentzv1alpha1.MCPConnectionSpec{
		Endpoint: agentzv1alpha1.MCPConnectionEndpoint{
			URL:                c.URL,
			Headers:            c.Headers,
			InsecureSkipVerify: c.InsecureSkipVerify,
		},
		Auth: &agentzv1alpha1.MCPConnectionAuth{
			Bearer: &agentzv1alpha1.MCPConnectionBearerAuth{Location: c.Location},
		},
	}
	if c.OAuth != nil {
		spec.Auth = &agentzv1alpha1.MCPConnectionAuth{
			OAuth: &agentzv1alpha1.MCPConnectionOAuthAuth{
				Location:              c.Location,
				Issuer:                c.OAuth.Issuer,
				AuthorizationEndpoint: c.OAuth.AuthorizationEndpoint,
				TokenEndpoint:         c.OAuth.TokenEndpoint,
				RegistrationEndpoint:  c.OAuth.RegistrationEndpoint,
				Resource:              c.OAuth.Resource,
				Scopes:                c.OAuth.Scopes,
			},
		}
	}
	if c.Timeout != "" {
		timeout, err := time.ParseDuration(c.Timeout)
		if err != nil {
			return spec, fmt.Errorf("parse MCP timeout: %w", err)
		}
		spec.Endpoint.Timeout = &metav1.Duration{Duration: timeout}
	}
	return spec, nil
}

// BearerCredential is the encrypted part of a bearer credential.
type BearerCredential struct {
	Token string `json:"token"`
}

// supersededAnnotation lists replaced credential revisions that are still
// stored. The spec cannot hold them: clearing it would raise the generation
// that delegated routes are bound to.
const supersededAnnotation = "agentz.accuknox.com/superseded-credentials"

// ParseConfiguration strictly decodes a descriptor's configuration.
func ParseConfiguration(raw jsontext.Value) (Configuration, error) {
	var c Configuration
	if err := jsonv2.Unmarshal(raw, &c, jsonv2.RejectUnknownMembers(true)); err != nil {
		return c, fmt.Errorf("decode MCP credential configuration: %w", err)
	}
	if c.Name == "" || strings.Contains(c.Name, "/") || c.URL == "" {
		return c, errors.New("MCP credential configuration is incomplete")
	}
	return c, nil
}

// ParseBearerToken trims a token and checks that a request can carry it.
func ParseBearerToken(token string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" || !httpguts.ValidHeaderFieldValue(token) {
		return "", errors.New("token is empty or contains control characters")
	}
	return token, nil
}

// secretRef returns the field that holds the connection's credential reference,
// or nil when it needs no credential.
func secretRef(spec *agentzv1alpha1.MCPConnectionSpec) **agentzv1alpha1.MCPConnectionSecretRef {
	switch {
	case spec.Auth == nil:
		return nil
	case spec.Auth.Bearer != nil:
		return &spec.Auth.Bearer.SecretRef
	case spec.Auth.OAuth != nil:
		return &spec.Auth.OAuth.SecretRef
	}
	return nil
}

// NeedsCredential reports whether requests to the server are authenticated.
func NeedsCredential(spec *agentzv1alpha1.MCPConnectionSpec) bool { return secretRef(spec) != nil }

// HasCredential reports whether spec refers to a stored credential.
func HasCredential(spec *agentzv1alpha1.MCPConnectionSpec) bool {
	ref := secretRef(spec)
	return ref != nil && *ref != nil
}

// Revision returns the credential revision conn uses, or "" when it has none.
func Revision(conn *agentzv1alpha1.MCPConnection) string {
	ref := secretRef(&conn.Spec)
	if ref == nil || *ref == nil {
		return ""
	}
	revision, ok := strings.CutPrefix((*ref).Path, SecretPath(conn.Namespace, conn.Name)+"/")
	if !ok {
		return ""
	}
	return revision
}

// UseRevision switches conn to another stored credential. The previous one is
// superseded, and stays stored until the new one works.
func UseRevision(conn *agentzv1alpha1.MCPConnection, revision string) {
	ref := secretRef(&conn.Spec)
	previous := Revision(conn)
	if ref == nil || previous == revision {
		return
	}
	if previous != "" {
		if conn.Annotations == nil {
			conn.Annotations = map[string]string{}
		}
		conn.Annotations[supersededAnnotation] = strings.Join(append(SupersededRevisions(conn), previous), ",")
	}
	*ref = &agentzv1alpha1.MCPConnectionSecretRef{
		Path: RevisionPath(conn, revision),
		Key:  SecretRecordKey,
	}
}

// SupersededRevisions returns the replaced revisions that are still stored.
func SupersededRevisions(conn *agentzv1alpha1.MCPConnection) []string {
	return strings.FieldsFunc(conn.Annotations[supersededAnnotation], func(r rune) bool { return r == ',' })
}

// ForgetSuperseded records that no replaced revision is stored.
func ForgetSuperseded(conn *agentzv1alpha1.MCPConnection) {
	delete(conn.Annotations, supersededAnnotation)
}

// RevisionPath locates one credential revision of a connection.
func RevisionPath(conn *agentzv1alpha1.MCPConnection, revision string) string {
	return SecretPath(conn.Namespace, conn.Name) + "/" + revision
}
