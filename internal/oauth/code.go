package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// ErrClientRequired means the server does not register clients by itself, so
// the person must supply a client ID and secret.
var ErrClientRequired = errors.New("this OAuth server requires a client ID and client secret")

// CodeProvider signs in with the authorization code flow and PKCE.
type CodeProvider struct{ HTTP *http.Client }

// Start registers a client unless the flow already names one.
func (p CodeProvider) Start(ctx context.Context, flow *Flow) error {
	server := flow.Server
	scopes := slices.Clone(server.Scopes)
	const offline = "offline_access"
	missingOffline := slices.Contains(server.SupportedScopes, offline) && !slices.Contains(scopes, offline)
	if len(scopes) == 0 || missingOffline {
		scopes = append(scopes, offline)
	}
	registered := ""
	if flow.Client.ClientID == "" {
		var err error
		if registered, err = p.register(ctx, flow, scopes); err != nil {
			return err
		}
	}
	flow.Client.AuthMethod = clientAuthMethod(registered, flow.Client.ClientSecret, server.AuthMethods)
	if server.RevocationEndpoint != "" {
		flow.Client.Revocation = map[string]any{"endpoint": server.RevocationEndpoint}
	}

	flow.Verifier = oauth2.GenerateVerifier()
	cfg := oauth2.Config{
		ClientID:    flow.Client.ClientID,
		RedirectURL: flow.RedirectURL,
		Scopes:      scopes,
		Endpoint:    oauth2.Endpoint{AuthURL: server.AuthorizationEndpoint},
	}
	options := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(flow.Verifier)}
	if server.Resource != "" {
		options = append(options, oauth2.SetAuthURLParam("resource", server.Resource))
	}
	authorize, err := url.Parse(server.AuthorizationEndpoint)
	if err != nil {
		return fmt.Errorf("parse authorization endpoint: %w", err)
	}
	// Without these, the provider issues no refresh token.
	switch strings.ToLower(authorize.Hostname()) {
	case "accounts.google.com":
		options = append(options, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent"))
	case "www.dropbox.com", "dropbox.com":
		options = append(options, oauth2.SetAuthURLParam("token_access_type", "offline"))
	default:
		if slices.Contains(scopes, offline) {
			options = append(options, oauth2.SetAuthURLParam("prompt", "consent"))
		}
	}
	flow.Challenge.URL = cfg.AuthCodeURL(flow.Challenge.State, options...)
	return nil
}

type registeredClient struct {
	ID     string `json:"client_id"`
	Secret string `json:"client_secret"`
	Method string `json:"token_endpoint_auth_method"`
}

func (p CodeProvider) register(ctx context.Context, flow *Flow, scopes []string) (string, error) {
	if flow.Server.RegistrationEndpoint == "" {
		return "", ErrClientRequired
	}
	redirect, err := url.Parse(flow.RedirectURL)
	if err != nil {
		return "", fmt.Errorf("parse redirect URL: %w", err)
	}
	body, err := json.Marshal(oauthex.ClientRegistrationMetadata{
		ClientName:              "AgentZ OAuth Client",
		ClientURI:               redirect.Scheme + "://" + redirect.Host + "/",
		RedirectURIs:            []string{flow.RedirectURL},
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: authPost,
		Scope:                   strings.Join(scopes, " "),
	})
	if err != nil {
		return "", fmt.Errorf("encode client registration: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, flow.Server.RegistrationEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build client registration: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	answer, err := Do(p.HTTP, req)
	if err != nil {
		return "", fmt.Errorf("register oauth client: %w", err)
	}
	if !answer.OK() {
		return "", fmt.Errorf("%w: %w", ErrClientRequired, answer.Failure())
	}
	var client registeredClient
	var registration map[string]any
	decoded := json.Unmarshal(answer.Body, &client) == nil && json.Unmarshal(answer.Body, &registration) == nil
	if !decoded || client.ID == "" {
		return "", errors.New("register oauth client: the server returned no client ID")
	}
	flow.Client.ClientID, flow.Client.ClientSecret = client.ID, client.Secret
	flow.Client.Registration = registration
	return client.Method, nil
}

// Exchange returns a Record with the provider's tokens.
func (p CodeProvider) Exchange(ctx context.Context, flow Flow, code string) (any, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {flow.Verifier},
		"redirect_uri":  {flow.RedirectURL},
	}
	if flow.Server.Resource != "" {
		form.Set("resource", flow.Server.Resource)
	}
	token, scopes, err := requestToken(ctx, p.HTTP, flow.Server.TokenEndpoint, form, flow.Client)
	if err != nil {
		return nil, fmt.Errorf("exchange authorization code: %w", err)
	}
	record := flow.Client
	record.Token, record.Scopes, record.UpdatedAt = token, scopes, time.Now().UTC()
	return record, nil
}

// Revoke implements Provider.
func (p CodeProvider) Revoke(ctx context.Context, grant json.RawMessage) error {
	var record Record
	if err := json.Unmarshal(grant, &record); err != nil {
		return errors.New("decode oauth grant")
	}
	return Revoke(ctx, p.HTTP, record)
}

// checkIssuer implements RFC 9207, which detects a callback meant for another
// authorization server.
func (s Server) checkIssuer(issuer string) error {
	if issuer == "" && !s.IssuerInCallback || s.Issuer == "" {
		return nil
	}
	if strings.TrimRight(issuer, "/") != strings.TrimRight(s.Issuer, "/") {
		return fmt.Errorf("%w: another authorization server answered", ErrFlowForeign)
	}
	return nil
}
