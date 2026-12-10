package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const providerUpdatedAtAnnotation = "agentz.accuknox.com/inference-provider-updated-at"

const (
	oauthTicketPathDir  = "inference-provider-oauth-tickets"
	oauthTicketLifetime = 15 * time.Minute
)

type inferenceOAuthTicketRecord struct {
	ProviderName    string                          `json:"providerName,omitempty"`
	ResourceVersion string                          `json:"resourceVersion,omitempty"`
	SecretHash      string                          `json:"secretHash"`
	TenantID        string                          `json:"tenantId"`
	UserID          string                          `json:"userId"`
	ExpiresAt       time.Time                       `json:"expiresAt"`
	Models          []agentzv1alpha1.InferenceModel `json:"models"`
	Subscription    inference.SubscriptionRecord    `json:"subscription"`
}

type openAIJWTClaims struct {
	AccountID     string               `json:"chatgpt_account_id"`
	Organizations []openAIOrganization `json:"organizations"`
	Auth          openAIAuthClaims     `json:"https://api.openai.com/auth"`
}

type openAIOrganization struct {
	ID string `json:"id"`
}

type openAIAuthClaims struct {
	AccountID string `json:"chatgpt_account_id"`
}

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

func (s *Service) resolveInferenceProviderAccess(ctx context.Context, workspaceID, name string, operation authorization.Operation) (resourceAccess, *apiutil.APIError) {
	req := resourceAccessRequest{
		resource:    "Inference Provider",
		workspaceID: workspaceID,
		operation:   operation,
	}
	mutating := operation == authorization.OperationUpdateInferenceProvider ||
		operation == authorization.OperationDeleteInferenceProvider ||
		operation == authorization.OperationReauthenticateInferenceProviderOAuthTicket
	if name != "" && mutating {
		req.creatorFallback = authorization.OperationCreateInferenceProvider
		req.isCreator = func(ctx context.Context, namespace, userID string) (bool, error) {
			item := &agentzv1alpha1.InferenceProvider{}
			err := s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Name: name, Namespace: namespace}, item)
			return item.Spec.CreatedByUserID == userID, err
		}
	}
	return s.resolveResourceAccess(ctx, req)
}

func (s *Service) createInferenceProviderEventTrail(ctx context.Context, access resourceAccess, name string, result gatewaydb.EventTrailResult, action string) error {
	return s.createResourceEventTrail(
		ctx,
		access,
		gatewaydb.EventTrailTargetInferenceProvider,
		name,
		"inference_provider",
		action,
		result,
	)
}

// ListInferenceProviders handles GET /api/inference/provider.
func (s *Service) ListInferenceProviders(w http.ResponseWriter, r *http.Request, params gatewayapi.ListInferenceProvidersParams) {
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	access, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		"",
		authorization.OperationListInferenceProviders,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ns := access.namespace
	limit := 50
	if params.Limit != nil {
		limit = int(*params.Limit)
	}
	if limit < 1 || limit > 200 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"limit must be between 1 and 200",
			errBadRequest,
		))
		return
	}
	offset, ok := decodeOffsetPageToken(w, r, params.PageToken)
	if !ok {
		return
	}
	items, err := s.listInferenceProviderItems(r.Context(), ns, nil, access)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if workspaceID != "" {
		inherited, err := s.listInheritedInferenceProviders(r.Context(), access)
		if err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		items = append(items, inherited...)
	}
	slices.SortFunc(
		items,
		func(a, b gatewayapi.InferenceProvider) int {
			if a.Id != b.Id {
				return strings.Compare(a.Id, b.Id)
			}
			return strings.Compare(string(a.Scope), string(b.Scope))
		},
	)
	start := min(offset, len(items))
	end := min(start+limit, len(items))
	var next string
	if end < len(items) {
		next = encodeOffsetToken(end)
	}
	apiutil.WriteJSON(
		w,
		http.StatusOK,
		gatewayapi.ListInferenceProvidersResponse{
			Providers:     items[start:end],
			NextPageToken: next,
		},
	)
}

func (s *Service) listInheritedInferenceProviders(ctx context.Context, access resourceAccess) ([]gatewayapi.InferenceProvider, error) {
	selected, err := s.selectedOrganizationResourceNames(
		ctx,
		access.workspaceID,
		access.claims.OrganizationID,
		agentzv1alpha1.OrganizationResourceKindInferenceProvider,
	)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return []gatewayapi.InferenceProvider{}, nil
	}
	organizationAccess := access
	organizationAccess.workspaceID = ""
	organizationNamespace := agentzv1alpha1.ScopeNamespace(
		agentzv1alpha1.ResourceScopeOrganisation,
		access.claims.OrganizationID,
	)
	items, err := s.listInferenceProviderItems(ctx, organizationNamespace, selected, organizationAccess)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].CanModify = false
		items[i].CanDelete = false
	}
	return items, nil
}

// WatchInferenceProviders handles POST /api/inference/provider/watch.
func (s *Service) WatchInferenceProviders(w http.ResponseWriter, r *http.Request, params gatewayapi.WatchInferenceProvidersParams) {
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	access, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		"",
		authorization.OperationWatchInferenceProviders,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ns := access.namespace
	var req gatewayapi.WatchInferenceProvidersRequest
	if r.Body != nil && !decodeJSONBody(w, r, &req, true) {
		return
	}
	var filter map[string]struct{}
	if req.Providers != nil {
		filter = make(map[string]struct{}, len(*req.Providers))
		for _, ref := range *req.Providers {
			filter[ref.Name] = struct{}{}
		}
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusInternalServerError,
			"internal_error",
			"streaming is unavailable",
			nil,
		))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	var previous []gatewayapi.InferenceProvider
	writeChanges := func() bool {
		items, err := s.listInferenceProviderItems(r.Context(), ns, filter, access)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				apiutil.RecordRequestError(w, "internal_error", err)
			}
			return false
		}
		if reflect.DeepEqual(previous, items) {
			return true
		}
		previous = items
		raw, err := json.Marshal(gatewayapi.WatchInferenceProvidersEvent{Providers: items})
		if err != nil {
			apiutil.RecordRequestError(w, "internal_error", err)
			return false
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if !writeChanges() {
		return
	}
	providers, err := s.agentz.AgentzV1alpha1().InferenceProviders(ns).Watch(
		r.Context(),
		metav1.ListOptions{},
	)
	if err != nil {
		apiutil.RecordRequestError(w, "internal_error", fmt.Errorf("watch inference providers: %w", err))
		return
	}
	defer providers.Stop()
	pools, err := s.agentz.AgentzV1alpha1().InferencePools(ns).Watch(
		r.Context(),
		metav1.ListOptions{},
	)
	if err != nil {
		apiutil.RecordRequestError(w, "internal_error", fmt.Errorf("watch dependent inference pools: %w", err))
		return
	}
	defer pools.Stop()
	sandboxes, err := s.agentz.AgentzV1alpha1().Sandboxes(ns).Watch(
		r.Context(),
		metav1.ListOptions{},
	)
	if err != nil {
		apiutil.RecordRequestError(w, "internal_error", fmt.Errorf("watch provider usage: %w", err))
		return
	}
	defer sandboxes.Stop()
	// Close the list-to-watch gap after both watches are established. Any
	// subsequent change is retained by its watch until the loop consumes it.
	if !writeChanges() {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case _, ok := <-providers.ResultChan():
			if !ok || !writeChanges() {
				return
			}
		case _, ok := <-pools.ResultChan():
			if !ok || !writeChanges() {
				return
			}
		case _, ok := <-sandboxes.ResultChan():
			if !ok || !writeChanges() {
				return
			}
		}
	}
}

func (s *Service) listInferenceProviderItems(ctx context.Context, namespace string, filter map[string]struct{}, access resourceAccess) ([]gatewayapi.InferenceProvider, error) {
	providers := &agentzv1alpha1.InferenceProviderList{}
	if err := s.k8sClient.List(ctx, providers, ctrlclient.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list inference providers: %w", err)
	}
	slices.SortFunc(
		providers.Items,
		func(a, b agentzv1alpha1.InferenceProvider) int {
			return strings.Compare(a.Name, b.Name)
		},
	)
	sandboxes := &agentzv1alpha1.SandboxList{}
	if err := s.usageReader.List(ctx, sandboxes, ctrlclient.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list inference provider usage: %w", err)
	}
	pools := &agentzv1alpha1.InferencePoolList{}
	if err := s.usageReader.List(ctx, pools, ctrlclient.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list inference pools: %w", err)
	}
	poolProviders := make(map[string][]string, len(pools.Items))
	for i := range pools.Items {
		seen := make(map[string]struct{}, len(pools.Items[i].Spec.Members))
		for _, member := range pools.Items[i].Spec.Members {
			if _, exists := seen[member.Provider]; exists {
				continue
			}
			seen[member.Provider] = struct{}{}
			poolProviders[pools.Items[i].Name] = append(
				poolProviders[pools.Items[i].Name],
				member.Provider,
			)
		}
	}
	usage := make(map[string]map[string]struct{})
	addUsage := func(provider, sandbox string) {
		if usage[provider] == nil {
			usage[provider] = make(map[string]struct{})
		}
		usage[provider][sandbox] = struct{}{}
	}
	for i := range sandboxes.Items {
		seenProviders := make(map[string]struct{}, len(sandboxes.Items[i].Spec.Inference.Models))
		seenPools := make(map[string]struct{}, len(sandboxes.Items[i].Spec.Inference.Models))
		for _, model := range sandboxes.Items[i].Spec.Inference.Models {
			if model.Provider == agentzv1alpha1.InferencePoolProvider {
				if _, exists := seenPools[model.Model]; exists {
					continue
				}
				seenPools[model.Model] = struct{}{}
				for _, provider := range poolProviders[model.Model] {
					addUsage(provider, sandboxes.Items[i].Name)
				}
				continue
			}
			if _, exists := seenProviders[model.Provider]; exists {
				continue
			}
			seenProviders[model.Provider] = struct{}{}
			addUsage(model.Provider, sandboxes.Items[i].Name)
		}
	}
	selected := make([]*agentzv1alpha1.InferenceProvider, 0, len(providers.Items))
	userIDs := make([]string, 0, len(providers.Items)*2)
	for i := range providers.Items {
		if filter != nil {
			if _, ok := filter[providers.Items[i].Name]; !ok {
				continue
			}
		}
		selected = append(selected, &providers.Items[i])
		userIDs = append(
			userIDs,
			providers.Items[i].Spec.CreatedByUserID,
			providers.Items[i].Spec.LastModifiedByUserID,
		)
	}
	actors, err := s.resourceActors(ctx, userIDs...)
	if err != nil {
		return nil, err
	}

	items := make([]gatewayapi.InferenceProvider, 0, len(selected))
	for _, provider := range selected {
		item, err := providerToAPI(provider, len(usage[provider.Name]), access, actors)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

// CreateInferenceProviderOAuthTicket handles POST
// /api/inference/provider/oauth-ticket.
func (s *Service) CreateInferenceProviderOAuthTicket(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateInferenceProviderOAuthTicketParams) {
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	s.createInferenceOAuthTicket(w, r, workspaceID, "", authorization.OperationCreateInferenceProviderOAuthTicket)
}

// ReauthenticateInferenceProviderOAuthTicket binds subscription sign-in to an existing provider.
func (s *Service) ReauthenticateInferenceProviderOAuthTicket(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.ReauthenticateInferenceProviderOAuthTicketParams) {
	workspaceID := ""
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	s.createInferenceOAuthTicket(w, r, workspaceID, providerName, authorization.OperationReauthenticateInferenceProviderOAuthTicket)
}

func (s *Service) createInferenceOAuthTicket(w http.ResponseWriter, r *http.Request, workspaceID, providerName string, operation authorization.Operation) {
	access, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		providerName,
		operation,
	)
	if apiErr != nil {
		if access.claims.OrganizationID != "" {
			err := s.createInferenceProviderEventTrail(
				r.Context(),
				access,
				"oauth-ticket",
				access.failureResult(),
				"create_oauth_ticket",
			)
			if err != nil {
				apiutil.WriteInternalError(w, r, err)
				return
			}
		}
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var persistenceEventTrailed bool
	defer func() {
		if persistenceEventTrailed {
			return
		}
		err := s.createInferenceProviderEventTrail(
			context.WithoutCancel(r.Context()),
			access,
			"oauth-ticket",
			gatewaydb.EventTrailResultFailed,
			"create_oauth_ticket",
		)
		if err != nil {
			slog.ErrorContext(r.Context(), "event trail failed Inference Provider OAuth ticket", slog.Any("err", err))
		}
	}()
	ns := access.namespace
	auth, ok := requestAuthState(r.Context())
	if !ok || auth.claims == nil {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusUnauthorized,
			"unauthorized",
			"oauth tickets require user authentication",
			errors.New("missing bearer claims"),
		))
		return
	}
	var req gatewayapi.CreateInferenceProviderOAuthTicketRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}

	var resourceVersion string
	if providerName != "" {
		provider := &agentzv1alpha1.InferenceProvider{}
		err := s.k8sClient.Get(r.Context(), ctrlclient.ObjectKey{Namespace: ns, Name: providerName}, provider)
		if err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("get inference provider", err))
			return
		}
		if req.ResourceVersion == nil || *req.ResourceVersion != provider.ResourceVersion {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusConflict,
				"conflict",
				"provider changed; reload before retrying",
				nil,
			))
			return
		}
		if provider.Spec.Kind != agentzv1alpha1.InferenceProviderKind(req.Kind) {
			writeProviderInputError(w, r, &inference.InputError{Field: "kind", Message: "provider kind is immutable"})
			return
		}
		resourceVersion = provider.ResourceVersion
	}

	kind := agentzv1alpha1.InferenceProviderKind(req.Kind)
	if !kind.IsSubscription() {
		writeProviderInputError(
			w,
			r,
			&inference.InputError{
				Field:   "kind",
				Message: "provider kind is not subscription-backed",
			},
		)
		return
	}
	if kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
		if err := inference.AuthorizeClaudeSubscription(r.Context(), s.k8sClient, ns); err != nil {
			writeProviderInputError(w, r, &inference.InputError{Field: "kind", Message: err.Error()})
			return
		}
	}
	if req.Credentials.AccessToken == nil || strings.TrimSpace(*req.Credentials.AccessToken) == "" {
		writeProviderInputError(
			w,
			r,
			&inference.InputError{
				Field:   "credentials.access_token",
				Message: "field is required",
			},
		)
		return
	}
	if req.Credentials.RefreshToken == nil || strings.TrimSpace(*req.Credentials.RefreshToken) == "" {
		writeProviderInputError(
			w,
			r,
			&inference.InputError{
				Field:   "credentials.refresh_token",
				Message: "field is required",
			},
		)
		return
	}
	accessToken := strings.TrimSpace(*req.Credentials.AccessToken)
	token := &oauth2.Token{
		AccessToken:  accessToken,
		RefreshToken: strings.TrimSpace(*req.Credentials.RefreshToken),
		TokenType:    "Bearer",
	}
	if req.Credentials.ExpiresAt != nil {
		token.Expiry = req.Credentials.ExpiresAt.UTC()
	}
	if !token.Expiry.After(time.Now().UTC()) {
		writeProviderInputError(
			w,
			r,
			&inference.InputError{
				Field:   "credentials.expires_at",
				Message: "must be in the future",
			},
		)
		return
	}
	record := inference.SubscriptionRecord{
		Kind:      kind,
		Token:     token,
		UpdatedAt: time.Now().UTC(),
	}
	if kind == agentzv1alpha1.InferenceProviderKindOpenAICodex {
		record.ClientID = inference.OpenAICodexClientID
		var idToken string
		if req.Credentials.IdToken != nil {
			idToken = *req.Credentials.IdToken
		}
		record.AccountID = openAIAccountID(idToken, accessToken)
		if record.AccountID == "" {
			writeProviderInputError(
				w,
				r,
				&inference.InputError{
					Field:   "credentials.id_token",
					Message: "account id claim is required",
				},
			)
			return
		}
	}
	models, provenance, discoveryErr := s.catalog.SubscriptionModels(r.Context(), record)
	if len(models) == 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadGateway,
			"model_discovery_failed",
			"subscription model discovery failed",
			discoveryErr,
		))
		return
	}
	if discoveryErr != nil {
		slog.WarnContext(
			r.Context(),
			"using embedded subscription model metadata",
			slog.String("providerKind", string(kind)),
			slog.Any("err", discoveryErr),
		)
	}
	idBytes := make([]byte, 18)
	secretBytes := make([]byte, 32)
	if _, err := rand.Read(idBytes); err != nil {
		apiutil.WriteInternalError(w, r, fmt.Errorf("create oauth ticket id: %w", err))
		return
	}
	if _, err := rand.Read(secretBytes); err != nil {
		apiutil.WriteInternalError(w, r, fmt.Errorf("create oauth ticket secret: %w", err))
		return
	}
	id := base64.RawURLEncoding.EncodeToString(idBytes)
	secret := base64.RawURLEncoding.EncodeToString(secretBytes)
	digest := sha256.Sum256(secretBytes)
	expiresAt := time.Now().UTC().Add(oauthTicketLifetime)
	ticket := inferenceOAuthTicketRecord{
		ProviderName:    providerName,
		ResourceVersion: resourceVersion,
		SecretHash:      base64.RawURLEncoding.EncodeToString(digest[:]),
		TenantID:        auth.claims.OrganizationID,
		UserID:          auth.claims.UserID,
		ExpiresAt:       expiresAt,
		Models:          models,
		Subscription:    record,
	}
	data, err := inferenceOAuthTicketData(ticket)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	path := ns + "/" + oauthTicketPathDir + "/" + id
	persistenceEventTrailed = true
	err = s.baoKV.PutMetadata(
		r.Context(),
		path,
		baoapi.KVMetadataPutInput{
			CASRequired:        true,
			DeleteVersionAfter: oauthTicketLifetime,
			MaxVersions:        1,
		},
	)
	if err != nil {
		eventTrailErr := s.createInferenceProviderEventTrail(
			r.Context(),
			access,
			id,
			gatewaydb.EventTrailResultFailed,
			"create_oauth_ticket",
		)

		if eventTrailErr != nil {
			apiutil.WriteInternalError(w, r, errors.Join(err, eventTrailErr))
			return
		}
		apiutil.WriteError(w, r, mapOpenBaoError(err))
		return
	}
	_, err = s.baoKV.Put(r.Context(), path, data, baoapi.WithCheckAndSet(0))
	if err != nil {
		cleanupErr := s.baoKV.DeleteMetadata(r.Context(), path)
		if cleanupErr != nil && !errors.Is(cleanupErr, baoapi.ErrSecretNotFound) {
			err = errors.Join(err, fmt.Errorf("clean up oauth ticket metadata: %w", cleanupErr))
		}
		eventTrailErr := s.createInferenceProviderEventTrail(
			r.Context(),
			access,
			id,
			gatewaydb.EventTrailResultFailed,
			"create_oauth_ticket",
		)

		if eventTrailErr != nil {
			apiutil.WriteInternalError(w, r, errors.Join(err, eventTrailErr))
			return
		}
		apiutil.WriteError(w, r, mapOpenBaoError(err))
		return
	}
	err = s.createInferenceProviderEventTrail(r.Context(), access, id, gatewaydb.EventTrailResultSucceeded, "create_oauth_ticket")
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	apiutil.WriteJSON(
		w,
		http.StatusCreated,
		gatewayapi.CreateInferenceProviderOAuthTicketResponse{
			Ticket:     id + "." + secret,
			ExpiresAt:  expiresAt,
			Models:     modelSuggestionsToAPI(models),
			Provenance: gatewayapi.InferenceModelSuggestionsProvenance(provenance),
		},
	)
}

// CreateInferenceProvider handles POST /api/inference/provider.
func (s *Service) CreateInferenceProvider(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateInferenceProviderParams) {
	var req gatewayapi.CreateInferenceProviderRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	name := "ip-" + strings.ReplaceAll(uuid.NewString()[:13], "-", "")
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	access, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		"",
		authorization.OperationCreateInferenceProvider,
	)
	if apiErr != nil {
		if access.claims.OrganizationID != "" {
			err := s.createInferenceProviderEventTrail(
				r.Context(),
				access,
				name,
				access.failureResult(),
				"create",
			)
			if err != nil {
				apiutil.WriteInternalError(w, r, err)
				return
			}
		}
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var persistenceEventTrailed bool
	defer func() {
		if persistenceEventTrailed {
			return
		}
		err := s.createInferenceProviderEventTrail(
			context.WithoutCancel(r.Context()),
			access,
			name,
			gatewaydb.EventTrailResultFailed,
			"create",
		)
		if err != nil {
			slog.ErrorContext(r.Context(), "event trail failed Inference Provider create", slog.Any("err", err))
		}
	}()
	ns := access.namespace
	input, err := providerInputFromWrite(req.Provider)
	if err != nil {
		writeProviderInputError(w, r, err)
		return
	}
	provider := providerFromInput(ns, name, input)
	provider.Spec.ResourceAudit = agentzv1alpha1.ResourceAudit{
		CreatedByUserID:      access.claims.UserID,
		LastModifiedByUserID: access.claims.UserID,
	}
	fields := inference.ValidateProvider(provider.Spec)
	if len(fields) > 0 {
		writeInferenceIssues(w, r, fields)
		return
	}
	isSubscription := provider.Spec.Kind.IsSubscription()
	var record map[string]any
	var ticketPath string
	if isSubscription {
		if req.OauthTicket == nil {
			writeProviderInputError(
				w,
				r,
				&inference.InputError{
					Field:   "oauth_ticket",
					Message: "field is required",
				},
			)
			return
		}
		subscription, consumedPath, err := s.consumeInferenceOAuthTicket(
			r.Context(),
			ns,
			*req.OauthTicket,
			provider,
		)
		if err != nil {
			writeProviderInputError(w, r, err)
			return
		}
		record, err = inference.SubscriptionRecordData(subscription)
		if err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		ticketPath = consumedPath
	}
	if !isSubscription {
		if req.OauthTicket != nil {
			writeProviderInputError(
				w,
				r,
				&inference.InputError{
					Field:   "oauth_ticket",
					Message: "field is only valid for subscription providers",
				},
			)
			return
		}
		record, err = inference.CredentialsForCreate(provider.Spec, input.Credentials)
		if err != nil {
			writeProviderInputError(w, r, err)
			return
		}
	}
	path := inference.CredentialPath(ns, name, provider.Spec.Kind, "")
	if record != nil {
		_, err := s.baoKV.Put(
			r.Context(),
			path,
			record,
			baoapi.WithCheckAndSet(0),
		)
		if err != nil {
			apiutil.WriteError(w, r, mapOpenBaoError(err))
			return
		}
	}
	if ticketPath != "" {
		if err := s.baoKV.DeleteMetadata(r.Context(), ticketPath); err != nil {
			cleanupErr := s.baoKV.DeleteMetadata(r.Context(), path)
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusInternalServerError,
				"oauth_ticket_cleanup_failed",
				"oauth ticket cleanup failed",
				errors.Join(err, cleanupErr),
			))
			return
		}
	}
	provider.OwnerReferences = []metav1.OwnerReference{access.owner}
	persistenceEventTrailed = true
	if err := s.k8sClient.Create(r.Context(), provider); err != nil {
		if record != nil {
			cleanupErr := s.baoKV.DeleteMetadata(r.Context(), path)
			if cleanupErr != nil && !errors.Is(cleanupErr, baoapi.ErrSecretNotFound) {
				apiutil.WriteError(w, r, apiutil.NewError(
					http.StatusInternalServerError,
					"compensation_failed",
					"provider creation failed and credential cleanup also failed",
					errors.Join(err, cleanupErr),
				))
				return
			}
		}
		eventTrailErr := s.createInferenceProviderEventTrail(
			r.Context(),
			access,
			name,
			gatewaydb.EventTrailResultFailed,
			"create",
		)

		if eventTrailErr != nil {
			apiutil.WriteInternalError(w, r, errors.Join(err, eventTrailErr))
			return
		}
		apiutil.WriteError(w, r, mapKubeHTTPError("create inference provider", err))
		return
	}
	err = s.createInferenceProviderEventTrail(r.Context(), access, name, gatewaydb.EventTrailResultSucceeded, "create")
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	actors, err := s.resourceActors(
		r.Context(),
		provider.Spec.CreatedByUserID,
		provider.Spec.LastModifiedByUserID,
	)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	item, err := providerToAPI(provider, 0, access, actors)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, item)
}

// GetInferenceProvider handles GET /api/inference/provider/{providerName}.
func (s *Service) GetInferenceProvider(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.GetInferenceProviderParams) {
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	access, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		providerName,
		authorization.OperationGetInferenceProvider,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	provider, usage, ok := s.providerAndUsage(w, r, access.namespace, providerName)
	if !ok {
		return
	}
	actors, err := s.resourceActors(
		r.Context(),
		provider.Spec.CreatedByUserID,
		provider.Spec.LastModifiedByUserID,
	)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	item, err := providerToAPI(provider, len(usage.sandboxes), access, actors)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, item)
}

// RefreshInferenceProviderModels handles GET
// /api/inference/provider/{providerName}/models.
func (s *Service) RefreshInferenceProviderModels(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.RefreshInferenceProviderModelsParams) {
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	access, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		providerName,
		authorization.OperationRefreshInferenceProviderModels,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	provider := &agentzv1alpha1.InferenceProvider{}
	key := ctrlclient.ObjectKey{Namespace: access.namespace, Name: providerName}
	err := s.k8sClient.Get(r.Context(), key, provider)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get inference provider", err))
		return
	}
	if !provider.Spec.Kind.IsSubscription() {
		writeProviderInputError(
			w,
			r,
			&inference.InputError{
				Field:   "providerName",
				Message: "provider is not subscription-backed",
			},
		)
		return
	}
	if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
		if err := inference.AuthorizeClaudeSubscription(r.Context(), s.k8sClient, provider.Namespace); err != nil {
			writeProviderInputError(w, r, &inference.InputError{Field: "kind", Message: err.Error()})
			return
		}
	}
	record, _, err := inference.ResolveSubscription(r.Context(), s.outboundHTTP, s.baoKV, provider)
	if errors.Is(err, inference.ErrSubscriptionRefresh) {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadGateway, "oauth_refresh_failed",
			"Subscription credentials could not be refreshed.", err,
		))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusServiceUnavailable, "credentials_unavailable",
			"Subscription credentials could not be refreshed. Retry shortly or re-authenticate this provider.", err,
		))
		return
	}
	models, provenance, discoveryErr := s.catalog.SubscriptionModels(r.Context(), record)
	if len(models) == 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadGateway,
			"model_discovery_failed",
			"subscription model discovery failed",
			discoveryErr,
		))
		return
	}
	if discoveryErr != nil {
		slog.WarnContext(
			r.Context(),
			"using embedded subscription model metadata",
			slog.String("provider", provider.Name),
			slog.Any("err", discoveryErr),
		)
	}
	apiutil.WriteJSON(
		w,
		http.StatusOK,
		gatewayapi.InferenceModelSuggestions{
			Models:     modelSuggestionsToAPI(models),
			Provenance: gatewayapi.InferenceModelSuggestionsProvenance(provenance),
		},
	)
}

// UpdateInferenceProvider handles PUT /api/inference/provider/{providerName}.
func (s *Service) UpdateInferenceProvider(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.UpdateInferenceProviderParams) {
	var req gatewayapi.UpdateInferenceProviderRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	input, inputErr := providerInputFromWrite(req.Provider)
	eventAction := "modify"
	if req.OauthTicket != nil || input.Credentials != (inference.CredentialValues{}) {
		eventAction = "reauthenticate"
	}
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	access, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		providerName,
		authorization.OperationUpdateInferenceProvider,
	)
	if apiErr != nil {
		if access.claims.OrganizationID != "" {
			err := s.createInferenceProviderEventTrail(
				r.Context(),
				access,
				providerName,
				access.failureResult(),
				eventAction,
			)
			if err != nil {
				apiutil.WriteInternalError(w, r, err)
				return
			}
		}
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var persistenceEventTrailed bool
	defer func() {
		if persistenceEventTrailed {
			return
		}
		err := s.createInferenceProviderEventTrail(
			context.WithoutCancel(r.Context()),
			access,
			providerName,
			gatewaydb.EventTrailResultFailed,
			eventAction,
		)
		if err != nil {
			slog.ErrorContext(r.Context(), "event trail failed Inference Provider update", slog.Any("err", err))
		}
	}()
	ns := access.namespace
	if inputErr != nil {
		writeProviderInputError(w, r, inputErr)
		return
	}
	current := &agentzv1alpha1.InferenceProvider{}
	key := ctrlclient.ObjectKey{Namespace: ns, Name: providerName}
	if err := s.k8sClient.Get(r.Context(), key, current); err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get inference provider", err))
		return
	}
	if current.ResourceVersion != req.ResourceVersion {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusConflict,
			"conflict",
			"provider changed since it was loaded",
			apierrors.NewConflict(
				agentzv1alpha1.Resource("inferenceproviders"),
				current.Name,
				fmt.Errorf("resource version does not match"),
			),
		))
		return
	}
	desired := providerFromInput(ns, current.Name, input)
	desired.ResourceVersion = current.ResourceVersion
	desired.Spec.CredentialRevision = current.Spec.CredentialRevision
	desired.Spec.ResourceAudit = agentzv1alpha1.ResourceAudit{
		CreatedByUserID:      current.Spec.CreatedByUserID,
		LastModifiedByUserID: access.claims.UserID,
	}
	if desired.Spec.Kind != current.Spec.Kind {
		writeInferenceIssues(
			w,
			r,
			[]inference.Issue{{
				Field:   "kind",
				Message: "provider kind is immutable",
			}},
		)
		return
	}
	if desired.Spec.CatalogProvider != current.Spec.CatalogProvider {
		writeInferenceIssues(
			w,
			r,
			[]inference.Issue{{
				Field:   "catalog_provider",
				Message: "catalog provider is immutable",
			}},
		)
		return
	}
	if fields := inference.ValidateProvider(desired.Spec); len(fields) > 0 {
		writeInferenceIssues(w, r, fields)
		return
	}
	modelIssues, err := inference.ValidateModelRemoval(
		r.Context(),
		s.usageReader,
		current,
		desired,
	)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if len(modelIssues) > 0 {
		writeInferenceIssues(w, r, modelIssues)
		return
	}
	record, rotate, err := inference.CredentialsForUpdate(
		desired.Spec,
		input.Credentials,
	)
	if err != nil {
		writeProviderInputError(w, r, err)
		return
	}
	if req.OauthTicket != nil {
		if !current.Spec.Kind.IsSubscription() {
			writeProviderInputError(w, r, &inference.InputError{
				Field:   "oauth_ticket",
				Message: "only valid for subscription providers",
			})
			return
		}
		subscription, ticketPath, ticketErr := s.consumeInferenceOAuthTicket(r.Context(), ns, *req.OauthTicket, desired)
		if ticketErr != nil {
			writeProviderInputError(w, r, ticketErr)
			return
		}
		record, err = inference.SubscriptionRecordData(subscription)
		if err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		if err = s.baoKV.DeleteMetadata(r.Context(), ticketPath); err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		rotate = true
	}
	oldCompatible := current.Spec.OpenAICompatible
	if oldCompatible == nil {
		oldCompatible = current.Spec.AnthropicCompatible
	}
	newCompatible := desired.Spec.OpenAICompatible
	if newCompatible == nil {
		newCompatible = desired.Spec.AnthropicCompatible
	}
	oldNoAuth := oldCompatible != nil && oldCompatible.AuthMode == agentzv1alpha1.CompatibleProviderAuthModeNone
	newNoAuth := newCompatible != nil && newCompatible.AuthMode == agentzv1alpha1.CompatibleProviderAuthModeNone
	azureAuthChanged := current.Spec.Azure != nil && desired.Spec.Azure != nil &&
		current.Spec.Azure.AuthMode != desired.Spec.Azure.AuthMode
	bedrockAuthChanged := current.Spec.Bedrock != nil && desired.Spec.Bedrock != nil &&
		current.Spec.Bedrock.AuthMode != desired.Spec.Bedrock.AuthMode
	if (azureAuthChanged || bedrockAuthChanged) && !rotate {
		writeProviderInputError(
			w,
			r,
			&inference.InputError{
				Field:   "credentials",
				Message: "complete credentials are required when changing authentication mode",
			},
		)
		return
	}
	if oldNoAuth && !newNoAuth && !rotate {
		writeProviderInputError(
			w,
			r,
			&inference.InputError{
				Field:   "credentials.api_key",
				Message: "field is required when enabling authentication",
			},
		)
		return
	}
	oldPath := inference.CredentialPath(ns, current.Name, current.Spec.Kind, current.Spec.CredentialRevision)
	path := oldPath
	credentialChanged := rotate || (!oldNoAuth && newNoAuth)
	if rotate {
		desired.Spec.CredentialRevision = uuid.NewString()
		path = inference.CredentialPath(ns, current.Name, current.Spec.Kind, desired.Spec.CredentialRevision)
		_, err = s.baoKV.Put(r.Context(), path, record, baoapi.WithCheckAndSet(0))
		if err != nil {
			apiutil.WriteError(w, r, mapOpenBaoError(err))
			return
		}
	}
	if !oldNoAuth && newNoAuth {
		eventAction = "remove_credentials"
	}
	current.Spec = desired.Spec
	if current.Annotations == nil {
		current.Annotations = map[string]string{}
	}
	if credentialChanged {
		// Persist cleanup with the spec so controller delays cannot remove
		// the source still referenced by the live ExternalSecret.
		key := inference.SupersededCredentialsAnnotation
		current.Annotations[key] += "\n" + oldPath
	}
	current.Annotations[providerUpdatedAtAnnotation] = time.Now().UTC().Format(time.RFC3339Nano)
	persistenceEventTrailed = true
	if err := s.k8sClient.Update(r.Context(), current); err != nil {
		if rotate && (apierrors.IsConflict(err) || apierrors.IsInvalid(err) || apierrors.IsForbidden(err)) {
			cleanupErr := s.baoKV.DeleteMetadata(context.WithoutCancel(r.Context()), path)
			if cleanupErr != nil {
				slog.ErrorContext(r.Context(), "clean up rejected provider credentials", "err", cleanupErr)
			}
		}
		eventTrailErr := s.createInferenceProviderEventTrail(
			r.Context(),
			access,
			providerName,
			gatewaydb.EventTrailResultFailed, eventAction,
		)

		if eventTrailErr != nil {
			apiutil.WriteInternalError(w, r, errors.Join(err, eventTrailErr))
			return
		}

		apiutil.WriteError(w, r, mapKubeHTTPError("update inference provider", err))
		return
	}

	err = s.createInferenceProviderEventTrail(r.Context(), access, providerName, gatewaydb.EventTrailResultSucceeded, eventAction)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	_, usage, ok := s.providerAndUsage(w, r, ns, current.Name)
	if !ok {
		return
	}
	actors, err := s.resourceActors(
		r.Context(),
		current.Spec.CreatedByUserID,
		current.Spec.LastModifiedByUserID,
	)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	item, err := providerToAPI(current, len(usage.sandboxes), access, actors)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, item)
}

// DeleteInferenceProvider handles DELETE /api/inference/provider/{providerName}.
func (s *Service) DeleteInferenceProvider(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.DeleteInferenceProviderParams) {
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	access, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		providerName,
		authorization.OperationDeleteInferenceProvider,
	)
	if apiErr != nil {
		if access.claims.OrganizationID != "" {
			err := s.createInferenceProviderEventTrail(
				r.Context(),
				access,
				providerName,
				access.failureResult(), "delete",
			)
			if err != nil {
				apiutil.WriteInternalError(w, r, err)
				return
			}
		}
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var persistenceEventTrailed bool
	defer func() {
		if persistenceEventTrailed {
			return
		}
		err := s.createInferenceProviderEventTrail(
			context.WithoutCancel(r.Context()),
			access,
			providerName,
			gatewaydb.EventTrailResultFailed, "delete",
		)
		if err != nil {
			slog.ErrorContext(r.Context(), "event trail failed Inference Provider delete", slog.Any("err", err))
		}
	}()
	provider, usage, ok := s.providerAndUsage(w, r, access.namespace, providerName)
	if !ok {
		return
	}
	conflict, err := s.selectedOrganizationResourceConflict(
		r.Context(),
		access,
		agentzv1alpha1.OrganizationResourceKindInferenceProvider,
		providerName,
	)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if conflict != nil {
		apiutil.WriteError(w, r, conflict)
		return
	}
	if len(usage.pools) > 0 || len(usage.sandboxes) > 0 {
		fields := make([]gatewayapi.FieldError, 0, len(usage.pools)+len(usage.sandboxes))
		for _, pool := range usage.pools {
			fields = append(
				fields,
				gatewayapi.FieldError{
					Field:   "pools",
					Message: pool,
				},
			)
		}
		for _, sandbox := range usage.sandboxes {
			fields = append(
				fields,
				gatewayapi.FieldError{
					Field:   "sandboxes",
					Message: sandbox,
				},
			)
		}
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusConflict,
			"provider_referenced",
			"provider is referenced by one or more pools or sandboxes",
			errBadRequest,
			fields...,
		))
		return
	}
	persistenceEventTrailed = true
	if err := s.k8sClient.Delete(r.Context(), provider); err != nil {
		eventTrailErr := s.createInferenceProviderEventTrail(
			r.Context(),
			access,
			providerName,
			gatewaydb.EventTrailResultFailed, "delete",
		)

		if eventTrailErr != nil {
			apiutil.WriteInternalError(w, r, errors.Join(err, eventTrailErr))
			return
		}
		apiutil.WriteError(w, r, mapKubeHTTPError("delete inference provider", err))
		return
	}
	err = s.createInferenceProviderEventTrail(r.Context(), access, providerName, gatewaydb.EventTrailResultSucceeded, "delete")
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetInferenceProviderUsage handles GET /api/inference/provider/{providerName}/usage.
func (s *Service) GetInferenceProviderUsage(w http.ResponseWriter, r *http.Request, providerName gatewayapi.InferenceProviderNamePath, params gatewayapi.GetInferenceProviderUsageParams) {
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	access, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		providerName,
		authorization.OperationGetInferenceProviderUsage,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	_, usage, ok := s.providerAndUsage(w, r, access.namespace, providerName)
	if !ok {
		return
	}
	apiutil.WriteJSON(
		w,
		http.StatusOK,
		gatewayapi.InferenceProviderUsage{
			Provider:  providerName,
			Pools:     usage.pools,
			Sandboxes: usage.sandboxes,
		},
	)
}

// ListInferenceProviderCatalog handles GET /api/inference/provider/catalog.
func (s *Service) ListInferenceProviderCatalog(w http.ResponseWriter, r *http.Request, params gatewayapi.ListInferenceProviderCatalogParams) {
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	_, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		"",
		authorization.OperationListInferenceProviderCatalog,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var query string
	if params.Q != nil {
		query = *params.Q
	}
	commit, entries := s.catalog.Entries(query)
	tenant, err := tenantObject(r.Context())
	allowClaudeSubscription := err == nil && tenant.Spec.AllowClaudeSubscription
	providers := make([]gatewayapi.InferenceProviderCatalogEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription && !allowClaudeSubscription {
			continue
		}
		provider := gatewayapi.InferenceProviderCatalogEntry{
			Name:         entry.Name,
			ProviderId:   entry.ProviderID,
			ProviderKind: gatewayapi.InferenceProviderKind(entry.Kind),
		}
		if entry.BaseURL != "" {
			provider.BaseUrl = &entry.BaseURL
		}
		if entry.BaseURLTemplate != "" {
			provider.BaseUrlTemplate = &entry.BaseURLTemplate
		}
		if entry.AuthHeader != "" {
			provider.AuthHeader = &entry.AuthHeader
		}
		if entry.AuthPrefix != "" {
			provider.AuthPrefix = &entry.AuthPrefix
		}
		if entry.Doc != "" {
			provider.DocumentationUrl = &entry.Doc
		}
		if entry.Formats != nil {
			provider.Formats = &entry.Formats
		}
		providers = append(providers, provider)
	}
	apiutil.WriteJSON(
		w,
		http.StatusOK,
		gatewayapi.InferenceProviderCatalog{
			Commit:    commit,
			Providers: providers,
		},
	)
}

// ListInferenceModelSuggestions handles the provider model-catalog endpoint.
func (s *Service) ListInferenceModelSuggestions(w http.ResponseWriter, r *http.Request, catalogProvider string, params gatewayapi.ListInferenceModelSuggestionsParams) {
	var workspaceID string
	if params.XAgentZWorkspaceID != nil {
		workspaceID = *params.XAgentZWorkspaceID
	}
	_, apiErr := s.resolveInferenceProviderAccess(
		r.Context(),
		workspaceID,
		"",
		authorization.OperationListInferenceModelSuggestions,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	models, provenance, err := s.catalog.Suggestions(
		r.Context(),
		catalogProvider,
		agentzv1alpha1.InferenceProviderKind(params.ProviderKind),
	)
	if err != nil {
		slog.WarnContext(
			r.Context(),
			"using embedded inference model catalog",
			slog.String("catalogProvider", catalogProvider),
			slog.String("providerKind", string(params.ProviderKind)),
			slog.Any("err", err),
		)
	}
	if models == nil {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"unsupported catalog provider and provider kind",
			errBadRequest,
		))
		return
	}
	apiutil.WriteJSON(
		w,
		http.StatusOK,
		gatewayapi.InferenceModelSuggestions{
			Models:     modelSuggestionsToAPI(models),
			Provenance: gatewayapi.InferenceModelSuggestionsProvenance(provenance),
		},
	)
}

func (s *Service) providerAndUsage(w http.ResponseWriter, r *http.Request, namespace, providerName string) (*agentzv1alpha1.InferenceProvider, providerUsage, bool) {
	usage := providerUsage{
		pools:     []string{},
		sandboxes: []string{},
	}
	provider := &agentzv1alpha1.InferenceProvider{}
	key := ctrlclient.ObjectKey{
		Namespace: namespace,
		Name:      strings.TrimSpace(providerName),
	}
	if err := s.k8sClient.Get(r.Context(), key, provider); err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get inference provider", err))
		return nil, usage, false
	}
	pools := &agentzv1alpha1.InferencePoolList{}
	err := s.usageReader.List(
		r.Context(),
		pools,
		ctrlclient.InNamespace(namespace),
		ctrlclient.MatchingFields{inference.PoolByProviderIndex: provider.Name},
	)
	if err != nil {
		apiutil.WriteInternalError(w, r, fmt.Errorf("list dependent inference pools: %w", err))
		return nil, usage, false
	}
	poolNames := make(map[string]struct{}, len(pools.Items))
	for _, pool := range pools.Items {
		poolNames[pool.Name] = struct{}{}
		usage.pools = append(usage.pools, pool.Name)
	}
	sandboxes := &agentzv1alpha1.SandboxList{}
	err = s.usageReader.List(r.Context(), sandboxes, ctrlclient.InNamespace(namespace))
	if err != nil {
		apiutil.WriteInternalError(w, r, fmt.Errorf("list inference provider usage: %w", err))
		return nil, usage, false
	}
	seen := make(map[string]struct{}, len(sandboxes.Items))
	for _, sandbox := range sandboxes.Items {
		for _, model := range sandbox.Spec.Inference.Models {
			direct := model.Provider == provider.Name
			_, transitive := poolNames[model.Model]
			if !direct && (model.Provider != agentzv1alpha1.InferencePoolProvider || !transitive) {
				continue
			}
			seen[sandbox.Name] = struct{}{}
			break
		}
	}
	for sandbox := range seen {
		usage.sandboxes = append(usage.sandboxes, sandbox)
	}
	slices.Sort(usage.pools)
	slices.Sort(usage.sandboxes)
	return provider, usage, true
}

func providerInputFromWrite(req gatewayapi.InferenceProviderWriteDiscriminator) (providerInput, error) {
	input := providerInput{}
	providerKind, err := req.Discriminator()
	if err != nil {
		return input, &inference.InputError{Field: "kind", Message: "provider kind is required"}
	}
	switch providerKind {
	case "OpenAI":
		value, err := req.AsOpenAIInferenceProviderWrite()
		if err != nil {
			return input, &inference.InputError{
				Field:   "kind",
				Message: "openai configuration does not match provider kind",
			}
		}
		input.DisplayName, input.CatalogProvider = value.DisplayName, value.CatalogProvider
		input.Kind, input.Models = gatewayapi.InferenceProviderKindOpenAI, value.Models
		input.OpenAI = &value.Openai
		if value.Credentials.ApiKey != nil {
			input.Credentials.APIKey = *value.Credentials.ApiKey
		}
	case "OpenAICodex":
		value, err := req.AsOpenAICodexInferenceProviderWrite()
		if err != nil {
			return input, &inference.InputError{
				Field:   "kind",
				Message: "openai codex configuration does not match provider kind",
			}
		}
		input.DisplayName = value.DisplayName
		input.CatalogProvider = string(value.CatalogProvider)
		input.Kind = gatewayapi.InferenceProviderKindOpenAICodex
		input.Models = value.Models
	case "ClaudeSubscription":
		value, err := req.AsClaudeSubscriptionInferenceProviderWrite()
		if err != nil {
			return input, &inference.InputError{
				Field:   "kind",
				Message: "Claude subscription configuration does not match provider kind",
			}
		}
		input.DisplayName = value.DisplayName
		input.CatalogProvider = string(value.CatalogProvider)
		input.Kind = gatewayapi.InferenceProviderKindClaudeSubscription
		input.Models = value.Models
	case "Anthropic":
		value, err := req.AsAnthropicInferenceProviderWrite()
		if err != nil {
			return input, &inference.InputError{
				Field:   "kind",
				Message: "anthropic configuration does not match provider kind",
			}
		}
		input.DisplayName = value.DisplayName
		input.CatalogProvider = value.CatalogProvider
		input.Kind = gatewayapi.InferenceProviderKindAnthropic
		input.Models = value.Models
		input.Anthropic = &value.Anthropic
		if value.Credentials.ApiKey != nil {
			input.Credentials.APIKey = *value.Credentials.ApiKey
		}
	case "Gemini":
		value, err := req.AsGeminiInferenceProviderWrite()
		if err != nil {
			return input, &inference.InputError{
				Field:   "kind",
				Message: "gemini configuration does not match provider kind",
			}
		}
		input.DisplayName, input.CatalogProvider = value.DisplayName, value.CatalogProvider
		input.Kind, input.Models = gatewayapi.InferenceProviderKindGemini, value.Models
		input.Gemini = &value.Gemini
		if value.Credentials.ApiKey != nil {
			input.Credentials.APIKey = *value.Credentials.ApiKey
		}
	case "VertexAI":
		value, err := req.AsVertexAIInferenceProviderWrite()
		if err != nil {
			return input, &inference.InputError{
				Field:   "kind",
				Message: "vertex ai configuration does not match provider kind",
			}
		}
		input.DisplayName = value.DisplayName
		input.CatalogProvider = value.CatalogProvider
		input.Kind = gatewayapi.InferenceProviderKindVertexAI
		input.Models = value.Models
		input.VertexAI = &value.VertexAi
		if value.Credentials.ServiceAccountJson != nil {
			input.Credentials.ServiceAccountJSON = *value.Credentials.ServiceAccountJson
		}
	case "Bedrock":
		value, err := req.AsBedrockInferenceProviderWrite()
		if err != nil {
			return input, &inference.InputError{
				Field:   "kind",
				Message: "bedrock configuration does not match provider kind",
			}
		}
		input.DisplayName, input.CatalogProvider = value.DisplayName, value.CatalogProvider
		input.Kind, input.Models = gatewayapi.InferenceProviderKindBedrock, value.Models
		input.Bedrock = &value.Bedrock
		if value.Credentials.AccessKey != nil {
			input.Credentials.AccessKey = *value.Credentials.AccessKey
		}
		if value.Credentials.SecretKey != nil {
			input.Credentials.SecretKey = *value.Credentials.SecretKey
		}
		if value.Credentials.SessionToken != nil {
			input.Credentials.SessionToken = *value.Credentials.SessionToken
		}
		if value.Credentials.BearerToken != nil {
			input.Credentials.BearerToken = *value.Credentials.BearerToken
		}
	case "Azure":
		value, err := req.AsAzureInferenceProviderWrite()
		if err != nil {
			return input, &inference.InputError{
				Field:   "kind",
				Message: "azure configuration does not match provider kind",
			}
		}
		input.DisplayName, input.CatalogProvider = value.DisplayName, value.CatalogProvider
		input.Kind, input.Models = gatewayapi.InferenceProviderKindAzure, value.Models
		input.Azure = &value.Azure
		if value.Credentials.ApiKey != nil {
			input.Credentials.APIKey = *value.Credentials.ApiKey
		}
		if value.Credentials.ClientId != nil {
			input.Credentials.ClientID = *value.Credentials.ClientId
		}
		if value.Credentials.TenantId != nil {
			input.Credentials.TenantID = *value.Credentials.TenantId
		}
		if value.Credentials.ClientSecret != nil {
			input.Credentials.ClientSecret = *value.Credentials.ClientSecret
		}
	case "OpenAICompatible":
		value, err := req.AsOpenAICompatibleInferenceProviderWrite()
		if err != nil {
			return input, &inference.InputError{
				Field:   "kind",
				Message: "custom configuration does not match provider kind",
			}
		}
		input.DisplayName = value.DisplayName
		input.CatalogProvider = value.CatalogProvider
		input.Kind = gatewayapi.InferenceProviderKindOpenAICompatible
		input.Models = value.Models
		input.Compatible = &value.OpenaiCompatible
		if value.Credentials.ApiKey != nil {
			input.Credentials.APIKey = *value.Credentials.ApiKey
		}
	case "AnthropicCompatible":
		value, err := req.AsAnthropicCompatibleInferenceProviderWrite()
		if err != nil {
			return input, &inference.InputError{
				Field:   "kind",
				Message: "anthropic-compatible configuration does not match provider kind",
			}
		}
		input.DisplayName = value.DisplayName
		input.CatalogProvider = value.CatalogProvider
		input.Kind = gatewayapi.InferenceProviderKindAnthropicCompatible
		input.Models = value.Models
		input.Compatible = &value.AnthropicCompatible
		if value.Credentials.ApiKey != nil {
			input.Credentials.APIKey = *value.Credentials.ApiKey
		}
	default:
		return input, &inference.InputError{Field: "kind", Message: "unsupported provider kind"}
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
				providerUpdatedAtAnnotation: time.Now().UTC().Format(time.RFC3339Nano),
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
		provider.Spec.OpenAI = &agentzv1alpha1.OpenAIProviderConfig{}
		if input.OpenAI.BaseUrl != nil {
			provider.Spec.OpenAI.BaseURL = *input.OpenAI.BaseUrl
		}
	}
	if input.Anthropic != nil {
		provider.Spec.Anthropic = &agentzv1alpha1.AnthropicProviderConfig{}
		if input.Anthropic.BaseUrl != nil {
			provider.Spec.Anthropic.BaseURL = *input.Anthropic.BaseUrl
		}
	}
	if input.Gemini != nil {
		provider.Spec.Gemini = &agentzv1alpha1.GeminiProviderConfig{}
		if input.Gemini.BaseUrl != nil {
			provider.Spec.Gemini.BaseURL = *input.Gemini.BaseUrl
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
		}
		if input.Azure.Project != nil {
			provider.Spec.Azure.Project = *input.Azure.Project
		}
	}
	if input.Compatible != nil {
		value := input.Compatible
		cfg := &agentzv1alpha1.CompatibleProviderConfig{
			BaseURL:  value.BaseUrl,
			AuthMode: agentzv1alpha1.CompatibleProviderAuthMode(value.AuthMode),
		}
		if value.Path != nil {
			cfg.Path = *value.Path
		}
		if value.PathPrefix != nil {
			cfg.PathPrefix = *value.PathPrefix
		}
		if value.Formats != nil {
			cfg.Formats = *value.Formats
		}
		if value.AuthHeader != nil {
			cfg.AuthHeader = *value.AuthHeader
		}
		if value.AuthPrefix != nil {
			cfg.AuthPrefix = *value.AuthPrefix
		}
		if value.AllowPrivateEndpoint != nil {
			cfg.AllowPrivateEndpoint = *value.AllowPrivateEndpoint
		}
		if value.SkipTlsVerify != nil {
			cfg.SkipTLSVerify = *value.SkipTlsVerify
		}
		if value.Headers != nil {
			cfg.Headers = make(
				[]agentzv1alpha1.InferenceProviderHeader,
				0,
				len(*value.Headers),
			)
			for _, header := range *value.Headers {
				cfg.Headers = append(
					cfg.Headers,
					agentzv1alpha1.InferenceProviderHeader{Name: header.Name, Value: header.Value},
				)
			}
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
	conditions := make([]gatewayapi.InferenceProviderCondition, 0, len(provider.Status.Conditions))
	for _, condition := range provider.Status.Conditions {
		conditions = append(
			conditions,
			gatewayapi.InferenceProviderCondition{
				Type:    condition.Type,
				Status:  gatewayapi.InferenceProviderConditionStatus(condition.Status),
				Reason:  condition.Reason,
				Message: condition.Message,
			},
		)
	}
	updatedAt := provider.CreationTimestamp.Time
	if raw := provider.Annotations[providerUpdatedAtAnnotation]; raw != "" {
		if value, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			updatedAt = value
		}
	}
	scope := authorization.Scope{
		OrganizationID: access.claims.OrganizationID,
		WorkspaceID:    access.workspaceID,
	}
	creator := provider.Spec.CreatedByUserID == access.claims.UserID &&
		access.effective.Allows(scope, authorization.OperationCreateInferenceProvider)
	out := gatewayapi.InferenceProvider{
		Scope:           resourceScope(access.workspaceID),
		Id:              provider.Name,
		ResourceVersion: provider.ResourceVersion,
		DisplayName:     provider.Spec.DisplayName,
		CatalogProvider: provider.Spec.CatalogProvider,
		Models:          modelsToAPI(provider.Spec.Models),
		State:           state,
		Conditions:      conditions,
		ModelCount:      len(provider.Spec.Models),
		UsageCount:      usage,
		CanModify:       access.effective.Allows(scope, authorization.OperationUpdateInferenceProvider) || creator,
		CanDelete:       access.effective.Allows(scope, authorization.OperationDeleteInferenceProvider) || creator,
		CreatedAt:       provider.CreationTimestamp.Time,
		UpdatedAt:       updatedAt,
		CreatedBy:       actors[provider.Spec.CreatedByUserID],
		LastModifiedBy:  actors[provider.Spec.LastModifiedByUserID],
	}
	switch provider.Spec.Kind {
	case agentzv1alpha1.InferenceProviderKindOpenAICodex:
		err := out.FromOpenAICodexInferenceProviderRead(
			gatewayapi.OpenAICodexInferenceProviderRead{
				Kind: gatewayapi.OpenAICodexInferenceProviderReadKindOpenAICodex,
			},
		)
		if err != nil {
			return out, fmt.Errorf("render openai codex provider response: %w", err)
		}
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
		err := out.FromClaudeSubscriptionInferenceProviderRead(
			gatewayapi.ClaudeSubscriptionInferenceProviderRead{
				Kind: gatewayapi.ClaudeSubscriptionInferenceProviderReadKindClaudeSubscription,
			},
		)
		if err != nil {
			return out, fmt.Errorf("render Claude subscription provider response: %w", err)
		}
	case agentzv1alpha1.InferenceProviderKindOpenAI:
		config := gatewayapi.OpenAIProviderConfig{}
		if provider.Spec.OpenAI.BaseURL != "" {
			config.BaseUrl = &provider.Spec.OpenAI.BaseURL
		}
		err := out.FromOpenAIInferenceProviderRead(gatewayapi.OpenAIInferenceProviderRead{
			Kind:   gatewayapi.OpenAIInferenceProviderReadKindOpenAI,
			Openai: config,
		})
		if err != nil {
			return out, fmt.Errorf("render OpenAI provider response: %w", err)
		}
	case agentzv1alpha1.InferenceProviderKindAnthropic:
		config := gatewayapi.AnthropicProviderConfig{}
		if provider.Spec.Anthropic.BaseURL != "" {
			config.BaseUrl = &provider.Spec.Anthropic.BaseURL
		}
		err := out.FromAnthropicInferenceProviderRead(gatewayapi.AnthropicInferenceProviderRead{
			Kind:      gatewayapi.AnthropicInferenceProviderReadKindAnthropic,
			Anthropic: config,
		})
		if err != nil {
			return out, fmt.Errorf("render Anthropic provider response: %w", err)
		}
	case agentzv1alpha1.InferenceProviderKindGemini:
		config := gatewayapi.GeminiProviderConfig{}
		if provider.Spec.Gemini.BaseURL != "" {
			config.BaseUrl = &provider.Spec.Gemini.BaseURL
		}
		err := out.FromGeminiInferenceProviderRead(gatewayapi.GeminiInferenceProviderRead{
			Kind:   gatewayapi.GeminiInferenceProviderReadKindGemini,
			Gemini: config,
		})
		if err != nil {
			return out, fmt.Errorf("render Gemini provider response: %w", err)
		}
	case agentzv1alpha1.InferenceProviderKindVertexAI:
		err := out.FromVertexAIInferenceProviderRead(gatewayapi.VertexAIInferenceProviderRead{
			Kind: gatewayapi.VertexAIInferenceProviderReadKindVertexAI,
			VertexAi: gatewayapi.VertexAIProviderConfig{
				Project: provider.Spec.VertexAI.Project,
				Region:  provider.Spec.VertexAI.Region,
			},
		})
		if err != nil {
			return out, fmt.Errorf("render Vertex AI provider response: %w", err)
		}
	case agentzv1alpha1.InferenceProviderKindBedrock:
		err := out.FromBedrockInferenceProviderRead(gatewayapi.BedrockInferenceProviderRead{
			Kind: gatewayapi.BedrockInferenceProviderReadKindBedrock,
			Bedrock: gatewayapi.BedrockProviderConfig{
				Region:   provider.Spec.Bedrock.Region,
				AuthMode: gatewayapi.BedrockProviderConfigAuthMode(provider.Spec.Bedrock.AuthMode),
			},
		})
		if err != nil {
			return out, fmt.Errorf("render Bedrock provider response: %w", err)
		}
	case agentzv1alpha1.InferenceProviderKindAzure:
		config := gatewayapi.AzureProviderConfig{
			ResourceType: gatewayapi.AzureProviderConfigResourceType(provider.Spec.Azure.ResourceType),
			ResourceName: provider.Spec.Azure.ResourceName,
			ApiVersion:   provider.Spec.Azure.APIVersion,
			AuthMode:     gatewayapi.AzureProviderConfigAuthMode(provider.Spec.Azure.AuthMode),
		}
		if provider.Spec.Azure.Project != "" {
			config.Project = &provider.Spec.Azure.Project
		}
		err := out.FromAzureInferenceProviderRead(gatewayapi.AzureInferenceProviderRead{
			Kind:  gatewayapi.AzureInferenceProviderReadKindAzure,
			Azure: config,
		})
		if err != nil {
			return out, fmt.Errorf("render Azure provider response: %w", err)
		}
	case agentzv1alpha1.InferenceProviderKindOpenAICompatible,
		agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		value := provider.Spec.OpenAICompatible
		if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindAnthropicCompatible {
			value = provider.Spec.AnthropicCompatible
		}
		formats := inference.Formats(provider.Spec)
		config := gatewayapi.CompatibleProviderConfig{
			BaseUrl:  value.BaseURL,
			AuthMode: gatewayapi.CompatibleProviderConfigAuthMode(value.AuthMode),
			Formats:  &formats,
		}
		if value.Path != "" {
			config.Path = &value.Path
		}
		if value.PathPrefix != "" {
			config.PathPrefix = &value.PathPrefix
		}
		if value.AuthHeader != "" {
			config.AuthHeader = &value.AuthHeader
		}
		if value.AuthPrefix != "" {
			config.AuthPrefix = &value.AuthPrefix
		}
		config.AllowPrivateEndpoint = &value.AllowPrivateEndpoint
		config.SkipTlsVerify = &value.SkipTLSVerify
		headers := make([]gatewayapi.InferenceProviderHeader, 0, len(value.Headers))
		for _, header := range value.Headers {
			headers = append(
				headers,
				gatewayapi.InferenceProviderHeader{
					Name:  header.Name,
					Value: header.Value,
				},
			)
		}
		config.Headers = &headers
		var err error
		switch provider.Spec.Kind {
		case agentzv1alpha1.InferenceProviderKindOpenAICompatible:
			err = out.FromOpenAICompatibleInferenceProviderRead(
				gatewayapi.OpenAICompatibleInferenceProviderRead{
					Kind:             gatewayapi.OpenAICompatibleInferenceProviderReadKindOpenAICompatible,
					OpenaiCompatible: config,
				},
			)
		case agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
			err = out.FromAnthropicCompatibleInferenceProviderRead(
				gatewayapi.AnthropicCompatibleInferenceProviderRead{
					Kind:                gatewayapi.AnthropicCompatibleInferenceProviderReadKindAnthropicCompatible,
					AnthropicCompatible: config,
				},
			)
		}
		if err != nil {
			return out, fmt.Errorf("render custom provider response: %w", err)
		}
	default:
		return out, fmt.Errorf("render unsupported provider kind %q", provider.Spec.Kind)
	}
	return out, nil
}

func inferenceOAuthTicketData(ticket inferenceOAuthTicketRecord) (map[string]any, error) {
	payload, err := json.Marshal(ticket)
	if err != nil {
		return nil, fmt.Errorf("marshal inference oauth ticket: %w", err)
	}
	data := map[string]any{}
	if err := json.Unmarshal(payload, &data); err != nil {
		return nil, fmt.Errorf("encode inference oauth ticket: %w", err)
	}
	return data, nil
}

func decodeInferenceOAuthTicket(data map[string]any) (inferenceOAuthTicketRecord, error) {
	payload, err := json.Marshal(data)
	if err != nil {
		return inferenceOAuthTicketRecord{}, fmt.Errorf("marshal inference oauth ticket: %w", err)
	}
	var ticket inferenceOAuthTicketRecord
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ticket); err != nil {
		return inferenceOAuthTicketRecord{}, fmt.Errorf("decode inference oauth ticket: %w", err)
	}
	return ticket, nil
}

func (s *Service) consumeInferenceOAuthTicket(ctx context.Context, namespace, raw string, provider *agentzv1alpha1.InferenceProvider) (inference.SubscriptionRecord, string, error) {
	if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
		if err := inference.AuthorizeClaudeSubscription(ctx, s.k8sClient, namespace); err != nil {
			return inference.SubscriptionRecord{}, "", &inference.InputError{Field: "kind", Message: err.Error()}
		}
	}
	id, secret, ok := strings.Cut(strings.TrimSpace(raw), ".")
	if !ok {
		return inference.SubscriptionRecord{}, "", &inference.InputError{
			Field:   "oauth_ticket",
			Message: "ticket is invalid or expired",
		}
	}
	idBytes, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil || len(idBytes) != 18 {
		return inference.SubscriptionRecord{}, "", &inference.InputError{
			Field:   "oauth_ticket",
			Message: "ticket is invalid or expired",
		}
	}
	secretBytes, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(secretBytes) != 32 {
		return inference.SubscriptionRecord{}, "", &inference.InputError{
			Field:   "oauth_ticket",
			Message: "ticket is invalid or expired",
		}
	}
	auth, ok := requestAuthState(ctx)
	if !ok || auth.claims == nil {
		return inference.SubscriptionRecord{}, "", &inference.InputError{
			Field:   "oauth_ticket",
			Message: "ticket is invalid or expired",
		}
	}
	path := namespace + "/" + oauthTicketPathDir + "/" + id
	secretRecord, err := s.baoKV.Get(ctx, path)
	if errors.Is(err, baoapi.ErrSecretNotFound) {
		return inference.SubscriptionRecord{}, "", &inference.InputError{
			Field:   "oauth_ticket",
			Message: "ticket is invalid or expired",
		}
	}
	if err != nil {
		return inference.SubscriptionRecord{}, "", fmt.Errorf(
			"read inference oauth ticket: %w",
			err,
		)
	}
	if secretRecord.VersionMetadata == nil {
		return inference.SubscriptionRecord{}, "", errors.New(
			"read inference oauth ticket: missing version metadata",
		)
	}
	ticket, err := decodeInferenceOAuthTicket(secretRecord.Data)
	if err != nil {
		return inference.SubscriptionRecord{}, "", &inference.InputError{
			Field:   "oauth_ticket",
			Message: "ticket is invalid or expired",
		}
	}
	digest := sha256.Sum256(secretBytes)
	wantDigest, err := base64.RawURLEncoding.DecodeString(ticket.SecretHash)
	if err != nil {
		return inference.SubscriptionRecord{}, "", &inference.InputError{
			Field:   "oauth_ticket",
			Message: "ticket is invalid or expired",
		}
	}
	secretMismatch := subtle.ConstantTimeCompare(digest[:], wantDigest) != 1
	expired := time.Now().UTC().After(ticket.ExpiresAt)
	identityMismatch := ticket.TenantID != auth.claims.OrganizationID || ticket.UserID != auth.claims.UserID
	kindMismatch := ticket.Subscription.Kind != provider.Spec.Kind
	targetMismatch := ticket.ProviderName != "" && (ticket.ProviderName != provider.Name || ticket.ResourceVersion != provider.ResourceVersion)
	if secretMismatch || expired || identityMismatch || kindMismatch || targetMismatch {
		return inference.SubscriptionRecord{}, "", &inference.InputError{
			Field:   "oauth_ticket",
			Message: "ticket is invalid or expired",
		}
	}
	for _, selected := range provider.Spec.Models {
		modelAvailable := slices.ContainsFunc(
			ticket.Models,
			func(available agentzv1alpha1.InferenceModel) bool {
				return reflect.DeepEqual(selected, available)
			},
		)
		if !modelAvailable {
			return inference.SubscriptionRecord{}, "", &inference.InputError{
				Field:   "models",
				Message: "model is not available to this subscription",
			}
		}
	}
	claim := map[string]any{
		"consumedAt": time.Now().UTC().Format(time.RFC3339Nano),
	}
	_, err = s.baoKV.Put(
		ctx,
		path,
		claim,
		baoapi.WithCheckAndSet(secretRecord.VersionMetadata.Version),
	)
	if err != nil {
		var responseErr *baoapi.ResponseError
		isResponseError := errors.As(err, &responseErr)
		isCASMismatch := isResponseError && slices.Contains(
			responseErr.Errors,
			"check-and-set parameter did not match the current version",
		)
		if !isCASMismatch {
			return inference.SubscriptionRecord{}, "", fmt.Errorf(
				"claim inference oauth ticket: %w",
				err,
			)
		}
		return inference.SubscriptionRecord{}, "", &inference.InputError{
			Field:   "oauth_ticket",
			Message: "ticket is invalid or already used",
		}
	}
	return ticket.Subscription, path, nil
}

func openAIAccountID(idToken, accessToken string) string {
	// These unverified claims are used only as routing metadata for the same
	// access token. OpenAI remains the authority that authenticates the token.
	tokens := []string{idToken, accessToken}
	for _, token := range tokens {
		parts := strings.Split(token, ".")
		if len(parts) != 3 {
			continue
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			continue
		}
		var claims openAIJWTClaims
		if err := json.Unmarshal(payload, &claims); err != nil {
			continue
		}
		if claims.AccountID != "" {
			return claims.AccountID
		}
		if claims.Auth.AccountID != "" {
			return claims.Auth.AccountID
		}
		if len(claims.Organizations) > 0 {
			return claims.Organizations[0].ID
		}
	}
	return ""
}

func modelsFromAPI(models []gatewayapi.InferenceModel) []agentzv1alpha1.InferenceModel {
	values := make([]agentzv1alpha1.InferenceModel, 0, len(models))
	for _, model := range models {
		value := agentzv1alpha1.InferenceModel{
			ID:          model.Id,
			DisplayName: model.DisplayName,
			Capabilities: agentzv1alpha1.InferenceModelCapabilities{
				Attachment:  model.Capabilities.Attachment,
				Reasoning:   model.Capabilities.Reasoning,
				Temperature: model.Capabilities.Temperature,
				ToolCall:    model.Capabilities.ToolCall,
			},
			Modalities: agentzv1alpha1.InferenceModelModalities{
				Input:  make([]agentzv1alpha1.InferenceModelModality, len(model.Modalities.Input)),
				Output: make([]agentzv1alpha1.InferenceModelModality, len(model.Modalities.Output)),
			},
			Limits: agentzv1alpha1.InferenceModelLimits{
				Context: model.Limits.Context,
				Input:   model.Limits.Input,
				Output:  model.Limits.Output,
			},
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
		var catalogProvider string
		if model.CatalogProvider != nil {
			catalogProvider = *model.CatalogProvider
		}
		suggestions = append(
			suggestions,
			gatewayapi.InferenceModelSuggestion{
				Id:              model.Id,
				DisplayName:     model.DisplayName,
				Capabilities:    model.Capabilities,
				Modalities:      model.Modalities,
				Limits:          model.Limits,
				Endpoints:       model.Endpoints,
				CatalogProvider: catalogProvider,
				Api:             model.Api,
			},
		)
	}
	return suggestions
}

func modelsToAPI(models []agentzv1alpha1.InferenceModel) []gatewayapi.InferenceModel {
	values := make([]gatewayapi.InferenceModel, 0, len(models))
	for _, model := range models {
		value := gatewayapi.InferenceModel{
			Id:          model.ID,
			DisplayName: model.DisplayName,
			Capabilities: gatewayapi.InferenceModelCapabilities{
				Attachment:  model.Capabilities.Attachment,
				Reasoning:   model.Capabilities.Reasoning,
				Temperature: model.Capabilities.Temperature,
				ToolCall:    model.Capabilities.ToolCall,
			},
			Modalities: gatewayapi.InferenceModelModalities{
				Input:  make([]gatewayapi.InferenceModelModality, len(model.Modalities.Input)),
				Output: make([]gatewayapi.InferenceModelModality, len(model.Modalities.Output)),
			},
			Limits: gatewayapi.InferenceModelLimits{
				Context: model.Limits.Context,
				Input:   model.Limits.Input,
				Output:  model.Limits.Output,
			},
		}
		for _, endpoint := range model.Endpoints {
			value.Endpoints = append(value.Endpoints, gatewayapi.InferenceModelEndpoint(endpoint))
		}
		for i, modality := range model.Modalities.Input {
			value.Modalities.Input[i] = gatewayapi.InferenceModelModality(modality)
		}
		for i, modality := range model.Modalities.Output {
			value.Modalities.Output[i] = gatewayapi.InferenceModelModality(modality)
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

func writeInferenceIssues(w http.ResponseWriter, r *http.Request, issues []inference.Issue) {
	fields := make([]gatewayapi.FieldError, 0, len(issues))
	for _, issue := range issues {
		fields = append(fields, gatewayapi.FieldError{Field: issue.Field, Message: issue.Message})
	}
	apiutil.WriteError(w, r, apiutil.NewError(
		http.StatusBadRequest,
		"invalid_request",
		"request validation failed",
		errBadRequest,
		fields...,
	))
}

func writeProviderInputError(w http.ResponseWriter, r *http.Request, err error) {
	var inputErr *inference.InputError
	if !errors.As(err, &inputErr) {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	writeInferenceIssues(
		w,
		r,
		[]inference.Issue{{
			Field:   inputErr.Field,
			Message: inputErr.Message,
		}},
	)
}
