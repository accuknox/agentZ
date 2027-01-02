package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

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
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (s *Service) providerCredentialAccess(ctx context.Context, workspace *string, name string) (resourceAccess, credentialScope, *apiutil.APIError) {
	op := authorization.OperationCreateInferenceProvider
	if name != "" {
		op = authorization.OperationUpdateInferenceProvider
	}
	a, e := s.inferenceAccess(ctx, ptr.Deref(workspace, ""), name, op)
	if e != nil {
		return a, credentialScope{}, e
	}
	scope, err := a.credentialScope(custody.KindInferenceProvider)
	if err != nil {
		return a, scope, credentialStoreError(err)
	}
	return a, scope, nil
}

func (s *Service) prepareProvider(w http.ResponseWriter, r *http.Request, workspace *string, name string) {
	ctx := r.Context()
	a, scope, e := s.providerCredentialAccess(ctx, workspace, name)
	if e != nil {
		apiutil.WriteError(w, r, e)
		return
	}
	var req gatewayapi.PrepareInferenceProviderCredentialRequest
	if e := apiutil.DecodeJSONBody(r, &req, false); e != nil {
		apiutil.WriteError(w, r, e)
		return
	}
	revision := ptr.Deref(req.ResourceVersion, "")
	creating := name == ""
	if creating != (revision == "") {
		apiutil.WriteError(w, r, configurationConflict())
		return
	}
	input, err := providerInputFromWrite(req.Provider)
	if err != nil {
		writeProviderInputError(w, r, err)
		return
	}
	action := "edit"
	if creating {
		action = "create"
		name = inferenceName("ip-", req.Id)
	}
	spec := providerFromInput(a.namespace, name, input).Spec
	cfg := inference.Compatible(spec)
	unsealed := input.Credentials != (inference.CredentialValues{}) || spec.Kind.IsSubscription()
	if unsealed || cfg != nil && cfg.AuthMode == api.CompatibleProviderAuthModeNone {
		apiutil.WriteError(w, r, apiutil.BadRequest("Prepare only public settings for a provider requiring credentials", errBadRequest))
		return
	}
	if issues := inference.ValidateProviderOnTarget(spec, a.destinations()); len(issues) != 0 {
		writeInferenceIssues(w, r, issues)
		return
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(raw) > 190<<10 {
		apiutil.WriteError(w, r, apiutil.BadRequest("The provider configuration is too large", errBadRequest))
		return
	}
	intent := credentialIntent{
		credentialScope: scope,
		id:              req.Id,
		actorID:         a.userID,
		resourceName:    name,
		purpose:         gatewaydb.CredentialPurposeCreate,
	}
	switch {
	case creating:
		_, e = s.readyCluster(ctx, a)
	default:
		e = s.providerEditIntent(ctx, a, &intent, revision)
	}
	if e != nil {
		apiutil.WriteError(w, r, e)
		return
	}
	row, _, e := s.reserveConfiguration(ctx, a, "InferenceProvider", name, action, req.Id, revision, &pb.InferenceWrite{
		Kind:             inferenceProvider,
		SpecJson:         raw,
		CredentialDigest: "sealed",
	})
	if e != nil {
		apiutil.WriteError(w, r, e)
		return
	}
	id, err := uuid.Parse(row.ResourceID)
	moved := intent.resourceUID != "" && (intent.resourceUID != row.Uid || intent.resourceID != id)
	if err != nil || id == uuid.Nil || moved {
		s.completeConfiguration(ctx, row, "rejected", "")
		apiutil.WriteError(w, r, configurationConflict())
		return
	}
	intent.resourceID, intent.resourceUID = id, row.Uid
	generation := row.Generation
	if creating {
		generation = 1
	}
	intent.configuration = runtime.ProviderConfiguration{
		Name:        name,
		Generation:  generation,
		Predecessor: row.Predecessor,
		Digest:      row.Digest,
		Spec:        raw,
	}
	prepared, e := s.prepareCredential(ctx, intent)
	if e != nil {
		if _, err := s.db.queries.GatewayGetCredential(ctx, req.Id); errors.Is(err, pgx.ErrNoRows) {
			s.completeConfiguration(ctx, row, "rejected", "")
		}
		apiutil.WriteError(w, r, e)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, prepared)
}

// providerEditIntent has an edit replace the provider's active credential. A
// provider without one must still have revision.
func (s *Service) providerEditIntent(ctx context.Context, a resourceAccess, intent *credentialIntent, revision string) *apiutil.APIError {
	current, err := s.db.queries.GatewayFindCredential(ctx, intent.named(intent.resourceName))
	switch {
	case err == nil && current.State == gatewaydb.CredentialStateActive:
		intent.purpose = gatewaydb.CredentialPurposeReplace
		intent.resourceID, intent.resourceUID = current.ResourceID, current.ResourceUid
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return apiutil.RequestFailed(err)
	default:
		existing, _, e := s.providerAndUsage(ctx, a, intent.resourceName)
		if e != nil {
			return e
		}
		if existing.Spec.CredentialRevision != "" || configuration.Revision(existing) != revision {
			return configurationConflict()
		}
	}
	err = s.discardUnsubmittedEdit(ctx, a, intent.resourceName, intent.id, revision)
	if err != nil {
		return credentialStoreError(err)
	}
	return nil
}

// discardUnsubmittedEdit lets a person start over after leaving a form. An edit
// of another revision keeps its reservation, so an outdated form cannot end it.
func (s *Service) discardUnsubmittedEdit(ctx context.Context, a resourceAccess, name string, id uuid.UUID, revision string) error {
	if a.installationID == "" || revision == "" || id == uuid.Nil {
		return nil
	}
	row, err := s.db.queries.UnsubmittedProviderEdit(ctx, gatewaydb.UnsubmittedProviderEditParams{
		OrganizationID: a.organizationID,
		InstallationID: a.installationID,
		WorkspaceID:    a.workspaceID,
		Name:           name,
		RequestID:      id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read unsubmitted credential: %w", err)
	}
	if changeTag(row.ConfigurationChange) != revision {
		return nil
	}
	// No value was sent. Closing it in the cluster would change the revision.
	return s.settleClosed(ctx, row.CredentialOperation, nil)
}

func (s *Service) providerCredential(w http.ResponseWriter, r *http.Request, workspace *string, name string, id uuid.UUID) {
	ctx := r.Context()
	a, scope, e := s.providerCredentialAccess(ctx, workspace, name)
	if e != nil {
		apiutil.WriteError(w, r, e)
		return
	}
	op, e := s.scopedCredential(ctx, scope, id)
	// Permission to create providers covers only a person's own new provider.
	covered := name != "" || op.ActorID == a.userID || a.allows(authorization.OperationUpdateInferenceProvider)
	if e == nil && !covered {
		e = credentialNotFound(id)
	}
	if e != nil {
		apiutil.WriteError(w, r, e)
		return
	}
	row, err := s.db.queries.ConfigurationAttempt(ctx, id)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	// A new provider can be live before its first credential settles.
	if name == "" && row.Action != "create" || name != "" && op.ResourceName != name {
		apiutil.WriteError(w, r, credentialNotFound(id))
		return
	}
	s.serveCredential(w, r, scope, op, a.userID)
}

func providerOperationAccess(row gatewaydb.ConfigurationChange) resourceAccess {
	a := configurationRepairAccess(row)
	a.eventTarget = gatewaydb.EventTrailTargetInferenceProvider
	return a
}

func (s *Service) reserveProvider(ctx context.Context, op gatewaydb.CredentialOperation) (string, error) {
	row, err := s.db.queries.ConfigurationAttempt(ctx, op.ID)
	if err != nil {
		return "", err
	}
	if row.Outcome != "pending" || row.ResourceID != op.ResourceID.String() {
		return "", errCredentialOwnerGone
	}
	if row.Uid != "" {
		return row.Uid, nil
	}
	var cfg runtime.ProviderConfiguration
	if err = json.Unmarshal(op.Configuration, &cfg); err != nil {
		return "", err
	}
	a := providerOperationAccess(row)
	t, err := s.inferenceRuntime(a, nil)
	if err != nil {
		return "", err
	}
	stage, err := t.Stage(ctx, &pb.InferenceWrite{
		Change:   configurationChange(a, row),
		Kind:     inferenceProvider,
		SpecJson: cfg.Spec,
	})
	if err == nil && stage.Generation != cfg.Generation {
		return "", errors.New("the cluster staged a different provider")
	}
	return s.recordStage(ctx, row, stage, err)
}

func (s *Service) providerCredentialAuthorized(ctx context.Context, op gatewaydb.CredentialOperation) (bool, error) {
	row, err := s.db.queries.ConfigurationAttempt(ctx, op.ID)
	if err != nil {
		return false, err
	}
	same := row.ResourceID == op.ResourceID.String() && row.ActorID == op.ActorID && row.Uid == op.ResourceUid
	if row.Outcome != "pending" || !same {
		return false, nil
	}
	a := providerOperationAccess(row)
	if op.WorkspaceID.Valid {
		a.installationID = ""
		a.owner.UID = ""
		if _, e := s.configurationPlacement(ctx, &a); e != nil {
			if e.Status >= 500 {
				return false, e
			}
			return false, nil
		}
		if a.installationID != op.InstallationID.String() || string(a.owner.UID) != row.OwnerUid {
			return false, nil
		}
	}
	author, live, err := s.credentialAuthor(ctx, op)
	if err != nil || !live {
		return false, err
	}
	create := author.allows(authorization.OperationCreateInferenceProvider)
	if row.Action == "create" {
		return create, nil
	}
	if author.allows(authorization.OperationUpdateInferenceProvider) {
		return true, nil
	}
	if !create {
		return false, nil
	}
	if e := s.requireInferenceCreator(ctx, a, row.Name); e != nil {
		if e.Status >= 500 {
			return false, e
		}
		return false, nil
	}
	return true, nil
}

func (s *Service) settledProviderCredential(ctx context.Context, tx pgx.Tx, op gatewaydb.CredentialOperation, active bool) error {
	q := gatewaydb.New(tx)
	row, err := q.ConfigurationAttempt(ctx, op.ID)
	if err != nil {
		return err
	}
	if row.Outcome != "pending" {
		return nil
	}
	if !active {
		_, err = q.CompleteConfiguration(ctx, gatewaydb.CompleteConfigurationParams{
			OperationID: op.ID,
			Uid:         row.Uid,
			Outcome:     "rejected",
		})
		return err
	}
	if row.ResourceID != op.ResourceID.String() || row.Uid != op.ResourceUid {
		return errors.New("credential belongs to a different provider")
	}
	a := providerOperationAccess(row)
	action := "create"
	if row.Action != "create" {
		action = "reauthenticate"
	}
	revision := configuration.Revision(&metav1.ObjectMeta{
		UID:        types.UID(row.Uid),
		Generation: row.Generation + 1,
		Annotations: map[string]string{
			configuration.ResourceID: row.ResourceID,
			configuration.Decision:   row.OperationID.String() + "." + row.Digest,
		},
	})
	_, err = q.SettleConfiguration(ctx, gatewaydb.SettleConfigurationParams{
		OperationID: op.ID,
		Uid:         row.Uid,
		Outcome:     "saved",
		Revision:    revision,
		State:       "Accepted",
		TargetType:  a.eventTarget,
		Action:      string(a.eventTarget) + "." + action,
	})
	return err
}

// PrepareInferenceProviderCredential handles POST /api/inference/provider/credential.
func (s *Service) PrepareInferenceProviderCredential(w http.ResponseWriter, r *http.Request, params gatewayapi.PrepareInferenceProviderCredentialParams) {
	s.prepareProvider(w, r, params.XAgentZWorkspaceID, "")
}

// PrepareInferenceProviderReplacement handles POST /api/inference/provider/{providerName}/credential.
func (s *Service) PrepareInferenceProviderReplacement(w http.ResponseWriter, r *http.Request, name gatewayapi.InferenceProviderNamePath, params gatewayapi.PrepareInferenceProviderReplacementParams) {
	s.prepareProvider(w, r, params.XAgentZWorkspaceID, name)
}

// GetInferenceProviderCredential handles GET /api/inference/provider/credential/{credentialId}.
func (s *Service) GetInferenceProviderCredential(w http.ResponseWriter, r *http.Request, id gatewayapi.CredentialIDPath, params gatewayapi.GetInferenceProviderCredentialParams) {
	s.providerCredential(w, r, params.XAgentZWorkspaceID, "", id)
}

// GetInferenceProviderReplacement handles GET /api/inference/provider/{providerName}/credential/{credentialId}.
func (s *Service) GetInferenceProviderReplacement(w http.ResponseWriter, r *http.Request, name gatewayapi.InferenceProviderNamePath, id gatewayapi.CredentialIDPath, params gatewayapi.GetInferenceProviderReplacementParams) {
	s.providerCredential(w, r, params.XAgentZWorkspaceID, name, id)
}

// SubmitInferenceProviderCredential handles PUT /api/inference/provider/credential/{credentialId}.
func (s *Service) SubmitInferenceProviderCredential(w http.ResponseWriter, r *http.Request, id gatewayapi.CredentialIDPath, params gatewayapi.SubmitInferenceProviderCredentialParams) {
	s.providerCredential(w, r, params.XAgentZWorkspaceID, "", id)
}

// SubmitInferenceProviderReplacement handles PUT /api/inference/provider/{providerName}/credential/{credentialId}.
func (s *Service) SubmitInferenceProviderReplacement(w http.ResponseWriter, r *http.Request, name gatewayapi.InferenceProviderNamePath, id gatewayapi.CredentialIDPath, params gatewayapi.SubmitInferenceProviderReplacementParams) {
	s.providerCredential(w, r, params.XAgentZWorkspaceID, name, id)
}

// CancelInferenceProviderCredential handles POST /api/inference/provider/credential/{credentialId}/cancel.
func (s *Service) CancelInferenceProviderCredential(w http.ResponseWriter, r *http.Request, id gatewayapi.CredentialIDPath, params gatewayapi.CancelInferenceProviderCredentialParams) {
	s.providerCredential(w, r, params.XAgentZWorkspaceID, "", id)
}

// CancelInferenceProviderReplacement handles POST /api/inference/provider/{providerName}/credential/{credentialId}/cancel.
func (s *Service) CancelInferenceProviderReplacement(w http.ResponseWriter, r *http.Request, name gatewayapi.InferenceProviderNamePath, id gatewayapi.CredentialIDPath, params gatewayapi.CancelInferenceProviderReplacementParams) {
	s.providerCredential(w, r, params.XAgentZWorkspaceID, name, id)
}

// A confirmed deletion or switch to no authentication releases the binding.
// Only a scoped lookup may identify a credential, even on a replay after deletion.
func (s *Service) settleProviderWithoutCredential(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, outcome, revision, state string) *apiutil.APIError {
	if row.Outcome == outcome {
		return nil
	}
	scope, err := a.credentialScope(custody.KindInferenceProvider)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	err = pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		settled, err := q.SettleConfiguration(ctx, gatewaydb.SettleConfigurationParams{
			OperationID: row.OperationID,
			Uid:         row.Uid,
			Outcome:     outcome,
			Revision:    revision,
			State:       state,
			TargetType:  a.eventTarget,
			Action:      string(a.eventTarget) + "." + a.auditAction(),
		})
		if err != nil {
			return err
		}
		if settled == 0 {
			return pgx.ErrNoRows
		}
		current, err := q.GatewayFindCredential(ctx, scope.named(row.Name))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.ResourceID.String() != row.ResourceID || current.ResourceUid != row.Uid {
			return nil
		}
		return q.GatewayReleaseCredential(ctx, current.ResourceID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return s.confirmConfiguration(ctx, row, outcome)
	}
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	return nil
}
