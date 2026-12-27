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
	"time"

	"golang.org/x/oauth2"
)

// refreshGrace is the safety window before expiry where tokens are refreshed.
const refreshGrace = time.Minute

const (
	authBasic = "client_secret_basic"
	authPost  = "client_secret_post"
	authNone  = "none"
)

// AuthConfig describes the non-sensitive OAuth metadata needed for refresh.
type AuthConfig struct {
	TokenEndpoint string
	Resource      string
	Scopes        []string
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

// TokenUsable reports whether one access token is still safe to inject.
func TokenUsable(token *oauth2.Token, now time.Time) bool {
	return validAt(token, now.Add(refreshGrace))
}

func validAt(token *oauth2.Token, at time.Time) bool {
	return token != nil && strings.TrimSpace(token.AccessToken) != "" && (token.Expiry.IsZero() || token.Expiry.After(at))
}

// Refresh exchanges one refresh token for a fresh access token. A provider
// that does not issue a new refresh token keeps accepting the current one.
func Refresh(ctx context.Context, client *http.Client, cfg AuthConfig, record Record) (*oauth2.Token, []string, error) {
	if record.Token == nil || strings.TrimSpace(record.Token.RefreshToken) == "" {
		return nil, nil, errNoRefreshToken
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {record.Token.RefreshToken},
	}
	scopes := cfg.Scopes
	if len(record.Scopes) > 0 {
		scopes = record.Scopes
	}
	if len(scopes) > 0 {
		form.Set("scope", strings.Join(scopes, " "))
	}
	if cfg.Resource != "" {
		form.Set("resource", cfg.Resource)
	}
	token, granted, err := requestToken(ctx, client, cfg.TokenEndpoint, form, record)
	if err != nil {
		return nil, nil, fmt.Errorf("refresh oauth token: %w", err)
	}
	token.RefreshToken = cmp.Or(token.RefreshToken, record.Token.RefreshToken)
	return token, granted, nil
}

func requestToken(ctx context.Context, client *http.Client, endpoint string, form url.Values, record Record) (*oauth2.Token, []string, error) {
	answer, err := postForm(ctx, client, endpoint, form, record)
	if err != nil {
		return nil, nil, err
	}
	if !answer.OK() {
		return nil, nil, answer.Failure()
	}
	var body tokenResponse
	if err := json.Unmarshal(answer.Body, &body); err != nil {
		// The decoder's error can quote the body, which may hold a token.
		return nil, nil, fmt.Errorf("%w: token response is not valid JSON", ErrOutcomeUnknown)
	}
	if strings.TrimSpace(body.AccessToken) == "" {
		// Some providers report errors with a successful status.
		return nil, nil, answer.Failure()
	}
	token := &oauth2.Token{
		AccessToken:  body.AccessToken,
		TokenType:    body.TokenType,
		RefreshToken: strings.TrimSpace(body.RefreshToken),
	}
	if body.ExpiresIn > 0 {
		token.Expiry = time.Now().UTC().Add(time.Duration(body.ExpiresIn) * time.Second)
	}
	return token, strings.Fields(body.Scope), nil
}

func postForm(ctx context.Context, client *http.Client, endpoint string, form url.Values, record Record) (Response, error) {
	if strings.TrimSpace(record.ClientID) == "" {
		return Response{}, errors.New("oauth client id is required")
	}
	method := record.AuthMethod
	if method == "" {
		method, _ = record.Registration["token_endpoint_auth_method"].(string)
	}
	switch cmp.Or(method, authBasic) {
	case authBasic:
	case authPost:
		form.Set("client_id", record.ClientID)
		if record.ClientSecret != "" {
			form.Set("client_secret", record.ClientSecret)
		}
	case authNone:
		form.Set("client_id", record.ClientID)
	default:
		return Response{}, fmt.Errorf("oauth token endpoint auth method %q is not supported", method)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(endpoint), strings.NewReader(form.Encode()))
	if err != nil {
		return Response{}, fmt.Errorf("build oauth request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if cmp.Or(method, authBasic) == authBasic {
		req.SetBasicAuth(record.ClientID, record.ClientSecret)
	}
	return Do(client, req)
}

// clientAuthMethod picks a method both sides support. registered is what the
// client registration asked for, if there was one.
func clientAuthMethod(registered, secret string, supported []string) string {
	known := registered == authBasic || registered == authPost || registered == authNone
	if known && (len(supported) == 0 || slices.Contains(supported, registered)) {
		return registered
	}
	if secret == "" {
		return authNone
	}
	if len(supported) > 0 && !slices.Contains(supported, authBasic) {
		return authPost
	}
	return authBasic
}

// Revoke asks the provider to end a grant that AgentZ will not use. It does
// nothing for providers without an RFC 7009 endpoint.
func Revoke(ctx context.Context, client *http.Client, record Record) error {
	endpoint, _ := record.Revocation["endpoint"].(string)
	if endpoint == "" || record.Token == nil {
		return nil
	}
	form := url.Values{
		"token":           {record.Token.RefreshToken},
		"token_type_hint": {"refresh_token"},
	}
	if record.Token.RefreshToken == "" {
		form = url.Values{
			"token":           {record.Token.AccessToken},
			"token_type_hint": {"access_token"},
		}
	}
	answer, err := postForm(ctx, client, endpoint, form, record)
	if err != nil {
		return fmt.Errorf("revoke oauth grant: %w", err)
	}
	if !answer.OK() {
		return fmt.Errorf("revoke oauth grant: %w", answer.Failure())
	}
	return nil
}
