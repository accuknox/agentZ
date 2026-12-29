package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// PrepareGuardrailConnectionCredential authorizes a new connection with its credential.
func (s *Service) PrepareGuardrailConnectionCredential(w http.ResponseWriter, r *http.Request, params gatewayapi.PrepareGuardrailConnectionCredentialParams) {
	s.prepareGuardrailCredential(w, r, params.XAgentZWorkspaceID, authorization.OperationCreateGuardrailConnection, "", "")
}

// PrepareGuardrailConnectionReplacement authorizes a credential for an existing connection.
func (s *Service) PrepareGuardrailConnectionReplacement(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.PrepareGuardrailConnectionReplacementParams) {
	s.prepareGuardrailCredential(w, r, params.XAgentZWorkspaceID, authorization.OperationUpdateGuardrailConnection, name, params.IfMatch)
}

func (s *Service) prepareGuardrailCredential(w http.ResponseWriter, r *http.Request, workspaceID *string, operation authorization.Operation, name, revision string) {
	access, apiErr := s.guardrailAccess(r.Context(), workspaceID, guardrailConnections, operation)
	var req gatewayapi.PrepareGuardrailConnectionCredentialRequest
	if apiErr == nil {
		apiErr = apiutil.DecodeJSONBody(r, &req, false)
	}
	if apiErr == nil {
		apiErr = validGuardrailName(req.Name)
	}
	if apiErr == nil && name != "" && req.Name != name {
		apiErr = apiutil.BadRequest("name cannot be changed", errBadRequest)
	}
	var intent credentialIntent
	if apiErr == nil {
		intent, apiErr = s.guardrailCredentialIntent(r.Context(), access, req, revision)
	}
	var prepared gatewayapi.PreparedCredential
	if apiErr == nil {
		prepared, apiErr = s.prepareCredential(r.Context(), intent)
	}
	if apiErr != nil {
		s.rejectResource(w, r, access, req.Name, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, prepared)
}

func (s *Service) guardrailCredentialIntent(ctx context.Context, access resourceAccess, req gatewayapi.PrepareGuardrailConnectionCredentialRequest, revision string) (credentialIntent, *apiutil.APIError) {
	scope, err := access.credentialScope(custody.KindGuardrailConnection)
	if err != nil {
		return credentialIntent{}, credentialStoreError(err)
	}
	cfg := runtime.GuardrailCredentialConfiguration{
		Name:        req.Name,
		Provider:    api.GuardrailProvider(req.Provider),
		Endpoint:    ptr.Deref(req.Endpoint, ""),
		Region:      ptr.Deref(req.Region, ""),
		DisplayName: req.DisplayName,
		Description: ptr.Deref(req.Description, ""),
		New:         revision == "",
		Generation:  1,
	}
	// The cluster also refuses its own protected services.
	err = guardrails.ValidateConnection(api.GuardrailConnectionSpec{
		DisplayName: cfg.DisplayName,
		Provider:    cfg.Provider,
		Endpoint:    cfg.Endpoint,
		Region:      cfg.Region,
	}, networkpolicy.Destinations{Private: true})
	if err != nil {
		return credentialIntent{}, apiutil.BadRequest(err.Error(), err)
	}
	intent := credentialIntent{
		credentialScope: scope,
		id:              req.Id,
		actorID:         access.userID,
		purpose:         gatewaydb.CredentialPurposeCreate,
		resourceName:    req.Name,
	}
	if cfg.New {
		intent.configuration = cfg
		return intent, nil
	}
	parts := strings.Split(strings.Trim(revision, `"`), ":")
	if len(parts) != 4 || parts[1] == "" {
		return intent, configurationConflict()
	}
	if intent.resourceID, err = uuid.Parse(parts[0]); err != nil {
		return intent, configurationConflict()
	}
	intent.resourceUID, cfg.Decision = parts[1], parts[3]
	if cfg.Generation, err = strconv.ParseInt(parts[2], 10, 64); err != nil || cfg.Generation < 1 {
		return intent, configurationConflict()
	}
	current, err := s.db.queries.GatewayFindCredential(ctx, scope.named(req.Name))
	switch {
	case err == nil:
		if current.ResourceID != intent.resourceID || current.ResourceUid != intent.resourceUID {
			return intent, configurationConflict()
		}
		intent.purpose = gatewaydb.CredentialPurposeReplace
	case !errors.Is(err, pgx.ErrNoRows):
		return intent, apiutil.RequestFailed(fmt.Errorf("read active guardrail credential: %w", err))
	default:
		saved, err := s.db.queries.GatewayGuardrailConnectionIdentity(ctx, gatewaydb.GatewayGuardrailConnectionIdentityParams{
			OrganizationID: access.organizationID,
			InstallationID: access.installationID,
			WorkspaceID:    access.workspaceID,
			OwnerUid:       string(access.owner.UID),
			Name:           req.Name,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return intent, apiutil.RequestFailed(fmt.Errorf("read guardrail connection: %w", err))
		}
		same := saved.ResourceID == intent.resourceID.String() && saved.Uid == intent.resourceUID
		if saved.Outcome != "saved" || !same {
			return intent, configurationConflict()
		}
	}
	intent.configuration = cfg
	return intent, nil
}

// guardrailCredential serves one submission of the named connection, or one that
// creates a connection when name is empty.
func (s *Service) guardrailCredential(w http.ResponseWriter, r *http.Request, workspaceID *string, name string, id uuid.UUID) {
	operation := authorization.OperationCreateGuardrailConnection
	if name != "" {
		operation = authorization.OperationUpdateGuardrailConnection
	}
	access, apiErr := s.guardrailAccess(r.Context(), workspaceID, guardrailConnections, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	scope, err := access.credentialScope(custody.KindGuardrailConnection)
	if err != nil {
		apiutil.WriteError(w, r, credentialStoreError(err))
		return
	}
	op, apiErr := s.scopedCredential(r.Context(), scope, id)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	cfg, err := runtime.ParseGuardrailConfiguration(op.Configuration)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if cfg.New != (name == "") || name != "" && cfg.Name != name {
		apiutil.WriteError(w, r, credentialNotFound(id))
		return
	}
	s.serveCredential(w, r, scope, op, access.userID)
}

// SubmitGuardrailConnectionCredential saves the encrypted credential of a new connection.
func (s *Service) SubmitGuardrailConnectionCredential(w http.ResponseWriter, r *http.Request, id gatewayapi.CredentialIDPath, params gatewayapi.SubmitGuardrailConnectionCredentialParams) {
	s.guardrailCredential(w, r, params.XAgentZWorkspaceID, "", id)
}

// GetGuardrailConnectionCredential reports the progress of a new connection's credential.
func (s *Service) GetGuardrailConnectionCredential(w http.ResponseWriter, r *http.Request, id gatewayapi.CredentialIDPath, params gatewayapi.GetGuardrailConnectionCredentialParams) {
	s.guardrailCredential(w, r, params.XAgentZWorkspaceID, "", id)
}

// CancelGuardrailConnectionCredential discards a new connection with its credential.
func (s *Service) CancelGuardrailConnectionCredential(w http.ResponseWriter, r *http.Request, id gatewayapi.CredentialIDPath, params gatewayapi.CancelGuardrailConnectionCredentialParams) {
	s.guardrailCredential(w, r, params.XAgentZWorkspaceID, "", id)
}

// SubmitGuardrailConnectionReplacement saves an encrypted credential for an existing connection.
func (s *Service) SubmitGuardrailConnectionReplacement(w http.ResponseWriter, r *http.Request, name string, id gatewayapi.CredentialIDPath, params gatewayapi.SubmitGuardrailConnectionReplacementParams) {
	s.guardrailCredential(w, r, params.XAgentZWorkspaceID, name, id)
}

// GetGuardrailConnectionReplacement reports the progress of a replacement credential.
func (s *Service) GetGuardrailConnectionReplacement(w http.ResponseWriter, r *http.Request, name string, id gatewayapi.CredentialIDPath, params gatewayapi.GetGuardrailConnectionReplacementParams) {
	s.guardrailCredential(w, r, params.XAgentZWorkspaceID, name, id)
}

// CancelGuardrailConnectionReplacement discards a replacement credential that is not in use.
func (s *Service) CancelGuardrailConnectionReplacement(w http.ResponseWriter, r *http.Request, name string, id gatewayapi.CredentialIDPath, params gatewayapi.CancelGuardrailConnectionReplacementParams) {
	s.guardrailCredential(w, r, params.XAgentZWorkspaceID, name, id)
}
