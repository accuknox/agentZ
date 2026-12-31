package gateway

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	tracev1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	observerdb "github.com/accuknox/agentz/internal/observer/db"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func copilotClient(kind gatewaydb.ExternalAgentKind) bool {
	return kind == gatewaydb.ExternalAgentKindGithubCopilotCli || kind == gatewaydb.ExternalAgentKindGithubCopilotDesktop
}

// Direct exports share the inference token. Only renewal of an existing export
// grant can use CP decisions. Consent and inference still need the live worker.
func (s *Service) copilotRefreshCatalog(ctx context.Context, claims *gatewayClaims, clientID, grantID string) (gatewayapi.DelegationCatalog, *apiutil.APIError) {
	var selection gatewayapi.DelegationCatalog
	denied := apiutil.Forbidden("This grant is no longer available for delegation.", nil)
	row, err := s.db.queries.GatewayGetDelegationGrant(ctx, gatewaydb.GatewayGetDelegationGrantParams{
		ID:       grantID,
		ClientID: clientID,
		UserID:   claims.UserID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return selection, denied
	}
	if err != nil {
		return selection, apiutil.RequestFailed(err)
	}
	grant := row.DelegationGrant
	forbidden := !copilotClient(row.Kind.ExternalAgentKind) || row.WorkspaceID.String != claims.WorkspaceID ||
		row.AgentOrganizationID.String != claims.OrganizationID || !slices.Contains(grant.Scopes, "inference:use") ||
		!slices.Contains(grant.Resources, strings.TrimRight(s.cfg.ExternalJWTIssuer, "/")+"/api/inference/v1")
	if forbidden {
		return selection, denied
	}
	if err := json.Unmarshal(grant.Selection, &selection); err != nil {
		return selection, apiutil.RequestFailed(err)
	}
	access, err := delegationAccess(row, selection)
	placed := err == nil && len(access.Workspaces) == 1 && access.Workspaces[0].InstallationId != ""
	if !placed || len(selection.Mcp) != 0 {
		return selection, denied
	}
	ref := access.Workspaces[0]
	inherited, err := s.workspaceResourceSelection(ctx, ref.WorkspaceId, ref.OrganizationId)
	if err != nil {
		return selection, apiutil.RequestFailed(err)
	}
	unverified := apiutil.NewError(
		http.StatusServiceUnavailable,
		"temporarily_unavailable",
		"A selected provider could not be verified. Try again.",
		nil,
	)
	providers := make(map[gatewayapi.ResourceScope]map[string]gatewayapi.DelegationOwner)
	for _, model := range selection.Models {
		if copilotProvider(ref, inherited, model) == nil {
			return selection, denied
		}
		if providers[model.Scope] == nil {
			providers[model.Scope] = make(map[string]gatewayapi.DelegationOwner)
		}
		if previous, ok := providers[model.Scope][model.Provider]; ok && previous != *model.Owner {
			return selection, denied
		}
		providers[model.Scope][model.Provider] = *model.Owner
	}
	for scope, owners := range providers {
		params := gatewaydb.GatewayDelegationProvidersParams{
			OrganizationID: ref.OrganizationId,
			InstallationID: ref.InstallationId,
			WorkspaceID:    ref.WorkspaceId,
			OwnerUid:       ref.Uid,
			Names:          slices.Collect(maps.Keys(owners)),
		}
		if scope == gatewayapi.ResourceScopeOrganisation {
			params.WorkspaceID, params.OwnerUid = "", ref.InstallationId
		}
		rows, err := s.db.queries.GatewayDelegationProviders(ctx, params)
		if err != nil {
			return selection, apiutil.RequestFailed(err)
		}
		if len(rows) != len(owners) {
			return selection, unverified
		}
		for _, row := range rows {
			if row.Outcome == "pending" {
				return selection, unverified
			}
			owner := owners[row.Name]
			// The saved revision carries the applied generation. An edit's
			// precondition records the previous generation.
			tag, ok := configuration.ParseRevision(row.Revision)
			current := ok && tag.UID == owner.Uid && tag.Generation == owner.Generation
			if row.Outcome != "saved" || !current {
				return selection, denied
			}
		}
	}
	return selection, nil
}

// ingestCopilot accepts the documented OTLP protocol. Caller-controlled resource
// labels never establish authority. The live registration and grant own scope.
func (s *Service) ingestCopilot(w http.ResponseWriter, r *http.Request, authority gatewaydb.GatewayGetDelegationGrantRow, models []gatewayapi.DelegationModel, providers map[string]*api.InferenceProvider) {
	if r.Header.Get("Origin") != "" {
		s.delegationError(w, r, http.StatusForbidden, "access_denied", "Native telemetry requires a local client.")
		return
	}
	grant := authority.DelegationGrant
	agent := gatewaydb.ExternalAgent{
		ClientID:       grant.ClientID,
		UserID:         authority.AgentUserID.String,
		Kind:           authority.Kind.ExternalAgentKind,
		OrganizationID: authority.AgentOrganizationID.String,
		WorkspaceID:    authority.WorkspaceID.String,
	}
	if !copilotClient(agent.Kind) || agent.UserID != grant.UserID {
		s.delegationError(w, r, http.StatusForbidden, "access_denied", "A registered Copilot client is required.")
		return
	}
	if r.Header.Get("Content-Type") != "application/x-protobuf" {
		s.delegationError(w, r, http.StatusUnsupportedMediaType, "invalid_request", "Use OTLP HTTP protobuf.")
		return
	}
	// Bound both a single batch and aggregate concurrent input, as for inference.
	const limit = 32 << 20
	if r.ContentLength > limit {
		s.delegationError(w, r, http.StatusRequestEntityTooLarge, "invalid_request", "The telemetry batch exceeds the gateway limit.")
		return
	}
	if !s.delegation.bodies.TryAcquire(limit) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	defer s.delegation.bodies.Release(limit)
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.delegationError(w, r, http.StatusRequestEntityTooLarge, "invalid_request", "The telemetry batch exceeds the gateway limit.")
		return
	}
	var batch tracev1.ExportTraceServiceRequest
	if err := proto.Unmarshal(body, &batch); err != nil {
		s.delegationError(w, r, http.StatusBadRequest, "invalid_request", "Invalid OTLP trace batch.")
		return
	}
	ctx := r.Context()
	var workspace gatewaydb.Workspace
	var inherited api.SelectedOrganizationResources
	if providers == nil || len(models) == 0 {
		workspace, err = s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
			ID:             agent.WorkspaceID,
			OrganizationID: agent.OrganizationID,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		consistent := workspace.InstallationID.Valid == (workspace.WorkerUid.String != "")
		ready := !workspace.DeletedAt.Valid && workspace.State == gatewaydb.WorkspaceStateReady
		if !ready || !consistent {
			s.delegationError(w, r, http.StatusForbidden, "access_denied", "Workspace unavailable.")
			return
		}
	}
	ref := workerWorkspaceRef(workspace)
	if workspace.InstallationID.Valid {
		inherited, err = s.workspaceResourceSelection(ctx, workspace.ID, workspace.OrganizationID)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		providers = make(map[string]*api.InferenceProvider, len(models))
		for _, model := range models {
			provider := copilotProvider(ref, inherited, model)
			if provider != nil {
				providers[model.Id] = provider
			}
		}
	}
	// Model and orchestration exports do not need another resource's grants.
	// Resolve MCP authority once, only if this batch actually executes MCP.
	mcpTools := sync.OnceValues(func() (map[string]copilotMCPTool, error) {
		params := gatewaydb.GatewayListExternalAgentMCPParams{
			ClientID:       agent.ClientID,
			UserID:         agent.UserID,
			OrganizationID: pgtype.Text{String: agent.OrganizationID, Valid: true},
		}
		grants, err := s.db.queries.GatewayListExternalAgentMCP(ctx, params)
		if err != nil {
			return nil, err
		}
		tools := make(map[string]copilotMCPTool)
		for _, mcpGrant := range grants {
			var approved gatewayapi.DelegationCatalog
			if err := json.Unmarshal(mcpGrant.Selection, &approved); err != nil {
				return nil, err
			}
			approved.Models = nil
			authority.DelegationGrant = mcpGrant
			access, err := delegationAccess(authority, approved)
			if err != nil {
				continue
			}
			var resources *delegationResources
			if !workspace.InstallationID.Valid {
				resources, err = s.grantedResources(ctx, access, approved)
				if err != nil {
					continue
				}
			}
			for _, selected := range approved.Mcp {
				var connection *api.MCPConnection
				switch {
				case resources != nil:
					connection = resources.mcp[selected.Id]
				default:
					connection = copilotConnection(ref, inherited, selected)
				}
				if connection == nil {
					continue
				}
				for _, tool := range selected.Tools {
					tools[selected.Id+"_"+tool] = copilotMCPTool{id: selected.Id, connection: connection}
				}
			}
		}
		return tools, nil
	})
	var rows []observerdb.InsertNativeAppOperationParams
	var traces [][]byte
	var keys []string
	var rejected int64
	for _, resource := range batch.GetResourceSpans() {
		for _, scope := range resource.GetScopeSpans() {
			for _, span := range scope.GetSpans() {
				row, err := copilotOperation(span, agent, grant.ID, models, providers, mcpTools)
				if err != nil {
					apiutil.WriteError(w, r, apiutil.RequestFailed(err))
					return
				}
				if row == nil {
					rejected++
					continue
				}
				rows = append(rows, *row)
				traces = append(traces, row.TraceID)
				keys = append(keys, "copilot:"+agent.ClientID+":"+hex.EncodeToString(row.TraceID))
			}
		}
	}
	if len(rows) > 0 {
		tx, err := s.db.pool.Begin(r.Context())
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		defer tx.Rollback(r.Context())
		queries := observerdb.New(tx)
		// Serialize exports of the same trace so a late root repairs children
		// even when the native exporter sends them in concurrent batches.
		if err := queries.LockAppInvocationKeys(r.Context(), keys); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		queries.InsertNativeAppOperation(r.Context(), rows).QueryRow(func(_ int, _ int64, next error) {
			err = errors.Join(err, next)
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		err = queries.AssignNativeRuns(r.Context(), observerdb.AssignNativeRunsParams{
			OrganizationID: agent.OrganizationID,
			WorkspaceID:    agent.WorkspaceID,
			ClientID:       agent.ClientID,
			TraceIds:       traces,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	response := &tracev1.ExportTraceServiceResponse{}
	if rejected > 0 {
		response.PartialSuccess = &tracev1.ExportTracePartialSuccess{
			RejectedSpans: rejected,
			ErrorMessage:  "Spans must contain valid native Copilot identifiers and approved models.",
		}
	}
	data, err := proto.Marshal(response)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.Write(data)
}

func copilotProvider(ref *pb.WorkspaceRef, inherited api.SelectedOrganizationResources, model gatewayapi.DelegationModel) *api.InferenceProvider {
	meta := copilotOwner(ref, inherited, model.Scope, api.OrganizationResourceKindInferenceProvider, model.Provider, model.Owner)
	provider := &api.InferenceProvider{ObjectMeta: meta}
	id := delegationModelID(ref.WorkspaceId, delegationOwner(ref, provider), model.Model)
	if meta.UID == "" || model.WorkspaceId != ref.WorkspaceId || model.Id != id {
		return nil
	}
	return provider
}

func copilotConnection(ref *pb.WorkspaceRef, inherited api.SelectedOrganizationResources, selected gatewayapi.DelegationMCP) *api.MCPConnection {
	meta := copilotOwner(ref, inherited, selected.Scope, api.OrganizationResourceKindMCPConnection, selected.Connection, selected.Owner)
	connection := &api.MCPConnection{ObjectMeta: meta}
	id := delegationMCPID(ref.WorkspaceId, delegationOwner(ref, connection))
	if meta.UID == "" || selected.WorkspaceId != ref.WorkspaceId || selected.Id != id {
		return nil
	}
	return connection
}

// A delayed export belongs to the approved resource incarnation, even if
// another resource now has its name.
func copilotOwner(ref *pb.WorkspaceRef, inherited api.SelectedOrganizationResources, scope gatewayapi.ResourceScope, kind api.OrganizationResourceKind, name string, owner *gatewayapi.DelegationOwner) metav1.ObjectMeta {
	if owner == nil || owner.Uid == "" || owner.Generation < 1 {
		return metav1.ObjectMeta{}
	}
	id := ref.WorkspaceId
	switch scope {
	case gatewayapi.ResourceScopeWorkspace:
	case gatewayapi.ResourceScopeOrganisation:
		if !slices.Contains(inherited.Names(kind), name) {
			return metav1.ObjectMeta{}
		}
		id = ref.OrganizationId
	default:
		return metav1.ObjectMeta{}
	}
	return metav1.ObjectMeta{
		Namespace:  api.ScopeNamespace(api.ResourceScope(scope), id),
		Name:       name,
		UID:        types.UID(owner.Uid),
		Generation: owner.Generation,
	}
}

type copilotMCPTool struct {
	id         string
	connection *api.MCPConnection
}

// copilotOperation projects native fields under the registered agent's scope.
// A nil operation rejects a span without failing the rest of its batch.
func copilotOperation(span *tracepb.Span, agent gatewaydb.ExternalAgent, grantID string, models []gatewayapi.DelegationModel, providers map[string]*api.InferenceProvider, mcpTools func() (map[string]copilotMCPTool, error)) (*observerdb.InsertNativeAppOperationParams, error) {
	var zeroTrace [16]byte
	var zeroSpan [8]byte
	attrs := make(map[string]*commonpb.AnyValue, len(span.GetAttributes()))
	for _, attr := range span.GetAttributes() {
		attrs[attr.GetKey()] = attr.GetValue()
	}
	session := attrs["gen_ai.conversation.id"].GetStringValue()
	call := attrs["gen_ai.tool.call.id"].GetStringValue()
	parent := len(span.GetParentSpanId())
	validIDs := len(span.GetTraceId()) == 16 && len(span.GetSpanId()) == 8 && (parent == 0 || parent == 8)
	// OTLP IDs must contain a nonzero byte. Length alone also
	// admits invalid roots and parent links that Lens cannot join.
	validIDs = validIDs && !bytes.Equal(span.GetTraceId(), zeroTrace[:])
	validIDs = validIDs && !bytes.Equal(span.GetSpanId(), zeroSpan[:])
	validIDs = validIDs && !bytes.Equal(span.GetParentSpanId(), zeroSpan[:])
	validTime := span.GetStartTimeUnixNano() <= math.MaxInt64 && span.GetEndTimeUnixNano() <= math.MaxInt64
	validTime = validTime && span.GetEndTimeUnixNano() >= span.GetStartTimeUnixNano()
	if !validIDs || !validTime || session == "" || len(session) > 512 || len(call) > 512 {
		return nil, nil
	}
	namespace := api.ScopeNamespace(api.ResourceScopeWorkspace, agent.WorkspaceID)
	row := observerdb.InsertNativeAppOperationParams{
		OrganizationID:    agent.OrganizationID,
		WorkspaceID:       agent.WorkspaceID,
		ClientID:          agent.ClientID,
		AppName:           agent.ClientID,
		GrantID:           grantID,
		UserID:            agent.UserID,
		ResourceNamespace: namespace,
		ResourceName:      agent.ClientID,
		ResourceUid:       agent.ClientID,
		TargetID:          agent.ClientID,
		TraceID:           span.GetTraceId(),
		SpanID:            span.GetSpanId(),
		ParentSpanID:      append([]byte{}, span.GetParentSpanId()...),
		StartTime:         time.Unix(0, int64(span.GetStartTimeUnixNano())),
		EndTime:           time.Unix(0, int64(span.GetEndTimeUnixNano())),
		DurationNs:        int64(span.GetEndTimeUnixNano() - span.GetStartTimeUnixNano()),
		Name:              span.GetName(),
		OperationName:     attrs["gen_ai.operation.name"].GetStringValue(),
		StatusCode:        "OK",
		ErrorType:         attrs["error.type"].GetStringValue(),
		ErrorMessage:      span.GetStatus().GetMessage(),
		Model:             attrs["gen_ai.request.model"].GetStringValue(),
		ToolName:          attrs["gen_ai.tool.name"].GetStringValue(),
		SessionID:         session,
		AgentKind:         string(agent.Kind),
		ToolCallID:        call,
	}
	if span.GetStatus().GetCode() == tracepb.Status_STATUS_CODE_ERROR || row.ErrorType != "" {
		row.StatusCode = "ERROR"
	}
	switch row.OperationName {
	case "invoke_agent":
		row.ResourceKind, row.SpanClass = "agent", "session"
		if len(row.ParentSpanID) == 0 {
			row.ResourceKind = "turn"
			row.TurnID = hex.EncodeToString(row.SpanID)
		}
	case "plan":
		row.ResourceKind, row.SpanClass = "agent", "session"
	case "chat":
		row.ResourceKind, row.SpanClass = "inference", "llm"
		index := slices.IndexFunc(models, func(model gatewayapi.DelegationModel) bool {
			return model.Id == row.Model
		})
		if index < 0 {
			return nil, nil
		}
		model := models[index]
		provider := providers[model.Id]
		if provider == nil {
			return nil, nil
		}
		row.ResourceNamespace, row.ResourceName = provider.Namespace, provider.Name
		row.ResourceUid, row.TargetID = string(provider.UID), model.Id
		row.Model = model.Model
		usage := map[string]*pgtype.Int8{
			"gen_ai.usage.input_tokens":             &row.InputTokens,
			"gen_ai.usage.output_tokens":            &row.OutputTokens,
			"gen_ai.usage.cache_read.input_tokens":  &row.CachedInputTokens,
			"gen_ai.usage.cache_write.input_tokens": &row.CachedWriteTokens,
		}
		for name, target := range usage {
			value, ok := attrs[name].GetValue().(*commonpb.AnyValue_IntValue)
			if ok && value.IntValue >= 0 {
				*target = pgtype.Int8{Int64: value.IntValue, Valid: true}
			}
		}
	case "execute_tool":
		row.ResourceKind, row.SpanClass = "tool", "tool"
		// gen_ai.tool.name is Copilot's display alias.
		// The MCP parameters preserve the full exported identity.
		server := attrs["github.copilot.tool.parameters.mcp_server_name"].GetStringValue()
		tool := attrs["github.copilot.tool.parameters.mcp_tool_name"].GetStringValue()
		if server != "agentz" {
			break
		}
		tools, err := mcpTools()
		if err != nil {
			return nil, err
		}
		selected, approved := tools[tool]
		if !approved {
			break
		}
		row.ResourceKind = "mcp"
		row.ResourceNamespace = selected.connection.Namespace
		row.ResourceName = selected.connection.Name
		row.ResourceUid = string(selected.connection.UID)
		row.TargetID = selected.id
		row.ToolName = strings.TrimPrefix(tool, selected.id+"_")
	default:
		return nil, nil
	}
	payloads := map[string]*[]byte{
		"gen_ai.input.messages":      &row.InputMessages,
		"gen_ai.output.messages":     &row.OutputMessages,
		"gen_ai.tool.call.arguments": &row.ToolArguments,
		"gen_ai.tool.call.result":    &row.ToolResult,
	}
	for name, target := range payloads {
		*target = []byte("null")
		value := []byte(attrs[name].GetStringValue())
		if json.Valid(value) {
			*target = value
		}
	}
	row.ToolError = []byte("null")
	if row.StatusCode == "ERROR" && row.SpanClass == "tool" {
		row.ToolError, _ = json.Marshal(row.ErrorMessage)
	}
	return &row, nil
}

// ExportExternalAgentTraces applies the inference grant before accepting native telemetry.
func (s *Service) ExportExternalAgentTraces(w http.ResponseWriter, r *http.Request) {
	s.handleDelegatedRequest(w, r)
}
