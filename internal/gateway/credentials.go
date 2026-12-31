package gateway

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

const (
	// reservationLifetime is how long a prepared credential waits for its value.
	reservationLifetime = 15 * time.Minute
	// Values queued for one cluster are bounded together.
	maxQueuedCredentials     = 200
	maxQueuedCredentialBytes = 32 << 20
	// maxCredentialDescriptor leaves room for framing in one runtime message.
	maxCredentialDescriptor = 192 << 10

	credentialPart        = 128 << 10
	credentialCallTimeout = 10 * time.Second
	credentialJobTimeout  = 90 * time.Second
	credentialRetry       = 15 * time.Second
	// clusterWait is only a fallback. A connecting cluster wakes its jobs.
	clusterWait = 5 * time.Minute
)

// credentialResource connects one kind of resource to credential delivery.
type credentialResource struct {
	// authorized reports whether the person who saved op may still do so.
	authorized func(ctx context.Context, op gatewaydb.CredentialOperation) (bool, error)
	// reserve creates op's inert resource in the cluster, or finds it again,
	// and returns its UID. An empty UID means the name is taken there.
	// It returns errCredentialOwnerGone if the resource can no longer exist.
	reserve func(ctx context.Context, op gatewaydb.CredentialOperation) (string, error)
	// settled runs with the decision whether op took effect.
	settled func(ctx context.Context, tx pgx.Tx, op gatewaydb.CredentialOperation, active bool) error
}

func (s *Service) credentialResource(kind string) (credentialResource, error) {
	switch custody.Kind(kind) {
	case custody.KindInferenceProvider:
		return credentialResource{
			authorized: s.providerCredentialAuthorized,
			reserve:    s.reserveProvider,
			settled:    s.settledProviderCredential,
		}, nil
	case custody.KindAgentSecret:
		return credentialResource{
			authorized: s.agentSecretAuthorized,
			reserve:    s.reserveAgentSecret,
		}, nil
	case custody.KindMCPConnection:
		return credentialResource{
			authorized: s.mcpCredentialAuthorized,
			reserve:    s.reserveMCPConnection,
			settled:    s.settledMCPCredential,
		}, nil
	case custody.KindGuardrailConnection:
		return credentialResource{
			authorized: s.guardrailCredentialAuthorized,
			reserve:    s.reserveGuardrailConnection,
			settled:    s.settleGuardrailCredential,
		}, nil
	}
	return credentialResource{}, fmt.Errorf("credential kind %q is not supported", kind)
}

// credentialScope holds the resources a request is authorized for.
type credentialScope struct {
	installationID uuid.UUID
	organizationID string
	// workspaceID is empty for organization resources.
	workspaceID string
	kind        custody.Kind
	// agentUID is set for resources that belong to one Agent.
	agentUID string
}

func (c credentialScope) holds(op gatewaydb.CredentialOperation) bool {
	return op.InstallationID == c.installationID && op.OrganizationID == c.organizationID &&
		op.WorkspaceID.String == c.workspaceID && op.Kind == string(c.kind) && op.AgentUid == c.agentUID
}

// named selects the unresolved or active credential of one resource.
func (c credentialScope) named(resource string) gatewaydb.GatewayFindCredentialParams {
	return gatewaydb.GatewayFindCredentialParams{
		InstallationID: c.installationID,
		Kind:           string(c.kind),
		WorkspaceID:    c.workspaceID,
		OrganizationID: c.organizationID,
		AgentUid:       c.agentUID,
		ResourceName:   resource,
	}
}

func (s *Service) listCredentials(ctx context.Context, scope credentialScope, pendingOnly bool) ([]gatewaydb.GatewayListCredentialsRow, error) {
	rows, err := s.db.queries.GatewayListCredentials(ctx, gatewaydb.GatewayListCredentialsParams{
		InstallationID: scope.installationID,
		Kind:           string(scope.kind),
		WorkspaceID:    scope.workspaceID,
		OrganizationID: scope.organizationID,
		AgentUid:       scope.agentUID,
		PendingOnly:    pendingOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("list %s credentials: %w", scope.kind, err)
	}
	return rows, nil
}

func (a resourceAccess) credentialScope(kind custody.Kind) (credentialScope, error) {
	if a.installationID == "" {
		return credentialScope{}, errHostedCredential
	}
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

func (s *Service) credentialWorkspace(ctx context.Context, op gatewaydb.CredentialOperation) (gatewaydb.Workspace, error) {
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             op.WorkspaceID.String,
		OrganizationID: op.OrganizationID,
	})
	if err != nil {
		return workspace, fmt.Errorf("read workspace: %w", err)
	}
	return workspace, nil
}

// credentialAuthor returns what op's author may do now, since a value can wait
// for its cluster long after they lost access. It reports false once op's
// workspace was deleted or moved to another cluster.
func (s *Service) credentialAuthor(ctx context.Context, op gatewaydb.CredentialOperation) (resourceAccess, bool, error) {
	a := resourceAccess{
		installationID: op.InstallationID.String(),
		userID:         op.ActorID,
		organizationID: op.OrganizationID,
		workspaceID:    op.WorkspaceID.String,
	}
	if op.WorkspaceID.Valid {
		workspace, err := s.credentialWorkspace(ctx, op)
		if errors.Is(err, pgx.ErrNoRows) {
			return a, false, nil
		}
		if err != nil {
			return a, false, err
		}
		if workspace.DeletedAt.Valid || workspace.InstallationID.Bytes != op.InstallationID {
			return a, false, nil
		}
		a.namespace = workspace.Namespace
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         op.ActorID,
		OrganizationID: op.OrganizationID,
	})
	a.effective = effective
	return a, err == nil, err
}

// credentialIntent is a request to give a resource a new credential.
type credentialIntent struct {
	credentialScope
	id           uuid.UUID
	actorID      string
	purpose      gatewaydb.CredentialPurpose
	resourceName string
	agentName    string
	// configuration is the public JSON the browser checks. A replacement
	// without one keeps the current configuration.
	configuration any
	// resourceID and resourceUID name a resource that already exists.
	resourceID  uuid.UUID
	resourceUID string
	// expectedRevision is the credential the person saw in use. A replacement
	// without one replaces whichever is current.
	expectedRevision *uuid.UUID
}

var (
	errCredentialNameTaken = apiutil.Conflict("This name is already in use", errors.New("credential resource name is taken"))
	errCredentialOwnerGone = apiutil.NotFound("This was deleted or replaced in the cluster", errors.New("credential owner is gone"))
	errCredentialPending   = apiutil.NewError(
		http.StatusConflict,
		"credential_pending",
		"Another value is still being saved. Wait for it, or cancel it first",
		errors.New("credential operation is unresolved"),
	)
	errCredentialChanged = apiutil.NewError(
		http.StatusConflict,
		"credential_changed",
		"This credential changed after you opened it. Yours was not saved",
		errors.New("expected credential is not active"),
	)
	errCredentialReused = apiutil.Conflict(
		"This request ID was already used for something else",
		errors.New("credential operation was reused"),
	)
	errHostedCredential = apiutil.Conflict(
		"Hosted does not use encrypted submissions",
		errors.New("encrypted credential submitted for Hosted"),
	)
	errKeyNotApproved = apiutil.NewError(
		http.StatusConflict,
		"encryption_key_not_approved",
		"An organization superadmin must approve this cluster's encryption key before you can save credentials",
		errors.New("installation has no approved recipient key"),
	)
	errKeyChanged = apiutil.NewError(
		http.StatusConflict,
		"encryption_key_changed",
		"The cluster's encryption key changed. Enter the value again",
		errors.New("recipient key is no longer active"),
	)
)

// prepareCredential authorizes one credential and returns what a client needs
// to encrypt it. Repeating a request resumes it.
func (s *Service) prepareCredential(ctx context.Context, intent credentialIntent) (gatewayapi.PreparedCredential, *apiutil.APIError) {
	op, err := s.reserveCredential(ctx, intent)
	if err != nil {
		return gatewayapi.PreparedCredential{}, credentialStoreError(err)
	}
	if op.Descriptor == nil {
		op, err = s.bindCredential(ctx, op)
		if err != nil {
			return gatewayapi.PreparedCredential{}, credentialStoreError(err)
		}
	}
	key, err := s.db.queries.GatewayGetRecipientKey(ctx, op.KeyID)
	if err != nil {
		return gatewayapi.PreparedCredential{}, apiutil.RequestFailed(fmt.Errorf("read recipient key: %w", err))
	}
	if key.RetiredAt.Valid {
		return gatewayapi.PreparedCredential{}, errKeyChanged
	}
	installation, err := s.db.queries.GatewayListClusters(ctx, gatewaydb.GatewayListClustersParams{
		OrganizationID: op.OrganizationID,
		InstallationID: pgtype.UUID{Bytes: op.InstallationID, Valid: true},
	})
	if err != nil || len(installation) != 1 {
		return gatewayapi.PreparedCredential{}, apiutil.RequestFailed(fmt.Errorf("read credential installation: %w", err))
	}
	prepared := gatewayapi.PreparedCredential{
		Id:          op.ID,
		Descriptor:  op.Descriptor,
		Fingerprint: key.ID,
		ClusterName: installation[0].Name,
	}
	if err := jsonv2.Unmarshal(key.PublicKey, &prepared.EncryptionKey); err != nil {
		return gatewayapi.PreparedCredential{}, apiutil.RequestFailed(fmt.Errorf("decode recipient key: %w", err))
	}
	return prepared, nil
}

func (s *Service) reserveCredential(ctx context.Context, intent credentialIntent) (gatewaydb.CredentialOperation, error) {
	op, err := s.db.queries.GatewayGetCredential(ctx, intent.id)
	if err == nil {
		same := intent.holds(op) && op.ActorID == intent.actorID && op.Purpose == intent.purpose &&
			strings.EqualFold(op.ResourceName, intent.resourceName) && op.State == gatewaydb.CredentialStateReserved
		if same && intent.configuration != nil {
			var configuration []byte
			configuration, err = jsonv2.Marshal(intent.configuration)
			same = bytes.Equal(op.Configuration, configuration)
		}
		if intent.expectedRevision != nil {
			same = same && op.ExpectedRevision.Bytes == *intent.expectedRevision
		}
		if err == nil && !same {
			err = errCredentialReused
		}
		return op, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return op, fmt.Errorf("read credential: %w", err)
	}

	key, err := s.db.queries.GatewayLockActiveRecipientKey(ctx, intent.installationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return op, errKeyNotApproved
	}
	if err != nil {
		return op, fmt.Errorf("read recipient key: %w", err)
	}
	next := gatewaydb.CredentialOperation{
		ID:             intent.id,
		InstallationID: intent.installationID,
		OrganizationID: intent.organizationID,
		WorkspaceID:    pgtype.Text{String: intent.workspaceID, Valid: intent.workspaceID != ""},
		Kind:           string(intent.kind),
		ResourceID:     intent.resourceID,
		ResourceName:   intent.resourceName,
		ResourceUid:    intent.resourceUID,
		AgentName:      intent.agentName,
		AgentUid:       intent.agentUID,
		ActorID:        intent.actorID,
		Purpose:        intent.purpose,
		KeyID:          key.ID,
	}
	if intent.configuration != nil {
		if next.Configuration, err = jsonv2.Marshal(intent.configuration); err != nil {
			return op, fmt.Errorf("encode credential configuration: %w", err)
		}
	}
	if intent.purpose == gatewaydb.CredentialPurposeReplace {
		current, err := s.db.queries.GatewayFindCredential(ctx, intent.named(intent.resourceName))
		inactive := err == nil && current.State != gatewaydb.CredentialStateActive
		if errors.Is(err, pgx.ErrNoRows) || inactive {
			return op, apiutil.NotFound("There is no active credential to replace", errors.New("credential is not active"))
		}
		if err != nil {
			return op, fmt.Errorf("read active credential: %w", err)
		}
		if intent.expectedRevision != nil && current.ID != *intent.expectedRevision {
			return op, errCredentialChanged
		}
		next.ResourceID, next.ResourceUid, next.ResourceName = current.ResourceID, current.ResourceUid, current.ResourceName
		next.ExpectedRevision = pgtype.UUID{Bytes: current.ID, Valid: true}
		if next.Configuration == nil {
			next.Configuration = current.Configuration
		}
	}
	if next.ResourceID == uuid.Nil {
		next.ResourceID = uuid.New()
	}
	if next.ResourceUid != "" {
		if next.Descriptor, err = credentialDescriptor(next); err != nil {
			return op, err
		}
	}
	if err := s.discardUnsubmitted(ctx, intent); err != nil {
		return op, err
	}
	err = pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		op, err = gatewaydb.New(tx).GatewayReserveCredential(ctx, gatewaydb.GatewayReserveCredentialParams{
			ID:               next.ID,
			InstallationID:   next.InstallationID,
			OrganizationID:   next.OrganizationID,
			WorkspaceID:      next.WorkspaceID,
			Kind:             next.Kind,
			ResourceID:       next.ResourceID,
			ResourceName:     next.ResourceName,
			ResourceUid:      next.ResourceUid,
			AgentName:        next.AgentName,
			AgentUid:         next.AgentUid,
			Configuration:    next.Configuration,
			ActorID:          next.ActorID,
			Purpose:          next.Purpose,
			ExpectedRevision: next.ExpectedRevision,
			KeyID:            next.KeyID,
			Descriptor:       next.Descriptor,
		})
		if err != nil {
			return err
		}
		return s.enqueueCredential(ctx, tx, op.ID, op.InstallationID, reservationLifetime)
	})
	return op, err
}

// discardUnsubmitted lets a person start over after leaving a form.
func (s *Service) discardUnsubmitted(ctx context.Context, intent credentialIntent) error {
	abandoned, err := s.db.queries.GatewayCloseUnsubmittedCredentials(ctx, gatewaydb.GatewayCloseUnsubmittedCredentialsParams{
		InstallationID: intent.installationID,
		Kind:           string(intent.kind),
		WorkspaceID:    intent.workspaceID,
		OrganizationID: intent.organizationID,
		AgentUid:       intent.agentUID,
		ResourceName:   intent.resourceName,
	})
	if err != nil {
		return fmt.Errorf("close unsubmitted credentials: %w", err)
	}
	for _, op := range abandoned {
		if err := s.closeCredential(ctx, op); err != nil {
			return err
		}
	}
	return nil
}

// bindCredential reserves the resource in the cluster and records its UID.
func (s *Service) bindCredential(ctx context.Context, op gatewaydb.CredentialOperation) (gatewaydb.CredentialOperation, error) {
	resource, err := s.credentialResource(op.Kind)
	if err != nil {
		return op, err
	}
	call, cancel := context.WithTimeout(ctx, credentialCallTimeout)
	defer cancel()
	uid, err := resource.reserve(call, op)
	if err != nil {
		return op, err
	}
	if uid == "" {
		if err := s.settleClosed(ctx, op, nil); err != nil {
			return op, err
		}
		return op, errCredentialNameTaken
	}
	op.ResourceUid = uid
	descriptor, err := credentialDescriptor(op)
	if err != nil {
		return op, err
	}
	bound, err := s.db.queries.GatewayBindCredential(ctx, gatewaydb.GatewayBindCredentialParams{
		ID:          op.ID,
		ResourceUid: uid,
		Descriptor:  descriptor,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return op, errCredentialReused
	}
	if err != nil {
		return op, fmt.Errorf("bind credential: %w", err)
	}
	if bound.ResourceUid != uid {
		return op, errCredentialNameTaken
	}
	return bound, nil
}

// recordStage binds row to the inert resource that its cluster staged, and
// returns the resource's UID. An empty UID means the name is taken there.
func (s *Service) recordStage(ctx context.Context, row gatewaydb.ConfigurationChange, staged configurationRecord, stageErr error) (string, error) {
	switch status.Code(stageErr) {
	case codes.OK:
	case codes.AlreadyExists:
		return "", nil
	case codes.InvalidArgument:
		// The cluster will never accept this one, so closing it needs no worker.
		if apiErr := s.completeConfiguration(ctx, row, "rejected", ""); apiErr != nil {
			return "", apiErr
		}
		return "", configurationError(stageErr)
	default:
		return "", stageErr
	}
	same := staged.GetName() == row.Name && staged.GetResourceId() == row.ResourceID && staged.GetUid() != ""
	if !same || !staged.GetStaged() {
		return "", errors.New("the cluster staged a different resource")
	}
	bound, err := s.db.queries.BindConfiguration(ctx, gatewaydb.BindConfigurationParams{
		OperationID: row.OperationID,
		Uid:         staged.GetUid(),
		Generation:  staged.GetGeneration(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Another request may have bound the same stage first.
		bound, err = s.db.queries.ConfigurationAttempt(ctx, row.OperationID)
	}
	if err != nil {
		return "", fmt.Errorf("bind %s reservation: %w", row.Kind, err)
	}
	if bound.Uid != staged.GetUid() {
		return "", errCredentialOwnerGone
	}
	return bound.Uid, nil
}

func credentialDescriptor(op gatewaydb.CredentialOperation) ([]byte, error) {
	raw, err := jsonv2.Marshal(custody.Descriptor{
		Binding:       credentialBinding(op),
		Configuration: jsontext.Value(op.Configuration),
	})
	if err != nil {
		return nil, fmt.Errorf("encode credential descriptor: %w", err)
	}
	if len(raw) > maxCredentialDescriptor {
		return nil, apiutil.NewError(
			http.StatusRequestEntityTooLarge,
			"payload_too_large",
			"The configuration is too large",
			fmt.Errorf("credential descriptor has %d bytes", len(raw)),
		)
	}
	return raw, nil
}

func credentialBinding(op gatewaydb.CredentialOperation) custody.Binding {
	return custody.Binding{
		Operation:        op.ID,
		Actor:            op.ActorID,
		Organization:     op.OrganizationID,
		Workspace:        op.WorkspaceID.String,
		Installation:     op.InstallationID,
		Kind:             custody.Kind(op.Kind),
		Purpose:          custody.Purpose(op.Purpose),
		Resource:         custody.Resource{ID: op.ResourceID, UID: types.UID(op.ResourceUid)},
		ExpectedRevision: op.ExpectedRevision.Bytes,
		KeyID:            op.KeyID,
	}
}

// submitCredential saves an encrypted value and its delivery in one
// transaction. Only the person who prepared it can submit it.
func (s *Service) submitCredential(ctx context.Context, scope credentialScope, id uuid.UUID, actorID, envelope string) (gatewayapi.Credential, *apiutil.APIError) {
	if len(envelope) > custody.MaxEnvelope {
		return gatewayapi.Credential{}, apiutil.NewError(
			http.StatusRequestEntityTooLarge,
			"payload_too_large",
			"The encrypted value is too large",
			errors.New("credential envelope exceeds its limit"),
		)
	}
	digest := custody.Digest([]byte(envelope))
	var op gatewaydb.CredentialOperation
	err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		var err error
		op, err = lockCredential(ctx, q, scope, id)
		if err != nil {
			return err
		}
		if op.ActorID != actorID {
			return credentialNotFound(id)
		}
		if op.SubmittedAt.Valid {
			if op.EnvelopeSha256 != digest {
				return errCredentialReused
			}
			return nil
		}
		if op.State != gatewaydb.CredentialStateReserved || op.Descriptor == nil {
			return apiutil.Conflict("This request expired. Enter the value again", errors.New("credential reservation has ended"))
		}
		// Approval of another key waits for this row lock.
		key, err := q.GatewayLockActiveRecipientKey(ctx, op.InstallationID)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && key.ID != op.KeyID {
			return errKeyChanged
		}
		if err != nil {
			return fmt.Errorf("lock recipient key: %w", err)
		}
		usage, err := q.GatewayQueuedCredentialUsage(ctx, op.InstallationID)
		if err != nil {
			return fmt.Errorf("measure queued credentials: %w", err)
		}
		full := usage.Operations >= maxQueuedCredentials || usage.Bytes+int64(len(envelope)) > maxQueuedCredentialBytes
		if full {
			return apiutil.NewError(
				http.StatusConflict,
				"credential_queue_full",
				"Too many credentials are waiting for this cluster. Reconnect it, or cancel some of them",
				errors.New("credential queue is full"),
			)
		}
		op, err = q.GatewayQueueCredential(ctx, gatewaydb.GatewayQueueCredentialParams{
			ID:             id,
			Envelope:       []byte(envelope),
			EnvelopeSha256: digest,
		})
		if err != nil {
			return fmt.Errorf("queue credential: %w", err)
		}
		return s.enqueueCredential(ctx, tx, op.ID, op.InstallationID, 0)
	})
	if err != nil {
		return gatewayapi.Credential{}, credentialStoreError(err)
	}
	return credentialView(op), nil
}

// scopedCredential reads a credential of scope. Any other is not found.
func (s *Service) scopedCredential(ctx context.Context, scope credentialScope, id uuid.UUID) (gatewaydb.CredentialOperation, *apiutil.APIError) {
	op, err := s.db.queries.GatewayGetCredential(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !scope.holds(op) {
		return op, credentialNotFound(id)
	}
	if err != nil {
		return op, apiutil.RequestFailed(fmt.Errorf("read credential: %w", err))
	}
	return op, nil
}

// cancelCredential records the decision to discard a value. The cluster
// reports whether the value was already in use.
func (s *Service) cancelCredential(ctx context.Context, scope credentialScope, id uuid.UUID) (gatewayapi.Credential, *apiutil.APIError) {
	var op gatewaydb.CredentialOperation
	err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		var err error
		op, err = lockCredential(ctx, q, scope, id)
		if err != nil {
			return err
		}
		switch op.State {
		case gatewaydb.CredentialStateClosing, gatewaydb.CredentialStateClosed:
			return nil
		case gatewaydb.CredentialStateReserved, gatewaydb.CredentialStateQueued, gatewaydb.CredentialStateAccepted:
		default:
			return apiutil.Conflict("This value is already in use", errors.New("credential is active"))
		}
		if _, err := q.GatewayCloseCredential(ctx, id); err != nil {
			return fmt.Errorf("cancel credential: %w", err)
		}
		op.State = gatewaydb.CredentialStateClosing
		return s.enqueueCredential(ctx, tx, op.ID, op.InstallationID, 0)
	})
	if err != nil {
		return gatewayapi.Credential{}, credentialStoreError(err)
	}
	return credentialView(op), nil
}

// serveCredential reads, submits or cancels op, which the caller has already
// been authorized for.
func (s *Service) serveCredential(w http.ResponseWriter, r *http.Request, scope credentialScope, op gatewaydb.CredentialOperation, actorID string) {
	credential := credentialView(op)
	var apiErr *apiutil.APIError
	code := http.StatusAccepted
	switch r.Method {
	case http.MethodGet:
		code = http.StatusOK
	case http.MethodPut:
		r.Body = http.MaxBytesReader(w, r.Body, custody.MaxEnvelope+1<<10)
		var req gatewayapi.SubmitCredentialRequest
		if apiErr = apiutil.DecodeJSONBody(r, &req, false); apiErr == nil {
			credential, apiErr = s.submitCredential(r.Context(), scope, op.ID, actorID, req.Envelope)
		}
	case http.MethodPost:
		credential, apiErr = s.cancelCredential(r.Context(), scope, op.ID)
	}
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, code, credential)
}

func (s *Service) withdrawCredentials(ctx context.Context, scope credentialScope, name, uid string, ids ...uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		withdrawn, err := gatewaydb.New(tx).GatewayWithdrawCredentials(ctx, gatewaydb.GatewayWithdrawCredentialsParams{
			OrganizationID: scope.organizationID,
			InstallationID: scope.installationID,
			WorkspaceID:    scope.workspaceID,
			Kind:           string(scope.kind),
			AgentUid:       scope.agentUID,
			ResourceName:   name,
			ResourceUid:    uid,
			ResourceIds:    ids,
		})
		if err != nil {
			return fmt.Errorf("withdraw credentials: %w", err)
		}
		return s.enqueueWithdrawals(ctx, tx, scope.installationID, withdrawn)
	})
}

// withdrawOwnedCredentials closes the entire scope when its owner is deleted.
func (s *Service) withdrawOwnedCredentials(ctx context.Context, tx pgx.Tx, owner gatewaydb.GatewayWithdrawOwnedCredentialsParams) error {
	withdrawn, err := gatewaydb.New(tx).GatewayWithdrawOwnedCredentials(ctx, owner)
	if err != nil {
		return fmt.Errorf("withdraw owned credentials: %w", err)
	}
	return s.enqueueWithdrawals(ctx, tx, owner.InstallationID, withdrawn)
}

func (s *Service) enqueueWithdrawals(ctx context.Context, tx pgx.Tx, installationID uuid.UUID, ids []uuid.UUID) error {
	for _, id := range ids {
		if err := s.enqueueCredential(ctx, tx, id, installationID, 0); err != nil {
			return err
		}
	}
	return nil
}

func workspaceCredentialOwner(workspace gatewaydb.Workspace, agentUID string) gatewaydb.GatewayWithdrawOwnedCredentialsParams {
	return gatewaydb.GatewayWithdrawOwnedCredentialsParams{
		OrganizationID: workspace.OrganizationID,
		InstallationID: workspace.InstallationID.Bytes,
		WorkspaceID:    workspace.ID,
		AgentUid:       pgtype.Text{String: agentUID, Valid: agentUID != ""},
	}
}

// credentialsSettled reports whether the cluster has confirmed the end of every
// credential in a workspace, or of the Agent with agentUID.
func (s *Service) credentialsSettled(ctx context.Context, workspace gatewaydb.Workspace, agentUID string) (bool, error) {
	unsettled, err := s.db.queries.GatewayHasUnsettledCredentials(ctx, gatewaydb.GatewayHasUnsettledCredentialsParams{
		WorkspaceID: workspace.ID,
		AgentUid:    pgtype.Text{String: agentUID, Valid: agentUID != ""},
	})
	if err != nil || !unsettled {
		return !unsettled, err
	}
	// Close can discover an activation whose reply was lost. Withdraw that
	// newly confirmed revision before waiting for its removal receipt.
	return false, pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		return s.withdrawOwnedCredentials(ctx, tx, workspaceCredentialOwner(workspace, agentUID))
	})
}

func lockCredential(ctx context.Context, q *gatewaydb.Queries, scope credentialScope, id uuid.UUID) (gatewaydb.CredentialOperation, error) {
	op, err := q.GatewayLockCredential(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !scope.holds(op) {
		return op, credentialNotFound(id)
	}
	if err != nil {
		return op, fmt.Errorf("lock credential: %w", err)
	}
	return op, nil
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

func credentialNotFound(id uuid.UUID) *apiutil.APIError {
	return apiutil.NotFound("Credential was not found", fmt.Errorf("credential %s was not found", id))
}

func credentialStoreError(err error) *apiutil.APIError {
	if apiErr, ok := errors.AsType[*apiutil.APIError](err); ok {
		return apiErr
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "credential_operations_name_idx":
			return errCredentialNameTaken
		case "credential_operations_unresolved_idx":
			return errCredentialPending
		}
		return errCredentialReused
	}
	if _, ok := status.FromError(err); ok {
		return clusterCallError(err)
	}
	return apiutil.RequestFailed(err)
}

type deliverCredentialArgs struct {
	CredentialID   uuid.UUID `json:"credential_id"`
	InstallationID uuid.UUID `json:"installation_id"`
}

// Kind identifies the job that settles one credential.
func (deliverCredentialArgs) Kind() string { return "deliver_credential" }

func (s *Service) enqueueCredential(ctx context.Context, tx pgx.Tx, id, installationID uuid.UUID, delay time.Duration) error {
	opts := &river.InsertOpts{Queue: clusterQueue}
	if delay > 0 {
		opts.ScheduledAt = time.Now().Add(delay)
	}
	args := deliverCredentialArgs{CredentialID: id, InstallationID: installationID}
	if _, err := s.cleanup.InsertTx(ctx, tx, args, opts); err != nil {
		return fmt.Errorf("schedule credential delivery: %w", err)
	}
	return nil
}

type credentialWorker struct {
	river.WorkerDefaults[deliverCredentialArgs]
	service *Service
}

// Timeout allows a large value to cross a slow connection.
func (*credentialWorker) Timeout(*river.Job[deliverCredentialArgs]) time.Duration {
	return credentialJobTimeout
}

// Work moves a credential forward until it settles or needs a person. Every
// step repeats safely, because the cluster answers from its own receipt.
func (w *credentialWorker) Work(ctx context.Context, job *river.Job[deliverCredentialArgs]) error {
	s := w.service
	for {
		op, err := s.db.queries.GatewayGetCredential(ctx, job.Args.CredentialID)
		if err != nil {
			return fmt.Errorf("read credential: %w", err)
		}
		switch op.State {
		case gatewaydb.CredentialStateReserved:
			if wait := time.Until(op.CreatedAt.Add(reservationLifetime)); wait > 0 {
				return river.JobSnooze(wait)
			}
			_, err = s.db.queries.GatewayCloseReservedCredential(ctx, op.ID)
		case gatewaydb.CredentialStateQueued, gatewaydb.CredentialStateAccepted:
			if op.Problem.Valid {
				return nil
			}
			err = s.advanceCredential(ctx, op)
		case gatewaydb.CredentialStateClosing:
			err = s.closeCredential(ctx, op)
		case gatewaydb.CredentialStateRemoving:
			err = s.removeCredential(ctx, op)
		case gatewaydb.CredentialStateActive, gatewaydb.CredentialStateClosed, gatewaydb.CredentialStateRemoved:
			if err = s.finishDeletion(ctx, op); err == nil {
				return nil
			}
		default:
			return nil
		}
		if err != nil {
			return credentialJobError(ctx, op, err)
		}
	}
}

func credentialJobError(ctx context.Context, op gatewaydb.CredentialOperation, err error) error {
	if _, ok := errors.AsType[*river.JobSnoozeError](err); ok {
		return err
	}
	if link.Undelivered(err) {
		return river.JobSnooze(clusterWait)
	}
	slog.WarnContext(ctx, "deliver credential", slog.String("credential_id", op.ID.String()),
		slog.String("state", string(op.State)), slog.Any("err", err))
	return river.JobSnooze(credentialRetry)
}

func (s *Service) advanceCredential(ctx context.Context, op gatewaydb.CredentialOperation) error {
	resource, err := s.credentialResource(op.Kind)
	if err != nil {
		return err
	}
	authorized, err := resource.authorized(ctx, op)
	if err != nil {
		return fmt.Errorf("authorize credential: %w", err)
	}
	if !authorized {
		return s.stopCredential(ctx, op, gatewaydb.CredentialProblemAccessWithdrawn)
	}
	if op.State == gatewaydb.CredentialStateQueued {
		return s.storeCredential(ctx, op)
	}

	client := runtimepb.NewCredentialsClient(s.clusters.Conn(op.InstallationID))
	call, cancel := context.WithTimeout(ctx, credentialCallTimeout)
	defer cancel()
	activation, err := client.Activate(call, credentialRequest(op))
	if err != nil {
		return err
	}
	if activation.Refusal != runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_NONE {
		return s.stopCredential(ctx, op, credentialProblem(activation.Refusal))
	}
	return s.settleActive(ctx, op, op.Receipt)
}

func (s *Service) storeCredential(ctx context.Context, op gatewaydb.CredentialOperation) error {
	stream, err := runtimepb.NewCredentialsClient(s.clusters.Conn(op.InstallationID)).Accept(ctx)
	if err != nil {
		return err
	}
	// A failed send reports io.EOF. CloseAndRecv returns the actual cause.
	err = stream.Send(&runtimepb.AcceptCredentialRequest{Intent: op.Descriptor})
	for part := range slices.Chunk(op.Envelope, credentialPart) {
		if err != nil {
			break
		}
		err = stream.Send(&runtimepb.AcceptCredentialRequest{Envelope: part})
	}
	decision, err := stream.CloseAndRecv()
	if err != nil {
		return err
	}
	if decision.Refusal != runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_NONE {
		if decision.Refusal == runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_KEY_UNAVAILABLE {
			// The cluster lost the key, so read the one it offers now.
			if err := s.learnRecipientKey(ctx, op.InstallationID, ""); err != nil {
				return err
			}
		}
		return s.stopCredential(ctx, op, credentialProblem(decision.Refusal))
	}
	receipt, err := verifyReceipt(op, decision.Receipt)
	if err != nil {
		return err
	}
	if receipt.Outcome == custody.OutcomeClosed {
		return s.settleClosed(ctx, op, decision.Receipt)
	}
	_, err = s.db.queries.GatewayAcceptCredential(ctx, gatewaydb.GatewayAcceptCredentialParams{
		ID:             op.ID,
		Receipt:        decision.Receipt,
		EnvelopeSha256: op.EnvelopeSha256,
	})
	if err != nil {
		return fmt.Errorf("record credential receipt: %w", err)
	}
	return nil
}

// closeCredential settles a value nobody wants. The cluster decides whether
// it was already in use.
func (s *Service) closeCredential(ctx context.Context, op gatewaydb.CredentialOperation) error {
	if op.Descriptor == nil {
		if op.WorkspaceID.Valid && !op.SubmittedAt.Valid {
			workspace, err := s.credentialWorkspace(ctx, op)
			if err != nil {
				return err
			}
			// No value could have been submitted without a descriptor. A frozen
			// workspace owns any inert stage, and refuses new reservations.
			if workspace.DeletedAt.Valid {
				return s.settleClosed(ctx, op, nil)
			}
		}
		// The reply that named the reserved resource was lost, so find it again.
		bound, err := s.bindCredential(ctx, op)
		if errors.Is(err, errCredentialNameTaken) {
			return nil
		}
		if errors.Is(err, errCredentialOwnerGone) {
			return s.settleClosed(ctx, op, nil)
		}
		if err != nil {
			return err
		}
		op = bound
	}
	if op.Purpose == gatewaydb.CredentialPurposeReplace && !op.SubmittedAt.Valid {
		return s.settleClosed(ctx, op, nil)
	}
	call, cancel := context.WithTimeout(ctx, credentialCallTimeout)
	defer cancel()
	closure, err := runtimepb.NewCredentialsClient(s.clusters.Conn(op.InstallationID)).Close(call, credentialRequest(op))
	if err != nil {
		return err
	}
	if _, err := verifyReceipt(op, closure.Receipt); err != nil {
		return err
	}
	if closure.Active {
		return s.settleActive(ctx, op, closure.Receipt)
	}
	return s.settleClosed(ctx, op, closure.Receipt)
}

// finishDeletion continues a deletion that waited for op to settle. The last
// credential to settle completes it, and the periodic repair is the fallback.
func (s *Service) finishDeletion(ctx context.Context, op gatewaydb.CredentialOperation) error {
	row, err := s.db.queries.PendingConfigurationDeletion(ctx, gatewaydb.PendingConfigurationDeletionParams{
		OrganizationID: op.OrganizationID,
		InstallationID: op.InstallationID.String(),
		WorkspaceID:    op.WorkspaceID.String,
		ResourceID:     op.ResourceID.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read pending deletion: %w", err)
	}
	call, cancel := context.WithTimeout(ctx, credentialCallTimeout)
	defer cancel()
	_ = configurationRepairs[row.Kind](s, call, configurationRepairAccess(row), row)
	return nil
}

func (s *Service) removeCredential(ctx context.Context, op gatewaydb.CredentialOperation) error {
	call, cancel := context.WithTimeout(ctx, credentialCallTimeout)
	defer cancel()
	removal, err := runtimepb.NewCredentialsClient(s.clusters.Conn(op.InstallationID)).Remove(call, credentialRequest(op))
	if err != nil {
		return err
	}
	if !removal.Complete {
		return river.JobSnooze(2 * time.Second)
	}
	_, err = s.db.queries.GatewayFinishCredentialRemoval(ctx, op.ID)
	return err
}

func (s *Service) settleActive(ctx context.Context, op gatewaydb.CredentialOperation, receipt []byte) error {
	return s.settleCredential(ctx, op, true, func(q *gatewaydb.Queries) (int64, error) {
		return q.GatewayActivateCredential(ctx, gatewaydb.GatewayActivateCredentialParams{ID: op.ID, Receipt: receipt})
	})
}

func (s *Service) settleClosed(ctx context.Context, op gatewaydb.CredentialOperation, receipt []byte) error {
	return s.settleCredential(ctx, op, false, func(q *gatewaydb.Queries) (int64, error) {
		if op.State == gatewaydb.CredentialStateReserved {
			closed, err := q.GatewayCloseReservedCredential(ctx, op.ID)
			if err != nil || closed == 0 {
				return 0, err
			}
		}
		return q.GatewaySettleClosedCredential(ctx, gatewaydb.GatewaySettleClosedCredentialParams{ID: op.ID, Receipt: receipt})
	})
}

func (s *Service) settleCredential(ctx context.Context, op gatewaydb.CredentialOperation, active bool, settle func(*gatewaydb.Queries) (int64, error)) error {
	resource, err := s.credentialResource(op.Kind)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		settled, err := settle(gatewaydb.New(tx))
		if err != nil {
			return fmt.Errorf("settle credential: %w", err)
		}
		// Another job may have settled it, or a person changed its course.
		if settled == 0 || resource.settled == nil {
			return nil
		}
		return resource.settled(ctx, tx, op, active)
	})
}

func (s *Service) stopCredential(ctx context.Context, op gatewaydb.CredentialOperation, problem gatewaydb.CredentialProblem) error {
	_, err := s.db.queries.GatewaySetCredentialProblem(ctx, gatewaydb.GatewaySetCredentialProblemParams{
		ID:      op.ID,
		State:   op.State,
		Problem: gatewaydb.NullCredentialProblem{CredentialProblem: problem, Valid: true},
	})
	if err != nil {
		return fmt.Errorf("record credential problem: %w", err)
	}
	return nil
}

func credentialRequest(op gatewaydb.CredentialOperation) *runtimepb.CredentialRequest {
	return &runtimepb.CredentialRequest{
		Intent:         op.Descriptor,
		EnvelopeSha256: op.EnvelopeSha256,
	}
}

// verifyReceipt accepts only the receipt of exactly this submission.
func verifyReceipt(op gatewaydb.CredentialOperation, raw []byte) (custody.Receipt, error) {
	var receipt custody.Receipt
	if err := jsonv2.Unmarshal(raw, &receipt, jsonv2.RejectUnknownMembers(true)); err != nil {
		return receipt, fmt.Errorf("decode credential receipt: %w", err)
	}
	if !receipt.Proves(credentialBinding(op), op.Descriptor, op.EnvelopeSha256) {
		return receipt, errors.New("the cluster returned a receipt for a different credential")
	}
	return receipt, nil
}

func credentialProblem(refusal runtimepb.CredentialRefusal) gatewaydb.CredentialProblem {
	switch refusal {
	case runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_INVALID_ENVELOPE:
		return gatewaydb.CredentialProblemInvalidEnvelope
	case runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_INVALID_CREDENTIAL:
		return gatewaydb.CredentialProblemInvalidCredential
	case runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_KEY_UNAVAILABLE:
		return gatewaydb.CredentialProblemKeyUnavailable
	case runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_RESOURCE_GONE:
		return gatewaydb.CredentialProblemResourceGone
	default:
		return gatewaydb.CredentialProblemConflict
	}
}

type credentialStatus struct {
	state   gatewayapi.CredentialState
	message string
}

var credentialStates = map[gatewaydb.CredentialState]credentialStatus{
	gatewaydb.CredentialStateReserved:  {gatewayapi.CredentialPrepared, "Waiting for the encrypted value."},
	gatewaydb.CredentialStateQueued:    {gatewayapi.CredentialQueued, "Encrypted and saved. Waiting for the cluster to store it."},
	gatewaydb.CredentialStateAccepted:  {gatewayapi.CredentialStored, "Stored in the cluster. Not in use yet."},
	gatewaydb.CredentialStateActive:    {gatewayapi.CredentialActive, "In use."},
	gatewaydb.CredentialStateReplaced:  {gatewayapi.CredentialReplaced, "Replaced by a newer value."},
	gatewaydb.CredentialStateClosing:   {gatewayapi.CredentialCanceling, "Canceling. Waiting for the cluster to confirm."},
	gatewaydb.CredentialStateClosed:    {gatewayapi.CredentialCanceled, "Canceled. The value was never used."},
	gatewaydb.CredentialStateRemoving:  {gatewayapi.CredentialRemoving, "Removing. Waiting for the cluster to confirm."},
	gatewaydb.CredentialStateRemoved:   {gatewayapi.CredentialRemoved, "Removed."},
	gatewaydb.CredentialStateAbandoned: {gatewayapi.CredentialAbandoned, "The cluster was abandoned. The value may remain there."},
}

var credentialProblems = map[gatewaydb.CredentialProblem]string{
	gatewaydb.CredentialProblemInvalidEnvelope:   "The cluster could not read this value. Cancel it, then enter the value again.",
	gatewaydb.CredentialProblemInvalidCredential: "The cluster rejected this value because it is not valid. Cancel it, then enter a valid one.",
	gatewaydb.CredentialProblemKeyUnavailable:    "The cluster no longer has the key for this value. Cancel it, then enter the value again.",
	gatewaydb.CredentialProblemResourceGone:      "This was deleted or replaced in the cluster. Cancel the value.",
	gatewaydb.CredentialProblemConflict:          "The cluster now uses a different value than the one this replaces. Cancel it, then try again.",
	gatewaydb.CredentialProblemAccessWithdrawn:   "The person who saved this value no longer has access. Cancel it, then enter the value again.",
}

func (s *Service) listPendingCredentials(ctx context.Context, a resourceAccess, kind custody.Kind) (map[string]gatewaydb.GatewayListCredentialsRow, error) {
	if a.installationID == "" {
		return nil, nil
	}
	scope, err := a.credentialScope(kind)
	if err != nil {
		return nil, err
	}
	rows, err := s.listCredentials(ctx, scope, true)
	if err != nil {
		return nil, err
	}
	return pendingCredentials(rows), nil
}

// pendingCredentials returns the unfinished work of each resource.
func pendingCredentials(rows []gatewaydb.GatewayListCredentialsRow) map[string]gatewaydb.GatewayListCredentialsRow {
	pending := map[string]gatewaydb.GatewayListCredentialsRow{}
	for _, row := range rows {
		id := row.ResourceID.String()
		_, exists := pending[id]
		firstPending := !exists && row.State != gatewaydb.CredentialStateActive
		if row.State == gatewaydb.CredentialStateRemoving || firstPending {
			pending[id] = row
		}
	}
	return pending
}

func listedCredentialView(row gatewaydb.GatewayListCredentialsRow) gatewayapi.Credential {
	return credentialView(gatewaydb.CredentialOperation{
		ID:          row.ID,
		Purpose:     row.Purpose,
		State:       row.State,
		Problem:     row.Problem,
		SubmittedAt: row.SubmittedAt,
		AcceptedAt:  row.AcceptedAt,
		ActivatedAt: row.ActivatedAt,
	})
}

func credentialView(op gatewaydb.CredentialOperation) gatewayapi.Credential {
	known := credentialStates[op.State]
	view := gatewayapi.Credential{
		Id:      op.ID,
		Purpose: gatewayapi.CredentialPurpose(op.Purpose),
		State:   known.state,
		Message: known.message,
	}
	waiting := op.State == gatewaydb.CredentialStateQueued || op.State == gatewaydb.CredentialStateAccepted
	view.CanCancel = waiting || op.State == gatewaydb.CredentialStateReserved
	if waiting && op.Problem.Valid {
		view.Problem = new(gatewayapi.CredentialProblem(op.Problem.CredentialProblem))
		view.Message = credentialProblems[op.Problem.CredentialProblem]
	}
	if op.SubmittedAt.Valid {
		view.SubmittedAt = &op.SubmittedAt.Time
	}
	if op.AcceptedAt.Valid {
		view.StoredAt = &op.AcceptedAt.Time
	}
	if op.ActivatedAt.Valid {
		view.ActivatedAt = &op.ActivatedAt.Time
	}
	return view
}
