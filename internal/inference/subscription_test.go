package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// baoWrite is the body of an OpenBao KV write.
type baoWrite struct {
	Data json.RawMessage
}

// TestCodexRefreshOutlivesTheRequestThatStartedIt saves a refresh token the
// provider rotated even after the request that started the refresh gave up.
func TestCodexRefreshOutlivesTheRequestThatStartedIt(t *testing.T) {
	ctx, giveUp := context.WithCancel(t.Context())
	defer giveUp()
	expired := SubscriptionRecord{
		Kind:     agentzv1alpha1.InferenceProviderKindOpenAICodex,
		ClientID: OpenAICodexClientID,
		Token: &oauth2.Token{
			AccessToken:  "expired",
			RefreshToken: "original",
			Expiry:       time.Unix(1, 0),
		},
	}
	var stored json.RawMessage
	stored, err := json.Marshal(expired)
	if err != nil {
		t.Fatal(err)
	}
	version := 1
	transport := roundTripper(func(r *http.Request) (*http.Response, error) {
		var payload any
		switch r.URL.Host {
		case "bao.invalid":
			if r.Method != http.MethodGet {
				var update baoWrite
				if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
					return nil, err
				}
				stored = update.Data
				version++
				payload = map[string]any{"data": map[string]any{"version": version}}
				break
			}
			payload = map[string]any{
				"data": map[string]any{
					"data":     stored,
					"metadata": map[string]any{"version": version},
				},
			}
		case "auth.openai.com":
			// AgentGateway abandons the authorization call mid-exchange,
			// after OpenAI has already rotated the refresh token.
			giveUp()
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
			payload = map[string]any{
				"access_token":  "fresh",
				"refresh_token": "rotated",
				"token_type":    "Bearer",
				"expires_in":    3600,
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
		}, nil
	})
	client := &http.Client{Transport: transport}
	bao, err := baoapi.NewClient(&baoapi.Config{Address: "http://bao.invalid", HttpClient: client})
	if err != nil {
		t.Fatal(err)
	}
	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "codex", Namespace: "organisation"},
		Spec: agentzv1alpha1.InferenceProviderSpec{
			Kind: agentzv1alpha1.InferenceProviderKindOpenAICodex,
		},
	}

	kv := bao.KVv2("secrets")
	_, _, _ = resolveSubscription(ctx, client, kv, provider)
	if _, _, err := resolveSubscription(t.Context(), client, kv, provider); err != nil {
		t.Fatal(err)
	}

	var saved SubscriptionRecord
	if err := json.Unmarshal(stored, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Token.RefreshToken != "rotated" {
		t.Fatalf("stored refresh token = %q, want the rotated one", saved.Token.RefreshToken)
	}
}

func TestSubscriptionCacheIsolatedByRevisionAndProvider(t *testing.T) {
	var calls atomic.Int32
	client := &http.Client{
		Transport: roundTripper(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodGet {
				return nil, fmt.Errorf("unexpected method %s", req.Method)
			}
			body := fmt.Sprintf(
				`{"data":{"data":{"kind":%q,"token":{"access_token":"token-%d","expiry":"2100-01-01T00:00:00Z"}},"metadata":{"version":1}}}`,
				agentzv1alpha1.InferenceProviderKindOpenAICodex, calls.Add(1),
			)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewBufferString(body)),
			}, nil
		}),
	}
	bao, err := baoapi.NewClient(&baoapi.Config{Address: "http://bao.invalid", HttpClient: client})
	if err != nil {
		t.Fatal(err)
	}
	kv := bao.KVv2("secrets")
	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "provider", Namespace: "a", UID: "one"},
		Spec: agentzv1alpha1.InferenceProviderSpec{
			Kind:               agentzv1alpha1.InferenceProviderKindOpenAICodex,
			CredentialRevision: "first",
		},
	}
	check := func(want string) {
		t.Helper()
		record, refreshed, err := resolveSubscription(t.Context(), client, kv, provider)
		if err != nil || refreshed || record.Token == nil || record.Token.AccessToken != want {
			t.Fatalf("expected %q, err=%v", want, err)
		}
		record.Token.AccessToken = "mutated"
	}
	check("token-1")
	check("token-1")
	provider.Spec.CredentialRevision = "second"
	check("token-2")
	provider.UID = "two"
	check("token-3")
	provider.Namespace = "b"
	check("token-4")
	provider.Spec.Kind = agentzv1alpha1.InferenceProviderKindClaudeSubscription
	if _, _, err := resolveSubscription(t.Context(), client, kv, provider); err == nil {
		t.Fatal("kind mismatch must not reuse cached credentials")
	}
}
