package inference

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	modelsDevURL      = "https://models.dev/api.json"
	modelsDevMaxBytes = 8 << 20
	catalogLifetime   = 24 * time.Hour

	// OpenAI gates model availability by the advertised Codex client version.
	openAICodexVersion = "0.171.0"
)

// CatalogProvenance identifies the source of model suggestions.
type CatalogProvenance string

const (
	// CatalogProvenanceLive identifies a successful Models.dev response.
	CatalogProvenanceLive CatalogProvenance = "live"
	// CatalogProvenanceCache identifies the last successful parsed response.
	CatalogProvenanceCache CatalogProvenance = "cache"
	// CatalogProvenanceSnapshot identifies the reviewed embedded fallback.
	CatalogProvenanceSnapshot CatalogProvenance = "snapshot"
)

type catalogProvider struct {
	NPM    string                  `json:"npm"`
	Models map[string]catalogModel `json:"models"`
}

type catalogModel struct {
	ID          string                                  `json:"id"`
	Type        string                                  `json:"type"`
	Name        string                                  `json:"name"`
	Attachment  bool                                    `json:"attachment"`
	Reasoning   bool                                    `json:"reasoning"`
	ToolCall    bool                                    `json:"tool_call"`
	Temperature bool                                    `json:"temperature"`
	Modalities  agentzv1alpha1.InferenceModelModalities `json:"modalities"`
	Limit       agentzv1alpha1.InferenceModelLimits     `json:"limit"`
	Provider    *catalogModelProvider                   `json:"provider"`
}

// catalogTypeEndpoints maps a Models.dev model type to the endpoints serving
// it, as agentgateway's catalog importer does. Chat models have no type or the
// chat type; models of other types serve endpoints AgentZ cannot describe.
var catalogTypeEndpoints = map[string][]agentzv1alpha1.InferenceModelEndpoint{
	"":              nil,
	"chat":          nil,
	"embedding":     {"/embeddings"},
	"reranking":     {"/rerank"},
	"image":         {"/images/generations", "/images/edits"},
	"speech":        {"/audio/speech"},
	"transcription": {"/audio/transcriptions"},
}

type catalogModelProvider struct {
	NPM string `json:"npm"`
}

type codexModelsResponse struct {
	Models []codexModel `json:"models"`
}

type codexModel struct {
	Slug             string                                  `json:"slug"`
	DisplayName      string                                  `json:"display_name"`
	Visibility       string                                  `json:"visibility"`
	Priority         int                                     `json:"priority"`
	ContextWindow    *int32                                  `json:"context_window"`
	MaxContextWindow *int32                                  `json:"max_context_window"`
	InputModalities  []agentzv1alpha1.InferenceModelModality `json:"input_modalities"`
}

// Catalog fetches and retains a parsed Models.dev projection.
type Catalog struct {
	client       *http.Client
	url          string
	mu           sync.Mutex
	providers    map[string]catalogProvider
	fetchedAt    time.Time
	etag         string
	lastModified string
}

// CatalogEntry is one selectable provider and configuration kind.
type CatalogEntry struct {
	ProviderID      string
	Name            string
	Kind            agentzv1alpha1.InferenceProviderKind
	BaseURL         string
	BaseURLTemplate string
	AuthHeader      string
	AuthPrefix      string
	Doc             string
	Formats         []agentgatewayv1alpha1.ProviderFormatConfig
}

// NewCatalog creates a bounded Models.dev catalog client. A nil client uses a
// five-second HTTP timeout.
func NewCatalog(client *http.Client) *Catalog {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	return &Catalog{client: client, url: modelsDevURL}
}

var selectableCatalog = func() []CatalogEntry {
	custom := []CatalogEntry{
		{
			ProviderID: "custom",
			Name:       "Custom OpenAI-compatible",
			Kind:       agentzv1alpha1.InferenceProviderKindOpenAICompatible,
			AuthHeader: "authorization",
			AuthPrefix: "Bearer ",
		},
		{
			ProviderID: "custom",
			Name:       "Custom Anthropic-compatible",
			Kind:       agentzv1alpha1.InferenceProviderKindAnthropicCompatible,
			AuthHeader: "x-api-key",
		},
	}
	claude := CatalogEntry{
		ProviderID: "anthropic",
		Name:       "Claude subscription",
		Kind:       agentzv1alpha1.InferenceProviderKindClaudeSubscription,
	}
	entries := slices.Concat(custom, catalogEntries, []CatalogEntry{claude})
	slices.SortStableFunc(entries[len(custom):], func(a, b CatalogEntry) int {
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	for i := range entries {
		if entries[i].Formats == nil {
			entries[i].Formats = defaultFormats[entries[i].Kind]
		}
	}
	return entries
}()

// Entries returns the pinned supported catalog variants matching query.
func (c *Catalog) Entries(query string) (string, []CatalogEntry) {
	query = strings.ToLower(strings.TrimSpace(query))
	entries := make([]CatalogEntry, 0, len(selectableCatalog))
	for _, entry := range selectableCatalog {
		if strings.Contains(strings.ToLower(entry.Name), query) || strings.Contains(entry.ProviderID, query) {
			entries = append(entries, entry)
		}
	}
	return catalogCommit, entries
}

// Suggestions returns models for one pinned provider/runtime variant and
// reports whether they came from the live response, cache, or snapshot.
func (c *Catalog) Suggestions(ctx context.Context, providerID string, providerKind agentzv1alpha1.InferenceProviderKind) ([]agentzv1alpha1.InferenceModel, CatalogProvenance, error) {
	supported := slices.ContainsFunc(selectableCatalog, func(entry CatalogEntry) bool {
		return entry.ProviderID == providerID && entry.Kind == providerKind
	})
	if !supported {
		return nil, "", fmt.Errorf("unsupported provider %q with kind %q", providerID, providerKind)
	}
	if providerID == "custom" {
		return []agentzv1alpha1.InferenceModel{}, CatalogProvenanceSnapshot, nil
	}
	if providerKind != agentzv1alpha1.InferenceProviderKindClaudeSubscription {
		return c.loadSuggestions(ctx, providerID, providerKind)
	}
	models, provenance, err := c.loadSuggestions(ctx, providerID, agentzv1alpha1.InferenceProviderKindAnthropic)
	for i := range models {
		models[i].API = new(agentzv1alpha1.InferenceModelAPIMessages)
	}
	return models, provenance, err
}

func (c *Catalog) loadSuggestions(ctx context.Context, providerID string, providerKind agentzv1alpha1.InferenceProviderKind) ([]agentzv1alpha1.InferenceModel, CatalogProvenance, error) {
	c.mu.Lock()
	if c.providers != nil && time.Since(c.fetchedAt) < catalogLifetime {
		models := modelsFromCatalog(c.providers[providerID], providerID, providerKind)
		c.mu.Unlock()
		return models, CatalogProvenanceCache, nil
	}
	etag := c.etag
	lastModified := c.lastModified
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, "", fmt.Errorf("create models.dev request: %w", err)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}
	resp, err := c.client.Do(req)
	if err == nil {
		defer resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusNotModified:
			c.mu.Lock()
			if c.providers != nil {
				c.fetchedAt = time.Now()
				models := modelsFromCatalog(c.providers[providerID], providerID, providerKind)
				c.mu.Unlock()
				return models, CatalogProvenanceCache, nil
			}
			c.mu.Unlock()
			err = errors.New("models.dev returned not modified without a cached catalog")
		case http.StatusOK:
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, modelsDevMaxBytes+1))
			switch {
			case readErr != nil:
				err = fmt.Errorf("read models.dev response: %w", readErr)
			case len(body) > modelsDevMaxBytes:
				err = fmt.Errorf("models.dev response exceeds %d bytes", modelsDevMaxBytes)
			default:
				providers := map[string]catalogProvider{}
				decodeErr := json.Unmarshal(body, &providers)
				if decodeErr != nil {
					err = fmt.Errorf("decode models.dev response: %w", decodeErr)
					break
				}
				c.mu.Lock()
				c.providers = providers
				c.fetchedAt = time.Now()
				c.etag = resp.Header.Get("ETag")
				c.lastModified = resp.Header.Get("Last-Modified")
				c.mu.Unlock()
				return modelsFromCatalog(providers[providerID], providerID, providerKind), CatalogProvenanceLive, nil
			}
		default:
			err = fmt.Errorf("models.dev returned %s", resp.Status)
		}
	}
	c.mu.Lock()
	if c.providers != nil && time.Since(c.fetchedAt) < catalogLifetime {
		models := modelsFromCatalog(c.providers[providerID], providerID, providerKind)
		c.mu.Unlock()
		return models, CatalogProvenanceCache, nil
	}
	c.mu.Unlock()
	models := slices.Clone(catalogSnapshot[providerID])
	if models == nil {
		models = []agentzv1alpha1.InferenceModel{}
	}
	for i := range models {
		models[i] = *models[i].DeepCopy()
	}
	return models, CatalogProvenanceSnapshot, err
}

// SubscriptionModels verifies credentials and returns provider model metadata.
// Codex supplies an entitlement list; Claude uses Anthropic catalog metadata,
// matching CLIProxyAPI's catalog approach.
func (c *Catalog) SubscriptionModels(ctx context.Context, record SubscriptionRecord) ([]agentzv1alpha1.InferenceModel, CatalogProvenance, error) {
	if record.Token == nil || strings.TrimSpace(record.Token.AccessToken) == "" {
		return nil, "", fmt.Errorf("subscription access token is unavailable")
	}
	if record.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
		payload, err := claudeOAuthRequest(ctx, c.client, http.MethodGet, "https://api.anthropic.com/api/oauth/profile", record.Token.AccessToken, nil)
		if err != nil {
			return nil, "", fmt.Errorf("verify Claude subscription: %w", err)
		}
		var profile claudeProfile
		if err := json.Unmarshal(payload, &profile); err != nil {
			return nil, "", fmt.Errorf("decode Claude subscription profile: %w", err)
		}
		if profile.Account.UUID == "" {
			return nil, "", errors.New("claude subscription profile has no account UUID")
		}
		_, err = claudeOAuthRequest(ctx, c.client, http.MethodGet, "https://api.anthropic.com/api/oauth/claude_cli/roles", record.Token.AccessToken, nil)
		if err != nil {
			return nil, "", fmt.Errorf("verify Claude subscription roles: %w", err)
		}
		return c.Suggestions(ctx, "anthropic", record.Kind)
	}
	if record.Kind != agentzv1alpha1.InferenceProviderKindOpenAICodex {
		return nil, "", fmt.Errorf("provider kind %q is not subscription-backed", record.Kind)
	}
	if strings.TrimSpace(record.AccountID) == "" {
		return nil, "", fmt.Errorf("openai codex account id is unavailable")
	}
	baseline, provenance, catalogErr := c.Suggestions(
		ctx,
		"openai",
		agentzv1alpha1.InferenceProviderKindOpenAICodex,
	)
	endpoint := OpenAICodexModelsEndpoint + "?client_version=" + openAICodexVersion
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", fmt.Errorf("create openai codex models request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+record.Token.AccessToken)
	req.Header.Set("ChatGPT-Account-ID", record.AccountID)
	req.Header.Set("Version", openAICodexVersion)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("fetch openai codex models: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, "", fmt.Errorf("fetch openai codex models: upstream returned %s", resp.Status)
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, modelsDevMaxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read openai codex models: %w", err)
	}
	if len(payload) > modelsDevMaxBytes {
		return nil, "", fmt.Errorf("read openai codex models: response exceeds %d bytes", modelsDevMaxBytes)
	}
	var response codexModelsResponse
	if err := json.Unmarshal(payload, &response); err != nil {
		return nil, "", fmt.Errorf("decode openai codex models: %w", err)
	}

	known := make(map[string]agentzv1alpha1.InferenceModel, len(baseline))
	for _, model := range baseline {
		known[model.ID] = model
	}
	slices.SortFunc(
		response.Models,
		func(a, b codexModel) int {
			return cmp.Compare(a.Priority, b.Priority)
		},
	)
	models := make([]agentzv1alpha1.InferenceModel, 0, len(response.Models))
	for _, remote := range response.Models {
		model, ok := known[remote.Slug]
		if !ok || remote.Visibility != "list" || remote.DisplayName == "" {
			continue
		}
		contextLimit := remote.ContextWindow
		if contextLimit == nil {
			contextLimit = remote.MaxContextWindow
		}
		if contextLimit == nil || *contextLimit < 1 || model.Limits.Output > *contextLimit {
			continue
		}
		input := make([]agentzv1alpha1.InferenceModelModality, 0, len(model.Modalities.Input))
		for _, modality := range model.Modalities.Input {
			if slices.Contains(remote.InputModalities, modality) {
				input = append(input, modality)
			}
		}
		if len(input) == 0 {
			continue
		}
		model.DisplayName = remote.DisplayName
		model.Modalities.Input = input
		model.Limits.Context = *contextLimit
		model.Limits.Input = nil
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil, "", fmt.Errorf("openai codex returned no eligible models")
	}
	return models, provenance, catalogErr
}

func modelsFromCatalog(provider catalogProvider, providerID string, providerKind agentzv1alpha1.InferenceProviderKind) []agentzv1alpha1.InferenceModel {
	models := make([]agentzv1alpha1.InferenceModel, 0, len(provider.Models))
	for key, model := range provider.Models {
		modelKind := catalogNPMKinds[provider.NPM]
		if catalogProviderKinds[providerID] != "" {
			modelKind = catalogProviderKinds[providerID]
		}
		if model.Provider != nil && model.Provider.NPM != "" {
			modelKind = catalogNPMKinds[model.Provider.NPM]
		}
		if providerID == "openai" && providerKind == agentzv1alpha1.InferenceProviderKindOpenAICodex {
			modelKind = providerKind
		}
		if modelKind != providerKind {
			continue
		}
		id := strings.TrimSpace(model.ID)
		if id == "" {
			id = key
		}
		endpoints, known := catalogTypeEndpoints[model.Type]
		chat := endpoints == nil
		if !chat {
			// Non-chat output limits are not tokens: Models.dev reports embedding dimensions there.
			model.Limit.Output = 0
		}
		missingIdentity := id == "" || strings.TrimSpace(model.Name) == ""
		missingModalities := len(model.Modalities.Input) == 0 ||
			chat && len(model.Modalities.Output) == 0
		invalidLimits := model.Limit.Context < 1 || chat && model.Limit.Output < 1
		if !known || missingIdentity || missingModalities || invalidLimits {
			continue
		}
		value := agentzv1alpha1.InferenceModel{
			ID:          id,
			DisplayName: model.Name,
			Capabilities: agentzv1alpha1.InferenceModelCapabilities{
				Attachment:  model.Attachment,
				Reasoning:   model.Reasoning,
				Temperature: model.Temperature,
				ToolCall:    model.ToolCall,
			},
			Modalities: agentzv1alpha1.InferenceModelModalities{
				Input:  slices.Clone(model.Modalities.Input),
				Output: slices.Clone(model.Modalities.Output),
			},
			Limits:    model.Limit,
			Endpoints: slices.Clone(endpoints),
			Catalog:   &agentzv1alpha1.InferenceModelCatalog{Provider: providerID},
		}
		if providerKind == agentzv1alpha1.InferenceProviderKindOpenAICodex {
			api := agentzv1alpha1.InferenceModelAPIResponses
			value.API = &api
		}
		models = append(models, value)
	}
	slices.SortFunc(
		models,
		func(a, b agentzv1alpha1.InferenceModel) int {
			return strings.Compare(a.DisplayName, b.DisplayName)
		},
	)
	return models
}

var catalogSnapshot = map[string][]agentzv1alpha1.InferenceModel{
	"openai": {{
		ID:          "gpt-5-mini",
		DisplayName: "GPT-5 Mini",
		Capabilities: agentzv1alpha1.InferenceModelCapabilities{
			Attachment: true,
			Reasoning:  true,
			ToolCall:   true,
		},
		Modalities: agentzv1alpha1.InferenceModelModalities{
			Input:  []agentzv1alpha1.InferenceModelModality{"text", "image"},
			Output: []agentzv1alpha1.InferenceModelModality{"text"},
		},
		Limits: agentzv1alpha1.InferenceModelLimits{
			Context: 400000,
			Output:  128000,
		},
		Catalog: &agentzv1alpha1.InferenceModelCatalog{Provider: "openai"},
	}},
	"anthropic": {{
		ID:          "claude-sonnet-4-5",
		DisplayName: "Claude Sonnet 4.5",
		Capabilities: agentzv1alpha1.InferenceModelCapabilities{
			Attachment:  true,
			Reasoning:   true,
			Temperature: true,
			ToolCall:    true,
		},
		Modalities: agentzv1alpha1.InferenceModelModalities{
			Input: []agentzv1alpha1.InferenceModelModality{
				"text", "image", "pdf",
			},
			Output: []agentzv1alpha1.InferenceModelModality{"text"},
		},
		Limits: agentzv1alpha1.InferenceModelLimits{
			Context: 1000000,
			Output:  64000,
		},
		Catalog: &agentzv1alpha1.InferenceModelCatalog{Provider: "anthropic"},
	}},
	"google": {{
		ID:          "gemini-2.5-pro",
		DisplayName: "Gemini 2.5 Pro",
		Capabilities: agentzv1alpha1.InferenceModelCapabilities{
			Attachment:  true,
			Reasoning:   true,
			Temperature: true,
			ToolCall:    true,
		},
		Modalities: agentzv1alpha1.InferenceModelModalities{
			Input: []agentzv1alpha1.InferenceModelModality{
				"text", "image", "audio", "video", "pdf",
			},
			Output: []agentzv1alpha1.InferenceModelModality{"text"},
		},
		Limits: agentzv1alpha1.InferenceModelLimits{
			Context: 1048576,
			Output:  65536,
		},
		Catalog: &agentzv1alpha1.InferenceModelCatalog{Provider: "google"},
	}},
	"google-vertex": {{
		ID:          "gemini-2.5-pro",
		DisplayName: "Gemini 2.5 Pro",
		Capabilities: agentzv1alpha1.InferenceModelCapabilities{
			Attachment:  true,
			Reasoning:   true,
			Temperature: true,
			ToolCall:    true,
		},
		Modalities: agentzv1alpha1.InferenceModelModalities{
			Input: []agentzv1alpha1.InferenceModelModality{
				"text", "image", "audio", "video", "pdf",
			},
			Output: []agentzv1alpha1.InferenceModelModality{"text"},
		},
		Limits: agentzv1alpha1.InferenceModelLimits{
			Context: 1048576,
			Output:  65536,
		},
		Catalog: &agentzv1alpha1.InferenceModelCatalog{Provider: "google-vertex"},
	}},
	"amazon-bedrock": {{
		ID:          "anthropic.claude-sonnet-4-5-20250929-v1:0",
		DisplayName: "Claude Sonnet 4.5",
		Capabilities: agentzv1alpha1.InferenceModelCapabilities{
			Attachment:  true,
			Reasoning:   true,
			Temperature: true,
			ToolCall:    true,
		},
		Modalities: agentzv1alpha1.InferenceModelModalities{
			Input: []agentzv1alpha1.InferenceModelModality{
				"text", "image", "pdf",
			},
			Output: []agentzv1alpha1.InferenceModelModality{"text"},
		},
		Limits: agentzv1alpha1.InferenceModelLimits{
			Context: 200000,
			Output:  64000,
		},
		Catalog: &agentzv1alpha1.InferenceModelCatalog{
			Provider: "amazon-bedrock",
		},
	}},
	"azure": {{
		ID:          "gpt-5-mini",
		DisplayName: "GPT-5 Mini",
		Capabilities: agentzv1alpha1.InferenceModelCapabilities{
			Attachment: true,
			Reasoning:  true,
			ToolCall:   true,
		},
		Modalities: agentzv1alpha1.InferenceModelModalities{
			Input:  []agentzv1alpha1.InferenceModelModality{"text", "image"},
			Output: []agentzv1alpha1.InferenceModelModality{"text"},
		},
		Limits: agentzv1alpha1.InferenceModelLimits{
			Context: 400000,
			Output:  128000,
		},
		Catalog: &agentzv1alpha1.InferenceModelCatalog{Provider: "azure"},
	}},
}
