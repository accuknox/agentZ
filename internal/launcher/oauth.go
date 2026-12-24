package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type oauthCatalog struct {
	Grant *gatewayapi.DelegationCatalog `json:"agentz_grant"`
}

// forwardOAuth relays a native client's OAuth request upstream. Claude Code
// never sees the result: the relay keeps the grant and issues its own session.
func (p *profile) forwardOAuth(w http.ResponseWriter, r *http.Request, client *http.Client) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid OAuth form.", http.StatusBadRequest)
		return
	}
	form := r.PostForm
	if clientID := form.Get("client_id"); clientID != "" && clientID != p.ClientID {
		http.Error(w, "This relay belongs to another OAuth client.", http.StatusBadRequest)
		return
	}
	form.Set("client_id", p.ClientID)

	claude := p.Provider == providerClaude
	grant := form.Get("grant_type")
	tokenRequest := r.URL.Path == "/oauth/token"
	revocation := r.URL.Path == "/oauth/revoke"

	ctx := r.Context()
	if claude && (tokenRequest || revocation) {
		// A disconnected client must not interrupt an exchange or its save.
		ctx = context.WithoutCancel(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, oauthRequestTimeout)
	defer cancel()

	if claude && tokenRequest && grant == "refresh_token" {
		p.renewClaudeSession(ctx, w, form.Get("refresh_token"))
		return
	}

	var path string
	switch r.URL.Path {
	case "/oauth/device_authorization":
		path = "/api/auth/device/code"
		form.Set("scope", "openid profile email offline_access inference:use")
		form.Set("resource", p.upstream.String()+"/api/inference/v1")
		form.Del("surface")
	case "/oauth/revoke":
		path = "/api/auth/oauth2/revoke"
	case "/oauth/token":
		path = "/api/auth/oauth2/token"
		switch grant {
		case "authorization_code", "urn:ietf:params:oauth:grant-type:device_code", "refresh_token":
		default:
			http.Error(w, "Unsupported OAuth grant type.", http.StatusBadRequest)
			return
		}
	}

	var response *http.Response
	var data []byte
	var err error
	switch {
	case claude && revocation:
		response, data, err = p.revokeClaudeGrant(ctx, client, form)
	default:
		response, data, err = p.requestOAuth(ctx, client, path, form)
	}
	if err != nil {
		http.Error(w, "AgentZ could not complete the OAuth request. Try again shortly.", http.StatusBadGateway)
		return
	}
	if response == nil {
		w.WriteHeader(http.StatusOK)
		return
	}

	succeeded := response.StatusCode == http.StatusOK
	if succeeded && claude && tokenRequest {
		p.startClaudeSession(ctx, w, data)
		return
	}
	code := grant == "authorization_code"
	refresh := grant == "refresh_token" && form.Get("resource") == p.upstream.String()+"/api/inference/v1"
	if succeeded && (code || refresh) && !p.saveCodexCatalog(w, data) {
		return
	}

	w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
	if retry := response.Header.Get("Retry-After"); retry != "" {
		w.Header().Set("Retry-After", retry)
	}
	w.WriteHeader(response.StatusCode)
	w.Write(data)
}

// requestOAuth returns the upstream response together with its consumed body.
func (p *profile) requestOAuth(ctx context.Context, client *http.Client, path string, form url.Values) (*http.Response, []byte, error) {
	target := p.upstream.ResolveReference(&url.URL{Path: path})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, nil, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, err
	}
	defer response.Body.Close()

	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return nil, nil, errInvalidOAuthResponse
	}
	const maxBody = 1 << 20
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil || len(data) > maxBody {
		return nil, nil, errInvalidOAuthResponse
	}
	return response, data, nil
}

// saveCodexCatalog caches the approved models that accompany a Codex grant. It
// writes the response and returns false on failure.
func (p *profile) saveCodexCatalog(w http.ResponseWriter, data []byte) bool {
	var metadata oauthCatalog
	if err := json.Unmarshal(data, &metadata); err != nil {
		http.Error(w, "Invalid AgentZ authentication response.", http.StatusBadGateway)
		return false
	}
	if metadata.Grant == nil {
		return true
	}

	catalog, err := json.Marshal(metadata.Grant)
	if err != nil {
		http.Error(w, "Cannot prepare approved model metadata.", http.StatusInternalServerError)
		return false
	}
	if err := writeProfileFile(filepath.Join(p.dir, "codex-catalog.json"), catalog); err != nil {
		http.Error(w, "Cannot save approved model metadata.", http.StatusInternalServerError)
		return false
	}
	return true
}

// startClaudeSession stores a new upstream grant and issues a local session.
func (p *profile) startClaudeSession(ctx context.Context, w http.ResponseWriter, data []byte) {
	refresh, err := p.acceptClaudeGrant(ctx, data)
	if errors.Is(err, errInvalidOAuthResponse) {
		http.Error(w, "Invalid AgentZ authentication response.", http.StatusBadGateway)
		return
	}
	if err != nil {
		http.Error(w, "Cannot save the AgentZ credential.", http.StatusServiceUnavailable)
		return
	}
	p.writeClaudeSession(w, refresh)
}

// renewClaudeSession extends a local session while its upstream grant is valid.
func (p *profile) renewClaudeSession(ctx context.Context, w http.ResponseWriter, refresh string) {
	_, err := p.accessToken(ctx, "inference", claudeSessionID(refresh))
	if errors.Is(err, errCredentialRequired) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	if err != nil {
		http.Error(w, "AgentZ could not renew your authorization. Try again shortly.", http.StatusServiceUnavailable)
		return
	}
	p.writeClaudeSession(w, refresh)
}
