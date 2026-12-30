// Package inference owns provider validation, credential shapes, and runtime
// rendering for the tenant inference plane.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	credentialAPIKey             = "apiKey"
	credentialBearerToken        = "bearerToken"
	credentialServiceAccountJSON = "serviceAccountJSON"
	credentialAccessKey          = "accessKey"
	credentialSecretKey          = "secretKey"
	credentialSessionToken       = "sessionToken"
	credentialClientID           = "clientID"
	credentialTenantID           = "tenantID"
	credentialClientSecret       = "clientSecret"

	// SandboxByProviderIndex indexes Sandboxes by referenced provider ID.
	SandboxByProviderIndex = "spec.inference.models.provider"
)

var gatewayControlledHeaders = map[string]struct{}{
	"connection":          {},
	"content-encoding":    {},
	"content-length":      {},
	"content-type":        {},
	"cookie":              {},
	"forwarded":           {},
	"host":                {},
	"keep-alive":          {},
	"proxy-authenticate":  {},
	"proxy-authorization": {},
	"proxy-connection":    {},
	"set-cookie":          {},
	"te":                  {},
	"trailer":             {},
	"transfer-encoding":   {},
	"upgrade":             {},
	"x-forwarded-for":     {},
	"x-forwarded-host":    {},
	"x-forwarded-proto":   {},
}

var credentialHeaders = map[string]struct{}{
	"api-key":              {},
	"authorization":        {},
	"x-amz-security-token": {},
	"x-api-key":            {},
	"x-goog-api-key":       {},
}

var (
	headerNamePattern    = regexp.MustCompile(`^[a-z0-9!#$%&'*+.^_|~-]+$`)
	bedrockRegionPattern = regexp.MustCompile(`^[a-z]{2}(-gov)?-[a-z]+-[0-9]+$`)
	providerPathPattern  = regexp.MustCompile(`^/[^?#]*$`)
)

// Issue identifies one invalid provider input field.
type Issue struct {
	Field   string
	Message string
}

// CredentialValues is the complete typed write-only credential input surface.
type CredentialValues struct {
	APIKey             string `json:"api_key,omitempty"`
	BearerToken        string `json:"bearer_token,omitempty"`
	ServiceAccountJSON string `json:"service_account_json,omitempty"`
	AccessKey          string `json:"access_key,omitempty"`
	SecretKey          string `json:"secret_key,omitempty"`
	SessionToken       string `json:"session_token,omitempty"`
	ClientID           string `json:"client_id,omitempty"`
	TenantID           string `json:"tenant_id,omitempty"`
	ClientSecret       string `json:"client_secret,omitempty"`
}

// InputError reports one invalid write-only credential field without its value.
type InputError struct {
	Field   string
	Message string
}

// Error returns a safe credential validation error.
func (e *InputError) Error() string {
	return e.Field + ": " + e.Message
}

type serviceAccount struct {
	Type        string `json:"type"`
	ProjectID   string `json:"project_id"`
	PrivateKey  string `json:"private_key"`
	ClientEmail string `json:"client_email"`
	TokenURI    string `json:"token_uri"`
}

// ValidateProvider defensively validates the provider union and safe endpoint
// controls before admission or rendering.
func ValidateProvider(spec agentzv1alpha1.InferenceProviderSpec) []Issue {
	return ValidateProviderOnTarget(spec, networkpolicy.Destinations{})
}

// ValidateProviderOnTarget restricts private endpoints to opted-in providers on customer clusters.
func ValidateProviderOnTarget(spec agentzv1alpha1.InferenceProviderSpec, destinations networkpolicy.Destinations) []Issue {
	issues := []Issue{}
	if strings.TrimSpace(spec.CatalogProvider) == "" {
		issues = append(issues, Issue{Field: "catalog_provider", Message: "field is required"})
	}
	isCatalogEntry := slices.ContainsFunc(selectableCatalog, func(entry CatalogEntry) bool {
		return entry.ProviderID == spec.CatalogProvider && entry.Kind == spec.Kind
	})
	if !isCatalogEntry {
		issues = append(issues, Issue{
			Field:   "catalog_provider",
			Message: "provider and kind are not supported together",
		})
	}
	if strings.TrimSpace(spec.DisplayName) == "" {
		issues = append(issues, Issue{Field: "display_name", Message: "field is required"})
	}
	if len(spec.Models) == 0 && spec.OpenAICompatible == nil && spec.AnthropicCompatible == nil {
		issues = append(issues, Issue{Field: "models", Message: "at least one model is required"})
	}

	var arms int
	if spec.OpenAI != nil {
		arms++
	}
	if spec.Anthropic != nil {
		arms++
	}
	if spec.Gemini != nil {
		arms++
	}
	if spec.VertexAI != nil {
		arms++
	}
	if spec.Bedrock != nil {
		arms++
	}
	if spec.Azure != nil {
		arms++
	}
	if spec.OpenAICompatible != nil {
		arms++
	}
	if spec.AnthropicCompatible != nil {
		arms++
	}
	isSubscription := spec.Kind.IsSubscription()
	expectedArms := 1
	if isSubscription {
		expectedArms = 0
	}
	if arms != expectedArms {
		issues = append(issues, Issue{Field: "kind", Message: "provider configuration does not match kind"})
	}

	switch spec.Kind {
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
		if spec.CatalogProvider != "anthropic" {
			issues = append(issues, Issue{
				Field:   "catalog_provider",
				Message: "Claude subscriptions require the anthropic catalog",
			})
		}
	case agentzv1alpha1.InferenceProviderKindOpenAICodex:
		if spec.CatalogProvider != "openai" {
			issues = append(issues, Issue{
				Field:   "catalog_provider",
				Message: "openai codex requires the openai catalog",
			})
		}
	case agentzv1alpha1.InferenceProviderKindOpenAI,
		agentzv1alpha1.InferenceProviderKindAnthropic,
		agentzv1alpha1.InferenceProviderKindGemini:
		issues = append(issues, ValidateProviderEndpoint(spec, destinations)...)
	case agentzv1alpha1.InferenceProviderKindVertexAI:
		if spec.VertexAI == nil || arms != 1 {
			issues = append(issues, Issue{Field: "vertex_ai", Message: "configuration must match kind"})
			break
		}
		if strings.TrimSpace(spec.VertexAI.Project) == "" {
			issues = append(issues, Issue{Field: "vertex_ai.project", Message: "field is required"})
		}
		if strings.TrimSpace(spec.VertexAI.Region) == "" {
			issues = append(issues, Issue{Field: "vertex_ai.region", Message: "field is required"})
		}
	case agentzv1alpha1.InferenceProviderKindBedrock:
		if spec.Bedrock == nil || arms != 1 {
			issues = append(issues, Issue{Field: "bedrock", Message: "configuration must match kind"})
			break
		}
		if !bedrockRegionPattern.MatchString(spec.Bedrock.Region) {
			issues = append(issues, Issue{Field: "bedrock.region", Message: "must be a valid AWS region"})
		}
		usesAccessKey := spec.Bedrock.AuthMode == agentzv1alpha1.BedrockAuthModeAccessKey
		usesBearerToken := spec.Bedrock.AuthMode == agentzv1alpha1.BedrockAuthModeBearerToken
		if !usesAccessKey && !usesBearerToken {
			issues = append(issues, Issue{Field: "bedrock.auth_mode", Message: "unsupported authentication mode"})
		}
	case agentzv1alpha1.InferenceProviderKindAzure:
		if spec.Azure == nil || arms != 1 {
			issues = append(issues, Issue{Field: "azure", Message: "configuration must match kind"})
			break
		}
		if strings.TrimSpace(spec.Azure.ResourceName) == "" {
			issues = append(issues, Issue{Field: "azure.resource_name", Message: "field is required"})
		}
		foundry := spec.Azure.ResourceType == agentzv1alpha1.AzureResourceTypeFoundry
		if foundry && strings.TrimSpace(spec.Azure.Project) == "" {
			issues = append(issues, Issue{Field: "azure.project", Message: "field is required for Foundry"})
		}
		if spec.Azure.ResourceType == agentzv1alpha1.AzureResourceTypeOpenAI && spec.Azure.Project != "" {
			issues = append(issues, Issue{Field: "azure.project", Message: "field is valid only for Foundry"})
		}
	case agentzv1alpha1.InferenceProviderKindOpenAICompatible,
		agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		cfg := Compatible(spec)
		field := "openai_compatible"
		if spec.Kind == agentzv1alpha1.InferenceProviderKindAnthropicCompatible {
			field = "anthropic_compatible"
		}
		if cfg == nil || arms != 1 {
			issues = append(issues, Issue{Field: field, Message: "configuration must match kind"})
			break
		}
		issues = append(issues, ValidateProviderEndpoint(spec, destinations)...)
		if cfg.Path != "" && cfg.PathPrefix != "" {
			issues = append(issues, Issue{
				Field:   field + ".path_prefix",
				Message: "path and path prefix are mutually exclusive",
			})
		}
		if cfg.Path != "" && !providerPathPattern.MatchString(cfg.Path) {
			issues = append(issues, Issue{
				Field:   field + ".path",
				Message: "must be an absolute path without query or fragment",
			})
		}
		if cfg.PathPrefix != "" && !providerPathPattern.MatchString(cfg.PathPrefix) {
			issues = append(issues, Issue{
				Field:   field + ".path_prefix",
				Message: "must be an absolute path without query or fragment",
			})
		}
		declared := map[agentgatewayv1alpha1.ProviderFormat]bool{}
		for i, format := range cfg.Formats {
			if declared[format.Type] {
				issues = append(issues, Issue{
					Field:   fmt.Sprintf("%s.formats.%d.type", field, i),
					Message: "format must be unique",
				})
			}
			declared[format.Type] = true
		}
		if cfg.AuthMode == agentzv1alpha1.CompatibleProviderAuthModeAPIKey && cfg.AuthHeader == "" {
			issues = append(issues, Issue{Field: field + ".auth_header", Message: "field is required"})
		}
		authDisabled := cfg.AuthMode == agentzv1alpha1.CompatibleProviderAuthModeNone
		hasAuthSettings := cfg.AuthHeader != "" || cfg.AuthPrefix != ""
		if authDisabled && hasAuthSettings {
			issues = append(issues, Issue{
				Field:   field + ".auth_mode",
				Message: "authentication settings require api-key authentication",
			})
		}
		if strings.ContainsFunc(cfg.AuthPrefix, invalidHeaderRune) {
			issues = append(issues, Issue{
				Field:   field + ".auth_prefix",
				Message: "must not contain invalid header control characters",
			})
		}
		if cfg.AuthHeader != "" {
			invalidHeader := cfg.AuthHeader != strings.ToLower(cfg.AuthHeader) ||
				!headerNamePattern.MatchString(cfg.AuthHeader)
			if invalidHeader {
				issues = append(issues, Issue{
					Field:   field + ".auth_header",
					Message: "must be a valid lowercase header name",
				})
			}
			if _, forbidden := gatewayControlledHeaders[cfg.AuthHeader]; forbidden {
				issues = append(issues, Issue{
					Field:   field + ".auth_header",
					Message: "header is controlled by the gateway",
				})
			}
		}
		seen := make(map[string]struct{}, len(cfg.Headers))
		for i, header := range cfg.Headers {
			headerField := fmt.Sprintf("%s.headers.%d.name", field, i)
			if header.Name != strings.ToLower(header.Name) {
				issues = append(issues, Issue{Field: headerField, Message: "header name must be lowercase"})
			}
			if !headerNamePattern.MatchString(header.Name) {
				issues = append(issues, Issue{Field: headerField, Message: "must be a valid header name"})
			}
			if len(header.Value) < 1 || len(header.Value) > 1024 {
				issues = append(issues, Issue{
					Field:   fmt.Sprintf("%s.headers.%d.value", field, i),
					Message: "must contain between 1 and 1024 characters",
				})
			}
			if strings.ContainsFunc(header.Value, invalidHeaderRune) {
				issues = append(issues, Issue{
					Field:   fmt.Sprintf("%s.headers.%d.value", field, i),
					Message: "must not contain invalid header control characters",
				})
			}
			if _, exists := seen[header.Name]; exists {
				issues = append(issues, Issue{Field: headerField, Message: "header name must be unique"})
			}
			seen[header.Name] = struct{}{}
			_, controlled := gatewayControlledHeaders[header.Name]
			_, credential := credentialHeaders[header.Name]
			if header.Name == cfg.AuthHeader {
				issues = append(issues, Issue{Field: headerField, Message: "header conflicts with authentication"})
				continue
			}
			if controlled || credential {
				issues = append(issues, Issue{Field: headerField, Message: "header is controlled by the gateway"})
			}
		}
	default:
		issues = append(issues, Issue{Field: "kind", Message: "unsupported provider kind"})
	}

	seenModels := make(map[string]struct{}, len(spec.Models))
	for i, model := range spec.Models {
		field := fmt.Sprintf("models.%d", i)
		if strings.TrimSpace(model.ID) == "" {
			issues = append(issues, Issue{Field: field + ".id", Message: "field is required"})
		}
		if _, exists := seenModels[model.ID]; exists {
			issues = append(issues, Issue{Field: field + ".id", Message: "model id must be unique"})
		}
		seenModels[model.ID] = struct{}{}
		if strings.TrimSpace(model.DisplayName) == "" {
			issues = append(issues, Issue{Field: field + ".display_name", Message: "field is required"})
		}
		chat := ChatModel(model)
		if len(model.Modalities.Input) == 0 || chat && len(model.Modalities.Output) == 0 {
			issues = append(issues, Issue{Field: field + ".modalities", Message: "input and output are required"})
		}
		if model.Limits.Context < 1 || model.Limits.Output < 0 || chat && model.Limits.Output == 0 {
			issues = append(issues, Issue{Field: field + ".limits", Message: "context and output must be positive"})
		}
		if model.Limits.Output > model.Limits.Context {
			issues = append(issues, Issue{Field: field + ".limits.output", Message: "cannot exceed context"})
		}
		if model.Limits.Input != nil && *model.Limits.Input > model.Limits.Context {
			issues = append(issues, Issue{Field: field + ".limits.input", Message: "cannot exceed context"})
		}
		if model.Limits.Input != nil && *model.Limits.Input < 1 {
			issues = append(issues, Issue{Field: field + ".limits.input", Message: "must be positive"})
		}
		if model.Catalog != nil && model.Catalog.Provider != spec.CatalogProvider {
			issues = append(issues, Issue{
				Field:   field + ".catalog_provider",
				Message: "must match the provider catalog",
			})
		}
		if isSubscription && model.API == nil {
			issues = append(issues, Issue{
				Field:   field + ".api",
				Message: "subscription models require a discovered api",
			})
		}
		wrongClaudeAPI := model.API != nil && *model.API != agentzv1alpha1.InferenceModelAPIMessages
		if spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription && wrongClaudeAPI {
			issues = append(issues, Issue{
				Field:   field + ".api",
				Message: "Claude subscriptions require the Messages API",
			})
		}
		if !isSubscription && model.API != nil {
			issues = append(issues, Issue{
				Field:   field + ".api",
				Message: "api is managed only for subscription models",
			})
		}
	}
	return issues
}

// invalidHeaderRune reports a control character a header value cannot carry.
func invalidHeaderRune(r rune) bool {
	return r == 0x7f || (r < 0x20 && r != '\t')
}

// SelectedProviderKey resolves a direct model reference against the namespace's provider selection.
func SelectedProviderKey(ctx context.Context, reader client.Reader, namespace string, ref agentzv1alpha1.InferenceModelRef) (client.ObjectKey, error) {
	ns, err := scope.SelectedNamespace(ctx, reader, namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
		Name:  ref.Provider,
	})
	return client.ObjectKey{Namespace: ns, Name: ref.Provider}, err
}

func providerScopeUnavailable(err error) bool {
	return errors.Is(err, scope.ErrNotSelected) || errors.Is(err, scope.ErrInvalidScope) || apierrors.IsNotFound(err)
}

// ValidateModelRemoval rejects removal of models referenced by Pools or Sandboxes.
func ValidateModelRemoval(ctx context.Context, reader client.Reader, current, desired *agentzv1alpha1.InferenceProvider) ([]Issue, error) {
	removed := make(map[string]bool, len(current.Spec.Models))
	for _, model := range current.Spec.Models {
		removed[model.ID] = true
	}
	for _, model := range desired.Spec.Models {
		delete(removed, model.ID)
	}
	if len(removed) == 0 {
		return nil, nil
	}

	org, err := scope.Namespace(ctx, reader, current.Namespace, agentzv1alpha1.ResourceScopeOrganisation)
	if err != nil {
		return nil, fmt.Errorf("resolve provider scope: %w", err)
	}
	ns := client.InNamespace(current.Namespace)
	providerScope := agentzv1alpha1.ResourceScopeWorkspace
	if org == current.Namespace {
		ns = client.InNamespace("")
		providerScope = agentzv1alpha1.ResourceScopeOrganisation
	}
	selected := map[string]bool{}
	inherited := map[string]bool{}
	record := func(source client.Object, ref agentzv1alpha1.InferenceModelRef, names map[string][]string) error {
		if ref.Scope != providerScope || ref.Provider != current.Name || !removed[ref.Model] {
			return nil
		}
		namespace := source.GetNamespace()
		if namespace == current.Namespace {
			names[ref.Model] = append(names[ref.Model], source.GetName())
			return nil
		}
		if _, checked := selected[namespace]; !checked {
			key, err := SelectedProviderKey(ctx, reader, namespace, ref)
			if err != nil && !providerScopeUnavailable(err) {
				return fmt.Errorf("resolve provider reference: %w", err)
			}
			selected[namespace] = err == nil && key.Namespace == current.Namespace
		}
		if selected[namespace] {
			inherited[ref.Model] = true
		}
		return nil
	}

	var pools agentzv1alpha1.InferencePoolList
	err = reader.List(ctx, &pools, ns, client.MatchingFields{PoolByProviderIndex: current.Name})
	if err != nil {
		return nil, fmt.Errorf("list pools referencing provider model: %w", err)
	}
	poolNames := map[string][]string{}
	for i := range pools.Items {
		pool := &pools.Items[i]
		for _, ref := range pool.Spec.Members {
			if err := record(pool, agentzv1alpha1.InferenceModelRef(ref), poolNames); err != nil {
				return nil, err
			}
		}
	}
	sandboxNames := map[string][]string{}
	if len(poolNames) < len(removed) {
		var sandboxes agentzv1alpha1.SandboxList
		err = reader.List(ctx, &sandboxes, ns, client.MatchingFields{SandboxByProviderIndex: current.Name})
		if err != nil {
			return nil, fmt.Errorf("list sandboxes referencing provider model: %w", err)
		}
		for i := range sandboxes.Items {
			sandbox := &sandboxes.Items[i]
			for _, ref := range sandbox.Spec.Inference.Models {
				if err := record(sandbox, ref, sandboxNames); err != nil {
					return nil, err
				}
			}
		}
	}
	var issues []Issue
	for _, model := range current.Spec.Models {
		kind, names := "pools", poolNames[model.ID]
		if len(names) == 0 {
			kind, names = "sandboxes", sandboxNames[model.ID]
		}
		var message string
		switch {
		case len(names) > 0:
			slices.Sort(names)
			message = fmt.Sprintf("model %q is referenced by %s %v", model.ID, kind, names)
		case inherited[model.ID]:
			message = fmt.Sprintf("model %q is referenced by a workspace", model.ID)
		default:
			continue
		}
		issues = append(issues, Issue{Field: "models", Message: message})
	}
	return issues, nil
}

// ValidateProviderEndpoint applies the same destination rules on admission and
// when serving an existing provider, independently of the selected model.
func ValidateProviderEndpoint(spec agentzv1alpha1.InferenceProviderSpec, destinations networkpolicy.Destinations) []Issue {
	var field string
	switch spec.Kind {
	case agentzv1alpha1.InferenceProviderKindOpenAI:
		field = "openai"
		if cfg := spec.OpenAI; cfg != nil {
			return validateEndpointURL(field, cfg.BaseURL, cfg.AllowPrivateEndpoint, cfg.SkipTLSVerify, destinations)
		}
	case agentzv1alpha1.InferenceProviderKindAnthropic:
		field = "anthropic"
		if cfg := spec.Anthropic; cfg != nil {
			return validateEndpointURL(field, cfg.BaseURL, cfg.AllowPrivateEndpoint, cfg.SkipTLSVerify, destinations)
		}
	case agentzv1alpha1.InferenceProviderKindGemini:
		field = "gemini"
		if cfg := spec.Gemini; cfg != nil {
			return validateEndpointURL(field, cfg.BaseURL, cfg.AllowPrivateEndpoint, cfg.SkipTLSVerify, destinations)
		}
	case agentzv1alpha1.InferenceProviderKindOpenAICompatible, agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		field = "openai_compatible"
		if spec.Kind == agentzv1alpha1.InferenceProviderKindAnthropicCompatible {
			field = "anthropic_compatible"
		}
		cfg := Compatible(spec)
		if cfg == nil {
			break
		}
		if cfg.BaseURL == "" {
			return []Issue{{
				Field:   field + ".base_url",
				Message: "must be an absolute endpoint url",
			}}
		}
		return validateEndpointURL(field, cfg.BaseURL, cfg.AllowPrivateEndpoint, cfg.SkipTLSVerify, destinations)
	default:
		return nil
	}
	return []Issue{{Field: field, Message: "configuration must match kind"}}
}

func validateEndpointURL(field, value string, allowPrivate, skipTLSVerify bool, destinations networkpolicy.Destinations) []Issue {
	if allowPrivate && !destinations.Private {
		return []Issue{{
			Field:   field + ".allow_private_endpoint",
			Message: "private endpoints require a customer cluster",
		}}
	}
	if value == "" {
		return nil
	}
	destinations.Private = allowPrivate
	field += ".base_url"
	issues := []Issue{}
	parsed, err := url.Parse(value)
	if err != nil || !parsed.IsAbs() || parsed.Hostname() == "" {
		return []Issue{{Field: field, Message: "must be an absolute endpoint url"}}
	}
	if parsed.User != nil {
		issues = append(issues, Issue{Field: field, Message: "embedded credentials are forbidden"})
	}
	if parsed.Port() != "" {
		port, err := strconv.Atoi(parsed.Port())
		if err != nil || port < 1 || port > 65535 {
			issues = append(issues, Issue{Field: field, Message: "port must be between 1 and 65535"})
		}
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		issues = append(issues, Issue{Field: field, Message: "query and fragment are forbidden"})
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		issues = append(issues, Issue{Field: field, Message: "scheme must be http or https"})
	}
	if err := destinations.CheckHost(parsed.Hostname()); err != nil {
		issues = append(issues, Issue{Field: field, Message: "host " + err.Error()})
	}
	if parsed.Scheme == "http" && skipTLSVerify {
		issues = append(issues, Issue{Field: field, Message: "tls verification does not apply to http"})
	}
	return issues
}

// CredentialsForCreate validates and returns the complete OpenBao record for a
// newly created provider. A nil record means credentials are not required.
func CredentialsForCreate(spec agentzv1alpha1.InferenceProviderSpec, values CredentialValues) (map[string]any, error) {
	record, changed, err := CredentialsForUpdate(spec, values)
	if err != nil {
		return nil, err
	}
	isCompatible := spec.Kind == agentzv1alpha1.InferenceProviderKindOpenAICompatible ||
		spec.Kind == agentzv1alpha1.InferenceProviderKindAnthropicCompatible
	if !changed && !isCompatible {
		return nil, &InputError{Field: "credentials", Message: "complete credentials are required"}
	}
	cfg := spec.OpenAICompatible
	if spec.AnthropicCompatible != nil {
		cfg = spec.AnthropicCompatible
	}
	if !changed && cfg != nil && cfg.AuthMode == agentzv1alpha1.CompatibleProviderAuthModeAPIKey {
		return nil, &InputError{Field: "credentials.api_key", Message: "field is required"}
	}
	return record, nil
}

// CredentialsForUpdate validates complete replacement semantics. A nil record
// and false changed result means the stored record must remain untouched.
func CredentialsForUpdate(spec agentzv1alpha1.InferenceProviderSpec, values CredentialValues) (map[string]any, bool, error) {
	hasAPIKey := strings.TrimSpace(values.APIKey) != ""
	hasBearerToken := strings.TrimSpace(values.BearerToken) != ""
	hasServiceAccount := strings.TrimSpace(values.ServiceAccountJSON) != ""
	hasAWS := strings.TrimSpace(values.AccessKey) != "" || strings.TrimSpace(values.SecretKey) != "" ||
		strings.TrimSpace(values.SessionToken) != ""
	hasAzure := strings.TrimSpace(values.ClientID) != "" || strings.TrimSpace(values.TenantID) != "" ||
		strings.TrimSpace(values.ClientSecret) != ""

	switch spec.Kind {
	case agentzv1alpha1.InferenceProviderKindOpenAICodex, agentzv1alpha1.InferenceProviderKindClaudeSubscription:
		if hasAPIKey || hasBearerToken || hasServiceAccount || hasAWS || hasAzure {
			return nil, false, &InputError{
				Field:   "credentials",
				Message: "subscription credentials require an oauth ticket",
			}
		}
		return nil, false, nil
	case agentzv1alpha1.InferenceProviderKindOpenAI,
		agentzv1alpha1.InferenceProviderKindAnthropic,
		agentzv1alpha1.InferenceProviderKindGemini:
		if hasBearerToken || hasServiceAccount || hasAWS || hasAzure {
			return nil, false, &InputError{
				Field:   "credentials",
				Message: "credential shape does not match provider kind",
			}
		}
		if !hasAPIKey {
			return nil, false, nil
		}
		return map[string]any{credentialAPIKey: values.APIKey}, true, nil
	case agentzv1alpha1.InferenceProviderKindVertexAI:
		if hasAPIKey || hasBearerToken || hasAWS || hasAzure {
			return nil, false, &InputError{
				Field:   "credentials",
				Message: "credential shape does not match provider kind",
			}
		}
		if !hasServiceAccount {
			return nil, false, nil
		}
		var account serviceAccount
		if err := json.Unmarshal([]byte(values.ServiceAccountJSON), &account); err != nil {
			return nil, false, &InputError{
				Field:   "credentials.service_account_json",
				Message: "must be valid json",
			}
		}
		isComplete := account.Type == "service_account" && account.ProjectID != "" &&
			account.PrivateKey != "" && account.ClientEmail != "" && account.TokenURI != ""
		if !isComplete {
			return nil, false, &InputError{
				Field:   "credentials.service_account_json",
				Message: "must be a complete service-account document",
			}
		}
		return map[string]any{credentialServiceAccountJSON: values.ServiceAccountJSON}, true, nil
	case agentzv1alpha1.InferenceProviderKindBedrock:
		if hasAPIKey || hasServiceAccount || hasAzure {
			return nil, false, &InputError{
				Field:   "credentials",
				Message: "credential shape does not match provider kind",
			}
		}
		if spec.Bedrock == nil {
			return nil, false, &InputError{Field: "bedrock", Message: "configuration must match provider kind"}
		}
		if spec.Bedrock.AuthMode == agentzv1alpha1.BedrockAuthModeBearerToken {
			if hasAWS {
				return nil, false, &InputError{
					Field:   "credentials",
					Message: "credential shape does not match authentication mode",
				}
			}
			if !hasBearerToken {
				return nil, false, nil
			}
			return map[string]any{credentialBearerToken: values.BearerToken}, true, nil
		}
		if hasBearerToken {
			return nil, false, &InputError{
				Field:   "credentials",
				Message: "credential shape does not match authentication mode",
			}
		}
		if !hasAWS {
			return nil, false, nil
		}
		if strings.TrimSpace(values.AccessKey) == "" || strings.TrimSpace(values.SecretKey) == "" {
			return nil, false, &InputError{
				Field:   "credentials",
				Message: "access key and secret key are required together",
			}
		}
		record := map[string]any{
			credentialAccessKey: values.AccessKey,
			credentialSecretKey: values.SecretKey,
		}
		if values.SessionToken != "" {
			record[credentialSessionToken] = values.SessionToken
		}
		return record, true, nil
	case agentzv1alpha1.InferenceProviderKindAzure:
		if spec.Azure == nil {
			return nil, false, &InputError{Field: "azure", Message: "configuration must match provider kind"}
		}
		if spec.Azure.AuthMode == agentzv1alpha1.AzureAuthModeAPIKey {
			if hasBearerToken || hasServiceAccount || hasAWS || hasAzure {
				return nil, false, &InputError{
					Field:   "credentials",
					Message: "credential shape does not match authentication mode",
				}
			}
			if !hasAPIKey {
				return nil, false, nil
			}
			return map[string]any{credentialAPIKey: values.APIKey}, true, nil
		}
		if hasAPIKey || hasBearerToken || hasServiceAccount || hasAWS {
			return nil, false, &InputError{
				Field:   "credentials",
				Message: "credential shape does not match authentication mode",
			}
		}
		if !hasAzure {
			return nil, false, nil
		}
		isComplete := strings.TrimSpace(values.ClientID) != "" &&
			strings.TrimSpace(values.TenantID) != "" &&
			strings.TrimSpace(values.ClientSecret) != ""
		if !isComplete {
			return nil, false, &InputError{
				Field:   "credentials",
				Message: "client id, tenant id, and client secret are required together",
			}
		}
		return map[string]any{
			credentialClientID:     values.ClientID,
			credentialTenantID:     values.TenantID,
			credentialClientSecret: values.ClientSecret,
		}, true, nil
	case agentzv1alpha1.InferenceProviderKindOpenAICompatible,
		agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		cfg := spec.OpenAICompatible
		field := "openai_compatible"
		if spec.Kind == agentzv1alpha1.InferenceProviderKindAnthropicCompatible {
			cfg = spec.AnthropicCompatible
			field = "anthropic_compatible"
		}
		if cfg == nil {
			return nil, false, &InputError{Field: field, Message: "configuration must match provider kind"}
		}
		if hasBearerToken || hasServiceAccount || hasAWS || hasAzure {
			return nil, false, &InputError{
				Field:   "credentials",
				Message: "credential shape does not match provider kind",
			}
		}
		if cfg.AuthMode == agentzv1alpha1.CompatibleProviderAuthModeNone {
			if hasAPIKey {
				return nil, false, &InputError{
					Field:   "credentials",
					Message: "credentials are forbidden for no-auth providers",
				}
			}
			return nil, false, nil
		}
		if !hasAPIKey {
			return nil, false, nil
		}
		return map[string]any{credentialAPIKey: values.APIKey}, true, nil
	default:
		return nil, false, &InputError{Field: "kind", Message: "unsupported provider kind"}
	}
}

// IndexSandboxes registers the direct provider reference index.
func IndexSandboxes(ctx context.Context, idx client.FieldIndexer) error {
	return idx.IndexField(ctx, &agentzv1alpha1.Sandbox{}, SandboxByProviderIndex, func(obj client.Object) []string {
		sandbox := obj.(*agentzv1alpha1.Sandbox)
		values := make([]string, 0, len(sandbox.Spec.Inference.Models))
		seen := make(map[string]struct{}, len(sandbox.Spec.Inference.Models))
		for _, model := range sandbox.Spec.Inference.Models {
			if model.Provider == agentzv1alpha1.InferencePoolProvider {
				continue
			}
			if _, exists := seen[model.Provider]; exists {
				continue
			}
			seen[model.Provider] = struct{}{}
			values = append(values, model.Provider)
		}
		return values
	})
}
