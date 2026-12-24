package launcher

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v7"
	"github.com/cli/browser"
	"github.com/gofrs/flock"
	"github.com/golang-jwt/jwt/v5"
	"github.com/urfave/cli/v3"
	"golang.org/x/oauth2"
)

var (
	errCredentialRequired   = errors.New("AgentZ sign-in required")
	errInvalidOAuthResponse = errors.New("invalid AgentZ authentication response")
)

const (
	oauthRequestTimeout = 20 * time.Second
	oauthRefreshTimeout = 15 * time.Second
	oauthRefreshTries   = 3
	claudeRefreshPrefix = "azr_"
)

type profileCredential struct {
	oauth2.Token
	GatewayRefreshToken string `json:"gateway_refresh_token,omitempty"`
	Revoking            bool   `json:"revoking,omitempty"`
}

// loginDevice signs in to one resource with the OAuth device flow.
func (p *profile) loginDevice(ctx context.Context, command *cli.Command, resource string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: refuseRedirect}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, client)

	scope, audience := "inference:use", p.upstream.String()+"/api/inference/v1"
	if resource == "mcp" {
		scope, audience = "mcp:use", p.upstream.String()+"/api/mcp"
	}
	config := oauth2.Config{
		ClientID: p.ClientID,
		Scopes:   []string{"openid", "profile", "email", "offline_access", scope},
		Endpoint: oauth2.Endpoint{
			DeviceAuthURL: p.upstream.String() + "/api/auth/device/code",
			TokenURL:      p.upstream.String() + "/api/auth/oauth2/token",
			AuthStyle:     oauth2.AuthStyleInParams,
		},
	}

	device, err := config.DeviceAuth(ctx, oauth2.SetAuthURLParam("resource", audience))
	if err != nil {
		return errors.New("AgentZ sign-in is unavailable. Check the server and client ID")
	}
	fmt.Fprintf(command.ErrWriter, "Sign in for %s at %s\nCode: %s\n", resource, device.VerificationURI, device.UserCode)
	if device.VerificationURIComplete != "" {
		_ = browser.OpenURL(device.VerificationURIComplete)
	}

	token, err := config.DeviceAccessToken(ctx, device, oauth2.SetAuthURLParam("resource", audience))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("AgentZ sign-in was denied or expired. Run agentz login %s again", p.Provider)
	}
	if !token.Valid() || token.Expiry.IsZero() || !strings.EqualFold(token.TokenType, "Bearer") {
		return errors.New("AgentZ returned an invalid OAuth credential")
	}

	lock, err := p.lockCredential(ctx, resource)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := p.saveCredential(resource, profileCredential{Token: *token}); err != nil {
		return err
	}
	fmt.Fprintf(command.ErrWriter, "AgentZ %s connected.\n", resource)
	return nil
}

func (p *profile) credentialPath(resource string) string {
	return filepath.Join(p.dir, resource+"-oauth.json")
}

func (p *profile) lockCredential(ctx context.Context, resource string) (*flock.Flock, error) {
	lock := flock.New(filepath.Join(p.dir, resource+"-oauth.lock"))
	locked, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil || !locked {
		lock.Close()
		return nil, fmt.Errorf("lock AgentZ credential: %w", errors.Join(err, ctx.Err()))
	}
	return lock, nil
}

func (p *profile) saveCredential(resource string, credential profileCredential) error {
	data, err := json.Marshal(credential)
	if err != nil {
		return err
	}
	return writeProfileFile(p.credentialPath(resource), data)
}

func (p *profile) readCredential(resource string) (profileCredential, error) {
	var credential profileCredential
	data, err := os.ReadFile(p.credentialPath(resource))
	if err != nil {
		return credential, err
	}
	err = json.Unmarshal(data, &credential)
	return credential, err
}

// accessToken returns a valid upstream token, renewing it when it is about to
// expire. It uses a verified session ID for Claude Code. Other launchers
// authenticate at the relay boundary with their local client key.
func (p *profile) accessToken(ctx context.Context, resource, sessionID string) (string, error) {
	lockCtx, cancel := context.WithTimeout(ctx, oauthRequestTimeout)
	defer cancel()
	lock, err := p.lockCredential(lockCtx, resource)
	if err != nil {
		return "", err
	}
	defer lock.Close()

	claude := p.Provider == providerClaude
	login := "agentz login " + p.Provider + " --profile NAME"
	switch {
	case claude:
		login = "/login in Claude Code"
	case resource == "mcp":
		login += " --mcp"
	}
	loginRequired := fmt.Errorf("%w. Run %s", errCredentialRequired, login)

	stored, err := p.readCredential(resource)
	if errors.Is(err, os.ErrNotExist) {
		return "", loginRequired
	}
	if err != nil {
		return "", fmt.Errorf("read AgentZ credential: %w", err)
	}
	if stored.Revoking || stored.Expiry.IsZero() || !strings.EqualFold(stored.TokenType, "Bearer") {
		return "", loginRequired
	}
	if claude {
		id := claudeSessionID(stored.GatewayRefreshToken)
		matches := hmac.Equal([]byte(id), []byte(sessionID))
		if stored.GatewayRefreshToken == "" || !matches {
			return "", loginRequired
		}
	}

	if stored.AccessToken != "" && time.Until(stored.Expiry) > 30*time.Second {
		return stored.AccessToken, nil
	}
	if stored.RefreshToken == "" {
		return "", loginRequired
	}
	if err := lockCtx.Err(); err != nil {
		return "", err
	}

	// Once the exchange starts, finish the rotation even if the caller disconnects.
	token, err := p.refreshToken(context.WithoutCancel(ctx), stored.RefreshToken)
	if err != nil {
		oauthErr, ok := errors.AsType[*oauth2.RetrieveError](err)
		rejected := ok && oauthErr.ErrorCode == "invalid_grant" && oauthErr.Response.StatusCode == http.StatusBadRequest
		if rejected && claude {
			if err := os.Remove(p.credentialPath(resource)); err != nil {
				return "", fmt.Errorf("remove expired AgentZ credential: %w", err)
			}
		}
		if rejected {
			return "", loginRequired
		}
		if claude && stored.AccessToken != "" && time.Now().Before(stored.Expiry) {
			return stored.AccessToken, nil
		}
		return "", errors.New("AgentZ could not renew your authorization. Try again shortly")
	}

	stored.Token = *token
	if err := p.saveCredential(resource, stored); err != nil {
		return "", fmt.Errorf("save renewed AgentZ credential: %w", err)
	}
	return token.AccessToken, nil
}

// refreshToken rotates an upstream grant. It retries transport and server
// failures within the rotation replay window, because the server may have
// rotated the grant before the response failed.
func (p *profile) refreshToken(ctx context.Context, refresh string) (*oauth2.Token, error) {
	client := &http.Client{Timeout: oauthRefreshTimeout, CheckRedirect: refuseRedirect}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, client)
	// Each grant contains exactly one resource. Better Auth retains that
	// resource on refresh when the OAuth client omits the resource parameter.
	config := oauth2.Config{
		ClientID: p.ClientID,
		Endpoint: oauth2.Endpoint{
			TokenURL:  p.upstream.String() + "/api/auth/oauth2/token",
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}

	exchange := func() (*oauth2.Token, error) {
		token, err := config.TokenSource(ctx, &oauth2.Token{RefreshToken: refresh}).Token()
		oauthErr, ok := errors.AsType[*oauth2.RetrieveError](err)
		if ok && oauthErr.Response.StatusCode < http.StatusInternalServerError {
			return nil, backoff.Permanent(err)
		}
		return token, err
	}
	return backoff.Retry(ctx, exchange, backoff.WithMaxTries(oauthRefreshTries))
}

// claudeSessionID lets the access token identify the session without
// disclosing its renewal key.
func claudeSessionID(refresh string) string {
	digest := sha256.Sum256([]byte(refresh))
	return hex.EncodeToString(digest[:])
}

// acceptClaudeGrant stores an upstream grant and returns the refresh token
// that stands in for it locally.
func (p *profile) acceptClaudeGrant(ctx context.Context, data []byte) (string, error) {
	var token oauth2.Token
	err := json.Unmarshal(data, &token)
	missingToken := token.AccessToken == "" || token.RefreshToken == ""
	validExpiry := token.ExpiresIn > 0 && token.ExpiresIn <= (1<<63-1)/int64(time.Second)
	if err != nil || missingToken || !validExpiry || !strings.EqualFold(token.TokenType, "Bearer") {
		return "", errInvalidOAuthResponse
	}
	token.Expiry = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)

	lock, err := p.lockCredential(ctx, "inference")
	if err != nil {
		return "", err
	}
	defer lock.Close()
	stored := profileCredential{
		Token:               token,
		GatewayRefreshToken: claudeRefreshPrefix + rand.Text(),
	}
	if err := p.saveCredential("inference", stored); err != nil {
		return "", err
	}
	return stored.GatewayRefreshToken, nil
}

// revokeClaudeGrant revokes the upstream grant behind a local session. It
// returns no response when the session is not the current one.
func (p *profile) revokeClaudeGrant(ctx context.Context, client *http.Client, form url.Values) (*http.Response, []byte, error) {
	lock, err := p.lockCredential(ctx, "inference")
	if err != nil {
		return nil, nil, err
	}
	defer lock.Close()

	const path = "/api/auth/oauth2/revoke"
	token := form.Get("token")
	stored, err := p.readCredential("inference")
	if errors.Is(err, os.ErrNotExist) && !strings.HasPrefix(token, claudeRefreshPrefix) {
		// Before the relay owned Claude sessions, Claude held the upstream token.
		return p.requestOAuth(ctx, client, path, form)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	matches := hmac.Equal([]byte(token), []byte(stored.GatewayRefreshToken))
	if stored.GatewayRefreshToken == "" || !matches {
		return nil, nil, nil
	}

	// Close local sessions immediately and keep the upstream token for retries.
	if !stored.Revoking {
		stored.Revoking = true
		if err := p.saveCredential("inference", stored); err != nil {
			return nil, nil, err
		}
	}
	form.Set("token", stored.RefreshToken)
	form.Set("token_type_hint", "refresh_token")
	response, data, err := p.requestOAuth(ctx, client, path, form)
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, data, err
	}
	return response, data, os.Remove(p.credentialPath("inference"))
}

// writeClaudeSession responds with credentials that only this relay accepts.
func (p *profile) writeClaudeSession(w http.ResponseWriter, refresh string) {
	const lifetime = time.Hour
	claims := jwt.RegisteredClaims{
		Issuer:    p.address,
		Subject:   p.ClientID,
		ID:        claudeSessionID(refresh),
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(lifetime)),
	}
	access, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(p.ownerKey))
	if err != nil {
		http.Error(w, "Cannot issue Claude gateway session.", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, oauth2.Token{
		AccessToken:  access,
		TokenType:    "Bearer",
		RefreshToken: refresh,
		ExpiresIn:    int64(lifetime / time.Second),
	})
}
