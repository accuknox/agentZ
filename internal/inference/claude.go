package inference

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/andybalholm/brotli"
	"golang.org/x/oauth2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/oauth"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	claudeClientID      = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	claudeResponseLimit = 1 << 20
	// ClaudeTokenEndpoint exchanges and refreshes Claude subscription credentials.
	ClaudeTokenEndpoint   = "https://platform.claude.com/v1/oauth/token"
	claudeProfileEndpoint = "https://api.anthropic.com/api/oauth/profile"
	claudeRolesEndpoint   = "https://api.anthropic.com/api/oauth/claude_cli/roles"
)

type claudeProfile struct {
	Account claudeAccount `json:"account"`
}

type claudeAccount struct {
	UUID string `json:"uuid"`
}

type claudeTokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

func refreshClaudeSubscription(ctx context.Context, client *http.Client, record SubscriptionRecord, now time.Time) (SubscriptionRecord, error) {
	if record.Token == nil || record.Token.RefreshToken == "" {
		return SubscriptionRecord{}, errors.New("claude refresh token is unavailable")
	}
	body, err := json.Marshal(map[string]string{
		"client_id":     claudeClientID,
		"grant_type":    "refresh_token",
		"refresh_token": record.Token.RefreshToken,
		"scope":         claudeScopes,
	})
	if err != nil {
		return SubscriptionRecord{}, err
	}
	payload, err := claudeOAuthRequest(ctx, client, http.MethodPost, ClaudeTokenEndpoint, "", body)
	if err != nil {
		return SubscriptionRecord{}, fmt.Errorf("refresh Claude token: %w", err)
	}
	var token claudeTokens
	if json.Unmarshal(payload, &token) != nil {
		return SubscriptionRecord{}, fmt.Errorf("%w: claude token response is not valid JSON", oauth.ErrOutcomeUnknown)
	}
	if token.AccessToken == "" || token.ExpiresIn <= 0 || token.ExpiresIn > 31536000 {
		return SubscriptionRecord{}, errors.New("invalid Claude refresh response")
	}
	refreshToken := token.RefreshToken
	if refreshToken == "" {
		refreshToken = record.Token.RefreshToken
	}
	record.Token = &oauth2.Token{
		AccessToken:  token.AccessToken,
		RefreshToken: refreshToken,
		TokenType:    "Bearer",
		Expiry:       now.Add(time.Duration(token.ExpiresIn) * time.Second),
	}
	record.UpdatedAt = now
	return record, nil
}

func claudeOAuthRequest(ctx context.Context, client *http.Client, method, endpoint, accessToken string, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	// Match the OAuth client headers independently of Messages requests.
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "axios/1.15.2")
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	req.Close = true
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
		req.Header.Set("Cache-Control", "no-cache")
	}
	answer, err := oauth.Do(client, req)
	if err != nil {
		return nil, err
	}
	payload, err := decodeClaudeBody(answer)
	if !answer.OK() {
		answer.Body = payload
		return nil, answer.Failure()
	}
	if err != nil {
		// The provider acted on the request, but its answer is unusable.
		return nil, fmt.Errorf("%w: %w", oauth.ErrOutcomeUnknown, err)
	}
	return payload, nil
}

func decodeClaudeBody(answer oauth.Response) ([]byte, error) {
	payload := answer.Body
	encodings := strings.Split(strings.Join(answer.Header.Values("Content-Encoding"), ","), ",")
	for i := len(encodings) - 1; i >= 0; i-- {
		var reader io.ReadCloser
		var err error
		switch strings.TrimSpace(strings.ToLower(encodings[i])) {
		case "", "identity":
			continue
		case "gzip":
			reader, err = gzip.NewReader(bytes.NewReader(payload))
		case "deflate":
			reader, err = zlib.NewReader(bytes.NewReader(payload))
			if err != nil {
				reader = flate.NewReader(bytes.NewReader(payload))
				err = nil
			}
		case "br":
			reader = io.NopCloser(brotli.NewReader(bytes.NewReader(payload)))
		default:
			return nil, errors.New("unsupported Claude OAuth content encoding")
		}
		if err != nil {
			return nil, err
		}
		payload, err = io.ReadAll(io.LimitReader(reader, claudeResponseLimit+1))
		closeErr := reader.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if len(payload) > claudeResponseLimit {
			return nil, errors.New("decoded Claude OAuth response exceeds 1 MiB")
		}
	}
	return payload, nil
}

// ErrClaudeSubscriptionDisabled indicates that the owning tenant has not opted in.
var ErrClaudeSubscriptionDisabled = errors.New("claude subscriptions are disabled for this tenant")

// AuthorizeClaudeSubscription checks the owning tenant on every use so disabling
// the flag revokes existing grants without copying policy into credentials.
func AuthorizeClaudeSubscription(ctx context.Context, reader client.Reader, namespace string) error {
	organization, err := scope.Namespace(ctx, reader, namespace, agentzv1alpha1.ResourceScopeOrganisation)
	if err != nil {
		return err
	}
	var tenant agentzv1alpha1.Tenant
	if err := reader.Get(ctx, client.ObjectKey{Name: organization}, &tenant); err != nil {
		return fmt.Errorf("get Claude subscription policy: %w", err)
	}
	if !tenant.Spec.AllowClaudeSubscription || !tenant.DeletionTimestamp.IsZero() {
		return ErrClaudeSubscriptionDisabled
	}
	return nil
}
