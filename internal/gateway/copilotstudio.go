package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	keyfunc "github.com/MicahParks/keyfunc/v3"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/guardrails"
	observerdb "github.com/accuknox/agentz/internal/observer/db"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type copilotStudioClaims struct {
	jwt.RegisteredClaims
	TenantID      string `json:"tid"`
	ApplicationID string `json:"azp"`
	IdentityType  string `json:"idtyp"`
	Scope         string `json:"scp"`
	Version       string `json:"ver"`
}

var errCopilotStudioPolicy = errors.New("policy cannot protect Copilot Studio tool calls")

type copilotStudioPageScope struct {
	OrganizationID string `json:"organization_id"`
	WorkspaceID    string `json:"workspace_id"`
	IntegrationID  string `json:"integration_id"`
	UserID         string `json:"user_id"`
}

type copilotStudioPageCursor struct {
	Scope copilotStudioPageScope `json:"scope"`
	ID    string                 `json:"id"`
}

func (c copilotStudioPageCursor) valid() bool { return c.ID != "" }

// ListCopilotStudioIntegrations lists a bounded page of environment connections.
func (s *Service) ListCopilotStudioIntegrations(w http.ResponseWriter, r *http.Request, params gatewayapi.ListCopilotStudioIntegrationsParams) {
	access, apiErr := s.copilotStudioAdministrator(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	cursor, set, apiErr := decodeCursorPageToken[copilotStudioPageCursor](params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	pageScope := copilotStudioPageScope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		UserID:         access.userID,
	}
	if set && cursor.Scope != pageScope {
		apiutil.WriteError(w, r, invalidPageToken(errBadRequest))
		return
	}
	query := gatewaydb.GatewayListCopilotStudioIntegrationsParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		CursorSet:      set,
		CursorID:       cursor.ID,
		PageSize:       int32(limit + 1),
	}
	rows, err := s.db.queries.GatewayListCopilotStudioIntegrations(r.Context(), query)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	pageCursor := func(row gatewaydb.CopilotStudioIntegration) copilotStudioPageCursor {
		return copilotStudioPageCursor{Scope: pageScope, ID: row.ID}
	}
	items, next := cursorPage(rows, limit, s.copilotStudioIntegrationView, pageCursor)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListCopilotStudioIntegrationsResponse{
		Enabled:       s.cfg.CopilotStudioAudience != "",
		Integrations:  items,
		NextPageToken: next,
		Audience:      s.cfg.CopilotStudioAudience,
		BaseUrl:       s.cfg.CopilotStudioBaseURL,
	})
}

// GetCopilotStudioIntegration returns one workspace's environment connection.
func (s *Service) GetCopilotStudioIntegration(w http.ResponseWriter, r *http.Request, id string, _ gatewayapi.GetCopilotStudioIntegrationParams) {
	access, apiErr := s.copilotStudioAdministrator(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	row, err := s.db.queries.GatewayGetCopilotStudioIntegration(r.Context(), id)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get integration", err))
		return
	}
	if row.OrganizationID != access.organizationID || row.WorkspaceID != access.workspaceID {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("integration belongs to another workspace")))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, s.copilotStudioIntegrationView(row))
}

// ListCopilotStudioAgents pages discovered identities without loading conversation history.
func (s *Service) ListCopilotStudioAgents(w http.ResponseWriter, r *http.Request, id string, params gatewayapi.ListCopilotStudioAgentsParams) {
	access, apiErr := s.copilotStudioAccess(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	cursor, set, apiErr := decodeCursorPageToken[copilotStudioPageCursor](params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	pageScope := copilotStudioPageScope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		IntegrationID:  id,
		UserID:         access.userID,
	}
	if set && cursor.Scope != pageScope {
		apiutil.WriteError(w, r, invalidPageToken(errBadRequest))
		return
	}
	integration, err := s.db.queries.GatewayGetCopilotStudioIntegration(r.Context(), id)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get integration", err))
		return
	}
	if integration.OrganizationID != access.organizationID || integration.WorkspaceID != access.workspaceID {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("integration belongs to another workspace")))
		return
	}
	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	rows, err := s.db.queries.GatewayListCopilotStudioAgents(r.Context(), gatewaydb.GatewayListCopilotStudioAgentsParams{
		IntegrationID:  id,
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		Administer:     access.effective.CanAdminister(scope),
		UserID:         access.userID,
		CursorSet:      set,
		CursorID:       cursor.ID,
		PageSize:       int32(limit + 1),
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	summary := func(row gatewaydb.GatewayListCopilotStudioAgentsRow) gatewayapi.CopilotStudioAgentSummary {
		item := gatewayapi.CopilotStudioAgentSummary{
			ClientId:  row.ClientID,
			AgentId:   row.AgentID,
			Name:      row.Name,
			CreatedAt: row.CreatedAt.Time,
			Disabled:  row.Disabled,
		}
		if row.LastSeenAt.Valid {
			item.LastActiveAt = &row.LastSeenAt.Time
		}
		return item
	}
	pageCursor := func(row gatewaydb.GatewayListCopilotStudioAgentsRow) copilotStudioPageCursor {
		return copilotStudioPageCursor{Scope: pageScope, ID: row.AgentID}
	}
	items, next := cursorPage(rows, limit, summary, pageCursor)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListCopilotStudioAgentsResponse{
		Agents:        items,
		NextPageToken: next,
	})
}

// CreateCopilotStudioIntegration binds an authenticated Microsoft caller to one workspace.
func (s *Service) CreateCopilotStudioIntegration(w http.ResponseWriter, r *http.Request, _ gatewayapi.CreateCopilotStudioIntegrationParams) {
	s.saveCopilotStudioIntegration(w, r, uuid.NewString())
}

// UpdateCopilotStudioIntegration changes policy assignments and availability without moving its identity.
func (s *Service) UpdateCopilotStudioIntegration(w http.ResponseWriter, r *http.Request, id string, _ gatewayapi.UpdateCopilotStudioIntegrationParams) {
	s.saveCopilotStudioIntegration(w, r, id)
}

func (s *Service) copilotStudioAdministrator(ctx context.Context) (resourceAccess, *apiutil.APIError) {
	access, apiErr := s.copilotStudioAccess(ctx)
	if apiErr != nil {
		return access, apiErr
	}
	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	if !access.effective.CanAdminister(scope) {
		return access, resourceForbidden(errors.New("workspace administrator access is required"))
	}
	return access, nil
}

func (s *Service) copilotStudioAccess(ctx context.Context) (resourceAccess, *apiutil.APIError) {
	access := resourceAccess{}
	claims, apiErr := externalWorkspaceClaims(ctx)
	if apiErr != nil {
		return access, apiErr
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		return access, apiutil.RequestFailed(err)
	}
	capabilities := resourceCapabilities(effective, claims.OrganizationID, claims.WorkspaceID)
	if claims.WorkspaceID == "" || !capabilities.externalAgent.Read {
		return access, resourceForbidden(errors.New("external use permission is required"))
	}
	namespace, _, apiErr := s.resolveResourceScope(ctx, claims.OrganizationID, claims.WorkspaceID, "Copilot Studio")
	if apiErr != nil {
		return access, apiErr
	}
	return resourceAccess{
		userID:         claims.UserID,
		organizationID: claims.OrganizationID,
		workspaceID:    claims.WorkspaceID,
		namespace:      namespace,
		authorized:     true,
		effective:      effective,
	}, nil
}

func (s *Service) saveCopilotStudioIntegration(w http.ResponseWriter, r *http.Request, id string) {
	access, apiErr := s.copilotStudioAdministrator(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if s.cfg.CopilotStudioAudience == "" {
		message := "Copilot Studio is not configured on this installation."
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusServiceUnavailable, "unavailable", message, nil))
		return
	}
	var input gatewayapi.CopilotStudioIntegrationInput
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	assignment := api.GuardrailAssignment{Policies: input.Assignment.Policies}
	if assignment.Policies == nil {
		assignment.Policies = []api.ResourceReference{}
	}
	if r.Method == http.MethodPut {
		previous, getErr := s.db.queries.GatewayGetCopilotStudioIntegration(r.Context(), id)
		if getErr != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("get integration", getErr))
			return
		}
		if previous.OrganizationID != access.organizationID || previous.WorkspaceID != access.workspaceID {
			apiutil.WriteError(w, r, resourceForbidden(errors.New("integration belongs to another workspace")))
			return
		}
	}
	// An existing connection must remain revocable if its policies break.
	if input.Enabled || r.Method != http.MethodPut {
		bundle, err := guardrails.Resolve(r.Context(), s.kube.client, access.namespace, assignment)
		if err == nil {
			err = copilotStudioPolicyCompatibility(bundle)
		}
		if err != nil {
			apiutil.WriteError(w, r, apiutil.BadRequest(err.Error(), err))
			return
		}
	}
	save := gatewaydb.GatewaySaveCopilotStudioIntegrationParams{
		ID:             id,
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		UserID:         access.userID,
		Name:           input.Name,
		TenantID:       input.TenantId.String(),
		ApplicationID:  input.ApplicationId.String(),
		EnvironmentID:  input.EnvironmentId,
		Enabled:        input.Enabled,
		FailureMode:    string(input.FailureMode),
		Policies:       assignment.Policies,
	}
	row, err := s.db.queries.GatewaySaveCopilotStudioIntegration(r.Context(), save)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("save integration", err))
		return
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	apiutil.WriteJSON(w, status, s.copilotStudioIntegrationView(row))
}

func (s *Service) copilotStudioIntegrationView(row gatewaydb.CopilotStudioIntegration) gatewayapi.CopilotStudioIntegration {
	result := gatewayapi.CopilotStudioIntegration{
		Id:            row.ID,
		Name:          row.Name,
		TenantId:      uuid.MustParse(row.TenantID),
		ApplicationId: uuid.MustParse(row.ApplicationID),
		EnvironmentId: row.EnvironmentID,
		Enabled:       row.Enabled,
		FailureMode:   gatewayapi.CopilotStudioIntegrationFailureMode(row.FailureMode),
		Assignment:    gatewayapi.GuardrailAssignment{Policies: row.Policies},
		CreatedAt:     row.CreatedAt.Time,
		RuntimeError:  row.RuntimeError,
		Endpoint:      strings.TrimSuffix(s.cfg.CopilotStudioBaseURL, "/") + "/api/copilot-studio/webhooks/" + row.ID,
		Audience:      s.cfg.CopilotStudioAudience,
	}
	// Microsoft encodes the first three GUID fields in .NET's little-endian order.
	tenant := result.TenantId
	slices.Reverse(tenant[:4])
	slices.Reverse(tenant[4:6])
	slices.Reverse(tenant[6:8])
	result.FederatedCredential = gatewayapi.CopilotStudioFederatedCredential{
		Issuer: "https://login.microsoftonline.com/" + row.TenantID + "/v2.0",
		Subject: "/eid1/c/pub/t/" + base64.RawURLEncoding.EncodeToString(tenant[:]) +
			"/a/m1WPnYRZpEaQKq1Cceg--g/" + base64.RawURLEncoding.EncodeToString([]byte(result.Endpoint)),
		Audience: "api://AzureADTokenExchange",
	}
	if row.ValidatedAt.Valid {
		result.ValidatedAt = &row.ValidatedAt.Time
	}
	if row.LastSeenAt.Valid {
		result.LastSeenAt = &row.LastSeenAt.Time
	}
	return result
}

func copilotStudioPolicyCompatibility(bundle *guardrails.Bundle) error {
	for _, resolved := range bundle.Checks {
		check := resolved.Check
		if check.Phase == "output" {
			return fmt.Errorf("%w: check %q requires an output hook", errCopilotStudioPolicy, check.Name)
		}
		if check.Action == "mask" && check.Mode == "enforce" {
			return fmt.Errorf("%w: check %q masks content, but the webhook accepts only allow or block", errCopilotStudioPolicy, check.Name)
		}
		available := slices.ContainsFunc(check.Scopes, func(scope string) bool {
			return scope != "instructions"
		})
		if !available {
			return fmt.Errorf("%w: check %q requires unavailable system instructions", errCopilotStudioPolicy, check.Name)
		}
	}
	return nil
}

func (s *Service) copilotStudioWebhook(w http.ResponseWriter, r *http.Request) {
	// Reserve the remaining webhook budget for durable decision recording.
	ctx, cancel := context.WithTimeout(r.Context(), 600*time.Millisecond)
	defer cancel()
	r = r.WithContext(ctx)
	integration, err := s.db.queries.GatewayGetCopilotStudioIntegration(ctx, chi.URLParam(r, "integrationId"))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !integration.Enabled) {
		http.Error(w, "Integration unavailable", http.StatusNotFound)
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	key, ok := s.copilot.lookup(integration.TenantID)
	if !ok {
		http.Error(w, "Authentication is initializing", http.StatusServiceUnavailable)
		return
	}
	claims := copilotStudioClaims{}
	bearer := strings.Fields(r.Header.Get("Authorization"))
	if len(bearer) != 2 || !strings.EqualFold(bearer[0], "Bearer") {
		http.Error(w, "Invalid Microsoft application token", http.StatusUnauthorized)
		return
	}
	issuer := "https://login.microsoftonline.com/" + integration.TenantID + "/v2.0"
	_, err = jwt.ParseWithClaims(
		bearer[1], &claims, key.KeyfuncCtx(ctx),
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithExpirationRequired(),
		jwt.WithAudience(s.cfg.CopilotStudioAudience), jwt.WithIssuer(issuer),
	)
	authenticated := err == nil && claims.Version == "2.0" && claims.TenantID == integration.TenantID
	authenticated = authenticated && claims.ApplicationID == integration.ApplicationID &&
		claims.IdentityType == "app" && claims.Scope == ""
	if !authenticated {
		http.Error(w, "Invalid Microsoft application token", http.StatusUnauthorized)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/validate") {
		err = s.db.queries.GatewayTouchCopilotStudio(ctx, gatewaydb.GatewayTouchCopilotStudioParams{
			ID:        integration.ID,
			Validated: true,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		apiutil.WriteJSON(w, http.StatusOK, map[string]any{"isSuccessful": true, "status": "OK"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Evaluation exceeds the request limit", http.StatusRequestEntityTooLarge)
		return
	}
	var input gatewayapi.CopilotStudioEvaluationRequest
	var document any
	err = json.Unmarshal(body, &document)
	if err == nil {
		err = s.openAPI.Components.Schemas["CopilotStudioEvaluationRequest"].Value.VisitJSON(document)
	}
	if err != nil {
		if schemaError, ok := errors.AsType[*openapi3.SchemaError](err); ok {
			slog.WarnContext(
				ctx,
				"Invalid Copilot Studio webhook contract",
				"integration", integration.ID,
				"field", schemaError.JSONPointer(),
				"reason", schemaError.Reason,
			)
		}
		http.Error(w, "Evaluation does not match the Microsoft webhook contract", http.StatusBadRequest)
		return
	}
	if err = json.Unmarshal(body, &input); err != nil {
		http.Error(w, "Invalid evaluation payload", http.StatusBadRequest)
		return
	}
	if input.PlannerContext.PreviousToolOutputs == nil {
		input.PlannerContext.PreviousToolOutputs = input.PlannerContext.PreviousToolsOutputs
	}
	metadata := input.ConversationMetadata
	agent := metadata.Agent
	if agent.TenantId != integration.TenantID || agent.EnvironmentId != integration.EnvironmentID {
		http.Error(w, "Evaluation does not match the configured environment", http.StatusForbidden)
		return
	}
	name := agent.Id
	if agent.Name != nil && *agent.Name != "" {
		name = *agent.Name
	}
	registered, err := s.copilotStudioAgent(ctx, integration.ID, agent.Id, name)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "Agent is disconnected", http.StatusForbidden)
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	assignment := api.GuardrailAssignment{Policies: integration.Policies}
	if registered.Assigned {
		assignment.Policies = registered.Policies
	}
	messages := []gatewayapi.GuardrailEvaluationMessage{}
	if input.PlannerContext.ChatHistory != nil {
		history := *input.PlannerContext.ChatHistory
		timestamped := !slices.ContainsFunc(history, func(message gatewayapi.CopilotStudioChatMessage) bool {
			return message.Timestamp == nil
		})
		// Order messages by timestamp when Microsoft supplies one for every message.
		if timestamped {
			slices.SortStableFunc(history, func(a, b gatewayapi.CopilotStudioChatMessage) int {
				return a.Timestamp.Compare(*b.Timestamp)
			})
		}
		for _, message := range history {
			switch message.Role {
			case "user", "assistant":
				messages = append(messages, gatewayapi.GuardrailEvaluationMessage{
					Role:    gatewayapi.GuardrailEvaluationMessageRole(message.Role),
					Content: message.Content,
				})
			}
		}
	}
	currentMessageIncluded := false
	if len(messages) > 0 {
		last := messages[len(messages)-1]
		currentMessageIncluded = last.Role == gatewayapi.GuardrailEvaluationMessageRoleUser &&
			last.Content == input.PlannerContext.UserMessage
	}
	if !currentMessageIncluded {
		messages = append(messages, gatewayapi.GuardrailEvaluationMessage{
			Role:    gatewayapi.GuardrailEvaluationMessageRoleUser,
			Content: input.PlannerContext.UserMessage,
		})
	}
	outputs := input.PlannerContext.PreviousToolOutputs
	if outputs != nil {
		for _, output := range *outputs {
			content, marshalErr := json.Marshal(output.Outputs)
			if marshalErr != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(marshalErr))
				return
			}
			messages = append(messages, gatewayapi.GuardrailEvaluationMessage{
				Role:       gatewayapi.GuardrailEvaluationMessageRoleTool,
				Content:    string(content),
				ToolCallId: &output.ToolId,
			})
		}
	}
	namespace := api.ScopeNamespace(api.ResourceScopeWorkspace, integration.WorkspaceID)
	result, err := s.evaluateCopilotStudio(ctx, namespace, assignment, input, messages)
	decision := gatewayapi.CopilotStudioEvaluationResponse{BlockAction: result.Blocked}
	if result.Blocked {
		decision.Reason = new("The proposed tool invocation was blocked by an AgentZ guardrail policy.")
	}
	if err != nil {
		decision.BlockAction = integration.FailureMode == "closed" || errors.Is(err, errCopilotStudioPolicy)
		message := "The current policy could not be evaluated by the guardrail runtime."
		switch {
		case errors.Is(err, context.Canceled):
			message = "The webhook caller disconnected before the guardrail evaluation completed."
		case errors.Is(err, context.DeadlineExceeded):
			message = "The guardrail evaluation exceeded its time limit."
		}
		decision.Reason = &message
		action := gatewayapi.GuardrailRuntimeEvaluationActionFailOpen
		if decision.BlockAction {
			action = gatewayapi.GuardrailRuntimeEvaluationActionReject
		}
		result.Evaluations = append(result.Evaluations, gatewayapi.GuardrailRuntimeEvaluation{
			Phase:  gatewayapi.GuardrailRuntimeEvaluationPhaseRequest,
			Guard:  "copilot-studio-runtime",
			Action: action,
			Error:  &message,
		})
		slog.WarnContext(ctx, "Copilot Studio guardrail evaluation unavailable", "integration", integration.ID, "error", err)
	}
	// Evaluation deadlines and caller disconnects must not erase the decision.
	recordCtx, cancelRecording := context.WithTimeout(context.WithoutCancel(r.Context()), 200*time.Millisecond)
	defer cancelRecording()
	correlation := r.Header.Get("x-ms-correlation-id")
	err = s.storeCopilotStudioObservation(recordCtx, integration, registered.ExternalAgent, input, messages, result, decision, correlation, body)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, decision)
}

// copilotStudioAgent returns a connected agent and its guardrail assignment,
// registering the agent on its first callback.
func (s *Service) copilotStudioAgent(ctx context.Context, integrationID, agentID, name string) (gatewaydb.GatewayGetCopilotStudioAgentRow, error) {
	lookup := gatewaydb.GatewayGetCopilotStudioAgentParams{IntegrationID: integrationID, AgentID: agentID}
	agent, err := s.db.queries.GatewayGetCopilotStudioAgent(ctx, lookup)
	if !errors.Is(err, pgx.ErrNoRows) {
		return agent, err
	}
	identity := sha256.Sum256([]byte(integrationID + "\x00" + agentID))
	registration := gatewaydb.GatewayRegisterCopilotStudioAgentParams{
		IntegrationID: integrationID,
		ClientID:      "mcs-" + hex.EncodeToString(identity[:16]),
		AgentID:       agentID,
		Name:          pgtype.Text{String: name, Valid: true},
	}
	_, err = s.db.queries.GatewayRegisterCopilotStudioAgent(ctx, registration)
	if errors.Is(err, pgx.ErrNoRows) {
		// A concurrent first callback can commit after this statement's snapshot.
		_, err = s.db.queries.GatewayRegisterCopilotStudioAgent(ctx, registration)
	}
	if err != nil {
		return gatewaydb.GatewayGetCopilotStudioAgentRow{}, err
	}
	return s.db.queries.GatewayGetCopilotStudioAgent(ctx, lookup)
}

func (s *copilotKeyCache) lookup(tenant string) (keyfunc.Keyfunc, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	key, ok := s.keys[tenant]
	return key, ok
}

func (s *copilotKeyCache) ensure(ctx context.Context, tenant string) error {
	if _, ok := s.lookup(tenant); ok {
		return nil
	}
	key, err := newExternalJWTKeyfunc(ctx, "https://login.microsoftonline.com/"+tenant+"/discovery/v2.0/keys")
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.keys == nil {
		s.keys = make(map[string]keyfunc.Keyfunc)
	}
	s.keys[tenant] = key
	s.mu.Unlock()
	return nil
}

func (s *Service) evaluateCopilotStudio(ctx context.Context, namespace string, assignment api.GuardrailAssignment, input gatewayapi.CopilotStudioEvaluationRequest, conversation []gatewayapi.GuardrailEvaluationMessage) (gatewayapi.GuardrailEvaluationResult, error) {
	result := gatewayapi.GuardrailEvaluationResult{
		Evaluations: []gatewayapi.GuardrailRuntimeEvaluation{},
	}
	bundle, err := guardrails.Resolve(ctx, s.kube.client, namespace, assignment)
	if err != nil {
		return result, err
	}
	if err = copilotStudioPolicyCompatibility(bundle); err != nil {
		return result, err
	}
	result.Revision = bundle.Revision
	if bundle.Guard == nil {
		return result, nil
	}
	messages := make([]any, 0, len(conversation)+1)
	for _, message := range conversation {
		messages = append(messages, message)
	}
	args, err := json.Marshal(input.InputValues)
	if err != nil {
		return result, err
	}
	messages = append(messages, map[string]any{
		"role":    "assistant",
		"content": "",
		"tool_calls": []map[string]any{{
			"id":       "proposed-tool",
			"type":     "function",
			"function": map[string]string{"name": input.ToolDefinition.Name, "arguments": string(args)},
		}},
	})
	payload, err := json.Marshal(map[string]any{
		"model":    "guardrail-evaluation",
		"stream":   false,
		"messages": messages,
	})
	if err != nil {
		return result, err
	}
	return s.evaluateGuardrails(ctx, bundle, payload)
}

// evaluateGuardrails runs the parts of an evaluation concurrently. Results
// merge in policy order and stop at the first block, as in one sequential
// evaluation.
func (s *Service) evaluateGuardrails(ctx context.Context, bundle *guardrails.Bundle, payload []byte) (gatewayapi.GuardrailEvaluationResult, error) {
	result := gatewayapi.GuardrailEvaluationResult{
		Revision:    bundle.Revision,
		Evaluations: []gatewayapi.GuardrailRuntimeEvaluation{},
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type outcome struct {
		result gatewayapi.GuardrailEvaluationResult
		err    error
	}
	outcomes := make([]chan outcome, len(guardrailEvaluationParts(bundle.Guard)))
	for part := range outcomes {
		outcomes[part] = make(chan outcome, 1)
		go func() {
			route := guardrailEvaluationRoute(bundle.Revision, part)
			evaluated, err := s.evaluateGuardrailRoute(ctx, route, bundle.Revision, payload)
			outcomes[part] <- outcome{evaluated, err}
		}()
	}
	for _, done := range outcomes {
		evaluated := <-done
		if evaluated.err != nil {
			return result, evaluated.err
		}
		result.Evaluations = append(result.Evaluations, evaluated.result.Evaluations...)
		if evaluated.result.Blocked {
			result.Blocked = true
			break
		}
	}
	return result, nil
}

// evaluateGuardrailRoute runs one part of an evaluation through its
// AgentGateway route.
func (s *Service) evaluateGuardrailRoute(ctx context.Context, route, revision string, payload []byte) (gatewayapi.GuardrailEvaluationResult, error) {
	var result gatewayapi.GuardrailEvaluationResult
	requestURL := strings.TrimSuffix(s.cfg.DelegationGatewayURL, "/") + "/" + route + "/v1/chat/completions"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(payload))
	if err != nil {
		return result, err
	}
	request.Header.Set("Content-Type", "application/json")
	// Concurrent parts multiplex over the delegation gateway's HTTP/2 connections.
	client := http.Client{Transport: s.delegation.transport}
	response, err := client.Do(request)
	if err != nil {
		return result, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusUnprocessableEntity {
		return result, fmt.Errorf("guardrail runtime returned HTTP %d", response.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result); err != nil {
		return result, fmt.Errorf("guardrail runtime result: %w", err)
	}
	if result.Revision != revision {
		return result, errors.New("guardrail runtime has not applied the current policy revision")
	}
	for _, evaluation := range result.Evaluations {
		switch evaluation.Action {
		case gatewayapi.GuardrailRuntimeEvaluationActionReject, gatewayapi.GuardrailRuntimeEvaluationActionMask:
			result.Blocked = true
		}
	}
	if response.StatusCode == http.StatusUnprocessableEntity && !result.Blocked {
		return result, errors.New("guardrail runtime rejected evaluation without a blocking result")
	}
	return result, nil
}

func (s *Service) storeCopilotStudioObservation(ctx context.Context, integration gatewaydb.CopilotStudioIntegration, agent gatewaydb.ExternalAgent, input gatewayapi.CopilotStudioEvaluationRequest, conversation []gatewayapi.GuardrailEvaluationMessage, result gatewayapi.GuardrailEvaluationResult, decision gatewayapi.CopilotStudioEvaluationResponse, correlation string, body []byte) error {
	now := time.Now().UTC()
	metadata := input.ConversationMetadata
	turn := correlation
	// A callback identifies a proposed action, not a new user turn. Reuse the
	// originating message identity so cumulative history is inserted only once.
	if input.PlannerContext.ChatHistory != nil {
		for _, message := range slices.Backward(*input.PlannerContext.ChatHistory) {
			if message.Role != "user" || message.Content != input.PlannerContext.UserMessage {
				continue
			}
			if message.Id != "" {
				turn = "message:" + message.Id
			}
			break
		}
	}
	if metadata.PlanId != nil && *metadata.PlanId != "" {
		turn = *metadata.PlanId
	}
	if turn == "" {
		turn = uuid.NewString()
	}
	trace := sha256.Sum256([]byte(agent.ClientID + "\x00" + metadata.ConversationId + "\x00" + turn))
	root := sha256.Sum256(append(trace[:], []byte("root")...))
	event := correlation
	if event == "" && metadata.PlanStepId != nil {
		event = *metadata.PlanStepId
	}
	if event == "" {
		event = uuid.NewString()
	}
	step := sha256.Sum256(append(trace[:], []byte(event)...))
	messages, err := json.Marshal(conversation)
	if err != nil {
		return err
	}
	arguments, err := json.Marshal(input.InputValues)
	if err != nil {
		return err
	}
	appName := metadata.Agent.Id
	if metadata.Agent.Name != nil && *metadata.Agent.Name != "" {
		appName = *metadata.Agent.Name
	}
	base := observerdb.InsertNativeAppOperationParams{
		OrganizationID:    integration.OrganizationID,
		WorkspaceID:       integration.WorkspaceID,
		ClientID:          agent.ClientID,
		AppName:           appName,
		UserID:            agent.UserID,
		ResourceNamespace: api.ScopeNamespace(api.ResourceScopeWorkspace, integration.WorkspaceID),
		ResourceName:      agent.ClientID,
		ResourceUid:       agent.ClientID,
		TargetID:          agent.ClientID,
		TraceID:           trace[:16],
		SpanID:            root[:8],
		ParentSpanID:      []byte{},
		StartTime:         now,
		EndTime:           now,
		Name:              "Copilot Studio context",
		ResourceKind:      "turn",
		SpanClass:         "session",
		OperationName:     "observe_context",
		StatusCode:        "UNSET",
		SessionID:         metadata.ConversationId,
		TurnID:            turn,
		AgentKind:         string(agent.Kind),
		InputMessages:     messages,
		OutputMessages:    []byte("null"),
		ToolArguments:     []byte("null"),
		ToolResult:        []byte("null"),
		ToolError:         []byte("null"),
	}
	tool := base
	tool.ResourceKind = "tool"
	tool.ResourceName = input.ToolDefinition.Type
	// Definition IDs can be reused. Attach output only when its ID matches
	// exactly one call in this session. Delivery IDs cannot identify results.
	tool.ExternalToolID = input.ToolDefinition.Id
	tool.ResourceUid = integration.ID + ":" + input.ToolDefinition.Type
	tool.Name = input.ToolDefinition.Name
	tool.ToolName = input.ToolDefinition.Name
	tool.SpanClass = "tool"
	tool.SpanID = step[:8]
	tool.ParentSpanID = root[:8]
	tool.ToolCallID = event
	tool.InputMessages = []byte("null")
	tool.ToolArguments = arguments
	tool.OperationName = "allow_tool"
	if decision.BlockAction {
		tool.OperationName = "block_tool"
		tool.StatusCode = "ERROR"
		tool.ErrorType = "guardrail_blocked"
		tool.ErrorMessage = "Blocked before tool execution."
	}
	rows := []observerdb.InsertNativeAppOperationParams{base, tool}
	outputs := input.PlannerContext.PreviousToolOutputs
	var results []observerdb.UpdateCopilotStudioToolResultParams
	if outputs != nil {
		results = make([]observerdb.UpdateCopilotStudioToolResultParams, 0, len(*outputs))
		for _, output := range *outputs {
			content, err := json.Marshal(output.Outputs)
			if err != nil {
				return err
			}
			update := observerdb.UpdateCopilotStudioToolResultParams{
				OrganizationID: integration.OrganizationID,
				WorkspaceID:    integration.WorkspaceID,
				ClientID:       agent.ClientID,
				UserID:         agent.UserID,
				SessionID:      metadata.ConversationId,
				ToolID:         output.ToolId,
				ToolResult:     content,
			}
			if output.Timestamp != nil {
				update.CompletedAt = pgtype.Timestamptz{Time: *output.Timestamp, Valid: true}
			}
			results = append(results, update)
		}
	}
	tx, err := s.db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := observerdb.New(tx)
	q.InsertNativeAppOperation(ctx, rows).QueryRow(func(_ int, _ int64, next error) {
		err = errors.Join(err, next)
	})
	if err != nil {
		return err
	}
	if len(results) > 0 {
		q.UpdateCopilotStudioToolResult(ctx, results).Exec(func(_ int, next error) {
			err = errors.Join(err, next)
		})
		if err != nil {
			return err
		}
	}

	err = q.AssignNativeRuns(ctx, observerdb.AssignNativeRunsParams{
		OrganizationID: integration.OrganizationID,
		WorkspaceID:    integration.WorkspaceID,
		ClientID:       agent.ClientID,
		TraceIds:       [][]byte{trace[:16]},
	})
	if err != nil {
		return err
	}
	for index, check := range result.Evaluations {
		evidence, marshalErr := json.Marshal(check)
		if marshalErr != nil {
			return marshalErr
		}
		_, err = q.InsertGuardrailEvent(ctx, observerdb.InsertGuardrailEventParams{
			ID:             fmt.Sprintf("%x:%x:%d", trace[:16], step[:8], index),
			OrganizationID: integration.OrganizationID,
			WorkspaceID:    integration.WorkspaceID,
			OccurredAt:     now,
			ExpiresAt:      now.Add(30 * 24 * time.Hour),
			ClientID:       agent.ClientID,
			SessionID:      metadata.ConversationId,
			TraceID:        trace[:16],
			SpanID:         step[:8],
			Revision:       result.Revision,
			Phase:          string(check.Phase),
			Action:         string(check.Action),
			Evaluation:     evidence,
		})
		if err != nil {
			return err
		}
	}
	if len(result.Evaluations) > 0 {
		err = q.InsertGuardrailRequest(ctx, observerdb.InsertGuardrailRequestParams{
			TraceID:   trace[:16],
			SpanID:    step[:8],
			ExpiresAt: now.Add(30 * 24 * time.Hour),
			Body:      body,
		})
		if err != nil {
			return err
		}
	}
	err = gatewaydb.New(tx).GatewayTouchCopilotStudio(ctx, gatewaydb.GatewayTouchCopilotStudioParams{
		ID:      integration.ID,
		AgentID: metadata.Agent.Id,
	})
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
