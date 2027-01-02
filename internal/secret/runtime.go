package secret

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"time"

	"golang.org/x/oauth2"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/oauth"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Record is one supported OpenBao runtime record.
type Record interface {
	record()
}

// StaticRecord stores one static agent secret runtime record in OpenBao.
type StaticRecord struct {
	Type       agentzv1alpha1.SecretType `json:"type"`
	SecretName string                    `json:"secretName"`
	Hosts      []string                  `json:"hosts"`
	Value      string                    `json:"value"`
	UpdatedAt  time.Time                 `json:"updatedAt"`
}

// LoginRecord stores one website login runtime record in OpenBao.
type LoginRecord struct {
	Type       agentzv1alpha1.SecretType `json:"type"`
	SecretName string                    `json:"secretName"`
	Hosts      []string                  `json:"hosts"`
	LoginCredential
	UpdatedAt time.Time `json:"updatedAt"`
}

// OAuthConfig stores the non-sensitive OAuth metadata needed at runtime.
type OAuthConfig struct {
	Provider              string   `json:"provider,omitempty"`
	Issuer                string   `json:"issuer,omitempty"`
	AuthorizationEndpoint string   `json:"authorizationEndpoint,omitempty"`
	TokenEndpoint         string   `json:"tokenEndpoint,omitempty"`
	RegistrationEndpoint  string   `json:"registrationEndpoint,omitempty"`
	Resource              string   `json:"resource,omitempty"`
	Scopes                []string `json:"scopes,omitempty"`
}

// OAuthRecord stores one OAuth-backed agent secret runtime record in OpenBao.
type OAuthRecord struct {
	Type       agentzv1alpha1.SecretType `json:"type"`
	SecretName string                    `json:"secretName"`
	Hosts      []string                  `json:"hosts"`
	Config     OAuthConfig               `json:"config"`
	oauth.Record
}

type recordHeader struct {
	Type agentzv1alpha1.SecretType `json:"type"`
}

func (StaticRecord) record() {}

func (OAuthRecord) record() {}

func (LoginRecord) record() {}

// SecretPrefix returns the OpenBao path that holds every revision of one Agent secret key.
func SecretPrefix(namespace, agentName, key string) string {
	return namespace + "/agent-secrets/" + agentName + "/" + key
}

// SecretPath returns the OpenBao path of one revision of secret.
func SecretPath(secret *agentzv1alpha1.Secret, revision string) string {
	return SecretPrefix(secret.Namespace, secret.Spec.AgentRef.Name, secret.Spec.Key) + "/" + revision
}

// RecordType reads the generated Secret type enum from raw OpenBao data.
func RecordType(raw map[string]any) (agentzv1alpha1.SecretType, error) {
	payload, err := json.Marshal(raw)
	if err != nil {
		return "", fmt.Errorf("marshal runtime record header: %w", err)
	}

	var header recordHeader
	if err := json.Unmarshal(payload, &header); err != nil {
		return "", fmt.Errorf("decode runtime record header: %w", err)
	}
	return header.Type, nil
}

// DecodeRecord decodes a controlled OpenBao runtime record into a generated type.
func DecodeRecord[T Record](raw map[string]any) (T, error) {
	var out T
	fields := maps.Clone(raw)
	delete(fields, custody.ReceiptField)
	payload, err := json.Marshal(fields)
	if err != nil {
		return out, fmt.Errorf("marshal runtime record: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return out, fmt.Errorf("decode runtime record: %w", err)
	}
	return out, nil
}

// RecordData encodes one controlled runtime record for OpenBao KV storage.
func RecordData(record Record) (map[string]any, error) {
	payload, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("marshal secret runtime: %w", err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(payload, &out); err != nil {
		return nil, fmt.Errorf("decode secret runtime: %w", err)
	}
	return out, nil
}

// StoredOAuth reads and renews OAuth-backed Agent secrets.
func StoredOAuth(client *http.Client) oauth.Stored[OAuthRecord] {
	return oauth.Stored[OAuthRecord]{
		Decode:  DecodeRecord[OAuthRecord],
		Encode:  func(record OAuthRecord) (map[string]any, error) { return RecordData(record) },
		Token:   func(record OAuthRecord) *oauth2.Token { return record.Token },
		Renewal: func(record *OAuthRecord) **oauth.Renewal { return &record.Renewal },
		Exchange: func(ctx context.Context, record OAuthRecord) (OAuthRecord, error) {
			token, scopes, err := oauth.Refresh(ctx, client, oauth.AuthConfig{
				TokenEndpoint: record.Config.TokenEndpoint,
				Resource:      record.Config.Resource,
				Scopes:        record.Config.Scopes,
			}, record.Record)
			if err != nil {
				return record, err
			}
			record.Token, record.UpdatedAt = token, time.Now().UTC()
			if len(scopes) > 0 {
				record.Scopes = scopes
			}
			return record, nil
		},
		Revoke: func(ctx context.Context, record OAuthRecord) error {
			return oauth.Revoke(ctx, client, record.Record)
		},
	}
}
