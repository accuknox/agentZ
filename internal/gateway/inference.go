package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type providerInput struct {
	DisplayName     string
	CatalogProvider string
	Kind            gatewayapi.InferenceProviderKind
	OpenAI          *gatewayapi.OpenAIProviderConfig
	Anthropic       *gatewayapi.AnthropicProviderConfig
	Gemini          *gatewayapi.GeminiProviderConfig
	VertexAI        *gatewayapi.VertexAIProviderConfig
	Bedrock         *gatewayapi.BedrockProviderConfig
	Azure           *gatewayapi.AzureProviderConfig
	Compatible      *gatewayapi.CompatibleProviderConfig
	Models          []gatewayapi.InferenceModel
	Credentials     inference.CredentialValues
}

type providerUsage struct {
	pools     []string
	sandboxes []string
}

// ListInferenceProviders handles GET /api/inference/provider.
func (s *Service) ListInferenceProviders(w http.ResponseWriter, r *http.Request, params gatewayapi.ListInferenceProvidersParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.inferenceAccess(r.Context(), workspaceID, "", authorization.OperationListInferenceProviders)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	list := func(scope resourceAccess, selected map[string]struct{}) ([]gatewayapi.InferenceProvider, error) {
		return s.listInferenceProviderItems(r.Context(), selected, scope)
	}
	kind := agentzv1alpha1.OrganizationResourceKindInferenceProvider
	items, err := listScopedWithInherited(r.Context(), s, access, kind, list, readOnlyProvider)
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	slices.SortFunc(items, func(a, b gatewayapi.InferenceProvider) int {
		return cmp.Or(strings.Compare(a.Id, b.Id), strings.Compare(string(a.Scope), string(b.Scope)))
	})
	page, next := offsetPage(items, offset, limit)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListInferenceProvidersResponse{Providers: page, NextPageToken: next})
}

// readOnlyProvider marks a provider that a workspace inherits.
func readOnlyProvider(item *gatewayapi.InferenceProvider) {
	item.CanModify, item.CanDelete = false, false
	if item.Credential != nil {
		item.Credential.CanCancel = false
	}
}

// WatchInferenceProviders handles POST /api/inference/provider/watch.
func (s *Service) WatchInferenceProviders(w http.ResponseWriter, r *http.Request, params gatewayapi.WatchInferenceProvidersParams) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
		access, apiErr := s.inferenceAccess(r.Context(), workspaceID, "", authorization.OperationWatchInferenceProviders)
		if apiErr != nil {
			return nil, apiErr
		}
		var req gatewayapi.WatchInferenceProvidersRequest
		if apiErr := apiutil.DecodeJSONBody(r, &req, true); apiErr != nil {
			return nil, apiErr
		}
		var filter map[string]struct{}
		if req.Providers != nil {
			filter = make(map[string]struct{}, len(*req.Providers))
			for _, ref := range *req.Providers {
				filter[ref.Name] = struct{}{}
			}
		}
		if access.installationID == "" {
			s.kube.resolver.providers.notify(r.Context(), access.namespace, nil, wake)
			s.kube.resolver.pools.notify(r.Context(), access.namespace, nil, wake)
			s.kube.resolver.sandboxes.notify(r.Context(), access.namespace, nil, wake)
		}
		return inferenceWatch(access, snapshots(
			func(ctx context.Context) ([]gatewayapi.InferenceProvider, error) {
				return s.listInferenceProviderItems(ctx, filter, access)
			},
			func(items []gatewayapi.InferenceProvider) any {
				return gatewayapi.WatchInferenceProvidersEvent{Providers: items}
			},
		)), nil
	})
}

// CreateInferenceProvider handles POST /api/inference/provider.
func (s *Service) CreateInferenceProvider(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateInferenceProviderParams) {
	var req gatewayapi.CreateInferenceProviderRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	name := inferenceName("ip-", params.IdempotencyKey)
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.inferenceAccess(r.Context(), workspaceID, "", authorization.OperationCreateInferenceProvider)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	s.saveProvider(w, r, access, name, params.IdempotencyKey, "", req.Provider, req.OauthTicket)
}

// GetInferenceProvider handles GET /api/inference/provider/{providerName}.
func (s *Service) GetInferenceProvider(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.GetInferenceProviderParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	operation := authorization.OperationGetInferenceProvider
	access, apiErr := s.providerReadAccess(r.Context(), workspaceID, providerName, params.Scope, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	provider, usage, apiErr := s.providerAndUsage(r.Context(), access, providerName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	actors, err := s.resourceActors(r.Context(), provider.Spec.CreatedByUserID, provider.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	item, err := providerToAPI(provider, len(usage.sandboxes), access, actors)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	pending, err := s.listPendingCredentials(r.Context(), access, custody.KindInferenceProvider)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if row, ok := pending[provider.Annotations[configuration.ResourceID]]; ok {
		reportCredential(&item, row, item.CanModify)
	}
	if workspaceID != access.workspaceID {
		readOnlyProvider(&item)
	}
	apiutil.WriteJSON(w, http.StatusOK, item)
}

// RefreshInferenceProviderModels handles GET
// /api/inference/provider/{providerName}/models.
func (s *Service) RefreshInferenceProviderModels(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.RefreshInferenceProviderModelsParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	operation := authorization.OperationRefreshInferenceProviderModels
	access, apiErr := s.providerReadAccess(r.Context(), workspaceID, providerName, params.Scope, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	provider, _, apiErr := s.providerAndUsage(r.Context(), access, providerName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if inference.Compatible(provider.Spec) != nil {
		s.refreshCompatibleModels(w, r, access, provider)
		return
	}
	s.refreshSubscriptionModels(w, r, access, provider)
}

// UpdateInferenceProvider handles PUT /api/inference/provider/{providerName}.
func (s *Service) UpdateInferenceProvider(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.UpdateInferenceProviderParams) {
	var req gatewayapi.UpdateInferenceProviderRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.inferenceAccess(r.Context(), workspaceID, providerName, authorization.OperationUpdateInferenceProvider)
	if apiErr != nil {
		s.rejectResource(w, r, access, providerName, apiErr)
		return
	}
	if req.ResourceVersion == "" {
		s.rejectResource(w, r, access, providerName, configurationConflict())
		return
	}
	s.saveProvider(w, r, access, providerName, params.IdempotencyKey, req.ResourceVersion, req.Provider, req.OauthTicket)
}

// DeleteInferenceProvider handles DELETE /api/inference/provider/{providerName}.
func (s *Service) DeleteInferenceProvider(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.DeleteInferenceProviderParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.inferenceAccess(r.Context(), workspaceID, providerName, authorization.OperationDeleteInferenceProvider)
	if apiErr != nil {
		s.rejectResource(w, r, access, providerName, apiErr)
		return
	}
	s.deleteInference(w, r, access, providerName, params.IdempotencyKey, params.IfMatch)
}

// GetInferenceProviderUsage handles GET /api/inference/provider/{providerName}/usage.
func (s *Service) GetInferenceProviderUsage(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.GetInferenceProviderUsageParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	operation := authorization.OperationGetInferenceProviderUsage
	access, apiErr := s.providerReadAccess(r.Context(), workspaceID, providerName, params.Scope, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	_, usage, apiErr := s.providerAndUsage(r.Context(), access, providerName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.InferenceProviderUsage{
		Provider:  providerName,
		Pools:     usage.pools,
		Sandboxes: usage.sandboxes,
	})
}

// ListInferenceProviderCatalog handles GET /api/inference/provider/catalog.
func (s *Service) ListInferenceProviderCatalog(w http.ResponseWriter, r *http.Request, params gatewayapi.ListInferenceProviderCatalogParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	_, apiErr := s.inferenceAccess(r.Context(), workspaceID, "", authorization.OperationListInferenceProviderCatalog)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	commit, entries := s.catalog.Entries(ptr.Deref(params.Q, ""))
	tenant, err := tenantObject(r.Context())
	allowClaudeSubscription := err == nil && tenant.Spec.AllowClaudeSubscription
	providers := make([]gatewayapi.InferenceProviderCatalogEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription && !allowClaudeSubscription {
			continue
		}
		provider := gatewayapi.InferenceProviderCatalogEntry{
			Name:             entry.Name,
			ProviderId:       entry.ProviderID,
			ProviderKind:     gatewayapi.InferenceProviderKind(entry.Kind),
			BaseUrl:          nonEmpty(entry.BaseURL),
			BaseUrlTemplate:  nonEmpty(entry.BaseURLTemplate),
			AuthHeader:       nonEmpty(entry.AuthHeader),
			AuthPrefix:       nonEmpty(entry.AuthPrefix),
			DocumentationUrl: nonEmpty(entry.Doc),
		}
		if entry.Formats != nil {
			provider.Formats = &entry.Formats
		}
		providers = append(providers, provider)
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.InferenceProviderCatalog{Commit: commit, Providers: providers})
}

// ListInferenceModelSuggestions handles the provider model-catalog endpoint.
func (s *Service) ListInferenceModelSuggestions(w http.ResponseWriter, r *http.Request, catalogProvider string, params gatewayapi.ListInferenceModelSuggestionsParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	_, apiErr := s.inferenceAccess(r.Context(), workspaceID, "", authorization.OperationListInferenceModelSuggestions)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	kind := agentzv1alpha1.InferenceProviderKind(params.ProviderKind)
	models, provenance, err := s.catalog.Suggestions(r.Context(), catalogProvider, kind)
	if err != nil {
		slog.WarnContext(r.Context(), "using embedded inference model catalog",
			"catalogProvider", catalogProvider, "providerKind", kind, "error", err)
	}
	if models == nil {
		apiutil.WriteError(w, r, apiutil.BadRequest("unsupported catalog provider and provider kind", errBadRequest))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.InferenceModelSuggestions{
		Models:     modelSuggestionsToAPI(models),
		Provenance: gatewayapi.InferenceModelSuggestionsProvenance(provenance),
	})
}

var providerKindLabels = map[string]string{
	"OpenAI":              "openai",
	"OpenAICodex":         "openai codex",
	"ClaudeSubscription":  "Claude subscription",
	"Anthropic":           "anthropic",
	"Gemini":              "gemini",
	"VertexAI":            "vertex ai",
	"Bedrock":             "bedrock",
	"Azure":               "azure",
	"OpenAICompatible":    "custom",
	"AnthropicCompatible": "anthropic-compatible",
}

func providerInputFromWrite(req gatewayapi.InferenceProviderWriteDiscriminator) (providerInput, error) {
	kind, err := req.Discriminator()
	if err != nil {
		return providerInput{}, &inference.InputError{Field: "kind", Message: "provider kind is required"}
	}
	label, known := providerKindLabels[kind]
	if !known {
		return providerInput{}, &inference.InputError{Field: "kind", Message: "unsupported provider kind"}
	}
	value, err := req.ValueByDiscriminator()
	if err != nil {
		return providerInput{}, &inference.InputError{
			Field:   "kind",
			Message: label + " configuration does not match provider kind",
		}
	}
	input := providerInput{Kind: gatewayapi.InferenceProviderKind(kind)}
	credentials := &input.Credentials
	switch v := value.(type) {
	case gatewayapi.OpenAIInferenceProviderWrite:
		input.DisplayName, input.CatalogProvider, input.Models = v.DisplayName, v.CatalogProvider, v.Models
		input.OpenAI = &v.Openai
		credentials.APIKey = ptr.Deref(v.Credentials.ApiKey, "")
	case gatewayapi.OpenAICodexInferenceProviderWrite:
		input.DisplayName, input.CatalogProvider, input.Models = v.DisplayName, string(v.CatalogProvider), v.Models
	case gatewayapi.ClaudeSubscriptionInferenceProviderWrite:
		input.DisplayName, input.CatalogProvider, input.Models = v.DisplayName, string(v.CatalogProvider), v.Models
	case gatewayapi.AnthropicInferenceProviderWrite:
		input.DisplayName, input.CatalogProvider, input.Models = v.DisplayName, v.CatalogProvider, v.Models
		input.Anthropic = &v.Anthropic
		credentials.APIKey = ptr.Deref(v.Credentials.ApiKey, "")
	case gatewayapi.GeminiInferenceProviderWrite:
		input.DisplayName, input.CatalogProvider, input.Models = v.DisplayName, v.CatalogProvider, v.Models
		input.Gemini = &v.Gemini
		credentials.APIKey = ptr.Deref(v.Credentials.ApiKey, "")
	case gatewayapi.VertexAIInferenceProviderWrite:
		input.DisplayName, input.CatalogProvider, input.Models = v.DisplayName, v.CatalogProvider, v.Models
		input.VertexAI = &v.VertexAi
		credentials.ServiceAccountJSON = ptr.Deref(v.Credentials.ServiceAccountJson, "")
	case gatewayapi.BedrockInferenceProviderWrite:
		input.DisplayName, input.CatalogProvider, input.Models = v.DisplayName, v.CatalogProvider, v.Models
		input.Bedrock = &v.Bedrock
		credentials.AccessKey = ptr.Deref(v.Credentials.AccessKey, "")
		credentials.SecretKey = ptr.Deref(v.Credentials.SecretKey, "")
		credentials.SessionToken = ptr.Deref(v.Credentials.SessionToken, "")
		credentials.BearerToken = ptr.Deref(v.Credentials.BearerToken, "")
	case gatewayapi.AzureInferenceProviderWrite:
		input.DisplayName, input.CatalogProvider, input.Models = v.DisplayName, v.CatalogProvider, v.Models
		input.Azure = &v.Azure
		credentials.APIKey = ptr.Deref(v.Credentials.ApiKey, "")
		credentials.ClientID = ptr.Deref(v.Credentials.ClientId, "")
		credentials.TenantID = ptr.Deref(v.Credentials.TenantId, "")
		credentials.ClientSecret = ptr.Deref(v.Credentials.ClientSecret, "")
	case gatewayapi.OpenAICompatibleInferenceProviderWrite:
		input.DisplayName, input.CatalogProvider, input.Models = v.DisplayName, v.CatalogProvider, v.Models
		input.Compatible = &v.OpenaiCompatible
		credentials.APIKey = ptr.Deref(v.Credentials.ApiKey, "")
	case gatewayapi.AnthropicCompatibleInferenceProviderWrite:
		input.DisplayName, input.CatalogProvider, input.Models = v.DisplayName, v.CatalogProvider, v.Models
		input.Compatible = &v.AnthropicCompatible
		credentials.APIKey = ptr.Deref(v.Credentials.ApiKey, "")
	}
	return input, nil
}

func providerFromInput(namespace, name string, input providerInput) *agentzv1alpha1.InferenceProvider {
	provider := &agentzv1alpha1.InferenceProvider{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "InferenceProvider",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Annotations: map[string]string{
				runtime.InferenceUpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
			},
		},
		Spec: agentzv1alpha1.InferenceProviderSpec{
			DisplayName:     input.DisplayName,
			CatalogProvider: input.CatalogProvider,
			Kind:            agentzv1alpha1.InferenceProviderKind(input.Kind),
			Models:          modelsFromAPI(input.Models),
		},
	}
	if input.OpenAI != nil {
		provider.Spec.OpenAI = &agentzv1alpha1.OpenAIProviderConfig{
			BaseURL:              ptr.Deref(input.OpenAI.BaseUrl, ""),
			AllowPrivateEndpoint: ptr.Deref(input.OpenAI.AllowPrivateEndpoint, false),
			SkipTLSVerify:        ptr.Deref(input.OpenAI.SkipTlsVerify, false),
		}
	}
	if input.Anthropic != nil {
		provider.Spec.Anthropic = &agentzv1alpha1.AnthropicProviderConfig{
			BaseURL:              ptr.Deref(input.Anthropic.BaseUrl, ""),
			AllowPrivateEndpoint: ptr.Deref(input.Anthropic.AllowPrivateEndpoint, false),
			SkipTLSVerify:        ptr.Deref(input.Anthropic.SkipTlsVerify, false),
		}
	}
	if input.Gemini != nil {
		provider.Spec.Gemini = &agentzv1alpha1.GeminiProviderConfig{
			BaseURL:              ptr.Deref(input.Gemini.BaseUrl, ""),
			AllowPrivateEndpoint: ptr.Deref(input.Gemini.AllowPrivateEndpoint, false),
			SkipTLSVerify:        ptr.Deref(input.Gemini.SkipTlsVerify, false),
		}
	}
	if input.VertexAI != nil {
		provider.Spec.VertexAI = &agentzv1alpha1.VertexAIProviderConfig{
			Project: input.VertexAI.Project,
			Region:  input.VertexAI.Region,
		}
	}
	if input.Bedrock != nil {
		provider.Spec.Bedrock = &agentzv1alpha1.BedrockProviderConfig{
			Region:   input.Bedrock.Region,
			AuthMode: agentzv1alpha1.BedrockAuthMode(input.Bedrock.AuthMode),
		}
	}
	if input.Azure != nil {
		provider.Spec.Azure = &agentzv1alpha1.AzureProviderConfig{
			ResourceType: agentzv1alpha1.AzureResourceType(input.Azure.ResourceType),
			ResourceName: input.Azure.ResourceName,
			APIVersion:   input.Azure.ApiVersion,
			AuthMode:     agentzv1alpha1.AzureAuthMode(input.Azure.AuthMode),
			Project:      ptr.Deref(input.Azure.Project, ""),
		}
	}
	if input.Compatible != nil {
		value := input.Compatible
		cfg := &agentzv1alpha1.CompatibleProviderConfig{
			BaseURL:              value.BaseUrl,
			AuthMode:             agentzv1alpha1.CompatibleProviderAuthMode(value.AuthMode),
			Path:                 ptr.Deref(value.Path, ""),
			PathPrefix:           ptr.Deref(value.PathPrefix, ""),
			Formats:              ptr.Deref(value.Formats, nil),
			AuthHeader:           ptr.Deref(value.AuthHeader, ""),
			AuthPrefix:           ptr.Deref(value.AuthPrefix, ""),
			AllowPrivateEndpoint: ptr.Deref(value.AllowPrivateEndpoint, false),
			SkipTLSVerify:        ptr.Deref(value.SkipTlsVerify, false),
		}
		for _, header := range ptr.Deref(value.Headers, nil) {
			cfg.Headers = append(cfg.Headers, agentzv1alpha1.InferenceProviderHeader(header))
		}
		target := &provider.Spec.AnthropicCompatible
		if input.Kind == gatewayapi.InferenceProviderKindOpenAICompatible {
			target = &provider.Spec.OpenAICompatible
		}
		*target = cfg
	}
	return provider
}

func providerToAPI(provider *agentzv1alpha1.InferenceProvider, usage int, access resourceAccess, actors map[string]gatewayapi.ResourceActor) (gatewayapi.InferenceProvider, error) {
	state := gatewayapi.InferenceProviderState(provider.Status.State)
	if state == "" {
		state = gatewayapi.InferenceProviderStateAccepted
	}
	creator := provider.Spec.CreatedByUserID == access.userID && access.allows(authorization.OperationCreateInferenceProvider)
	out := gatewayapi.InferenceProvider{
		Scope:           resourceScope(access.workspaceID),
		Id:              provider.Name,
		ResourceVersion: configuration.Revision(provider),
		DisplayName:     provider.Spec.DisplayName,
		CatalogProvider: provider.Spec.CatalogProvider,
		Models:          modelsToAPI(provider.Spec.Models),
		State:           state,
		Conditions:      inferenceConditions(provider.Status.Conditions),
		ModelCount:      len(provider.Spec.Models),
		UsageCount:      usage,
		CanModify:       access.allows(authorization.OperationUpdateInferenceProvider) || creator,
		CanDelete:       access.allows(authorization.OperationDeleteInferenceProvider) || creator,
		CreatedAt:       provider.CreationTimestamp.Time,
		UpdatedAt:       inferenceUpdatedAt(provider),
		CreatedBy:       actors[provider.Spec.CreatedByUserID],
		LastModifiedBy:  actors[provider.Spec.LastModifiedByUserID],
	}
	var err error
	switch spec := provider.Spec; spec.Kind {
	case agentzv1alpha1.InferenceProviderKindOpenAICodex:
		err = out.FromOpenAICodexInferenceProviderRead(gatewayapi.OpenAICodexInferenceProviderRead{
			Kind: gatewayapi.OpenAICodexInferenceProviderReadKindOpenAICodex,
		})
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
		err = out.FromClaudeSubscriptionInferenceProviderRead(gatewayapi.ClaudeSubscriptionInferenceProviderRead{
			Kind: gatewayapi.ClaudeSubscriptionInferenceProviderReadKindClaudeSubscription,
		})
	case agentzv1alpha1.InferenceProviderKindOpenAI:
		err = out.FromOpenAIInferenceProviderRead(gatewayapi.OpenAIInferenceProviderRead{
			Kind: gatewayapi.OpenAIInferenceProviderReadKindOpenAI,
			Openai: gatewayapi.OpenAIProviderConfig{
				BaseUrl:              nonEmpty(spec.OpenAI.BaseURL),
				AllowPrivateEndpoint: &spec.OpenAI.AllowPrivateEndpoint,
				SkipTlsVerify:        &spec.OpenAI.SkipTLSVerify,
			},
		})
	case agentzv1alpha1.InferenceProviderKindAnthropic:
		err = out.FromAnthropicInferenceProviderRead(gatewayapi.AnthropicInferenceProviderRead{
			Kind: gatewayapi.AnthropicInferenceProviderReadKindAnthropic,
			Anthropic: gatewayapi.AnthropicProviderConfig{
				BaseUrl:              nonEmpty(spec.Anthropic.BaseURL),
				AllowPrivateEndpoint: &spec.Anthropic.AllowPrivateEndpoint,
				SkipTlsVerify:        &spec.Anthropic.SkipTLSVerify,
			},
		})
	case agentzv1alpha1.InferenceProviderKindGemini:
		err = out.FromGeminiInferenceProviderRead(gatewayapi.GeminiInferenceProviderRead{
			Kind: gatewayapi.GeminiInferenceProviderReadKindGemini,
			Gemini: gatewayapi.GeminiProviderConfig{
				BaseUrl:              nonEmpty(spec.Gemini.BaseURL),
				AllowPrivateEndpoint: &spec.Gemini.AllowPrivateEndpoint,
				SkipTlsVerify:        &spec.Gemini.SkipTLSVerify,
			},
		})
	case agentzv1alpha1.InferenceProviderKindVertexAI:
		err = out.FromVertexAIInferenceProviderRead(gatewayapi.VertexAIInferenceProviderRead{
			Kind: gatewayapi.VertexAIInferenceProviderReadKindVertexAI,
			VertexAi: gatewayapi.VertexAIProviderConfig{
				Project: spec.VertexAI.Project,
				Region:  spec.VertexAI.Region,
			},
		})
	case agentzv1alpha1.InferenceProviderKindBedrock:
		err = out.FromBedrockInferenceProviderRead(gatewayapi.BedrockInferenceProviderRead{
			Kind: gatewayapi.BedrockInferenceProviderReadKindBedrock,
			Bedrock: gatewayapi.BedrockProviderConfig{
				Region:   spec.Bedrock.Region,
				AuthMode: gatewayapi.BedrockProviderConfigAuthMode(spec.Bedrock.AuthMode),
			},
		})
	case agentzv1alpha1.InferenceProviderKindAzure:
		err = out.FromAzureInferenceProviderRead(gatewayapi.AzureInferenceProviderRead{
			Kind: gatewayapi.AzureInferenceProviderReadKindAzure,
			Azure: gatewayapi.AzureProviderConfig{
				ResourceType: gatewayapi.AzureProviderConfigResourceType(spec.Azure.ResourceType),
				ResourceName: spec.Azure.ResourceName,
				ApiVersion:   spec.Azure.APIVersion,
				AuthMode:     gatewayapi.AzureProviderConfigAuthMode(spec.Azure.AuthMode),
				Project:      nonEmpty(spec.Azure.Project),
			},
		})
	case agentzv1alpha1.InferenceProviderKindOpenAICompatible:
		err = out.FromOpenAICompatibleInferenceProviderRead(gatewayapi.OpenAICompatibleInferenceProviderRead{
			Kind:             gatewayapi.OpenAICompatibleInferenceProviderReadKindOpenAICompatible,
			OpenaiCompatible: compatibleProviderToAPI(spec, spec.OpenAICompatible),
		})
	case agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		err = out.FromAnthropicCompatibleInferenceProviderRead(gatewayapi.AnthropicCompatibleInferenceProviderRead{
			Kind:                gatewayapi.AnthropicCompatibleInferenceProviderReadKindAnthropicCompatible,
			AnthropicCompatible: compatibleProviderToAPI(spec, spec.AnthropicCompatible),
		})
	default:
		return out, fmt.Errorf("render unsupported provider kind %q", provider.Spec.Kind)
	}
	if err != nil {
		return out, fmt.Errorf("render %s provider response: %w", provider.Spec.Kind, err)
	}
	return out, nil
}

func compatibleProviderToAPI(spec agentzv1alpha1.InferenceProviderSpec, value *agentzv1alpha1.CompatibleProviderConfig) gatewayapi.CompatibleProviderConfig {
	formats := inference.Formats(spec)
	headers := make([]gatewayapi.InferenceProviderHeader, 0, len(value.Headers))
	for _, header := range value.Headers {
		headers = append(headers, gatewayapi.InferenceProviderHeader(header))
	}
	return gatewayapi.CompatibleProviderConfig{
		BaseUrl:              value.BaseURL,
		AuthMode:             gatewayapi.CompatibleProviderConfigAuthMode(value.AuthMode),
		Formats:              &formats,
		Path:                 nonEmpty(value.Path),
		PathPrefix:           nonEmpty(value.PathPrefix),
		AuthHeader:           nonEmpty(value.AuthHeader),
		AuthPrefix:           nonEmpty(value.AuthPrefix),
		AllowPrivateEndpoint: &value.AllowPrivateEndpoint,
		SkipTlsVerify:        &value.SkipTLSVerify,
		Headers:              &headers,
	}
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func modelsFromAPI(models []gatewayapi.InferenceModel) []agentzv1alpha1.InferenceModel {
	values := make([]agentzv1alpha1.InferenceModel, 0, len(models))
	for _, model := range models {
		value := agentzv1alpha1.InferenceModel{
			ID:           model.Id,
			DisplayName:  model.DisplayName,
			Capabilities: agentzv1alpha1.InferenceModelCapabilities(model.Capabilities),
			Modalities: agentzv1alpha1.InferenceModelModalities{
				Input:  make([]agentzv1alpha1.InferenceModelModality, len(model.Modalities.Input)),
				Output: make([]agentzv1alpha1.InferenceModelModality, len(model.Modalities.Output)),
			},
			Limits: agentzv1alpha1.InferenceModelLimits(model.Limits),
		}
		for _, endpoint := range model.Endpoints {
			value.Endpoints = append(value.Endpoints, agentzv1alpha1.InferenceModelEndpoint(endpoint))
		}
		for i, modality := range model.Modalities.Input {
			value.Modalities.Input[i] = agentzv1alpha1.InferenceModelModality(modality)
		}
		for i, modality := range model.Modalities.Output {
			value.Modalities.Output[i] = agentzv1alpha1.InferenceModelModality(modality)
		}
		if model.CatalogProvider != nil {
			value.Catalog = &agentzv1alpha1.InferenceModelCatalog{Provider: *model.CatalogProvider}
		}
		if model.Api != nil {
			api := agentzv1alpha1.InferenceModelAPI(*model.Api)
			value.API = &api
		}
		values = append(values, value)
	}
	return values
}

func modelSuggestionsToAPI(models []agentzv1alpha1.InferenceModel) []gatewayapi.InferenceModelSuggestion {
	values := modelsToAPI(models)
	suggestions := make([]gatewayapi.InferenceModelSuggestion, 0, len(values))
	for _, model := range values {
		suggestions = append(suggestions, gatewayapi.InferenceModelSuggestion{
			Id:              model.Id,
			DisplayName:     model.DisplayName,
			Capabilities:    model.Capabilities,
			Modalities:      model.Modalities,
			Limits:          model.Limits,
			Endpoints:       model.Endpoints,
			CatalogProvider: ptr.Deref(model.CatalogProvider, ""),
			Api:             model.Api,
		})
	}
	return suggestions
}

func modelsToAPI(models []agentzv1alpha1.InferenceModel) []gatewayapi.InferenceModel {
	values := make([]gatewayapi.InferenceModel, 0, len(models))
	for _, model := range models {
		value := gatewayapi.InferenceModel{
			Id:           model.ID,
			DisplayName:  model.DisplayName,
			Capabilities: gatewayapi.InferenceModelCapabilities(model.Capabilities),
			Modalities:   modalitiesToAPI(model.Modalities),
			Limits:       gatewayapi.InferenceModelLimits(model.Limits),
		}
		for _, endpoint := range model.Endpoints {
			value.Endpoints = append(value.Endpoints, gatewayapi.InferenceModelEndpoint(endpoint))
		}
		if model.Catalog != nil {
			value.CatalogProvider = &model.Catalog.Provider
		}
		if model.API != nil {
			api := gatewayapi.InferenceModelAPI(*model.API)
			value.Api = &api
		}
		values = append(values, value)
	}
	return values
}

func modalitiesToAPI(modalities agentzv1alpha1.InferenceModelModalities) gatewayapi.InferenceModelModalities {
	out := gatewayapi.InferenceModelModalities{
		Input:  make([]gatewayapi.InferenceModelModality, len(modalities.Input)),
		Output: make([]gatewayapi.InferenceModelModality, len(modalities.Output)),
	}
	for i, modality := range modalities.Input {
		out.Input[i] = gatewayapi.InferenceModelModality(modality)
	}
	for i, modality := range modalities.Output {
		out.Output[i] = gatewayapi.InferenceModelModality(modality)
	}
	return out
}

func inferenceConditions(conditions []metav1.Condition) []gatewayapi.InferenceProviderCondition {
	out := make([]gatewayapi.InferenceProviderCondition, 0, len(conditions))
	for _, condition := range conditions {
		out = append(out, gatewayapi.InferenceProviderCondition{
			Type:    condition.Type,
			Status:  gatewayapi.InferenceProviderConditionStatus(condition.Status),
			Reason:  condition.Reason,
			Message: condition.Message,
		})
	}
	return out
}

// inferenceUpdatedAt falls back to creation for a resource never edited.
func inferenceUpdatedAt(obj metav1.Object) time.Time {
	updatedAt, err := time.Parse(time.RFC3339Nano, obj.GetAnnotations()[runtime.InferenceUpdatedAt])
	if err != nil {
		return obj.GetCreationTimestamp().Time
	}
	return updatedAt
}

func writeInferenceIssues(w http.ResponseWriter, r *http.Request, issues []inference.Issue) {
	fields := make([]gatewayapi.FieldError, 0, len(issues))
	for _, issue := range issues {
		fields = append(fields, gatewayapi.FieldError{Field: issue.Field, Message: issue.Message})
	}
	apiutil.WriteError(w, r, invalidRequest(fields...))
}

func writeProviderInputError(w http.ResponseWriter, r *http.Request, err error) {
	inputErr, ok := errors.AsType[*inference.InputError](err)
	if !ok {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	writeInferenceIssues(w, r, []inference.Issue{{Field: inputErr.Field, Message: inputErr.Message}})
}
