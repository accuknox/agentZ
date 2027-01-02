package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"golang.org/x/oauth2"

	"github.com/accuknox/agentz/internal/oauth"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// SecretRecordKey is the OpenBao field key for stored MCP credentials.
const SecretRecordKey = "credentials"

// BearerSecretRecord stores one bearer credential in OpenBao.
type BearerSecretRecord struct {
	Token     string    `json:"token"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// OAuthSecretRecord stores one OAuth credential record in OpenBao.
type OAuthSecretRecord struct {
	oauth.Record
}

// OAuthRecordData encodes an OAuth credential for OpenBao.
func OAuthRecordData(record OAuthSecretRecord) (map[string]any, error) {
	raw, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	return map[string]any{SecretRecordKey: string(raw)}, nil
}

// StoredOAuth reads and renews the credential of a connection that uses auth.
func StoredOAuth(client *http.Client, auth *agentzv1alpha1.MCPConnectionOAuthAuth) oauth.Stored[OAuthSecretRecord] {
	return oauth.Stored[OAuthSecretRecord]{
		Decode: func(data map[string]any) (OAuthSecretRecord, error) {
			var record OAuthSecretRecord
			raw, ok := data[SecretRecordKey].(string)
			if !ok {
				return record, oauth.ErrWithdrawn
			}
			if err := json.Unmarshal([]byte(raw), &record); err != nil {
				return record, errors.New("decode MCP credential")
			}
			return record, nil
		},
		Encode:  OAuthRecordData,
		Token:   func(record OAuthSecretRecord) *oauth2.Token { return record.Token },
		Renewal: func(record *OAuthSecretRecord) **oauth.Renewal { return &record.Renewal },
		Exchange: func(ctx context.Context, record OAuthSecretRecord) (OAuthSecretRecord, error) {
			token, scopes, err := oauth.Refresh(ctx, client, oauth.AuthConfig{
				TokenEndpoint: auth.TokenEndpoint,
				Resource:      auth.Resource,
				Scopes:        auth.Scopes,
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
		Revoke: func(ctx context.Context, record OAuthSecretRecord) error {
			return oauth.Revoke(ctx, client, record.Record)
		},
	}
}
