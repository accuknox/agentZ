package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	jwtrequest "github.com/golang-jwt/jwt/v5/request"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/http/httpguts"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	kjson "sigs.k8s.io/json"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var errDelegationLookup = errors.New("delegation lookup failed")

// delegationAPIKeyPrefix tells API keys apart from OAuth access tokens, which are JWTs.
const delegationAPIKeyPrefix = "azk_"

// Empty grants have no upstream routes or MCP session state. The SDK still
// handles initialization, empty discovery, and rejected execution requests.
var emptyDelegationMCP = func() http.Handler {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{
		Name:    "agentz",
		Version: "v0.0.1",
	}, &mcpsdk.ServerOptions{
		Capabilities: &mcpsdk.ServerCapabilities{
			Tools:     &mcpsdk.ToolCapabilities{},
			Prompts:   &mcpsdk.PromptCapabilities{},
			Resources: &mcpsdk.ResourceCapabilities{},
		},
		GetSessionID: func() string { return "" },
	})
	return mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server {
		return server
	}, &mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}()

type delegatedMCPMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
}

type openAIModel struct {
	ID                 string                `json:"id"`
	Object             string                `json:"object"`
	Created            int64                 `json:"created"`
	OwnedBy            string                `json:"owned_by"`
	SupportedEndpoints []inference.Operation `json:"supported_endpoints"`
	StreamingOnly      bool                  `json:"streaming_only"`
	PreferredEndpoints []inference.Operation `json:"preferred_endpoints,omitempty"`
}

type openAIModels struct {
	Object string        `json:"object"`
	Data   []openAIModel `json:"data"`
}

type inferenceErrorDetail struct {
	Message   string                       `json:"message"`
	Type      string                       `json:"type"`
	Param     *string                      `json:"param"`
	Code      string                       `json:"code"`
	Guardrail *gatewayapi.GuardrailContext `json:"guardrail,omitempty"`
}

// providerFailureLimit bounds how much of a unary success body is read to
// recognize a provider error envelope.
const providerFailureLimit = 64 << 10

// providerFailure tells a provider error envelope, in the client's chat,
// Messages or Responses format, from a result. A failed Responses object is
// a result that the client reads like any other.
type providerFailure struct {
	Object  string            `json:"object"`
	Choices []json.RawMessage `json:"choices"`
	Message *string           `json:"message"`
	Error   *providerFailure  `json:"error"`
}

// replayedBody returns the part of a response body already read before the
// rest, and closes the original body.
type replayedBody struct {
	io.Reader
	io.Closer
}

// delegatedChatAPI is a chat API whose compatibility the catalog reports, and
// the operation that serves it.
type delegatedChatAPI struct {
	api       gatewayapi.InferenceModelAPI
	operation inference.Operation
}

type inferenceError struct {
	Type  string               `json:"type,omitempty"`
	Error inferenceErrorDetail `json:"error"`
}

// GetDelegatedCatalog returns current compatibility for the caller's approved models.
func (s *Service) GetDelegatedCatalog(w http.ResponseWriter, r *http.Request) {
	s.handleDelegatedRequest(w, r)
}

func delegatedModelCompatibility(spec agentzv1alpha1.InferenceProviderSpec, model agentzv1alpha1.InferenceModel) []gatewayapi.DelegationAPICompatibility {
	kind := spec.Kind
	upstream := inference.ProviderAPI(kind, model)
	operations := inference.ProviderOperations(spec)
	openAI := kind == agentzv1alpha1.InferenceProviderKindOpenAI || kind == agentzv1alpha1.InferenceProviderKindAzure
	providerConversion := kind == agentzv1alpha1.InferenceProviderKindGemini ||
		kind == agentzv1alpha1.InferenceProviderKindVertexAI || kind == agentzv1alpha1.InferenceProviderKindBedrock
	apis := []delegatedChatAPI{
		{api: gatewayapi.ChatCompletions, operation: inference.ChatCompletions},
		{api: gatewayapi.Responses, operation: inference.Responses},
		{api: gatewayapi.Messages, operation: inference.Messages},
	}
	result := make([]gatewayapi.DelegationAPICompatibility, 0, len(apis))
	for _, entry := range apis {
		api := entry.api
		compatibility := gatewayapi.DelegationAPICompatibility{
			Api:     api,
			Support: gatewayapi.DelegationAPICompatibilitySupportUnsupported,
			Warning: "AgentGateway does not support this direct conversion.",
		}
		if slices.Contains(operations, entry.operation) {
			compatibility.Support = gatewayapi.DelegationAPICompatibilitySupportTranslated
			compatibility.Warning = "Conversion may omit provider-specific reasoning, media or tool fields. Use the native API for full fidelity."
			if api == gatewayapi.Responses {
				compatibility.Warning += " Custom, namespaced and search tools, used by Codex, require a native Responses provider."
			}
			native := false
			switch upstream {
			case agentzv1alpha1.InferenceModelAPIChatCompletions:
				native = api == gatewayapi.ChatCompletions
			case agentzv1alpha1.InferenceModelAPIResponses:
				native = api == gatewayapi.Responses
			case agentzv1alpha1.InferenceModelAPIMessages:
				native = api == gatewayapi.Messages
			}
			dualOpenAI := model.API == nil && openAI && api != gatewayapi.Messages
			if (native || dualOpenAI) && !providerConversion {
				compatibility.Support = gatewayapi.DelegationAPICompatibilitySupportNative
				compatibility.Warning = ""
			}
		}
		result = append(result, compatibility)
	}
	return result
}

// GetDelegationCatalog discovers exact capabilities under current Workspace permissions.
func (s *Service) GetDelegationCatalog(w http.ResponseWriter, r *http.Request, params gatewayapi.GetDelegationCatalogParams) {
	auth, ok := requestAuthState(r.Context())
	if !ok || auth.claims == nil || auth.claims.WorkspaceID == "" {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusForbidden,
			"forbidden",
			"Select a workspace.",
			nil,
		))
		return
	}
	catalog, err := s.delegationCatalog(
		r.Context(), auth.claims.UserID, auth.claims.OrganizationID, auth.claims.WorkspaceID,
		params.IncludeUnavailable != nil && *params.IncludeUnavailable,
	)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, catalog)
}

func (s *Service) delegationCatalog(ctx context.Context, userID, organizationID, workspaceID string, includeUnavailable bool) (gatewayapi.DelegationCatalog, error) {
	catalog := gatewayapi.DelegationCatalog{
		Models: []gatewayapi.DelegationModel{},
		Mcp:    []gatewayapi.DelegationMCP{},
	}
	workspace, err := s.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             workspaceID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return catalog, err
	}
	if workspace.DeletedAt.Valid || workspace.State != gatewaydb.WorkspaceStateReady {
		return catalog, errors.New("workspace is unavailable")
	}
	effective, err := authorization.New(s.queries).Resolve(ctx, authorization.Subject{
		UserID:         userID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return catalog, err
	}
	selectedScope := authorization.Scope{OrganizationID: organizationID, WorkspaceID: workspaceID}
	workspaceNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, workspaceID)
	organizationNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
	namespaces := []string{workspaceNamespace, organizationNamespace}
	for _, namespace := range namespaces {
		resourceScope := agentzv1alpha1.ResourceScopeWorkspace
		if namespace == organizationNamespace {
			resourceScope = agentzv1alpha1.ResourceScopeOrganisation
		}
		if effective.CanDelegate(selectedScope, gatewaydb.PermissionResourceInferenceProvider) {
			providers := &agentzv1alpha1.InferenceProviderList{}
			if err := s.k8sClient.List(ctx, providers, ctrlclient.InNamespace(namespace)); err != nil {
				return catalog, err
			}
			for _, provider := range providers.Items {
				unavailable := !includeUnavailable && provider.Status.State != agentzv1alpha1.InferenceProviderStateReady
				if !provider.DeletionTimestamp.IsZero() || unavailable {
					continue
				}
				_, err := scope.SelectedNamespace(ctx, s.k8sClient, workspaceNamespace, scope.Selection{
					Scope: resourceScope,
					Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
					Name:  provider.Name,
				})
				if err != nil {
					continue
				}
				isClaudeSubscription := provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription
				// Existing grants can contain other resources whose access still needs verification.
				// Execution checks Claude's policy separately.
				if isClaudeSubscription && !includeUnavailable {
					err := inference.AuthorizeClaudeSubscription(ctx, s.k8sClient, provider.Namespace)
					if err != nil {
						continue
					}
				}
				for _, model := range provider.Spec.Models {
					target, err := inference.RenderProviderTarget(&provider, model.ID)
					if err != nil || target.Policies.TLS == nil || target.Policies.TLS.InsecureSkipVerify != nil {
						continue
					}
					compatibility := delegatedModelCompatibility(provider.Spec, model)
					metadata := modelsToAPI([]agentzv1alpha1.InferenceModel{model})[0]
					catalog.Models = append(catalog.Models, gatewayapi.DelegationModel{
						Id:                  workspaceID + "/" + string(provider.UID) + "/" + model.ID,
						WorkspaceId:         workspaceID,
						Namespace:           namespace,
						Provider:            provider.Name,
						ProviderDisplayName: provider.Spec.DisplayName,
						ProviderKind:        new(gatewayapi.InferenceProviderKind(provider.Spec.Kind)),
						Uid:                 string(provider.UID),
						Model:               model.ID,
						ModelDisplayName:    model.DisplayName,
						ApiCompatibility:    &compatibility,
						ModelInfo:           &metadata,
					})
				}
			}
		}
		if !effective.CanDelegate(selectedScope, gatewaydb.PermissionResourceMcpConnection) {
			continue
		}
		connections := &agentzv1alpha1.MCPConnectionList{}
		if err := s.k8sClient.List(ctx, connections, ctrlclient.InNamespace(namespace)); err != nil {
			return catalog, err
		}
		for _, connection := range connections.Items {
			probe := meta.FindStatusCondition(connection.Status.Conditions, mcp.ConditionProbeHealthy)
			currentCatalog := probe != nil && probe.ObservedGeneration == connection.Generation
			unavailable := !includeUnavailable && (!connection.Status.ToolCatalogReady || !currentCatalog)
			unusableConnection := !connection.DeletionTimestamp.IsZero() ||
				connection.Spec.Endpoint.InsecureSkipVerify ||
				unavailable
			if unusableConnection {
				continue
			}
			target, err := mcp.ParseTarget(&connection)
			if err != nil || !target.Secure {
				continue
			}
			_, err = scope.SelectedNamespace(ctx, s.k8sClient, workspaceNamespace, scope.Selection{
				Scope: resourceScope,
				Kind:  agentzv1alpha1.OrganizationResourceKindMCPConnection,
				Name:  connection.Name,
			})
			if err != nil {
				continue
			}
			tools := make([]string, 0, len(connection.Status.Tools))
			for _, tool := range connection.Status.Tools {
				tools = append(tools, tool.Name)
			}
			targetID := sha256.Sum256([]byte(workspaceID + "/" + string(connection.UID)))
			catalog.Mcp = append(catalog.Mcp, gatewayapi.DelegationMCP{
				Id:          fmt.Sprintf("mcp-%x", targetID[:16]),
				WorkspaceId: workspaceID,
				Namespace:   namespace,
				Connection:  connection.Name,
				Uid:         string(connection.UID),
				Tools:       tools,
				Prompts:     append([]string{}, connection.Status.Prompts...),
				Resources:   append([]string{}, connection.Status.Resources...),
			})
		}
	}
	return catalog, nil
}

// delegationResources keeps the same owner objects through validation and projection.
type delegationResources struct {
	providers map[ctrlclient.ObjectKey]*agentzv1alpha1.InferenceProvider
	mcp       map[ctrlclient.ObjectKey]*agentzv1alpha1.MCPConnection
}

func (s *Service) resolveDelegation(ctx context.Context, grant gatewaydb.DelegationGrant, selection gatewayapi.DelegationCatalog) (*delegationResources, error) {
	agent, agentErr := s.queries.GatewayGetExternalAgent(ctx, grant.ClientID)
	if agentErr != nil && !errors.Is(agentErr, pgx.ErrNoRows) {
		return nil, errors.Join(errDelegationLookup, agentErr)
	}
	empty := len(selection.Models) == 0 && len(selection.Mcp) == 0
	if empty && agentErr != nil {
		return &delegationResources{}, nil
	}
	organizationID := grant.OrganizationID.String
	if agentErr == nil {
		organizationID = agent.OrganizationID
	}
	effective, err := authorization.New(s.queries).Resolve(ctx, authorization.Subject{
		UserID:         grant.UserID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return nil, errors.Join(errDelegationLookup, err)
	}
	if agentErr == nil {
		workspace, err := s.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
			ID:             agent.WorkspaceID,
			OrganizationID: agent.OrganizationID,
		})
		if err != nil {
			return nil, errors.Join(errDelegationLookup, err)
		}
		if workspace.DeletedAt.Valid || workspace.State != gatewaydb.WorkspaceStateReady {
			return nil, errors.New("external agent workspace is unavailable")
		}
		scope := authorization.Scope{
			OrganizationID: agent.OrganizationID,
			WorkspaceID:    agent.WorkspaceID,
		}
		delegate := effective.CanDelegate(scope, gatewaydb.PermissionResourceInferenceProvider) ||
			effective.CanDelegate(scope, gatewaydb.PermissionResourceMcpConnection)
		if agent.UserID != grant.UserID || !delegate {
			return nil, errors.New("external agent access is no longer allowed")
		}
		if !empty && grant.OrganizationID.String != agent.OrganizationID {
			return nil, errors.New("external agent organization does not match")
		}
		for _, model := range selection.Models {
			if model.WorkspaceId != agent.WorkspaceID {
				return nil, errors.New("external agent model belongs to another workspace")
			}
		}
		for _, connection := range selection.Mcp {
			if connection.WorkspaceId != agent.WorkspaceID {
				return nil, errors.New("external agent MCP connection belongs to another workspace")
			}
		}
	}
	if empty {
		return &delegationResources{}, nil
	}
	workspaces := make(map[string]bool)
	// Health affects execution, not consent. Recheck ownership and permissions
	// without coupling a healthy target to another target's catalog probe.
	selectedNamespace := func(workspaceID, namespace, name string, kind agentzv1alpha1.OrganizationResourceKind, resource gatewaydb.PermissionResource) error {
		selectedScope := authorization.Scope{
			OrganizationID: grant.OrganizationID.String,
			WorkspaceID:    workspaceID,
		}
		if !effective.CanDelegate(selectedScope, resource) {
			return errors.New("resource delegation is no longer allowed")
		}
		if !workspaces[workspaceID] {
			workspace, err := s.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
				ID:             workspaceID,
				OrganizationID: grant.OrganizationID.String,
			})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				return errors.Join(errDelegationLookup, err)
			}
			if workspace.DeletedAt.Valid || workspace.State != gatewaydb.WorkspaceStateReady {
				return errors.New("workspace is unavailable")
			}
			workspaces[workspaceID] = true
		}
		workspaceNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, workspaceID)
		resourceScope := agentzv1alpha1.ResourceScopeWorkspace
		if namespace != workspaceNamespace {
			resourceScope = agentzv1alpha1.ResourceScopeOrganisation
		}
		current, err := scope.SelectedNamespace(ctx, s.k8sClient, workspaceNamespace, scope.Selection{
			Scope: resourceScope,
			Kind:  kind,
			Name:  name,
		})
		if err != nil {
			return err
		}
		if current != namespace {
			return errors.New("resource owner changed")
		}
		return nil
	}
	resources := &delegationResources{
		providers: make(map[ctrlclient.ObjectKey]*agentzv1alpha1.InferenceProvider, len(selection.Models)),
		mcp:       make(map[ctrlclient.ObjectKey]*agentzv1alpha1.MCPConnection, len(selection.Mcp)),
	}
	for _, model := range selection.Models {
		err := selectedNamespace(model.WorkspaceId, model.Namespace, model.Provider,
			agentzv1alpha1.OrganizationResourceKindInferenceProvider, gatewaydb.PermissionResourceInferenceProvider)
		if err != nil {
			return nil, err
		}
		key := ctrlclient.ObjectKey{Namespace: model.Namespace, Name: model.Provider}
		provider := resources.providers[key]
		if provider == nil {
			provider = &agentzv1alpha1.InferenceProvider{}
			if err := s.k8sClient.Get(ctx, key, provider); err != nil {
				return nil, err
			}
			if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
				isClaude := agent.Kind == gatewaydb.ExternalAgentKindClaude || agent.Kind == gatewaydb.ExternalAgentKindClaudeDesktop
				if agentErr != nil || !isClaude {
					return nil, errors.New("claude subscriptions require an external Claude Code or Desktop agent")
				}
				if err := inference.AuthorizeClaudeSubscription(ctx, s.k8sClient, provider.Namespace); err != nil {
					return nil, err
				}
			}
			resources.providers[key] = provider
		}
		identity := model.WorkspaceId + "/" + string(provider.UID) + "/" + model.Model
		currentModel := slices.ContainsFunc(provider.Spec.Models, func(current agentzv1alpha1.InferenceModel) bool {
			return current.ID == model.Model
		})
		changed := string(provider.UID) != model.Uid || model.Id != identity || !currentModel
		if !provider.DeletionTimestamp.IsZero() || changed {
			return nil, errors.New("model delegation is no longer allowed")
		}
		target, err := inference.RenderProviderTarget(provider, model.Model)
		if err != nil {
			return nil, err
		}
		if target.Policies.TLS == nil || target.Policies.TLS.InsecureSkipVerify != nil {
			return nil, errors.New("delegated inference requires verified upstream TLS")
		}
	}
	for _, selected := range selection.Mcp {
		err := selectedNamespace(selected.WorkspaceId, selected.Namespace, selected.Connection,
			agentzv1alpha1.OrganizationResourceKindMCPConnection, gatewaydb.PermissionResourceMcpConnection)
		if err != nil {
			return nil, err
		}
		key := ctrlclient.ObjectKey{Namespace: selected.Namespace, Name: selected.Connection}
		connection := resources.mcp[key]
		if connection == nil {
			connection = &agentzv1alpha1.MCPConnection{}
			if err := s.k8sClient.Get(ctx, key, connection); err != nil {
				return nil, err
			}
			resources.mcp[key] = connection
		}
		target, err := mcp.ParseTarget(connection)
		if err != nil {
			return nil, err
		}
		if !target.Secure || connection.Spec.Endpoint.InsecureSkipVerify {
			return nil, errors.New("delegated MCP requires verified upstream TLS")
		}
		identity := sha256.Sum256([]byte(selected.WorkspaceId + "/" + string(connection.UID)))
		changed := string(connection.UID) != selected.Uid || selected.Id != fmt.Sprintf("mcp-%x", identity[:16])
		if !connection.DeletionTimestamp.IsZero() || changed {
			return nil, errors.New("MCP delegation is no longer allowed")
		}
	}
	return resources, nil
}

func configureClaudeSubscriptionRequest(req *httputil.ProxyRequest) {
	req.Out.URL.RawQuery = "beta=true"
	headers := req.Out.Header
	if headers.Get("X-Client-Request-Id") == "" {
		headers.Set("X-Client-Request-Id", uuid.NewString())
	}
	// Keep the client's beta ordering, inserting the OAuth beta after Claude Code.
	betas := []string{}
	for beta := range strings.SplitSeq(strings.Join(req.In.Header.Values("Anthropic-Beta"), ","), ",") {
		if beta = strings.TrimSpace(beta); beta != "" {
			betas = append(betas, beta)
		}
	}
	const oauthBeta = "oauth-2025-04-20"
	if !slices.Contains(betas, oauthBeta) {
		index := 0
		if len(betas) > 0 && betas[0] == "claude-code-20250219" {
			index = 1
		}
		betas = slices.Insert(betas, index, oauthBeta)
	}

	defaults := map[string]string{
		"Accept":            "application/json",
		"Anthropic-Version": "2023-06-01",
		"Anthropic-Dangerous-Direct-Browser-Access": "true",
		"X-App":                   "cli",
		"X-Stainless-Retry-Count": "0",
		"X-Stainless-Runtime":     "node",
		"X-Stainless-Lang":        "js",
		"X-Stainless-Timeout":     "600",
	}
	if strings.HasSuffix(req.In.URL.Path, string(inference.AnthropicTokenCount)) {
		delete(defaults, "X-Stainless-Timeout")
		const tokenCounting = "token-counting-2024-11-01"
		if !slices.Contains(betas, tokenCounting) {
			betas = append(betas, tokenCounting)
		}
	}
	headers.Set("Anthropic-Beta", strings.Join(betas, ","))
	for name, value := range defaults {
		if headers.Get(name) == "" {
			headers.Set(name, value)
		}
	}
}

// Anthropic's token count endpoint rejects these Messages-only fields.
func claudeTokenCountBody(body []byte) ([]byte, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	fields := len(payload)
	delete(payload, "metadata")
	delete(payload, "context_management")
	delete(payload, "diagnostics")
	delete(payload, "prompt_cache_options")
	if len(payload) == fields {
		return body, nil
	}
	return json.Marshal(payload)
}

// Limit both the received body and the decoded body before validation.
func readDelegatedBody(body io.Reader, limit int64, compressed bool) ([]byte, error) {
	if !compressed {
		return io.ReadAll(body)
	}
	reader, err := gzip.NewReader(body)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	decoded, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if int64(len(decoded)) > limit {
		return nil, &http.MaxBytesError{Limit: limit}
	}
	return decoded, err
}

func (s *Service) handleDelegatedRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	requestContext := r.Context()

	admissionContext, cancelAdmission := context.WithTimeout(requestContext, 30*time.Second)
	defer cancelAdmission()

	r = r.WithContext(admissionContext)
	controller := http.NewResponseController(w)
	// deadlines belong to this request, not later requests on its connection.
	defer func() {
		_ = controller.SetReadDeadline(time.Time{})
		_ = controller.SetWriteDeadline(time.Time{})
	}()

	err := controller.SetReadDeadline(time.Now().Add(30 * time.Second))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.delegationError(
			w,
			r,
			http.StatusServiceUnavailable,
			"service_unavailable",
			"The gateway is unavailable.",
		)
		return
	}

	mcpRequest := r.URL.Path == "/api/mcp"
	suffix := strings.TrimPrefix(r.URL.Path, "/api/inference/v1")
	endpoint, addressed := inference.ParseModelPath(suffix)
	if !addressed {
		endpoint.Operation = inference.Operation(suffix)
	}
	operation := endpoint.Operation
	countTokens := operation == inference.AnthropicTokenCount
	messages := operation == inference.Messages || countTokens
	resourcePath, requiredScope := "/api/inference/v1", "inference:use"
	if mcpRequest {
		resourcePath, requiredScope = "/api/mcp", "mcp:use"
	}

	audience := strings.TrimRight(s.cfg.ExternalJWTIssuer, "/") + resourcePath
	claims := authorization.DelegationClaims{}
	deny := func(err error, unavailable bool) {
		var networkError net.Error
		unavailable = unavailable || errors.Is(err, errDelegationLookup) || errors.As(err, &networkError)
		unavailable = unavailable || errors.Is(err, context.DeadlineExceeded)
		unavailable = unavailable || apierrors.IsServiceUnavailable(err) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err)
		status, code, message := http.StatusForbidden, "access_denied", "This authorization is no longer available."
		if unavailable {
			status, code, message = http.StatusServiceUnavailable, "service_unavailable", "Authorization is temporarily unavailable."
		}
		slog.WarnContext(
			r.Context(),
			"delegated request denied",
			slog.String("grant", claims.GrantID),
			slog.Any("error", err),
		)
		s.delegationError(w, r, status, code, message)
	}
	isAPIKey := func(credential string) bool { return strings.HasPrefix(credential, delegationAPIKeyPrefix) }
	for _, values := range r.URL.Query() {
		if slices.ContainsFunc(values, isAPIKey) {
			s.delegationError(w, r, http.StatusUnauthorized, "invalid_token", "Send the API key in a request header, never in the URL.")
			return
		}
	}
	bearer, err := jwtrequest.BearerExtractor{}.ExtractToken(r)
	secondary := r.Header.Values("X-AgentZ-Authorization")
	if len(secondary) == 0 && len(r.Header.Values("Authorization")) != 1 {
		err = errors.New("provide one bearer credential")
	}
	if len(secondary) != 0 {
		err = errors.New("invalid secondary bearer credential")
		if len(secondary) == 1 {
			scheme, token, found := strings.Cut(secondary[0], " ")
			if found && strings.EqualFold(scheme, "Bearer") && token != "" {
				bearer, err = token, nil
			}
		}
	}
	// Anthropic and Gemini SDKs send keys in their own headers. Other values
	// there are provider placeholders that OAuth clients already send. Some
	// clients repeat one key in several headers; every carrier must hold it.
	keys := slices.DeleteFunc(
		slices.Concat(r.Header.Values("X-Api-Key"), r.Header.Values("X-Goog-Api-Key")),
		func(value string) bool { return !isAPIKey(value) },
	)
	if len(keys) != 0 {
		if len(r.Header.Values("Authorization")) != 0 || len(secondary) != 0 {
			if err != nil {
				bearer = ""
			}
			keys = append(keys, bearer)
		}
		bearer, err = keys[0], nil
		if slices.ContainsFunc(keys, func(key string) bool { return key != keys[0] }) {
			err = errors.New("provide one credential")
		}
	}
	apiKey := err == nil && isAPIKey(bearer)
	if _, browser := r.Header["Origin"]; apiKey && browser {
		s.delegationError(w, r, http.StatusForbidden, "access_denied", "API keys cannot be used from a browser.")
		return
	}
	switch {
	case apiKey:
		hash := sha256.Sum256([]byte(bearer))
		var grant gatewaydb.GatewayGetDelegationAPIKeyGrantRow
		grant, err = s.queries.GatewayGetDelegationAPIKeyGrant(r.Context(), base64.RawURLEncoding.EncodeToString(hash[:]))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			deny(err, true)
			return
		}
		// A key stands in for an offline access token of its grant.
		claims.Subject, claims.ClientID, claims.GrantID = grant.UserID, grant.ClientID, grant.ID
		claims.Scope = strings.Join(grant.Scopes, " ")
	case err == nil:
		claims, err = authorization.VerifyDelegationToken(
			bearer,
			s.cfg.ExternalJWTIssuer,
			audience,
			s.externalJWTKeyfunc,
		)
	}
	if err != nil {
		w.Header().Set(
			"WWW-Authenticate",
			fmt.Sprintf(
				`Bearer resource_metadata=%q`,
				strings.TrimRight(s.cfg.ExternalJWTIssuer, "/")+"/.well-known/oauth-protected-resource"+resourcePath,
			),
		)
		message := "A valid AgentZ access token is required."
		if apiKey {
			message = "The API key is invalid, expired or revoked."
		}
		s.delegationError(w, r, http.StatusUnauthorized, "invalid_token", message)
		return
	}

	claimedScopes := strings.Fields(claims.Scope)
	if !slices.Contains(claimedScopes, requiredScope) {
		w.Header().Set(
			"WWW-Authenticate",
			fmt.Sprintf(`Bearer error="insufficient_scope", scope=%q`, requiredScope),
		)
		s.delegationError(
			w,
			r,
			http.StatusForbidden,
			"insufficient_scope",
			"The required scope was not granted.",
		)
		return
	}
	if claims.SessionID != "" && !slices.Contains(claimedScopes, "offline_access") {
		active, err := s.queries.GatewayCheckDelegationSession(r.Context(), gatewaydb.GatewayCheckDelegationSessionParams{
			ID:     claims.SessionID,
			UserID: claims.Subject,
		})
		if err != nil {
			deny(err, true)
			return
		}
		if !active {
			s.delegationError(w, r, http.StatusForbidden, "access_denied", "This sign-in session is no longer available.")
			return
		}
	}
	grant, err := s.queries.GatewayGetDelegationGrant(r.Context(), gatewaydb.GatewayGetDelegationGrantParams{
		ID:       claims.GrantID,
		ClientID: claims.ClientID,
		UserID:   claims.Subject,
		Origin:   r.Header.Get("Origin"),
	})
	if err != nil {
		deny(err, !errors.Is(err, pgx.ErrNoRows))
		return
	}
	selection := gatewayapi.DelegationCatalog{}
	if err := json.Unmarshal(grant.Selection, &selection); err != nil {
		deny(err, true)
		return
	}
	for _, scope := range claimedScopes {
		if !slices.Contains(grant.Scopes, scope) {
			s.delegationError(w, r, http.StatusForbidden, "access_denied", "The requested scope is not granted.")
			return
		}
	}
	if !slices.Contains(grant.Resources, audience) {
		s.delegationError(w, r, http.StatusForbidden, "access_denied", "The gateway resource was not granted.")
		return
	}
	if r.URL.Path == "/api/inference/v1/traces" {
		_, err := s.resolveDelegation(r.Context(), grant, gatewayapi.DelegationCatalog{Models: selection.Models})
		if err != nil {
			deny(err, false)
			return
		}
		s.ingestCopilot(w, r, grant, selection)
		return
	}
	if r.URL.Path == "/api/inference/v1/models" || r.URL.Path == "/api/inference/v1/catalog" {
		resources, err := s.resolveDelegation(r.Context(), grant, gatewayapi.DelegationCatalog{Models: selection.Models})
		if err != nil {
			deny(err, false)
			return
		}
		if r.URL.Path == "/api/inference/v1/catalog" {
			for i := range selection.Models {
				selected := &selection.Models[i]
				provider := resources.providers[ctrlclient.ObjectKey{Namespace: selected.Namespace, Name: selected.Provider}]
				for _, model := range provider.Spec.Models {
					if model.ID == selected.Model {
						compatibility := delegatedModelCompatibility(provider.Spec, model)
						selected.ApiCompatibility = &compatibility
						metadata := modelsToAPI([]agentzv1alpha1.InferenceModel{model})[0]
						selected.ModelInfo = &metadata
						break
					}
				}
			}
			selection.Mcp = []gatewayapi.DelegationMCP{}
			apiutil.WriteJSON(w, http.StatusOK, selection)
			return
		}
		models := openAIModels{Object: "list", Data: []openAIModel{}}
		for _, selected := range selection.Models {
			provider := resources.providers[ctrlclient.ObjectKey{Namespace: selected.Namespace, Name: selected.Provider}]
			model := provider.Spec.Models[slices.IndexFunc(provider.Spec.Models, func(current agentzv1alpha1.InferenceModel) bool {
				return current.ID == selected.Model
			})]
			models.Data = append(models.Data, openAIModel{
				ID:                 selected.Id,
				Object:             "model",
				Created:            grant.CreatedAt.Time.Unix(),
				OwnedBy:            selected.Provider,
				SupportedEndpoints: inference.ProviderOperations(provider.Spec),
				StreamingOnly:      provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindOpenAICodex,
				PreferredEndpoints: inference.PreferredEndpoints(provider.Spec, model),
			})
		}
		apiutil.WriteJSON(w, http.StatusOK, models)
		return
	}
	if mcpRequest {
		_, err := s.resolveDelegation(r.Context(), grant, gatewayapi.DelegationCatalog{Mcp: selection.Mcp})
		if err != nil {
			deny(err, false)
			return
		}
	}
	var body []byte
	if r.Method == http.MethodPost {
		limit := int64(32 << 20)
		if mcpRequest {
			limit = 4 << 20
		}
		weight := r.ContentLength
		compressed := messages && strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip")
		if weight < 0 || compressed && weight <= limit {
			weight = limit
		}
		if weight > limit {
			s.delegationError(
				w,
				r,
				http.StatusRequestEntityTooLarge,
				"invalid_request",
				"The request body exceeds the gateway limit.",
			)
			return
		}
		// Bound retained request buffers across concurrent streams, including
		// chunked requests whose size is unknown before reading.
		if !s.delegationBodies.TryAcquire(weight) {
			w.Header().Set("Retry-After", "1")
			s.delegationError(
				w,
				r,
				http.StatusTooManyRequests,
				"rate_limit_exceeded",
				"The gateway is busy. Retry shortly.",
			)
			return
		}
		defer s.delegationBodies.Release(weight)
		body, err = readDelegatedBody(http.MaxBytesReader(w, r.Body, limit), limit, compressed)
		if err != nil {
			status := http.StatusBadRequest
			message := "The request body cannot be read."
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				status = http.StatusRequestEntityTooLarge
				message = "The request body exceeds the gateway limit."
			}
			s.delegationError(w, r, status, "invalid_request_error", message)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if compressed {
			r.Header.Del("Content-Encoding")
			r.ContentLength = int64(len(body))
			r.TransferEncoding = nil
		}
	}

	claudeSubscription := false
	initializingMCP := false
	path := "/delegations/" + claims.GrantID + "/mcp"
	query := ""
	transport := s.delegationTransport
	if !mcpRequest {
		upgrade := r.ContentLength == 0 && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") &&
			httpguts.HeaderValuesContainsToken(r.Header["Connection"], "Upgrade")
		if operation == inference.Realtime && !upgrade {
			s.delegationError(w, r, http.StatusBadRequest, "invalid_request_error", "Open Realtime with a WebSocket upgrade and no body.")
			return
		}
		input, err := inference.ValidateDelegated(endpoint, r.URL.Query(), r.Header.Get("Content-Type"), body)
		if err != nil {
			s.delegationError(w, r, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		index := slices.IndexFunc(selection.Models, func(selected gatewayapi.DelegationModel) bool {
			return selected.Id == input.Model
		})
		if index < 0 {
			s.delegationError(
				w,
				r,
				http.StatusNotFound,
				"model_not_found",
				"The requested model is not available.",
			)
			return
		}
		selected := selection.Models[index]
		resources, err := s.resolveDelegation(
			r.Context(),
			grant,
			gatewayapi.DelegationCatalog{
				Models: []gatewayapi.DelegationModel{selected},
			},
		)
		if err != nil {
			deny(err, false)
			return
		}
		key := ctrlclient.ObjectKey{Namespace: selected.Namespace, Name: selected.Provider}
		provider := resources.providers[key]
		claudeSubscription = provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription
		err = input.ValidateProvider(provider.Spec)
		if err != nil {
			s.delegationError(w, r, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		if claudeSubscription && countTokens {
			body, err = claudeTokenCountBody(body)
			if err != nil {
				s.delegationError(w, r, http.StatusBadRequest, "invalid_request_error", "Invalid token count request.")
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			r.TransferEncoding = nil
		}
		name := fmt.Sprintf("d-%s-model-%d", grant.ID, index)
		err = s.delegationReady(r.Context(), grant, selected.Namespace, inference.GatewayName, name, name+"-telemetry")
		if err != nil {
			s.delegationError(
				w,
				r,
				http.StatusServiceUnavailable,
				"service_unavailable",
				"The delegated inference route is not ready.",
			)
			return
		}
		err = s.delegationReady(r.Context(), grant, s.cfg.DelegationNamespace, "delegations", name)
		if err != nil {
			s.delegationError(
				w,
				r,
				http.StatusServiceUnavailable,
				"service_unavailable",
				"The delegated inference route is not ready.",
			)
			return
		}
		if addressed {
			suffix = endpoint.Path(provider)
		}
		path = fmt.Sprintf("/delegations/%s/models/%d%s", claims.GrantID, index, suffix)
		if operation == inference.Realtime {
			query = url.Values{"model": {input.Model}}.Encode()
			transport = s.delegationUpgrades
		}
		// Gemini streams SSE only when asked; otherwise it streams a JSON array.
		if operation == inference.StreamGenerateContent && r.URL.Query().Get("alt") == "sse" {
			query = "alt=sse"
		}
	}
	if mcpRequest {
		if r.Method != http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		}
		if r.Method != http.MethodPost && r.Method != http.MethodGet && r.Method != http.MethodDelete {
			w.Header().Set("Allow", "GET, POST, DELETE, OPTIONS")
			s.delegationError(
				w,
				r,
				http.StatusMethodNotAllowed,
				"method_not_allowed",
				"Use a supported MCP transport method.",
			)
			return
		}
		if r.Method == http.MethodPost {
			var message delegatedMCPMessage
			strictErrors, decodeErr := kjson.UnmarshalStrict(body, &message, kjson.DisallowDuplicateFields)
			invalid := decodeErr != nil || len(strictErrors) != 0
			if invalid || message.JSONRPC != "2.0" || message.Method == "" {
				s.delegationError(
					w,
					r,
					http.StatusBadRequest,
					"invalid_request",
					"Provide a valid MCP JSON-RPC message.",
				)
				return
			}
			initializingMCP = message.Method == "initialize"
			switch message.Method {
			case "initialize", "ping", "notifications/initialized", "notifications/cancelled",
				"tools/list", "tools/call", "prompts/list", "prompts/get",
				"resources/list", "resources/read", "resources/templates/list":
			default:
				if len(message.ID) == 0 {
					w.WriteHeader(http.StatusAccepted)
					return
				}
				apiutil.WriteJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      message.ID,
					"error": map[string]any{
						"code":    -32601,
						"message": "This MCP operation is unavailable through delegated access.",
					},
				})
				return
			}
		}
		if len(selection.Mcp) == 0 {
			emptyDelegationMCP.ServeHTTP(w, r)
			return
		}
		if session := r.Header.Get("Mcp-Session-Id"); session != "" {
			valid, err := s.queries.GatewayCheckDelegationMCPSession(r.Context(), gatewaydb.GatewayCheckDelegationMCPSessionParams{
				ID:      session,
				GrantID: grant.ID,
			})
			if err != nil {
				deny(err, true)
				return
			}
			if !valid {
				s.delegationError(
					w,
					r,
					http.StatusNotFound,
					"invalid_session",
					"The MCP session does not belong to this authorization.",
				)
				return
			}
		}
		for index, selected := range selection.Mcp {
			name := fmt.Sprintf("d-%s-mcp-%d", grant.ID, index)
			err := s.delegationReady(r.Context(), grant, selected.Namespace, mcp.GatewayName, name, name+"-auth", name+"-telemetry")
			if err != nil {
				s.delegationError(
					w,
					r,
					http.StatusServiceUnavailable,
					"service_unavailable",
					"The delegated MCP route is not ready.",
				)
				return
			}
		}
		err := s.delegationReady(r.Context(), grant, s.cfg.DelegationNamespace, "delegations", "d-"+grant.ID+"-mcp")
		if err != nil {
			s.delegationError(
				w,
				r,
				http.StatusServiceUnavailable,
				"service_unavailable",
				"The delegated MCP route is not ready.",
			)
			return
		}
	}
	readErr := controller.SetReadDeadline(time.Time{})
	if readErr != nil && !errors.Is(readErr, http.ErrNotSupported) {
		s.delegationError(
			w,
			r,
			http.StatusServiceUnavailable,
			"service_unavailable",
			"The gateway is unavailable.",
		)
		return
	}
	deadline := time.Now().Add(10 * time.Minute)
	err = controller.SetWriteDeadline(deadline)
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.delegationError(
			w,
			r,
			http.StatusServiceUnavailable,
			"service_unavailable",
			"The gateway is unavailable.",
		)
		return
	}
	ctx, cancel := context.WithDeadline(requestContext, deadline)
	cancelAdmission()
	defer cancel()
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(s.delegationTarget)
			req.Out.URL.RawQuery = query
			req.Out.URL.Path = path
			req.Out.URL.RawPath = ""
			// Let the transport negotiate and decode compression before inspecting errors.
			req.Out.Header.Del("Accept-Encoding")
			if claudeSubscription {
				configureClaudeSubscriptionRequest(req)
			}
			req.Out.Header.Del("Authorization")
			req.Out.Header.Del("Cookie")
			req.Out.Header.Del("Origin")
			req.Out.Header.Del("OpenAI-Organization")
			req.Out.Header.Del("OpenAI-Project")
			req.Out.Header.Del("ChatGPT-Account-Id")
			req.Out.Header.Del("Api-Key")
			req.Out.Header.Del("X-Api-Key")
			req.Out.Header.Del("X-Goog-Api-Key")
			// OpenAI Realtime clients may also carry their key as a subprotocol.
			var protocols []string
			for _, value := range req.Out.Header.Values("Sec-WebSocket-Protocol") {
				for protocol := range strings.SplitSeq(value, ",") {
					protocol = strings.TrimSpace(protocol)
					if !strings.HasPrefix(protocol, "openai-insecure-api-key.") {
						protocols = append(protocols, protocol)
					}
				}
			}
			req.Out.Header.Del("Sec-WebSocket-Protocol")
			if len(protocols) != 0 {
				req.Out.Header.Set("Sec-WebSocket-Protocol", strings.Join(protocols, ", "))
			}
			for key := range req.Out.Header {
				name := strings.ToLower(key)
				if strings.HasPrefix(name, "x-agentz-") || strings.HasPrefix(name, "x-sandbox-") {
					req.Out.Header.Del(key)
				}
			}
		},
		FlushInterval: -1,
		ModifyResponse: func(response *http.Response) error {
			for header := range response.Header {
				if strings.HasPrefix(strings.ToLower(header), "access-control-") {
					delete(response.Header, header)
				}
			}
			response.Header.Del("Set-Cookie")
			// Intermediary compression must not buffer streamed inference or MCP events.
			response.Header.Set("Cache-Control", "no-store, no-transform")
			gatewayGuardrail := !mcpRequest && response.Header.Get("X-Agentgateway-Guardrail-Error") == "true"
			response.Header.Del("X-Agentgateway-Guardrail-Error")
			failed := response.StatusCode >= http.StatusMultipleChoices
			chat := operation == inference.ChatCompletions || operation == inference.Responses || operation == inference.Messages
			mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
			if !failed && chat && mediaType == "application/json" {
				// agentgateway forwards a unary provider error envelope with its
				// success status. Envelopes are small; larger results pass unread.
				head, err := io.ReadAll(io.LimitReader(response.Body, providerFailureLimit+1))
				if err != nil {
					return err
				}
				response.Body = replayedBody{
					Reader: io.MultiReader(bytes.NewReader(head), response.Body),
					Closer: response.Body,
				}
				if len(head) <= providerFailureLimit {
					// agentgateway serializes every unary result it forwards as JSON.
					var result providerFailure
					err := json.Unmarshal(head, &result)
					envelope := result.Message != nil || result.Error != nil && result.Error.Message != nil
					failed = err != nil || envelope && len(result.Choices) == 0 && result.Object != "response"
				}
			}
			if failed {
				var policyError *gatewayapi.GuardrailError
				if gatewayGuardrail {
					var rejection gatewayapi.GuardrailRejection
					decodeErr := json.NewDecoder(io.LimitReader(response.Body, 32<<10)).Decode(&rejection)
					violation := response.StatusCode == http.StatusUnprocessableEntity && rejection.Error.Code == gatewayapi.ContentPolicyViolation
					unavailable := response.StatusCode == http.StatusServiceUnavailable && rejection.Error.Code == gatewayapi.GuardrailUnavailable
					if decodeErr == nil && (violation || unavailable) {
						policyError = &rejection.Error
					}
				}
				if err := response.Body.Close(); err != nil {
					return err
				}
				// Providers may include their API key or account details in errors.
				// Preserve the HTTP status while keeping credential-bearing diagnostics private.
				// Resource clients must not follow upstream redirects with their bearer.
				if response.StatusCode >= http.StatusMultipleChoices && response.StatusCode < http.StatusBadRequest {
					response.StatusCode = http.StatusBadGateway
				}
				retryAfter := response.Header.Get("Retry-After")
				response.Header = http.Header{"Cache-Control": {"no-store, no-transform"}}
				response.Trailer = nil
				failure := inferenceError{
					Error: inferenceErrorDetail{
						Message: "The upstream service could not complete this request.",
						Type:    "server_error",
						Code:    "upstream_error",
					},
				}
				if messages {
					failure.Type = "error"
					failure.Error.Type = "api_error"
				}
				if claudeSubscription {
					failure.Error.Type = anthropicErrorType(response.StatusCode)
					switch response.StatusCode {
					case http.StatusUnauthorized, http.StatusForbidden:
						response.Header.Set("X-Should-Retry", "false")
						failure.Error.Message = "The upstream service denied access. Check the Claude subscription and model access."
					case http.StatusTooManyRequests, http.StatusServiceUnavailable, 529:
						seconds, err := strconv.ParseUint(retryAfter, 10, 32)
						if err == nil {
							response.Header.Set("Retry-After", strconv.FormatUint(seconds, 10))
							break
						}
						if when, err := http.ParseTime(retryAfter); err == nil {
							response.Header.Set("Retry-After", when.UTC().Format(http.TimeFormat))
						}
					}
				}
				if !mcpRequest && response.StatusCode == http.StatusUnprocessableEntity {
					failure.Error.Message = "The model gateway rejected this request. Review your input and assigned policies, then try again."
					failure.Error.Type = "invalid_request_error"
					failure.Error.Code = "request_rejected"
				}
				if policyError != nil {
					failure.Error = inferenceErrorDetail{
						Message:   policyError.Message,
						Type:      string(policyError.Type),
						Code:      string(policyError.Code),
						Param:     policyError.Param,
						Guardrail: &policyError.Guardrail,
					}
				}
				body, err := json.Marshal(failure)
				if err != nil {
					return err
				}
				response.Body = io.NopCloser(bytes.NewReader(body))
				response.ContentLength = int64(len(body))
				response.Header.Set("Content-Type", "application/json")
				return nil
			}
			if !mcpRequest {
				return nil
			}
			if r.Method == http.MethodDelete {
				response.Header.Del("Mcp-Session-Id")
				return s.queries.GatewayDeleteDelegationMCPSession(ctx, gatewaydb.GatewayDeleteDelegationMCPSessionParams{
					ID:      r.Header.Get("Mcp-Session-Id"),
					GrantID: grant.ID,
				})
			}
			if !initializingMCP {
				return nil
			}
			session := response.Header.Get("Mcp-Session-Id")
			if session == "" {
				return nil
			}
			updated, err := s.queries.GatewaySaveDelegationMCPSession(ctx, gatewaydb.GatewaySaveDelegationMCPSessionParams{
				ID:      session,
				GrantID: grant.ID,
				ExpiresAt: pgtype.Timestamptz{
					Time:  time.Now().Add(24 * time.Hour),
					Valid: true,
				},
			})
			if err != nil {
				return err
			}
			if updated != 1 {
				return errors.New("MCP session binding collision")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.ErrorContext(
				r.Context(),
				"proxy delegated request",
				slog.String("grant", grant.ID),
				slog.String("target", s.delegationTarget.Host),
				slog.Any("error", err),
			)
			s.delegationError(
				w,
				r,
				http.StatusServiceUnavailable,
				"service_unavailable",
				"The delegated gateway is unavailable.",
			)
		},
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
}

func anthropicErrorType(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case 529:
		return "overloaded_error"
	default:
		if status >= http.StatusInternalServerError || status < http.StatusMultipleChoices {
			return "api_error"
		}
		return "invalid_request_error"
	}
}

func (s *Service) delegationError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	if r.URL.Path == "/api/mcp" || r.URL.Path == "/api/inference/v1/catalog" {
		apiutil.WriteError(w, r, apiutil.NewError(
			status,
			code,
			message,
			nil,
		))
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/inference/v1/messages") {
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			w.Header().Set("x-should-retry", "false")
		}
		apiutil.WriteJSON(w, status, inferenceError{
			Type:  "error",
			Error: inferenceErrorDetail{Message: message, Type: anthropicErrorType(status)},
		})
		return
	}
	apiutil.WriteJSON(w, status, inferenceError{
		Error: inferenceErrorDetail{
			Message: message,
			Type:    code,
			Code:    code,
		},
	})
}

func (s *Service) delegationCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		if r.Method == http.MethodOptions {
			w.Header().Add("Vary", "Access-Control-Request-Method, Access-Control-Request-Headers")
		}
		select {
		case s.delegationRequests <- struct{}{}:
			defer func() { <-s.delegationRequests }()
		default:
			w.Header().Set("Retry-After", "1")
			s.delegationError(w, r, http.StatusTooManyRequests, "rate_limit_exceeded", "The gateway is busy. Retry shortly.")
			return
		}
		origins, present := r.Header["Origin"]
		if !present {
			next.ServeHTTP(w, r)
			return
		}
		if len(origins) != 1 || origins[0] == "" {
			s.delegationError(w, r, http.StatusForbidden, "access_denied", "An exact application origin is required.")
			return
		}
		origin := origins[0]
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		allowed, err := s.queries.GatewayCheckDelegationOrigin(ctx, origin)
		cancel()
		if err != nil {
			s.delegationError(
				w,
				r,
				http.StatusServiceUnavailable,
				"service_unavailable",
				"Application registration is unavailable.",
			)
			return
		}
		if !allowed {
			s.delegationError(
				w,
				r,
				http.StatusForbidden,
				"access_denied",
				"This application origin is not registered.",
			)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set(
			"Access-Control-Expose-Headers",
			"MCP-Session-Id, MCP-Protocol-Version, WWW-Authenticate, Retry-After, X-Request-Id",
		)
		if r.Method == http.MethodOptions {
			var methods []string
			switch r.URL.Path {
			case "/api/mcp":
				methods = []string{http.MethodGet, http.MethodPost, http.MethodDelete}
			case "/api/inference/v1/models", "/api/inference/v1/catalog":
				methods = []string{http.MethodGet}
			default:
				operation := inference.Operation(strings.TrimPrefix(r.URL.Path, "/api/inference/v1"))
				if _, addressed := inference.ParseModelPath(string(operation)); addressed {
					methods = []string{http.MethodPost}
				} else if slices.Contains(inference.DelegatedOperations, operation) {
					methods = []string{operation.Method()}
				}
			}
			if !slices.Contains(methods, r.Header.Get("Access-Control-Request-Method")) {
				s.delegationError(
					w,
					r,
					http.StatusForbidden,
					"access_denied",
					"Unsupported CORS method.",
				)
				return
			}
			headers := []string{"Authorization"}
			for header := range strings.SplitSeq(r.Header.Get("Access-Control-Request-Headers"), ",") {
				header = strings.TrimSpace(header)
				if header == "" && r.Header.Get("Access-Control-Request-Headers") == "" {
					break
				}
				if !httpguts.ValidHeaderFieldName(header) {
					s.delegationError(w, r, http.StatusForbidden, "access_denied", "Invalid CORS header name.")
					return
				}
				if !strings.EqualFold(header, "Authorization") {
					headers = append(headers, header)
				}
			}
			w.Header().Set("Access-Control-Allow-Methods", strings.Join(methods, ", ")+", OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", strings.Join(headers, ", "))
			w.Header().Set("Access-Control-Max-Age", "300")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
