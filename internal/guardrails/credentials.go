package guardrails

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// supersededAnnotation lists replaced credentials that may still be projected.
// Unlike the spec, changing it neither rolls out a policy nor conflicts with an
// edit in progress.
const supersededAnnotation = "agentz.accuknox.com/superseded-credentials"

// CredentialData validates a provider's credentials and returns what its
// detector reads. Errors never contain a submitted value.
func CredentialData(provider api.GuardrailProvider, credentials gatewayapi.GuardrailCredentials) (map[string]any, error) {
	value := func(field *string) string {
		if field == nil {
			return ""
		}
		return *field
	}
	blank := func(field *string) bool { return strings.TrimSpace(value(field)) == "" }
	switch provider {
	case "AccuKnox", "OpenAI", "Webhook":
		if blank(credentials.ApiKey) {
			return nil, errors.New("a nonempty API key or bearer token is required")
		}
		return map[string]any{"token": *credentials.ApiKey}, nil
	case "Bedrock":
		if blank(credentials.AccessKeyId) || blank(credentials.SecretAccessKey) {
			return nil, errors.New("AWS credentials require both an access key ID and secret access key")
		}
		data := map[string]any{
			"accessKey": *credentials.AccessKeyId,
			"secretKey": *credentials.SecretAccessKey,
		}
		if credentials.SessionToken != nil {
			data["sessionToken"] = *credentials.SessionToken
		}
		return data, nil
	case "ModelArmor":
		if !json.Valid([]byte(value(credentials.GoogleCredentialsJson))) {
			return nil, errors.New("a Model Armor provider needs Google credentials as valid ADC credential JSON")
		}
		return map[string]any{"credentials.json": *credentials.GoogleCredentialsJson}, nil
	default:
		return nil, errors.New("unsupported guardrail provider")
	}
}

// Superseded returns the replaced credential revisions that were not removed yet.
func Superseded(connection *api.GuardrailConnection) []string {
	return strings.Fields(connection.Annotations[supersededAnnotation])
}

// Supersede remembers a replaced credential revision until SetSuperseded drops it.
func Supersede(connection *api.GuardrailConnection, revision string) {
	revisions := Superseded(connection)
	if !slices.Contains(revisions, revision) {
		SetSuperseded(connection, append(revisions, revision))
	}
}

// SetSuperseded replaces the revisions that still have to be removed.
func SetSuperseded(connection *api.GuardrailConnection, revisions []string) {
	if len(revisions) == 0 {
		delete(connection.Annotations, supersededAnnotation)
		return
	}
	if connection.Annotations == nil {
		connection.Annotations = map[string]string{}
	}
	connection.Annotations[supersededAnnotation] = strings.Join(revisions, " ")
}
