// Package oauthtest provides a synthetic OAuth provider for tests.
package oauthtest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Provider is an authorization server and the resource it protects. Change its
// exported fields only between requests.
type Provider struct {
	*httptest.Server
	// KeepRefreshToken renews access tokens without replacing the refresh token.
	KeepRefreshToken bool
	// NoRegistration requires clients that were registered by hand.
	NoRegistration bool
	// Intercept can answer a token request instead of the provider. It runs
	// after the provider has acted, so it can lose the answer.
	Intercept func(w http.ResponseWriter, form url.Values) bool

	mu       sync.Mutex
	issued   int
	codes    map[string]url.Values
	refresh  map[string]bool
	spent    []string
	revoked  []string
	requests []url.Values
}

// New starts a provider that trusts only its own certificate.
func New(t *testing.T) *Provider {
	t.Helper()
	p := &Provider{codes: map[string]url.Values{}, refresh: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]any{
			"resource":              p.URL + "/mcp",
			"authorization_servers": []string{p.URL},
			"scopes_supported":      []string{"tools"},
		})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		meta := map[string]any{
			"issuer":                                         p.URL,
			"authorization_endpoint":                         p.URL + "/authorize",
			"token_endpoint":                                 p.URL + "/token",
			"revocation_endpoint":                            p.URL + "/revoke",
			"response_types_supported":                       []string{"code"},
			"code_challenge_methods_supported":               []string{"S256"},
			"token_endpoint_auth_methods_supported":          []string{"client_secret_post"},
			"authorization_response_iss_parameter_supported": true,
		}
		if !p.NoRegistration {
			meta["registration_endpoint"] = p.URL + "/register"
		}
		reply(w, http.StatusOK, meta)
	})
	mux.HandleFunc("POST /register", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusCreated, map[string]any{
			"client_id":                  "registered-client",
			"client_secret":              "synthetic-client-secret",
			"token_endpoint_auth_method": "client_secret_post",
		})
	})
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("POST /revoke", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p.mu.Lock()
		defer p.mu.Unlock()
		p.revoked = append(p.revoked, r.PostForm.Get("token"))
		w.WriteHeader(http.StatusOK)
	})
	p.Server = httptest.NewTLSServer(mux)
	t.Cleanup(p.Close)
	return p
}

// Approve acts for the person who opens authorizeURL, and returns the query of
// the provider's callback.
func (p *Provider) Approve(t *testing.T, authorizeURL string) url.Values {
	t.Helper()
	parsed, err := url.Parse(authorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if query.Get("code_challenge_method") != "S256" || query.Get("response_type") != "code" {
		t.Fatalf("authorization request is incomplete: %v", query)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.issued++
	code := fmt.Sprintf("synthetic-code-%d", p.issued)
	p.codes[code] = query
	return url.Values{"code": {code}, "state": {query.Get("state")}, "iss": {p.URL}}
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	form := r.PostForm
	p.mu.Lock()
	p.requests = append(p.requests, form)
	status, body := p.grant(form)
	p.mu.Unlock()
	if p.Intercept != nil && p.Intercept(w, form) {
		return
	}
	reply(w, status, body)
}

func (p *Provider) grant(form url.Values) (int, map[string]any) {
	invalid := map[string]any{
		"error":             "invalid_grant",
		"error_description": "echo " + form.Encode(),
	}
	switch form.Get("grant_type") {
	case "authorization_code":
		asked, ok := p.codes[form.Get("code")]
		delete(p.codes, form.Get("code"))
		sum := sha256.Sum256([]byte(form.Get("code_verifier")))
		proven := base64.RawURLEncoding.EncodeToString(sum[:]) == asked.Get("code_challenge")
		same := form.Get("redirect_uri") == asked.Get("redirect_uri") && form.Get("client_id") == asked.Get("client_id")
		if !ok || !proven || !same {
			return http.StatusBadRequest, invalid
		}
	case "refresh_token":
		token := form.Get("refresh_token")
		if !p.refresh[token] {
			p.spent = append(p.spent, token)
			return http.StatusBadRequest, invalid
		}
		if p.KeepRefreshToken {
			p.issued++
			return http.StatusOK, map[string]any{
				"access_token": fmt.Sprintf("synthetic-access-%d", p.issued),
				"token_type":   "Bearer",
				"expires_in":   3600,
			}
		}
		delete(p.refresh, token)
	default:
		return http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"}
	}
	p.issued++
	refresh := fmt.Sprintf("synthetic-refresh-%d", p.issued)
	p.refresh[refresh] = true
	return http.StatusOK, map[string]any{
		"access_token":  fmt.Sprintf("synthetic-access-%d", p.issued),
		"refresh_token": refresh,
		"token_type":    "Bearer",
		"expires_in":    3600,
		"scope":         "tools",
	}
}

// Requests returns the token requests of one grant type.
func (p *Provider) Requests(grantType string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	var count int
	for _, form := range p.requests {
		if form.Get("grant_type") == grantType {
			count++
		}
	}
	return count
}

// Replayed returns refresh tokens that were sent after they were replaced.
func (p *Provider) Replayed() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.spent)
}

// Revoked returns the tokens that were revoked.
func (p *Provider) Revoked() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.revoked)
}

// Drop is an Intercept that closes the connection without an answer.
func Drop(w http.ResponseWriter, _ url.Values) bool {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
	return true
}

func reply(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// Leaks returns the secret markers found in text.
func Leaks(text string) []string {
	var found []string
	markers := []string{"synthetic-code", "synthetic-access", "synthetic-refresh", "synthetic-client-secret"}
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			found = append(found, marker)
		}
	}
	return found
}

// IssueRefreshToken returns a refresh token the provider accepts.
func (p *Provider) IssueRefreshToken() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.issued++
	token := fmt.Sprintf("synthetic-refresh-%d", p.issued)
	p.refresh[token] = true
	return token
}
