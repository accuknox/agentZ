package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"
	"k8s.io/utils/lru"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/oauth"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// OpenAICodexClientID is OpenAI's public Codex OAuth client identifier.
	OpenAICodexClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
	// OpenAICodexTokenEndpoint exchanges and refreshes Codex tokens.
	OpenAICodexTokenEndpoint = "https://auth.openai.com/oauth/token"
	// OpenAICodexModelsEndpoint serves the authenticated Codex model catalog.
	OpenAICodexModelsEndpoint = "https://chatgpt.com/backend-api/codex/models"
)

// SubscriptionRecord is the complete credential record retained only in
// OpenBao for a subscription-backed inference provider.
type SubscriptionRecord struct {
	Kind      agentzv1alpha1.InferenceProviderKind `json:"kind"`
	AccountID string                               `json:"accountId,omitempty"`
	ClientID  string                               `json:"clientId,omitempty"`
	Token     *oauth2.Token                        `json:"token"`
	Scopes    []string                             `json:"scopes,omitempty"`
	Renewal   *oauth.Renewal                       `json:"renewal,omitempty"`
	UpdatedAt time.Time                            `json:"updatedAt"`
}

// SubscriptionRecordData encodes a typed subscription record for OpenBao.
func SubscriptionRecordData(record SubscriptionRecord) (map[string]any, error) {
	payload, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("marshal inference subscription record: %w", err)
	}
	data := map[string]any{}
	if err := json.Unmarshal(payload, &data); err != nil {
		return nil, fmt.Errorf("encode inference subscription record: %w", err)
	}
	return data, nil
}

// DecodeSubscriptionRecord decodes one controlled OpenBao record strictly.
func DecodeSubscriptionRecord(data map[string]any) (SubscriptionRecord, error) {
	fields := maps.Clone(data)
	delete(fields, custody.ReceiptField)
	payload, err := json.Marshal(fields)
	if err != nil {
		return SubscriptionRecord{}, fmt.Errorf("marshal inference subscription record: %w", err)
	}
	var record SubscriptionRecord
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&record); err != nil {
		return SubscriptionRecord{}, fmt.Errorf("decode inference subscription record: %w", err)
	}
	return record, nil
}

func refreshSubscription(ctx context.Context, client *http.Client, record SubscriptionRecord) (SubscriptionRecord, error) {
	now := time.Now().UTC()
	if record.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
		return refreshClaudeSubscription(ctx, client, record, now)
	}
	if record.Kind != agentzv1alpha1.InferenceProviderKindOpenAICodex {
		return SubscriptionRecord{}, fmt.Errorf("provider kind %q is not subscription-backed", record.Kind)
	}
	token, scopes, err := oauth.Refresh(
		ctx,
		client,
		oauth.AuthConfig{
			TokenEndpoint: OpenAICodexTokenEndpoint,
		},
		oauth.Record{
			ClientID:   record.ClientID,
			AuthMethod: "none",
			Token:      record.Token,
			Scopes:     record.Scopes,
			UpdatedAt:  record.UpdatedAt,
		},
	)
	if err != nil {
		return SubscriptionRecord{}, fmt.Errorf("refresh openai codex token: %w", err)
	}
	record.Token = token
	if len(scopes) > 0 {
		record.Scopes = scopes
	}
	record.UpdatedAt = now
	return record, nil
}

// ErrSubscriptionRefresh marks a failed token exchange with the provider.
var ErrSubscriptionRefresh = errors.New("subscription token exchange failed")

var (
	subscriptions       = lru.New(1024)
	subscriptionRefresh singleflight.Group
)

type subscriptionKey struct {
	kv   *baoapi.KVv2
	path string
	kind agentzv1alpha1.InferenceProviderKind
	uid  string
}

type subscriptionResult struct {
	record    SubscriptionRecord
	refreshed bool
}

func (r SubscriptionRecord) clone() SubscriptionRecord {
	if r.Token != nil {
		token := *r.Token
		r.Token = &token
	}
	r.Scopes = slices.Clone(r.Scopes)
	if r.Renewal != nil {
		renewal := *r.Renewal
		r.Renewal = &renewal
	}
	return r
}

func cachedSubscription(key subscriptionKey) (SubscriptionRecord, bool) {
	value, ok := subscriptions.Get(key)
	if !ok {
		return SubscriptionRecord{}, false
	}
	record := value.(SubscriptionRecord)
	record.Renewal = nil
	return record, oauth.TokenUsable(record.Token, time.Now())
}

// ResolveSubscription reads a usable credential, renewing it first if needed.
func ResolveSubscription(ctx context.Context, reader client.Reader, httpClient *http.Client, kv *baoapi.KVv2, provider *agentzv1alpha1.InferenceProvider) (SubscriptionRecord, bool, error) {
	if provider.Spec.Kind != agentzv1alpha1.InferenceProviderKindClaudeSubscription {
		return resolveSubscription(ctx, httpClient, kv, provider)
	}
	if err := AuthorizeClaudeSubscription(ctx, reader, provider.Namespace); err != nil {
		return SubscriptionRecord{}, false, err
	}
	record, refreshed, err := resolveSubscription(ctx, httpClient, kv, provider)
	if err != nil || !refreshed {
		return record, refreshed, err
	}
	// Keep a rotated token even if consent changed during the exchange, but
	// never release it to a caller that is no longer authorized.
	if err := AuthorizeClaudeSubscription(ctx, reader, provider.Namespace); err != nil {
		return SubscriptionRecord{}, true, err
	}
	var current agentzv1alpha1.InferenceProvider
	if err := reader.Get(ctx, client.ObjectKeyFromObject(provider), &current); err != nil {
		return SubscriptionRecord{}, true, err
	}
	if current.UID != provider.UID || current.Generation != provider.Generation || current.Spec.CredentialRevision != provider.Spec.CredentialRevision || !current.DeletionTimestamp.IsZero() {
		return SubscriptionRecord{}, true, oauth.ErrWithdrawn
	}
	return record, true, nil
}

func resolveSubscription(ctx context.Context, client *http.Client, kv *baoapi.KVv2, provider *agentzv1alpha1.InferenceProvider) (SubscriptionRecord, bool, error) {
	kind := provider.Spec.Kind
	path := CredentialPath(provider.Namespace, provider.Name, kind, provider.Spec.CredentialRevision)
	if err := ctx.Err(); err != nil {
		return SubscriptionRecord{}, false, err
	}
	// Both subscription kinds share a directory. Keep mounts and kinds isolated.
	key := subscriptionKey{kv, path, kind, string(provider.UID)}
	if record, ok := cachedSubscription(key); ok {
		return record.clone(), false, nil
	}
	ch := subscriptionRefresh.DoChan(fmt.Sprintf("%p/%s/%s/%s", kv, kind, path, key.uid), func() (any, error) {
		if record, ok := cachedSubscription(key); ok {
			return subscriptionResult{record: record}, nil
		}
		subscriptions.Remove(key)
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		record, refreshed, err := loadSubscription(refreshCtx, client, kv, path, kind)
		if err == nil && oauth.TokenUsable(record.Token, time.Now()) {
			subscriptions.Add(key, record)
		}
		return subscriptionResult{record: record, refreshed: refreshed}, err
	})
	select {
	case <-ctx.Done():
		return SubscriptionRecord{}, false, ctx.Err()
	case result := <-ch:
		value := result.Val.(subscriptionResult)
		return value.record.clone(), value.refreshed, result.Err
	}
}

func loadSubscription(ctx context.Context, client *http.Client, kv *baoapi.KVv2, path string, kind agentzv1alpha1.InferenceProviderKind) (SubscriptionRecord, bool, error) {
	stored := oauth.Stored[SubscriptionRecord]{
		Decode: func(data map[string]any) (SubscriptionRecord, error) {
			record, err := DecodeSubscriptionRecord(data)
			if err == nil && record.Token != nil && record.Kind != kind {
				err = errors.New("inference credentials do not match provider")
			}
			return record, err
		},
		Encode:  SubscriptionRecordData,
		Token:   func(record SubscriptionRecord) *oauth2.Token { return record.Token },
		Renewal: func(record *SubscriptionRecord) **oauth.Renewal { return &record.Renewal },
		Exchange: func(ctx context.Context, record SubscriptionRecord) (SubscriptionRecord, error) {
			return refreshSubscription(ctx, client, record)
		},
	}
	record, refreshed, err := stored.Renew(ctx, kv, path)
	if err != nil && refreshed {
		err = fmt.Errorf("%w: %w", ErrSubscriptionRefresh, err)
	}
	return record, refreshed, err
}
