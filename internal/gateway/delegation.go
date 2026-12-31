package gateway

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	"sync"
	"time"

	jwtrequest "github.com/golang-jwt/jwt/v5/request"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/net/http/httpguts"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	kjson "sigs.k8s.io/json"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Empty grants have no upstream routes or MCP session state. The SDK still
// handles initialization, empty discovery, and rejected execution requests.
var emptyDelegationMCP = func() http.Handler {
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "agentz", Version: "v0.0.1"}, &mcpsdk.ServerOptions{
		Capabilities: &mcpsdk.ServerCapabilities{
			Tools:     &mcpsdk.ToolCapabilities{},
			Prompts:   &mcpsdk.PromptCapabilities{},
			Resources: &mcpsdk.ResourceCapabilities{},
		},
		GetSessionID: func() string { return "" },
	})
	return mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server {
			return server
		},
		&mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
	)
}()

// clientOnlyHeaders carry client credentials, account selection or retry
// state that must never reach the owner's gateway.
var clientOnlyHeaders = []string{
	"Accept-Encoding", "Idempotency-Key", "X-Idempotency-Key", "Authorization", "Cookie", "Origin",
	"OpenAI-Organization", "OpenAI-Project", "ChatGPT-Account-Id", "Api-Key", "X-Api-Key", "X-Goog-Api-Key",
}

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
	apis := []gatewayapi.InferenceModelAPI{
		gatewayapi.ChatCompletions,
		gatewayapi.Responses,
		gatewayapi.Messages,
	}
	served := map[gatewayapi.InferenceModelAPI]inference.Operation{
		gatewayapi.ChatCompletions: inference.ChatCompletions,
		gatewayapi.Responses:       inference.Responses,
		gatewayapi.Messages:        inference.Messages,
	}
	result := make([]gatewayapi.DelegationAPICompatibility, 0, len(apis))
	for _, api := range apis {
		compatibility := gatewayapi.DelegationAPICompatibility{
			Api:     api,
			Support: gatewayapi.DelegationAPICompatibilitySupportUnsupported,
			Warning: "This API conversion is not supported for this model.",
		}
		if slices.Contains(operations, served[api]) {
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
		apiutil.WriteError(w, r, apiutil.Forbidden("Select a workspace.", nil))
		return
	}
	claims := auth.claims
	includeUnavailable := ptr.Deref(params.IncludeUnavailable, false)
	if params.RefreshGrantId != nil || params.ClientId != nil {
		if params.RefreshGrantId == nil || params.ClientId == nil || includeUnavailable {
			apiutil.WriteError(w, r, apiutil.BadRequest("Specify a grant and client for renewal.", nil))
			return
		}
		catalog, apiErr := s.copilotRefreshCatalog(r.Context(), claims, *params.ClientId, *params.RefreshGrantId)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		apiutil.WriteJSON(w, http.StatusOK, catalog)
		return
	}
	catalog, err := s.delegationCatalog(r.Context(), claims.UserID, claims.OrganizationID, claims.WorkspaceID, includeUnavailable)
	if err != nil {
		apiutil.WriteError(w, r, clusterCallError(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, catalog)
}

func (s *Service) delegationCatalog(ctx context.Context, userID, organizationID, workspaceID string, includeUnavailable bool) (gatewayapi.DelegationCatalog, error) {
	catalog := gatewayapi.DelegationCatalog{
		Models: []gatewayapi.DelegationModel{},
		Mcp:    []gatewayapi.DelegationMCP{},
	}
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             workspaceID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return catalog, err
	}
	if workspace.DeletedAt.Valid || workspace.State != gatewaydb.WorkspaceStateReady {
		return catalog, errors.New("workspace is unavailable")
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         userID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return catalog, err
	}
	selectedScope := authorization.Scope{OrganizationID: organizationID, WorkspaceID: workspaceID}
	query := &pb.DelegationQuery{
		Workspace:          &pb.WorkspaceRef{OrganizationId: organizationID, WorkspaceId: workspaceID},
		Inference:          effective.CanDelegate(selectedScope, gatewaydb.PermissionResourceInferenceProvider),
		Mcp:                effective.CanDelegate(selectedScope, gatewaydb.PermissionResourceMcpConnection),
		IncludeUnavailable: includeUnavailable,
	}
	if !workspace.InstallationID.Valid {
		return s.localCatalog(ctx, query)
	}
	query.Workspace = workerWorkspaceRef(workspace)
	conn, err := s.clusterConn(query.Workspace.InstallationId)
	if err != nil {
		return catalog, err
	}
	stream, err := pb.NewDelegationsClient(conn).Catalog(ctx, query)
	if err != nil {
		return catalog, err
	}
	var data bytes.Buffer
	for {
		part, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return catalog, err
		}
		if data.Len()+len(part.CatalogJson) > 32<<20 {
			return catalog, errors.New("delegation catalog too large")
		}
		data.Write(part.CatalogJson)
	}
	if err := json.Unmarshal(data.Bytes(), &catalog); err != nil {
		return catalog, err
	}
	if !includeUnavailable && slices.ContainsFunc(catalog.Models, claudeSubscriptionModel) {
		allowed, err := s.claudeSubscriptionAllowed(ctx, organizationID)
		if err != nil {
			return catalog, err
		}
		if !allowed {
			catalog.Models = slices.DeleteFunc(catalog.Models, claudeSubscriptionModel)
		}
	}
	return catalog, nil
}

func claudeSubscriptionModel(model gatewayapi.DelegationModel) bool {
	return ptr.Deref(model.ProviderKind, "") == gatewayapi.InferenceProviderKindClaudeSubscription
}

func (s *Service) localCatalog(ctx context.Context, query *pb.DelegationQuery) (gatewayapi.DelegationCatalog, error) {
	catalog := gatewayapi.DelegationCatalog{
		Models: []gatewayapi.DelegationModel{},
		Mcp:    []gatewayapi.DelegationMCP{},
	}
	workspaceID, organizationID, includeUnavailable := query.Workspace.WorkspaceId, query.Workspace.OrganizationId, query.IncludeUnavailable
	workspaceNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, workspaceID)
	organizationNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
	reader := scope.Snapshot(s.kube.client)
	namespaces := []string{workspaceNamespace, organizationNamespace}
	for _, namespace := range namespaces {
		resourceScope := agentzv1alpha1.ResourceScopeWorkspace
		if namespace == organizationNamespace {
			resourceScope = agentzv1alpha1.ResourceScopeOrganisation
		}
		if query.Inference {
			providers := &agentzv1alpha1.InferenceProviderList{}
			err := s.kube.client.List(ctx, providers, ctrlclient.InNamespace(namespace))
			if err != nil {
				return catalog, err
			}
			for _, provider := range providers.Items {
				unavailable := !includeUnavailable && provider.Status.State != agentzv1alpha1.InferenceProviderStateReady
				if !configuration.Live(&provider) || unavailable {
					continue
				}
				_, err := scope.SelectedNamespace(ctx, reader, workspaceNamespace, scope.Selection{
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
					err := inference.AuthorizeClaudeSubscription(ctx, reader, provider.Namespace)
					if err != nil {
						continue
					}
				}
				issues := inference.ValidateProviderEndpoint(provider.Spec, s.delegation.destinations)
				if len(issues) != 0 {
					continue
				}
				for _, model := range provider.Spec.Models {
					compatibility := delegatedModelCompatibility(provider.Spec, model)
					metadata := modelsToAPI([]agentzv1alpha1.InferenceModel{model})[0]
					catalog.Models = append(catalog.Models, gatewayapi.DelegationModel{
						Owner:               delegationCatalogOwner(query.Workspace, &provider),
						Id:                  delegationModelID(workspaceID, delegationOwner(query.Workspace, &provider), model.ID),
						WorkspaceId:         workspaceID,
						Scope:               gatewayapi.ResourceScope(resourceScope),
						Provider:            provider.Name,
						ProviderDisplayName: provider.Spec.DisplayName,
						ProviderKind:        new(gatewayapi.InferenceProviderKind(provider.Spec.Kind)),
						Model:               model.ID,
						ModelDisplayName:    model.DisplayName,
						ApiCompatibility:    &compatibility,
						ModelInfo:           &metadata,
					})
				}
			}
		}
		if !query.Mcp {
			continue
		}
		connections := &agentzv1alpha1.MCPConnectionList{}
		err := s.kube.client.List(ctx, connections, ctrlclient.InNamespace(namespace))
		if err != nil {
			return catalog, err
		}
		for _, connection := range connections.Items {
			probe := meta.FindStatusCondition(connection.Status.Conditions, mcp.ConditionProbeHealthy)
			currentCatalog := probe != nil && probe.ObservedGeneration == connection.Generation
			unavailable := !includeUnavailable && (!connection.Status.ToolCatalogReady || !currentCatalog)
			unusableConnection := !configuration.Live(&connection) ||
				connection.Spec.Endpoint.InsecureSkipVerify || unavailable
			if unusableConnection {
				continue
			}
			target, err := mcp.ParseTarget(&connection)
			if err != nil || !target.Secure {
				continue
			}
			_, err = scope.SelectedNamespace(ctx, reader, workspaceNamespace, scope.Selection{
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
			catalog.Mcp = append(catalog.Mcp, gatewayapi.DelegationMCP{
				Owner:       delegationCatalogOwner(query.Workspace, &connection),
				Id:          delegationMCPID(workspaceID, delegationOwner(query.Workspace, &connection)),
				WorkspaceId: workspaceID,
				Scope:       gatewayapi.ResourceScope(resourceScope),
				Connection:  connection.Name,
				Tools:       tools,
				Prompts:     append([]string{}, connection.Status.Prompts...),
				Resources:   append([]string{}, connection.Status.Resources...),
			})
		}
	}
	return catalog, nil
}

func delegationCatalogOwner(ref *pb.WorkspaceRef, obj ctrlclient.Object) *gatewayapi.DelegationOwner {
	if ref.GetInstallationId() == "" {
		return nil
	}
	return &gatewayapi.DelegationOwner{
		Uid:        string(obj.GetUID()),
		Generation: obj.GetGeneration(),
	}
}

func delegationOwner(ref *pb.WorkspaceRef, obj ctrlclient.Object) types.UID {
	if ref.GetInstallationId() == "" {
		return obj.GetUID()
	}
	return types.UID(fmt.Sprintf("%s/%s/%s/%d", ref.InstallationId, ref.Uid, obj.GetUID(), obj.GetGeneration()))
}

// delegationTargetID binds a delegated target to one incarnation of its owner
// in one Workspace, so recreating the owner under the same name revokes access.
func delegationTargetID(workspaceID string, uid types.UID) string {
	sum := sha256.Sum256([]byte(workspaceID + "/" + string(uid)))
	return hex.EncodeToString(sum[:16])
}

func delegationModelID(workspaceID string, uid types.UID, model string) string {
	return workspaceID + "/" + delegationTargetID(workspaceID, uid) + "/" + model
}

func delegationMCPID(workspaceID string, uid types.UID) string {
	return "mcp-" + delegationTargetID(workspaceID, uid)
}

// delegationResources keeps the same owner objects, by selected ID, through
// validation and projection.
type delegationResources struct {
	access    *pb.DelegationAccess
	reader    ctrlclient.Reader
	providers map[string]*agentzv1alpha1.InferenceProvider
	mcp       map[string]*agentzv1alpha1.MCPConnection
}

func (s *Service) grantedResources(ctx context.Context, a *pb.DelegationAccess, selection gatewayapi.DelegationCatalog) (*delegationResources, error) {
	private := s.delegation.destinations.Private
	refs := make(map[string]*pb.WorkspaceRef, len(a.Workspaces))
	for _, ref := range a.Workspaces {
		placed := ref.GetInstallationId() != ""
		switch {
		case private && !placed:
			return nil, errors.New("missing installation")
		case !private && placed:
			return nil, errors.New("wrong installation")
		case private:
			if _, err := runtime.ReadyWorkspace(ctx, s.kube.live, ref); err != nil {
				return nil, err
			}
		}
		refs[ref.WorkspaceId] = ref
	}
	kind := gatewaydb.ExternalAgentKind(a.AgentKind)
	reader := scope.Snapshot(s.kube.authorityReader())
	// Health affects execution, not consent. Recheck ownership and permissions
	// without coupling a healthy target to another target's catalog probe.
	selectedKey := func(workspaceID string, resourceScope gatewayapi.ResourceScope, name string, kind agentzv1alpha1.OrganizationResourceKind) (ctrlclient.ObjectKey, error) {
		if refs[workspaceID] == nil {
			return ctrlclient.ObjectKey{}, errors.New("resource delegation is no longer allowed")
		}
		workspaceNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, workspaceID)
		namespace, err := scope.SelectedNamespace(ctx, reader, workspaceNamespace, scope.Selection{
			Scope: agentzv1alpha1.ResourceScope(resourceScope),
			Kind:  kind,
			Name:  name,
		})
		return ctrlclient.ObjectKey{Namespace: namespace, Name: name}, err
	}
	resources := &delegationResources{
		access:    a,
		reader:    reader,
		providers: make(map[string]*agentzv1alpha1.InferenceProvider, len(selection.Models)),
		mcp:       make(map[string]*agentzv1alpha1.MCPConnection, len(selection.Mcp)),
	}
	providers := make(map[ctrlclient.ObjectKey]*agentzv1alpha1.InferenceProvider, len(selection.Models))
	for _, model := range selection.Models {
		key, err := selectedKey(
			model.WorkspaceId, model.Scope, model.Provider,
			agentzv1alpha1.OrganizationResourceKindInferenceProvider,
		)
		if err != nil {
			return nil, err
		}
		provider := providers[key]
		if provider == nil {
			provider = &agentzv1alpha1.InferenceProvider{}
			if err := reader.Get(ctx, key, provider); err != nil {
				return nil, err
			}
			if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
				isClaude := kind == gatewaydb.ExternalAgentKindClaude ||
					kind == gatewaydb.ExternalAgentKindClaudeDesktop
				if !isClaude {
					return nil, errors.New("claude subscriptions require an external Claude Code or Desktop agent")
				}
				err := inference.AuthorizeClaudeSubscription(ctx, reader, provider.Namespace)
				if err != nil {
					return nil, err
				}
			}
			issues := inference.ValidateProviderEndpoint(provider.Spec, s.delegation.destinations)
			if len(issues) != 0 {
				return nil, errors.New(issues[0].Message)
			}
			providers[key] = provider
		}
		claude := provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription
		hosted := claude && refs[model.WorkspaceId].InstallationId != ""
		if hosted && !claudeSubscriptionModel(model) {
			return nil, errors.New("approved selection is missing the Claude subscription")
		}
		currentModel := slices.ContainsFunc(provider.Spec.Models, func(current agentzv1alpha1.InferenceModel) bool {
			return current.ID == model.Model
		})
		id := delegationModelID(model.WorkspaceId, delegationOwner(refs[model.WorkspaceId], provider), model.Model)
		if !configuration.Live(provider) || model.Id != id || !currentModel {
			return nil, errors.New("model delegation is no longer allowed")
		}
		resources.providers[model.Id] = provider
	}
	for _, selected := range selection.Mcp {
		key, err := selectedKey(
			selected.WorkspaceId, selected.Scope, selected.Connection,
			agentzv1alpha1.OrganizationResourceKindMCPConnection,
		)
		if err != nil {
			return nil, err
		}
		connection := &agentzv1alpha1.MCPConnection{}
		if err := reader.Get(ctx, key, connection); err != nil {
			return nil, err
		}
		target, err := mcp.ParseTarget(connection)
		if err != nil {
			return nil, err
		}
		if !target.Secure || connection.Spec.Endpoint.InsecureSkipVerify {
			return nil, errors.New("delegated MCP requires verified upstream TLS")
		}
		id := delegationMCPID(selected.WorkspaceId, delegationOwner(refs[selected.WorkspaceId], connection))
		if !configuration.Live(connection) || selected.Id != id {
			return nil, errors.New("MCP delegation is no longer allowed")
		}
		resources.mcp[selected.Id] = connection
	}
	return resources, nil
}

func configureClaudeSubscriptionRequest(r *http.Request) {
	r.URL.RawQuery = "beta=true"
	headers := r.Header
	if headers.Get("X-Client-Request-Id") == "" {
		headers.Set("X-Client-Request-Id", uuid.NewString())
	}
	// Keep the client's beta ordering, inserting the OAuth beta after Claude Code.
	betas := []string{}
	for beta := range strings.SplitSeq(strings.Join(headers.Values("Anthropic-Beta"), ","), ",") {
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
	if strings.HasSuffix(r.URL.Path, string(inference.AnthropicTokenCount)) {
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

type delegatedGzipReader struct {
	input *bufio.Reader
	gzip.Reader
}

var delegatedGzipReaders = sync.Pool{
	New: func() any {
		return &delegatedGzipReader{input: bufio.NewReader(nil)}
	},
}

// Limit both the received body and the decoded body before validation.
func readDelegatedBody(body io.Reader, length, limit int64, compressed bool) ([]byte, error) {
	if !compressed {
		if length <= bytes.MinRead {
			return io.ReadAll(body)
		}
		// The admission budget covers length. Leave space for ReadFrom's
		// final EOF check so it never grows and copies the full prompt.
		buf := bytes.NewBuffer(make([]byte, 0, length+bytes.MinRead))
		n, err := buf.ReadFrom(body)
		if err == nil && n != length {
			return nil, io.ErrUnexpectedEOF
		}
		return buf.Bytes(), err
	}
	reader := delegatedGzipReaders.Get().(*delegatedGzipReader)
	reader.input.Reset(body)
	if err := reader.Reset(reader.input); err != nil {
		return nil, err
	}
	defer func() {
		_ = reader.Close()
		reader.input.Reset(nil)
		delegatedGzipReaders.Put(reader)
	}()
	decoded, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if int64(len(decoded)) > limit {
		return nil, &http.MaxBytesError{Limit: limit}
	}
	return decoded, err
}

// Chunked and compressed requests briefly reserve the entire size limit.
// Allow overlapping reads to return unused capacity before shedding load.
func (s *delegationProxy) reserveBody(ctx context.Context, weight int64) bool {
	if s.bodies.TryAcquire(weight) {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return s.bodies.Acquire(ctx, weight) == nil
}

type delegatedBody struct {
	mu      sync.Mutex
	reader  *bytes.Reader
	release func()
}

// Read reads the retained body while Close may concurrently release it.
func (b *delegatedBody) Read(buf []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reader.Read(buf)
}

// Close drops the retained body and returns its reservation once.
func (b *delegatedBody) Close() error {
	b.mu.Lock()
	b.reader.Reset(nil)
	b.mu.Unlock()
	b.release()
	return nil
}

// inferenceTarget is the owner's private inference gateway, whose delegation
// listener admits only this gateway's service account.
func (s *Service) inferenceTarget(namespace string) *url.URL {
	host := s.cfg.InferenceTargetOverride
	if host == "" {
		host = inference.GatewayName + "." + namespace + ".svc.cluster.local:8080"
	}
	return &url.URL{Scheme: "http", Host: host}
}

func delegationUnavailable(err error) bool {
	var networkError net.Error
	return errors.As(err, &networkError) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		apierrors.IsServiceUnavailable(err) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) ||
		apierrors.IsTooManyRequests(err) || apierrors.IsInternalError(err)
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
		s.delegationError(w, r, http.StatusServiceUnavailable, "service_unavailable", "The gateway is unavailable.")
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
		status, code, message := http.StatusForbidden, "access_denied", "This authorization is no longer available."
		if unavailable || delegationUnavailable(err) {
			status, code, message = http.StatusServiceUnavailable, "service_unavailable", "Authorization is temporarily unavailable."
		}
		slog.WarnContext(r.Context(), "delegated request denied", "grant", claims.GrantID, "error", err)
		s.delegationError(w, r, status, code, message)
	}
	// The prefix tells API keys apart from OAuth access tokens, which are JWTs.
	isAPIKey := func(credential string) bool { return strings.HasPrefix(credential, "azk_") }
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
	// clients repeat one key in several headers, so every carrier must hold it.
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
	var keyHash string
	apiKey := err == nil && isAPIKey(bearer)
	if _, browser := r.Header["Origin"]; apiKey && browser {
		s.delegationError(w, r, http.StatusForbidden, "access_denied", "API keys cannot be used from a browser.")
		return
	}
	switch {
	case apiKey:
		hash := sha256.Sum256([]byte(bearer))
		var grant gatewaydb.GatewayGetDelegationAPIKeyGrantRow
		keyHash = base64.RawURLEncoding.EncodeToString(hash[:])
		grant, err = s.db.queries.GatewayGetDelegationAPIKeyGrant(r.Context(), keyHash)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			deny(err, true)
			return
		}
		// A key stands in for an offline access token of its grant.
		claims.Subject, claims.ClientID, claims.GrantID = grant.UserID, grant.ClientID, grant.ID
		claims.Scope = strings.Join(grant.Scopes, " ")
	case err == nil:
		claims, err = authorization.VerifyDelegationToken(bearer, s.cfg.ExternalJWTIssuer, audience, s.externalJWTKeyfunc(r.Context()))
	}
	invalidToken := func() {
		metadata := strings.TrimRight(s.cfg.ExternalJWTIssuer, "/") + "/.well-known/oauth-protected-resource" + resourcePath
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata=%q`, metadata))
		message := "A valid AgentZ access token is required."
		if apiKey {
			message = "The API key is invalid, expired or revoked."
		}
		s.delegationError(w, r, http.StatusUnauthorized, "invalid_token", message)
	}
	if err != nil {
		invalidToken()
		return
	}

	claimedScopes := strings.Fields(claims.Scope)
	if !slices.Contains(claimedScopes, requiredScope) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error="insufficient_scope", scope=%q`, requiredScope))
		s.delegationError(w, r, http.StatusForbidden, "insufficient_scope", "The required scope was not granted.")
		return
	}
	// Read the bounded payload before taking the live grant and policy snapshot.
	var body []byte
	var reserved *delegatedBody
	if r.Method == http.MethodPost && r.URL.Path != "/api/inference/v1/traces" {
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
			s.delegationError(w, r, http.StatusRequestEntityTooLarge, "invalid_request", "The request body exceeds the gateway limit.")
			return
		}
		// Bound retained request buffers across concurrent streams, including
		// chunked requests whose size is unknown before reading.
		if !s.delegation.reserveBody(r.Context(), weight) {
			w.Header().Set("Retry-After", "1")
			s.delegationError(w, r, http.StatusTooManyRequests, "rate_limit_exceeded", "The gateway is busy. Retry shortly.")
			return
		}
		body, err = readDelegatedBody(http.MaxBytesReader(w, r.Body, weight), r.ContentLength, limit, compressed)
		if err != nil {
			s.delegation.bodies.Release(weight)
			status := http.StatusBadRequest
			message := "The request body cannot be read."
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				status = http.StatusRequestEntityTooLarge
				message = "The request body exceeds the gateway limit."
			}
			s.delegationError(w, r, status, "invalid_request_error", message)
			return
		}
		actual := int64(len(body))
		s.delegation.bodies.Release(weight - actual)
		reserved = &delegatedBody{
			reader:  bytes.NewReader(body),
			release: sync.OnceFunc(func() { s.delegation.bodies.Release(actual) }),
		}
		defer reserved.Close()
		r.Body = reserved
		if compressed {
			r.Header.Del("Content-Encoding")
			r.ContentLength = int64(len(body))
			r.TransferEncoding = nil
		}
	}

	sessionID := claims.SessionID
	if slices.Contains(claimedScopes, "offline_access") {
		sessionID = ""
	}
	params := gatewaydb.GatewayGetDelegationGrantParams{
		SessionID: sessionID,
		KeyHash:   keyHash,
		ID:        claims.GrantID,
		ClientID:  claims.ClientID,
		UserID:    claims.Subject,
		Origin:    r.Header.Get("Origin"),
	}
	row, err := s.db.queries.GatewayGetDelegationGrant(r.Context(), params)
	if err != nil {
		deny(err, !errors.Is(err, pgx.ErrNoRows))
		return
	}
	if !row.KeyActive {
		invalidToken()
		return
	}
	if !row.SessionActive {
		s.delegationError(w, r, http.StatusForbidden, "access_denied", "This sign-in session is no longer available.")
		return
	}
	grant := row.DelegationGrant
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
	access, err := delegationAccess(row, selection)
	if err != nil {
		deny(err, false)
		return
	}
	placed := len(access.Workspaces) > 0 && access.Workspaces[0].InstallationId != ""
	if r.URL.Path == "/api/inference/v1/traces" {
		var providers map[string]*agentzv1alpha1.InferenceProvider
		if !placed {
			resolved, err := s.grantedResources(r.Context(), access, gatewayapi.DelegationCatalog{Models: selection.Models})
			if err != nil {
				deny(err, false)
				return
			}
			providers = resolved.providers
		}
		s.ingestCopilot(w, r, row, selection.Models, providers)
		return
	}
	call := &pb.DelegatedCall{
		Access:    access,
		Operation: string(operation),
		Length:    int64(len(body)),
	}
	open := &pb.InteractiveOpen{Service: &pb.InteractiveOpen_Delegated{Delegated: call}}
	targets := gatewayapi.DelegationCatalog{}
	initializingMCP := false
	catalog := operation == inference.Models || operation == "/catalog"
	var input *inference.DelegatedRequest
	switch {
	case catalog:
		targets.Models = selection.Models
	case mcpRequest:
		if r.Method != http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		}
		if r.Method != http.MethodPost && r.Method != http.MethodGet && r.Method != http.MethodDelete {
			w.Header().Set("Allow", "GET, POST, DELETE, OPTIONS")
			s.delegationError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "Use a supported MCP transport method.")
			return
		}
		if r.Method == http.MethodPost {
			var message delegatedMCPMessage
			strictErrors, decodeErr := kjson.UnmarshalStrict(body, &message, kjson.DisallowDuplicateFields)
			invalid := decodeErr != nil || len(strictErrors) != 0
			if invalid || message.JSONRPC != "2.0" || message.Method == "" {
				s.delegationError(w, r, http.StatusBadRequest, "invalid_request", "Provide a valid MCP JSON-RPC message.")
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
		if len(r.Header.Values("Mcp-Session-Id")) > 1 {
			s.delegationError(w, r, http.StatusBadRequest, "invalid_session", "Send a single MCP session ID.")
			return
		}
		if session := r.Header.Get("Mcp-Session-Id"); session != "" {
			params := gatewaydb.GatewayCheckDelegationMCPSessionParams{
				ID:      session,
				GrantID: grant.ID,
			}
			valid, err := s.db.queries.GatewayCheckDelegationMCPSession(r.Context(), params)
			if err != nil {
				deny(err, true)
				return
			}
			if !valid {
				s.delegationError(w, r, http.StatusNotFound, "invalid_session", "The MCP session does not belong to this authorization.")
				return
			}
		}
		targets.Mcp = selection.Mcp
		call.Operation = "mcp." + r.Method
	default:
		websocket := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
		upgrade := r.ContentLength == 0 && websocket && httpguts.HeaderValuesContainsToken(r.Header["Connection"], "Upgrade")
		if operation == inference.Realtime && !upgrade {
			s.delegationError(w, r, http.StatusBadRequest, "invalid_request_error", "Open Realtime with a WebSocket upgrade and no body.")
			return
		}
		input, err = inference.ValidateDelegated(endpoint, r.URL.Query(), r.Header.Get("Content-Type"), body)
		if err != nil {
			s.delegationError(w, r, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		index := slices.IndexFunc(selection.Models, func(m gatewayapi.DelegationModel) bool { return m.Id == input.Model })
		if index < 0 {
			s.delegationError(w, r, http.StatusNotFound, "model_not_found", "The requested model is not available.")
			return
		}
		targets.Models = selection.Models[index : index+1]
		call.Index = uint32(index)
		call.Model = input.Model
		call.Publisher = endpoint.Publisher
		call.Sse = r.URL.Query().Get("alt") == "sse"
		if operation == inference.Realtime {
			open.Upgrade = &pb.WebSocketHandshake{
				Key:     r.Header.Get("Sec-WebSocket-Key"),
				Version: r.Header.Get("Sec-WebSocket-Version"),
			}
		}
	}
	// A worker can still have the previous policy while a projection is in flight.
	checkClaude := placed && slices.ContainsFunc(targets.Models, claudeSubscriptionModel)
	if checkClaude {
		allowed, err := s.claudeSubscriptionAllowed(r.Context(), grant.OrganizationID.String)
		if err != nil {
			deny(err, true)
			return
		}
		if !allowed {
			deny(inference.ErrClaudeSubscriptionDisabled, false)
			return
		}
	}
	if !catalog && r.Method == http.MethodPost && len(r.Header.Values("Idempotency-Key")) != 0 {
		key := r.Header.Get("Idempotency-Key")
		if key == "" || len(key) > 255 || len(r.Header.Values("Idempotency-Key")) != 1 {
			s.delegationError(w, r, 400, "invalid_request", "Send one idempotency key of at most 255 bytes.")
			return
		}
		hash := sha256.Sum256([]byte(key))
		n, err := s.db.queries.GatewayReserveDelegatedRequest(r.Context(), gatewaydb.GatewayReserveDelegatedRequestParams{
			GrantID: grant.ID,
			KeyHash: hash[:],
		})
		if err != nil {
			deny(err, true)
			return
		}
		if n == 0 {
			w.Header().Set("X-Should-Retry", "false")
			s.delegationError(
				w, r, 409, "request_already_submitted",
				"This request was already submitted. Its outcome may be unknown. It was not sent again.",
			)
			return
		}
	}
	readErr := controller.SetReadDeadline(time.Time{})
	if readErr != nil && !errors.Is(readErr, http.ErrNotSupported) {
		s.delegationError(w, r, http.StatusServiceUnavailable, "service_unavailable", "The gateway is unavailable.")
		return
	}
	deadline := time.Now().Add(10 * time.Minute)
	if claims.ExpiresAt != nil && claims.ExpiresAt.Before(deadline) {
		deadline = claims.ExpiresAt.Time
	}
	err = controller.SetWriteDeadline(deadline)
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.delegationError(w, r, http.StatusServiceUnavailable, "service_unavailable", "The gateway is unavailable.")
		return
	}
	ctx, cancel := context.WithDeadline(requestContext, deadline)
	cancelAdmission()
	defer cancel()
	if !catalog {
		go monitorDelegation(ctx, cancel, func(check context.Context) bool {
			row, err := s.db.queries.GatewayGetDelegationGrant(check, params)
			if err != nil || !row.SessionActive || !row.KeyActive {
				return false
			}
			if checkClaude {
				allowed, err := s.claudeSubscriptionAllowed(check, grant.OrganizationID.String)
				if err != nil || !allowed {
					return false
				}
			}
			current, err := delegationAccess(row, selection)
			if err != nil || !proto.Equal(access, current) {
				return false
			}
			return slices.Equal(grant.Scopes, row.DelegationGrant.Scopes) && slices.Equal(grant.Resources, row.DelegationGrant.Resources)
		})
	}
	proxy := &httputil.ReverseProxy{
		BufferPool: &proxyBuffers,
		Transport: &delegatedTransport{
			service:   s,
			open:      open,
			selection: targets,
			body:      body,
			input:     input,
			cancel:    cancel,
		},
		Rewrite: func(req *httputil.ProxyRequest) {
			req.Out.Trailer = nil
			for _, name := range clientOnlyHeaders {
				req.Out.Header.Del(name)
			}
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
			succeeded := response.StatusCode >= 200 && response.StatusCode < 300
			if !mcpRequest && !catalog && succeeded && response.ContentLength < 0 {
				// A partial streamed result cannot be retried as an unstarted generation.
				response.Header.Set("X-Should-Retry", "false")
			}
			if !mcpRequest || response.StatusCode >= 300 {
				return nil
			}
			if r.Method == http.MethodDelete {
				response.Header.Del("Mcp-Session-Id")
				params := gatewaydb.GatewayDeleteDelegationMCPSessionParams{
					ID:      r.Header.Get("Mcp-Session-Id"),
					GrantID: grant.ID,
				}
				return s.db.queries.GatewayDeleteDelegationMCPSession(ctx, params)
			}
			if !initializingMCP {
				return nil
			}
			session := response.Header.Get("Mcp-Session-Id")
			if session == "" {
				return nil
			}
			params := gatewaydb.GatewaySaveDelegationMCPSessionParams{
				ID:        session,
				GrantID:   grant.ID,
				ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(24 * time.Hour), Valid: true},
			}
			updated, err := s.db.queries.GatewaySaveDelegationMCPSession(ctx, params)
			if err != nil {
				return err
			}
			if updated != 1 {
				return errors.New("MCP session binding collision")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			switch status.Code(err) {
			case codes.InvalidArgument:
				s.delegationError(w, r, 400, "invalid_request_error", status.Convert(err).Message())
			case codes.PermissionDenied:
				deny(err, false)
			case codes.FailedPrecondition, codes.ResourceExhausted, codes.Unimplemented:
				s.delegationError(
					w, r, 503, "service_unavailable",
					"The delegated route is not ready. Check the cluster connection and assigned policies.",
				)
			default:
				if link.Undelivered(err) || catalog {
					s.delegationError(w, r, 503, "service_unavailable", "The delegated gateway is unavailable.")
					return
				}
				w.Header().Set("X-Should-Retry", "false")
				s.delegationError(
					w, r, 502, "outcome_unknown",
					"The connection ended. The provider may have accepted this request. Check the outcome before sending it again.",
				)
			}
		},
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
}

func delegatedJSON(value any) (*http.Response, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode:    200,
		Header:        http.Header{"Content-Type": {"application/json"}},
		ContentLength: int64(len(data)),
		Body:          io.NopCloser(bytes.NewReader(data)),
	}, nil
}

func (s *Service) invokeDelegated(r *http.Request, cancel context.CancelFunc, call *pb.DelegatedCall, selection gatewayapi.DelegationCatalog, body []byte, input *inference.DelegatedRequest) (*http.Response, error) {
	a := call.Access
	operation := inference.Operation(call.Operation)
	resources, err := s.grantedResources(r.Context(), a, selection)
	if err != nil {
		if delegationUnavailable(err) {
			return nil, status.Error(codes.FailedPrecondition, "Resource unavailable")
		}
		return nil, status.Error(codes.PermissionDenied, "Access changed")
	}
	switch operation {
	case "/catalog":
		for i := range selection.Models {
			selected := &selection.Models[i]
			provider := resources.providers[selected.Id]
			for _, model := range provider.Spec.Models {
				if model.ID != selected.Model {
					continue
				}
				compatibility := delegatedModelCompatibility(provider.Spec, model)
				selected.ApiCompatibility = &compatibility
				selected.ModelDisplayName, selected.ProviderDisplayName = model.DisplayName, provider.Spec.DisplayName
				selected.ProviderKind = new(gatewayapi.InferenceProviderKind(provider.Spec.Kind))
				metadata := modelsToAPI([]agentzv1alpha1.InferenceModel{model})[0]
				selected.ModelInfo = &metadata
				break
			}
		}
		selection.Mcp = []gatewayapi.DelegationMCP{}
		return delegatedJSON(selection)
	case inference.Models:
		models := openAIModels{Object: "list", Data: []openAIModel{}}
		for _, selected := range selection.Models {
			provider := resources.providers[selected.Id]
			index := slices.IndexFunc(provider.Spec.Models, func(model agentzv1alpha1.InferenceModel) bool {
				return model.ID == selected.Model
			})
			model := provider.Spec.Models[index]
			models.Data = append(models.Data, openAIModel{
				ID:                 selected.Id,
				Object:             "model",
				Created:            a.CreatedAt,
				OwnedBy:            selected.Provider,
				SupportedEndpoints: inference.ProviderOperations(provider.Spec),
				StreamingOnly:      provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindOpenAICodex,
				PreferredEndpoints: inference.PreferredEndpoints(provider.Spec, model),
			})
		}
		return delegatedJSON(models)
	}
	selectionHash := hex.EncodeToString(a.Revision)
	mcpRequest := strings.HasPrefix(call.Operation, "mcp.")
	claudeSubscription := false
	path := "/delegations/" + a.GrantId + "/mcp"
	query := ""
	target := s.delegation.target
	transport := s.delegation.transport
	pending := status.Error(codes.FailedPrecondition, "The delegated route is not ready")
	invalid := status.Error(codes.InvalidArgument, "Invalid delegated request")
	var guardRevision string
	switch {
	case mcpRequest:
		r.Method = strings.TrimPrefix(call.Operation, "mcp.")
		allowed := r.Method == "POST" || r.Method == "DELETE" || r.Method == "GET"
		if len(selection.Mcp) == 0 || !allowed {
			return nil, invalid
		}
		var checks errgroup.Group
		checks.SetLimit(4)
		checks.Go(func() error {
			return s.delegationReady(r.Context(), selectionHash, s.cfg.DelegationNamespace, delegationGatewayName, "d-"+a.GrantId+"-mcp", "")
		})
		for index, selected := range selection.Mcp {
			name := fmt.Sprintf("d-%s-mcp-%d", a.GrantId, index)
			namespace := resources.mcp[selected.Id].Namespace
			checks.Go(func() error {
				return s.delegationReady(r.Context(), selectionHash, namespace, mcp.GatewayName, name, "")
			})
		}
		if checks.Wait() != nil {
			return nil, pending
		}
	default:
		if len(selection.Models) != 1 || selection.Models[0].Id != call.Model {
			return nil, invalid
		}
		selected := selection.Models[0]
		provider := resources.providers[selected.Id]
		r.Method = operation.Method()
		endpoint := inference.ModelPath{Operation: operation}
		suffix := string(operation)
		switch {
		case slices.Contains(inference.ModelPathOperations, operation):
			endpoint.Model, endpoint.Publisher = call.Model, call.Publisher
			suffix = endpoint.Path(provider)
		case !slices.Contains(inference.DelegatedOperations, operation):
			return nil, invalid
		}
		q := url.Values{}
		if operation == inference.Realtime {
			q.Set("model", call.Model)
			query = q.Encode()
			transport = s.delegation.upgrades
		}
		if operation == inference.StreamGenerateContent && call.Sse {
			query = "alt=sse"
		}
		if input == nil {
			input, err = inference.ValidateDelegated(endpoint, q, r.Header.Get("Content-Type"), body)
		}
		if err != nil || input.Model != selected.Id {
			return nil, invalid
		}
		if err := input.ValidateProvider(provider.Spec); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		claudeSubscription = provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription
		if claudeSubscription {
			r.URL.Path = suffix
			configureClaudeSubscriptionRequest(r)
			query = r.URL.RawQuery
			if operation == inference.AnthropicTokenCount {
				body, err = claudeTokenCountBody(body)
				if err != nil {
					return nil, invalid
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				r.ContentLength = int64(len(body))
				r.TransferEncoding = nil
			}
		}
		policies, err := delegationPolicies(a)
		if err != nil {
			return nil, pending
		}
		bundle, err := clientGuardrails(
			r.Context(), resources.reader, a.Workspaces[0].OrganizationId, selected.WorkspaceId, policies,
			a.Application,
		)
		if err != nil {
			return nil, pending
		}
		guardRevision = bundle.Revision
		revision := ""
		if bundle.Guard != nil {
			revision = bundle.Revision
		}
		name := fmt.Sprintf("d-%s-model-%d", a.GrantId, call.Index)
		err = s.delegationReady(r.Context(), selectionHash, provider.Namespace, inference.GatewayName, name, revision)
		if err != nil {
			return nil, pending
		}
		r.Header.Set(inference.DelegatedTargetHeader, url.QueryEscape(selected.Id))
		target = s.inferenceTarget(provider.Namespace)
		path = fmt.Sprintf("/delegations/%s/models/%d%s", a.GrantId, call.Index, suffix)
	}
	r.URL = &url.URL{Scheme: target.Scheme, Host: target.Host, Path: path, RawQuery: query}
	r.Host = ""
	go monitorDelegation(r.Context(), cancel, func(ctx context.Context) bool {
		current, err := s.grantedResources(ctx, a, selection)
		if err != nil {
			return false
		}
		for id, connection := range resources.mcp {
			if current.mcp[id].Generation != connection.Generation {
				return false
			}
		}
		if mcpRequest {
			return true
		}
		selected := selection.Models[0]
		generation := resources.providers[selected.Id].Generation
		if current.providers[selected.Id].Generation != generation {
			return false
		}
		policies, err := delegationPolicies(a)
		if err != nil {
			return false
		}
		bundle, err := clientGuardrails(ctx, current.reader, a.Workspaces[0].OrganizationId, selected.WorkspaceId, policies, a.Application)
		return err == nil && bundle.Revision == guardRevision
	})
	response, err := transport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	err = sanitizeDelegatedResponse(response, operation, mcpRequest, claudeSubscription)
	if err != nil {
		response.Body.Close()
		return nil, err
	}
	return response, nil
}

func sanitizeDelegatedResponse(response *http.Response, operation inference.Operation, mcpRequest, claudeSubscription bool) error {
	messages := operation == inference.Messages || operation == inference.AnthropicTokenCount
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
		// success status. Envelopes are small, and larger results pass unread.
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
			violation := response.StatusCode == http.StatusUnprocessableEntity &&
				rejection.Error.Code == gatewayapi.ContentPolicyViolation
			unavailable := response.StatusCode == http.StatusServiceUnavailable &&
				rejection.Error.Code == gatewayapi.GuardrailUnavailable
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
		redirect := response.StatusCode >= http.StatusMultipleChoices && response.StatusCode < http.StatusBadRequest
		if redirect {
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
			denied := response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden
			if denied {
				response.Header.Set("X-Should-Retry", "false")
				failure.Error.Message = "The upstream service denied access. Check the Claude subscription and model access."
			}
		}
		switch response.StatusCode {
		case http.StatusTooManyRequests, http.StatusServiceUnavailable, 529:
			if seconds, err := strconv.ParseUint(retryAfter, 10, 32); err == nil {
				response.Header.Set("Retry-After", strconv.FormatUint(seconds, 10))
				break
			}
			if when, err := http.ParseTime(retryAfter); err == nil {
				response.Header.Set("Retry-After", when.UTC().Format(http.TimeFormat))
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
	return nil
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
		apiutil.WriteError(w, r, apiutil.NewError(status, code, message, nil))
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
		Error: inferenceErrorDetail{Message: message, Type: code, Code: code},
	})
}

func (s *Service) delegationCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		if r.Method == http.MethodOptions {
			w.Header().Add("Vary", "Access-Control-Request-Method, Access-Control-Request-Headers")
		}
		select {
		case s.delegation.requests <- struct{}{}:
			defer func() { <-s.delegation.requests }()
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
		allowed, err := s.db.queries.GatewayCheckDelegationOrigin(ctx, origin)
		cancel()
		if err != nil {
			s.delegationError(w, r, http.StatusServiceUnavailable, "service_unavailable", "Application registration is unavailable.")
			return
		}
		if !allowed {
			s.delegationError(w, r, http.StatusForbidden, "access_denied", "This application origin is not registered.")
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set(
			"Access-Control-Expose-Headers",
			"MCP-Session-Id, MCP-Protocol-Version, WWW-Authenticate, Retry-After, X-Request-Id, X-Should-Retry",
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
				if slices.Contains(inference.DelegatedOperations, operation) {
					methods = []string{operation.Method()}
				}
				if _, addressed := inference.ParseModelPath(string(operation)); addressed {
					methods = []string{http.MethodPost}
				}
			}
			if !slices.Contains(methods, r.Header.Get("Access-Control-Request-Method")) {
				s.delegationError(w, r, http.StatusForbidden, "access_denied", "Unsupported CORS method.")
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
