package gateway

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	internalmcp "github.com/accuknox/agentz/internal/mcp"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	mcpconnwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/mcpconn"
)

var (
	errMCPEncryptionRequired = apiutil.NewError(http.StatusConflict, "encryption_required",
		"This connection belongs to your own cluster. Encrypt its credential before you submit it",
		errors.New("plaintext MCP credential submitted for a customer cluster"))
	errMCPHosted = apiutil.Conflict("Hosted connections do not use encrypted submissions",
		errors.New("encrypted MCP credential submitted for Hosted"))
)

func (a resourceAccess) credentialScope(kind custody.Kind) (credentialScope, error) {
	id, err := uuid.Parse(a.installationID)
	if err != nil {
		return credentialScope{}, fmt.Errorf("parse installation ID: %w", err)
	}
	return credentialScope{
		installationID: id,
		organizationID: a.organizationID,
		workspaceID:    a.workspaceID,
		kind:           kind,
	}, nil
}

func (s *Service) mcpCredentials(ctx context.Context, a resourceAccess) ([]gatewaydb.GatewayListCredentialsRow, error) {
	scope, err := a.credentialScope(custody.KindMCPConnection)
	if err != nil {
		return nil, err
	}
	return s.listCredentials(ctx, scope, false)
}

func mcpCredentialView(row gatewaydb.GatewayListCredentialsRow) gatewayapi.Credential {
	view := listedCredentialView(row)
	if row.State == gatewaydb.CredentialStateRemoving {
		view.Message = "Removing. This finishes once the cluster confirms that no sandbox uses the connection."
	}
	return view
}

// pendingMCPSummary describes a connection the cluster is still creating or
// removing.
func pendingMCPSummary(a resourceAccess, row gatewaydb.GatewayListCredentialsRow, actors map[string]gatewayapi.ResourceActor) (gatewayapi.MCPConnectionSummary, error) {
	cfg, err := internalmcp.ParseConfiguration(row.Configuration)
	if err != nil {
		return gatewayapi.MCPConnectionSummary{}, err
	}
	credential := mcpCredentialView(row)
	mode := "Bearer"
	if cfg.OAuth != nil {
		mode = "OAuth"
	}
	return gatewayapi.MCPConnectionSummary{
		Scope:          resourceScope(a.workspaceID),
		Name:           cfg.Name,
		AuthMode:       mode,
		EndpointUrl:    cfg.URL,
		CreatedAt:      row.ResourceCreatedAt,
		Status:         gatewayapi.MCPConnectionLifecycleAccepted,
		Reason:         gatewayapi.MCPConnectionReasonCredentialPending,
		Message:        credential.Message,
		Credential:     &credential,
		CreatedBy:      actors[row.CreatedBy],
		LastModifiedBy: actors[row.ActorID],
	}, nil
}

// PrepareMCPConnectionCredential handles POST /api/mcp-connection/credential.
func (s *Service) PrepareMCPConnectionCredential(w http.ResponseWriter, r *http.Request, params gatewayapi.PrepareMCPConnectionCredentialParams) {
	var req gatewayapi.PrepareMCPConnectionCredentialRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	name := strings.TrimSpace(req.Name)
	a, apiErr := s.mcpAccess(r.Context(), ptr.Deref(params.XAgentZWorkspaceID, ""), "", authorization.OperationCreateMCPConnection)
	if apiErr == nil && a.installationID == "" {
		apiErr = errMCPHosted
	}
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	cfg := internalmcp.Configuration{
		Name:               name,
		URL:                strings.TrimSpace(req.Endpoint.Url),
		Headers:            req.Endpoint.Headers,
		Timeout:            strings.TrimSpace(ptr.Deref(req.Endpoint.Timeout, "")),
		InsecureSkipVerify: req.Endpoint.InsecureSkipVerify,
		Location:           authLocationFromRequest(req.Auth.Location),
	}
	fields := validateMCPConnectionName(name, "name")
	spec, err := cfg.Spec()
	if err != nil {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "endpoint.timeout",
			Message: "must be a valid duration",
		})
	}
	// The browser compares the address the cluster will store.
	mcpconnwebhook.ApplyDefaults(&spec)
	cfg.URL = spec.Endpoint.URL
	if len(fields) > 0 {
		s.rejectResource(w, r, a, name, invalidRequest(fields...))
		return
	}
	prepared, apiErr := s.prepareMCPConnection(r.Context(), a, cfg, req.Id)
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, prepared)
}

func (s *Service) prepareMCPConnection(ctx context.Context, a resourceAccess, cfg internalmcp.Configuration, id uuid.UUID) (gatewayapi.PreparedCredential, *apiutil.APIError) {
	var zero gatewayapi.PreparedCredential
	scope, err := a.credentialScope(custody.KindMCPConnection)
	if err != nil {
		return zero, apiutil.RequestFailed(err)
	}
	// Sorted keys, because a retry must produce the same bytes.
	public, err := json.Marshal(cfg)
	if err != nil {
		return zero, apiutil.RequestFailed(err)
	}
	intent := credentialIntent{
		credentialScope: scope,
		id:              id,
		actorID:         a.userID,
		purpose:         gatewaydb.CredentialPurposeCreate,
		resourceName:    cfg.Name,
		configuration:   jsontext.Value(public),
	}
	_, err = s.db.queries.GatewayGetCredential(ctx, id)
	started := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return zero, apiutil.RequestFailed(err)
	}
	if !started {
		// An abandoned form still holds the name.
		if err := s.discardUnsubmitted(ctx, intent); err != nil {
			return zero, credentialStoreError(err)
		}
	}
	row, _, apiErr := s.reserveConfiguration(ctx, a, mcpKind, cfg.Name, "create", id, "", &pb.MCPConnectionWrite{SpecJson: public})
	if apiErr != nil {
		return zero, apiErr
	}
	intent.resourceID, err = uuid.Parse(row.ResourceID)
	if err != nil {
		return zero, apiutil.RequestFailed(err)
	}
	prepared, apiErr := s.prepareCredential(ctx, intent)
	if apiErr == nil {
		return prepared, nil
	}
	if _, err := s.db.queries.GatewayGetCredential(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		// Nothing will settle this reservation, so release the name now.
		if closed := s.completeConfiguration(ctx, row, "rejected", ""); closed != nil {
			return zero, closed
		}
	}
	return zero, apiErr
}

// PrepareMCPConnectionReplacement handles POST /api/mcp-connection/{name}/credential.
func (s *Service) PrepareMCPConnectionReplacement(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, params gatewayapi.PrepareMCPConnectionReplacementParams) {
	var req gatewayapi.PrepareMCPConnectionReplacementRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	a, apiErr := s.mcpAccess(
		r.Context(), ptr.Deref(params.XAgentZWorkspaceID, ""), name,
		authorization.OperationReauthenticateMCPConnection,
	)
	if apiErr == nil && a.installationID == "" {
		apiErr = errMCPHosted
	}
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	scope, err := a.credentialScope(custody.KindMCPConnection)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	prepared, apiErr := s.prepareCredential(r.Context(), credentialIntent{
		credentialScope:  scope,
		id:               req.Id,
		actorID:          a.userID,
		purpose:          gatewaydb.CredentialPurposeReplace,
		resourceName:     name,
		expectedRevision: &req.ExpectedRevision,
	})
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, prepared)
}

// GetMCPConnectionCredential handles GET /api/mcp-connection/credential/{credentialId}.
func (s *Service) GetMCPConnectionCredential(w http.ResponseWriter, r *http.Request, id gatewayapi.CredentialIDPath, params gatewayapi.GetMCPConnectionCredentialParams) {
	s.respondMCPCredential(w, r, params.XAgentZWorkspaceID, "", id, s.credentialStatus)
}

// GetMCPConnectionReplacement handles GET /api/mcp-connection/{name}/credential/{credentialId}.
func (s *Service) GetMCPConnectionReplacement(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, id gatewayapi.CredentialIDPath, params gatewayapi.GetMCPConnectionReplacementParams) {
	s.respondMCPCredential(w, r, params.XAgentZWorkspaceID, name, id, s.credentialStatus)
}

// SubmitMCPConnectionCredential handles PUT /api/mcp-connection/credential/{credentialId}.
func (s *Service) SubmitMCPConnectionCredential(w http.ResponseWriter, r *http.Request, id gatewayapi.CredentialIDPath, params gatewayapi.SubmitMCPConnectionCredentialParams) {
	s.submitMCPCredential(w, r, params.XAgentZWorkspaceID, "", id)
}

// SubmitMCPConnectionReplacement handles PUT /api/mcp-connection/{name}/credential/{credentialId}.
func (s *Service) SubmitMCPConnectionReplacement(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, id gatewayapi.CredentialIDPath, params gatewayapi.SubmitMCPConnectionReplacementParams) {
	s.submitMCPCredential(w, r, params.XAgentZWorkspaceID, name, id)
}

// CancelMCPConnectionCredential handles POST /api/mcp-connection/credential/{credentialId}/cancel.
func (s *Service) CancelMCPConnectionCredential(w http.ResponseWriter, r *http.Request, id gatewayapi.CredentialIDPath, params gatewayapi.CancelMCPConnectionCredentialParams) {
	s.cancelMCPCredential(w, r, params.XAgentZWorkspaceID, "", id)
}

// CancelMCPConnectionReplacement handles POST /api/mcp-connection/{name}/credential/{credentialId}/cancel.
func (s *Service) CancelMCPConnectionReplacement(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, id gatewayapi.CredentialIDPath, params gatewayapi.CancelMCPConnectionReplacementParams) {
	s.cancelMCPCredential(w, r, params.XAgentZWorkspaceID, name, id)
}

func (s *Service) submitMCPCredential(w http.ResponseWriter, r *http.Request, workspaceID *string, name string, id uuid.UUID) {
	r.Body = http.MaxBytesReader(w, r.Body, custody.MaxEnvelope+1<<10)
	var req gatewayapi.SubmitCredentialRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.respondMCPCredential(w, r, workspaceID, name, id, func(ctx context.Context, scope credentialScope, id uuid.UUID) (gatewayapi.Credential, *apiutil.APIError) {
		claims, apiErr := externalWorkspaceClaims(ctx)
		if apiErr != nil {
			return gatewayapi.Credential{}, apiErr
		}
		return s.submitCredential(ctx, scope, id, claims.UserID, req.Envelope)
	})
}

func (s *Service) cancelMCPCredential(w http.ResponseWriter, r *http.Request, workspaceID *string, name string, id uuid.UUID) {
	s.respondMCPCredential(w, r, workspaceID, name, id, func(ctx context.Context, scope credentialScope, id uuid.UUID) (gatewayapi.Credential, *apiutil.APIError) {
		claims, apiErr := externalWorkspaceClaims(ctx)
		if apiErr != nil {
			return gatewayapi.Credential{}, apiErr
		}
		op, err := s.db.queries.GatewayGetCredential(ctx, id)
		if err != nil {
			return gatewayapi.Credential{}, apiutil.RequestFailed(err)
		}
		if op.ActorID != claims.UserID {
			op.ActorID = claims.UserID
			allowed, err := s.mcpCredentialAuthorized(ctx, op)
			if err != nil {
				return gatewayapi.Credential{}, apiutil.RequestFailed(err)
			}
			if !allowed {
				return gatewayapi.Credential{}, resourceForbidden(errors.New("credential belongs to another user"))
			}
		}
		return s.cancelCredential(ctx, scope, id)
	})
}

// respondMCPCredential serves one credential of the selected scope. An empty
// name addresses the first credential of a new connection.
func (s *Service) respondMCPCredential(w http.ResponseWriter, r *http.Request, workspaceID *string, name string, id uuid.UUID, act func(context.Context, credentialScope, uuid.UUID) (gatewayapi.Credential, *apiutil.APIError)) {
	operation := authorization.OperationCreateMCPConnection
	if name != "" {
		operation = authorization.OperationReauthenticateMCPConnection
	}
	a, apiErr := s.mcpAccess(r.Context(), ptr.Deref(workspaceID, ""), name, operation)
	if apiErr == nil && a.installationID == "" {
		apiErr = errMCPHosted
	}
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	scope, err := a.credentialScope(custody.KindMCPConnection)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	op, err := s.db.queries.GatewayGetCredential(r.Context(), id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	addressed := op.Purpose == gatewaydb.CredentialPurposeCreate && name == "" ||
		op.Purpose == gatewaydb.CredentialPurposeReplace && op.ResourceName == name
	if err != nil || !scope.holds(op) || !addressed {
		apiutil.WriteError(w, r, credentialNotFound(id))
		return
	}
	credential, apiErr := act(r.Context(), scope, id)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	code := http.StatusOK
	if r.Method != http.MethodGet {
		code = http.StatusAccepted
	}
	apiutil.WriteJSON(w, code, credential)
}

// mcpCredentialAuthorized checks the author again, since a value can wait for
// its cluster long after they lost access.
func (s *Service) mcpCredentialAuthorized(ctx context.Context, op gatewaydb.CredentialOperation) (bool, error) {
	if op.WorkspaceID.Valid {
		workspace, err := s.credentialWorkspace(ctx, op)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if workspace.DeletedAt.Valid || workspace.InstallationID.Bytes != op.InstallationID {
			return false, nil
		}
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         op.ActorID,
		OrganizationID: op.OrganizationID,
	})
	if err != nil {
		return false, err
	}
	scope := authorization.Scope{
		OrganizationID: op.OrganizationID,
		WorkspaceID:    op.WorkspaceID.String,
	}
	mayCreate := effective.Allows(scope, authorization.OperationCreateMCPConnection)
	if op.Purpose == gatewaydb.CredentialPurposeCreate {
		return mayCreate, nil
	}
	if effective.Allows(scope, authorization.OperationReauthenticateMCPConnection) {
		return true, nil
	}
	if !mayCreate {
		return false, nil
	}
	rows, err := s.mcpCredentials(ctx, mcpOperationAccess(op))
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.ResourceID == op.ResourceID {
			return row.CreatedBy == op.ActorID, nil
		}
	}
	return false, nil
}

func mcpOperationAccess(op gatewaydb.CredentialOperation) resourceAccess {
	operation := authorization.OperationReauthenticateMCPConnection
	if op.Purpose == gatewaydb.CredentialPurposeCreate {
		operation = authorization.OperationCreateMCPConnection
	}
	return resourceAccess{
		installationID: op.InstallationID.String(),
		organizationID: op.OrganizationID,
		workspaceID:    op.WorkspaceID.String,
		userID:         op.ActorID,
		operation:      operation,
		eventTarget:    gatewaydb.EventTrailTargetMcpConnection,
	}
}

// reserveMCPConnection stages op's connection in the cluster under the
// configuration change that shares op's ID.
func (s *Service) reserveMCPConnection(ctx context.Context, op gatewaydb.CredentialOperation) (string, error) {
	row, err := s.db.queries.ConfigurationAttempt(ctx, op.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errCredentialOwnerGone
	}
	if err != nil {
		return "", fmt.Errorf("read MCP reservation: %w", err)
	}
	if row.Outcome != "pending" {
		return "", errCredentialOwnerGone
	}
	if row.Uid != "" {
		return row.Uid, nil
	}
	cfg, err := internalmcp.ParseConfiguration(op.Configuration)
	if err != nil {
		return "", err
	}
	spec, err := cfg.Spec()
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	a := mcpOperationAccess(op)
	a.owner = metav1.OwnerReference{UID: types.UID(row.OwnerUid)}
	target, err := s.mcpTarget(a)
	if err != nil {
		return "", err
	}
	staged, err := target.stage(ctx, &pb.MCPConnectionWrite{Change: configurationChange(a, row), SpecJson: data})
	return s.recordStage(ctx, row, staged, err)
}

// settledMCPCredential records what the credential's decision means for the
// connection, in the same transaction.
func (s *Service) settledMCPCredential(ctx context.Context, tx pgx.Tx, op gatewaydb.CredentialOperation, active bool) error {
	q := gatewaydb.New(tx)
	if op.Purpose == gatewaydb.CredentialPurposeCreate {
		row, err := q.ConfigurationAttempt(ctx, op.ID)
		if err != nil {
			return fmt.Errorf("read MCP reservation: %w", err)
		}
		if row.Outcome == "pending" {
			outcome := gatewaydb.CompleteConfigurationParams{
				OperationID: op.ID,
				Uid:         row.Uid,
				Outcome:     "rejected",
			}
			if active {
				outcome.Outcome = "saved"
				outcome.Revision = mcpIdentity(row.ResourceID, row.Uid)
				outcome.State = string(gatewayapi.MCPConnectionLifecycleAccepted)
			}
			if _, err := q.CompleteConfiguration(ctx, outcome); err != nil {
				return fmt.Errorf("complete MCP reservation: %w", err)
			}
		}
	}
	if !active {
		return nil
	}
	a := mcpOperationAccess(op)
	action := "create"
	if op.Purpose == gatewaydb.CredentialPurposeReplace {
		action = "reauthenticate"
	}
	event, err := resourceEvent(a, a.eventTarget, op.ResourceName, op.ResourceID.String(), action, gatewaydb.EventTrailResultSucceeded)
	if err != nil {
		return err
	}
	if _, err := q.GatewayCreateEventTrailEvent(ctx, event); err != nil {
		return fmt.Errorf("record MCP credential: %w", err)
	}
	return nil
}

func (s *Service) credentialUnresolved(ctx context.Context, id uuid.UUID) (bool, error) {
	op, err := s.db.queries.GatewayGetCredential(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read credential: %w", err)
	}
	switch op.State {
	case gatewaydb.CredentialStateReserved, gatewaydb.CredentialStateQueued,
		gatewaydb.CredentialStateAccepted, gatewaydb.CredentialStateClosing:
		return true, nil
	}
	return false, nil
}

// withdrawMCPCredential stops the use of a connection's credentials and has the
// cluster remove both, now or once it reconnects. It reports whether that is
// still under way.
func (s *Service) withdrawMCPCredential(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) (bool, error) {
	resourceID, err := uuid.Parse(row.ResourceID)
	if err != nil {
		return false, fmt.Errorf("parse MCP resource ID: %w", err)
	}
	scope, err := a.credentialScope(custody.KindMCPConnection)
	if err != nil {
		return false, err
	}
	if err := s.withdrawCredentials(ctx, scope, row.Name, row.Uid, resourceID); err != nil {
		return false, err
	}
	return s.db.queries.GatewayMCPRemovalPending(ctx, gatewaydb.GatewayMCPRemovalPendingParams{
		OrganizationID: scope.organizationID,
		InstallationID: scope.installationID,
		WorkspaceID:    scope.workspaceID,
		ResourceID:     resourceID,
		ResourceUid:    row.Uid,
		ResourceName:   row.Name,
	})
}
