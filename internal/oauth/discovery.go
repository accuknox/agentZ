package oauth

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// Settings are the public details of one authorization server. A user may
// supply any of them, and discovery fills in the rest.
type Settings struct {
	Issuer                string   `json:"issuer,omitempty"`
	AuthorizationEndpoint string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint         string   `json:"token_endpoint,omitempty"`
	RegistrationEndpoint  string   `json:"registration_endpoint,omitempty"`
	Resource              string   `json:"resource,omitempty"`
	Scopes                []string `json:"scopes,omitempty"`
}

// Server is a discovered authorization server.
type Server struct {
	Settings
	RevocationEndpoint string
	// AuthMethods lists how clients may authenticate. Empty means unknown.
	AuthMethods []string
	// IssuerInCallback means that every callback must name the issuer.
	IssuerInCallback bool
	// SupportedScopes holds every scope the server and resource advertise.
	SupportedScopes []string
}

// ErrNotDiscovered means a server does not publish usable OAuth metadata.
var ErrNotDiscovered = errors.New("the server does not publish usable OAuth metadata")

// Discover resolves the authorization server that protects endpoint. Values in
// known take precedence over discovered ones.
func Discover(ctx context.Context, client *http.Client, endpoint string, known Settings) (Server, error) {
	server := Server{Settings: known}
	target, err := url.Parse(endpoint)
	if err != nil {
		return server, fmt.Errorf("parse endpoint: %w", err)
	}
	given := []string{endpoint, known.Issuer, known.AuthorizationEndpoint, known.TokenEndpoint, known.RegistrationEndpoint, known.Resource}
	for _, value := range given {
		if value == "" {
			continue
		}
		if err := checkEndpoint(value); err != nil {
			return server, err
		}
	}

	resource, err := discoverResource(ctx, client, target)
	if err != nil {
		return server, err
	}
	server.Resource = cmp.Or(known.Resource, resource.Resource)
	server.SupportedScopes = slices.Clone(resource.ScopesSupported)
	if len(server.Scopes) == 0 {
		server.Scopes = resource.ScopesSupported
	}
	issuer := known.Issuer
	if issuer == "" && len(resource.AuthorizationServers) > 0 {
		issuer = resource.AuthorizationServers[0]
	}
	if issuer == "" {
		issuer = target.Scheme + "://" + target.Host + "/"
	}

	meta, err := discoverServer(ctx, client, issuer)
	complete := known.AuthorizationEndpoint != "" && known.TokenEndpoint != ""
	if err != nil && (!complete || !errors.Is(err, ErrNotDiscovered)) {
		return server, err
	}
	server.Issuer = cmp.Or(known.Issuer, meta.Issuer)
	server.AuthorizationEndpoint = cmp.Or(known.AuthorizationEndpoint, meta.AuthorizationEndpoint)
	server.TokenEndpoint = cmp.Or(known.TokenEndpoint, meta.TokenEndpoint)
	server.RegistrationEndpoint = cmp.Or(known.RegistrationEndpoint, meta.RegistrationEndpoint)
	server.RevocationEndpoint = meta.RevocationEndpoint
	server.AuthMethods = meta.TokenEndpointAuthMethodsSupported
	server.IssuerInCallback = meta.AuthorizationResponseIssParameterSupported
	for _, scope := range meta.ScopesSupported {
		if !slices.Contains(server.SupportedScopes, scope) {
			server.SupportedScopes = append(server.SupportedScopes, scope)
		}
	}
	for _, value := range []string{server.AuthorizationEndpoint, server.TokenEndpoint} {
		if err := checkEndpoint(value); err != nil {
			return server, fmt.Errorf("%w: %w", ErrNotDiscovered, err)
		}
	}
	return server, nil
}

// discoverResource reads RFC 9728 metadata. Servers are not required to have it.
func discoverResource(ctx context.Context, client *http.Client, target *url.URL) (oauthex.ProtectedResourceMetadata, error) {
	const wellKnown = "/.well-known/oauth-protected-resource"
	origin := target.Scheme + "://" + target.Host
	candidates := []string{origin + wellKnown}
	if path := strings.TrimRight(target.EscapedPath(), "/"); path != "" {
		candidates = []string{origin + wellKnown + path, origin + wellKnown}
	}
	var meta oauthex.ProtectedResourceMetadata
	for _, candidate := range candidates {
		found, err := getMetadata(ctx, client, candidate, &meta)
		if err != nil {
			return meta, err
		}
		if !found {
			continue
		}
		if !coversResource(meta.Resource, target) {
			return meta, fmt.Errorf("%w: its metadata describes another resource", ErrNotDiscovered)
		}
		for _, issuer := range meta.AuthorizationServers {
			if err := checkEndpoint(issuer); err != nil {
				return meta, fmt.Errorf("%w: %w", ErrNotDiscovered, err)
			}
		}
		return meta, nil
	}
	return oauthex.ProtectedResourceMetadata{}, nil
}

// coversResource reports whether resource names target or one of its parents.
func coversResource(resource string, target *url.URL) bool {
	parent, err := url.Parse(resource)
	if err != nil {
		return false
	}
	if !strings.EqualFold(parent.Host, target.Host) || parent.Scheme != target.Scheme {
		return false
	}
	return strings.HasPrefix(strings.TrimRight(target.Path, "/")+"/", strings.TrimRight(parent.Path, "/")+"/")
}

// discoverServer reads RFC 8414 or OpenID Connect metadata.
func discoverServer(ctx context.Context, client *http.Client, issuer string) (oauthex.AuthServerMeta, error) {
	var meta oauthex.AuthServerMeta
	base, err := url.Parse(issuer)
	if err != nil {
		return meta, fmt.Errorf("parse OAuth issuer: %w", err)
	}
	origin := base.Scheme + "://" + base.Host
	path := strings.TrimRight(base.EscapedPath(), "/")
	candidates := []string{
		origin + "/.well-known/oauth-authorization-server" + path,
		origin + "/.well-known/openid-configuration" + path,
	}
	if path != "" {
		candidates = append(candidates, origin+path+"/.well-known/openid-configuration")
	}
	for _, candidate := range candidates {
		found, err := getMetadata(ctx, client, candidate, &meta)
		if err != nil {
			return meta, err
		}
		if !found {
			continue
		}
		return meta, checkServer(meta, issuer)
	}
	return meta, ErrNotDiscovered
}

func checkServer(meta oauthex.AuthServerMeta, issuer string) error {
	if strings.TrimRight(meta.Issuer, "/") != strings.TrimRight(issuer, "/") {
		return fmt.Errorf("%w: its metadata names another issuer", ErrNotDiscovered)
	}
	supportsCode := len(meta.ResponseTypesSupported) == 0 || slices.Contains(meta.ResponseTypesSupported, "code")
	if !supportsCode {
		return fmt.Errorf("%w: it does not support authorization codes", ErrNotDiscovered)
	}
	supportsPKCE := len(meta.CodeChallengeMethodsSupported) == 0 || slices.Contains(meta.CodeChallengeMethodsSupported, "S256")
	if !supportsPKCE {
		return fmt.Errorf("%w: it does not support PKCE with S256", ErrNotDiscovered)
	}
	for _, endpoint := range []string{meta.RegistrationEndpoint, meta.RevocationEndpoint} {
		if endpoint == "" {
			continue
		}
		if err := checkEndpoint(endpoint); err != nil {
			return fmt.Errorf("%w: %w", ErrNotDiscovered, err)
		}
	}
	return nil
}

func getMetadata(ctx context.Context, client *http.Client, location string, out any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	answer, err := Do(client, req)
	if err != nil {
		return false, err
	}
	if answer.Status >= http.StatusInternalServerError && answer.Status != http.StatusBadGateway {
		return false, &ProviderError{Status: answer.Status}
	}
	if !answer.OK() {
		return false, nil
	}
	if err := json.Unmarshal(answer.Body, out); err != nil {
		return false, fmt.Errorf("%w: it is not valid JSON", ErrNotDiscovered)
	}
	return true, nil
}
