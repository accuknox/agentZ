package inference

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/accuknox/agentz/internal/oauth"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	codexDeviceEndpoint = "https://auth.openai.com/api/accounts/deviceauth/usercode"
	codexPollEndpoint   = "https://auth.openai.com/api/accounts/deviceauth/token"
	codexApprovalPage   = "https://auth.openai.com/codex/device"
	codexRedirectURL    = "https://auth.openai.com/deviceauth/callback"

	claudeAuthorizeEndpoint = "https://claude.ai/oauth/authorize"
	// claudeRedirectURL never answers. The person copies it from the browser.
	claudeRedirectURL = "http://localhost:54545/callback"
	claudeScopes      = "user:profile user:inference user:sessions:claude_code user:mcp_servers user:file_upload"
)

// SignInProvider returns how people sign in to a kind of subscription.
func SignInProvider(kind agentzv1alpha1.InferenceProviderKind, client *http.Client) (oauth.Provider, error) {
	switch kind {
	case agentzv1alpha1.InferenceProviderKindOpenAICodex:
		return codexSignIn{http: client}, nil
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
		return claudeSignIn{http: client}, nil
	}
	return nil, fmt.Errorf("provider kind %q is not subscription-backed", kind)
}

// codexSignIn implements OpenAI's device sign-in.
type codexSignIn struct{ http *http.Client }

type codexDevice struct {
	ID       string `json:"device_auth_id"`
	UserCode string `json:"user_code"`
	Interval string `json:"interval"`
}

func (p codexSignIn) Start(ctx context.Context, flow *oauth.Flow) error {
	var device codexDevice
	answer, err := p.post(ctx, codexDeviceEndpoint, map[string]string{"client_id": OpenAICodexClientID})
	if err != nil {
		return err
	}
	if !answer.OK() {
		return answer.Failure()
	}
	if json.Unmarshal(answer.Body, &device) != nil || device.ID == "" || device.UserCode == "" {
		return errors.New("openai returned an incomplete device challenge")
	}
	interval, err := strconv.Atoi(device.Interval)
	if err != nil || interval < 1 {
		return errors.New("openai returned an invalid polling interval")
	}
	flow.DeviceID = device.ID
	flow.Challenge.URL = codexApprovalPage
	flow.Challenge.UserCode = device.UserCode
	flow.Challenge.Interval = time.Duration(interval) * time.Second
	return nil
}

type codexApproval struct {
	Code     string `json:"authorization_code"`
	Verifier string `json:"code_verifier"`
}

func (p codexSignIn) Poll(ctx context.Context, flow *oauth.Flow) (string, error) {
	answer, err := p.post(ctx, codexPollEndpoint, map[string]string{
		"device_auth_id": flow.DeviceID,
		"user_code":      flow.Challenge.UserCode,
	})
	switch {
	case err != nil:
		return "", err
	case answer.Status == http.StatusForbidden, answer.Status == http.StatusNotFound, answer.Status == http.StatusTooManyRequests:
		return "", oauth.ErrFlowPending
	case answer.Status >= http.StatusInternalServerError:
		return "", answer.Failure()
	case !answer.OK():
		return "", fmt.Errorf("%w: %w", oauth.ErrFlowDenied, answer.Failure())
	}
	var approved codexApproval
	err = json.Unmarshal(answer.Body, &approved)
	if err != nil || approved.Code == "" || approved.Verifier == "" {
		return "", fmt.Errorf("%w: openai returned an incomplete approval", oauth.ErrFlowDenied)
	}
	flow.Verifier = approved.Verifier
	return approved.Code, nil
}

func (p codexSignIn) post(ctx context.Context, endpoint string, body map[string]string) (oauth.Response, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return oauth.Response{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return oauth.Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "agentz/1.0")
	return oauth.Do(p.http, req)
}

type codexTokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

func (p codexSignIn) Exchange(ctx context.Context, flow oauth.Flow, code string) (any, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {codexRedirectURL},
		"client_id":     {OpenAICodexClientID},
		"code_verifier": {flow.Verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, OpenAICodexTokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	answer, err := oauth.Do(p.http, req)
	if err != nil {
		return nil, err
	}
	if !answer.OK() {
		return nil, answer.Failure()
	}
	var tokens codexTokens
	if json.Unmarshal(answer.Body, &tokens) != nil {
		return nil, fmt.Errorf("%w: openai token response is not valid JSON", oauth.ErrOutcomeUnknown)
	}
	account := openAIAccountID(tokens.IDToken, tokens.AccessToken)
	if tokens.AccessToken == "" || tokens.RefreshToken == "" || account == "" {
		return nil, errors.New("openai returned incomplete credentials")
	}
	record := subscriptionGrant(
		agentzv1alpha1.InferenceProviderKindOpenAICodex, tokens.AccessToken, tokens.RefreshToken,
		cmp.Or(tokens.ExpiresIn, 3600),
	)
	record.ClientID, record.AccountID = OpenAICodexClientID, account
	return record, nil
}

// Revoke does nothing, because OpenAI does not document a way to do it.
func (codexSignIn) Revoke(context.Context, json.RawMessage) error { return nil }

// claudeSignIn implements Claude's sign-in with a pasted callback address.
type claudeSignIn struct{ http *http.Client }

func (claudeSignIn) Start(_ context.Context, flow *oauth.Flow) error {
	flow.Verifier = oauth2.GenerateVerifier()
	flow.RedirectURL = claudeRedirectURL
	cfg := oauth2.Config{
		ClientID:    claudeClientID,
		RedirectURL: claudeRedirectURL,
		Scopes:      strings.Fields(claudeScopes),
		Endpoint:    oauth2.Endpoint{AuthURL: claudeAuthorizeEndpoint},
	}
	flow.Challenge.URL = cfg.AuthCodeURL(flow.Challenge.State,
		oauth2.S256ChallengeOption(flow.Verifier), oauth2.SetAuthURLParam("code", "true"))
	return nil
}

func (p claudeSignIn) Exchange(ctx context.Context, flow oauth.Flow, code string) (any, error) {
	body, err := json.Marshal(map[string]string{
		"grant_type":    "authorization_code",
		"code":          code,
		"redirect_uri":  claudeRedirectURL,
		"client_id":     claudeClientID,
		"code_verifier": flow.Verifier,
		"state":         flow.Challenge.State,
	})
	if err != nil {
		return nil, err
	}
	payload, err := claudeOAuthRequest(ctx, p.http, http.MethodPost, ClaudeTokenEndpoint, "", body)
	if err != nil {
		return nil, err
	}
	var tokens claudeTokens
	if json.Unmarshal(payload, &tokens) != nil {
		return nil, fmt.Errorf("%w: claude token response is not valid JSON", oauth.ErrOutcomeUnknown)
	}
	lifetime := tokens.ExpiresIn > 0 && tokens.ExpiresIn <= 365*24*60*60
	if tokens.AccessToken == "" || tokens.RefreshToken == "" || !lifetime {
		return nil, errors.New("claude returned incomplete credentials")
	}
	return subscriptionGrant(
		agentzv1alpha1.InferenceProviderKindClaudeSubscription, tokens.AccessToken, tokens.RefreshToken,
		tokens.ExpiresIn,
	), nil
}

// Revoke does nothing, because Anthropic does not document a way to do it.
func (claudeSignIn) Revoke(context.Context, json.RawMessage) error { return nil }

func subscriptionGrant(kind agentzv1alpha1.InferenceProviderKind, access, refresh string, lifetime int64) SubscriptionRecord {
	now := time.Now().UTC()
	return SubscriptionRecord{
		Kind: kind,
		Token: &oauth2.Token{
			AccessToken:  access,
			RefreshToken: refresh,
			TokenType:    "Bearer",
			Expiry:       now.Add(time.Duration(lifetime) * time.Second),
		},
		UpdatedAt: now,
	}
}

type codexAuth struct {
	AccountID string `json:"chatgpt_account_id"`
}

type codexOrganization struct {
	ID string `json:"id"`
}

type openAIClaims struct {
	AccountID     string              `json:"chatgpt_account_id"`
	Organizations []codexOrganization `json:"organizations"`
	Auth          codexAuth           `json:"https://api.openai.com/auth"`
}

// openAIAccountID reads the account from tokens that came straight from
// OpenAI, so their signatures add nothing.
func openAIAccountID(tokens ...string) string {
	for _, token := range tokens {
		parts := strings.Split(token, ".")
		if len(parts) != 3 {
			continue
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			continue
		}
		var claims openAIClaims
		if json.Unmarshal(payload, &claims) != nil {
			continue
		}
		if id := cmp.Or(claims.AccountID, claims.Auth.AccountID); id != "" {
			return id
		}
		if len(claims.Organizations) > 0 && claims.Organizations[0].ID != "" {
			return claims.Organizations[0].ID
		}
	}
	return ""
}
