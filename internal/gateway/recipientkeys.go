package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/riverqueue/river"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

const recipientChallengeLifetime = time.Minute

var errKeyNotPending = apiutil.NewError(
	http.StatusConflict,
	"encryption_key_changed",
	"The cluster's encryption key changed. Compare the new fingerprint before you approve it",
	errors.New("recipient key is not waiting for approval"),
)

type registerRecipientKeyArgs struct {
	InstallationID uuid.UUID `json:"installation_id"`
	// Replace asks the cluster for a newer key than this one.
	Replace string `json:"replace"`
}

// Kind identifies the job that learns a cluster's encryption key.
func (registerRecipientKeyArgs) Kind() string { return "register_recipient_key" }

type retireRecipientKeyArgs struct {
	InstallationID uuid.UUID `json:"installation_id"`
	KeyID          string    `json:"key_id"`
}

// Kind identifies the job that destroys a replaced encryption key.
func (retireRecipientKeyArgs) Kind() string { return "retire_recipient_key" }

func (s *Service) enqueueRecipientKey(ctx context.Context, tx pgx.Tx, installationID uuid.UUID, replace string) error {
	args := registerRecipientKeyArgs{InstallationID: installationID, Replace: replace}
	_, err := s.cleanup.InsertTx(ctx, tx, args, &river.InsertOpts{Queue: clusterQueue})
	if err != nil {
		return fmt.Errorf("schedule recipient key registration: %w", err)
	}
	return nil
}

func (s *Service) registerRecipientKey(ctx context.Context, job *river.Job[registerRecipientKeyArgs]) error {
	err := s.learnRecipientKey(ctx, job.Args.InstallationID, job.Args.Replace)
	if link.Undelivered(err) {
		return river.JobSnooze(clusterWait)
	}
	return err
}

// learnRecipientKey records the cluster's current key for approval, once the
// cluster proves that it can decrypt with it.
func (s *Service) learnRecipientKey(ctx context.Context, installationID uuid.UUID, replace string) error {
	client := runtimepb.NewCredentialsClient(s.clusters.Conn(installationID))
	call, cancel := context.WithTimeout(ctx, credentialCallTimeout)
	defer cancel()
	offered, err := client.Recipient(call, &runtimepb.RecipientRequest{Replace: replace})
	if err != nil {
		return err
	}
	key, err := custody.PublicKey(offered.PublicKey, offered.KeyId)
	if err != nil {
		return err
	}

	organizationID, err := s.db.queries.GatewayGetInstallationOrganization(ctx, installationID)
	if err != nil {
		return fmt.Errorf("read installation organization: %w", err)
	}
	known, err := s.db.queries.GatewayGetRecipientKey(ctx, key.KeyID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read recipient key: %w", err)
	}
	if err == nil && known.RetiredAt.Valid {
		if replace == key.KeyID {
			return errors.New("the cluster did not replace its retired recipient key")
		}
		return s.learnRecipientKey(ctx, installationID, key.KeyID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		challenge, envelope, err := custody.NewChallenge(key, organizationID, installationID, recipientChallengeLifetime)
		if err != nil {
			return err
		}
		proof, err := client.ProveRecipient(call, &runtimepb.ProveRecipientRequest{KeyId: key.KeyID, Challenge: envelope})
		if err != nil {
			return err
		}
		if !challenge.Answered(proof.Nonce) {
			return errors.New("the cluster could not prove possession of its recipient key")
		}
	}

	var lost []string
	err = pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		// Removal may have started while the proof was in flight.
		_, err := q.GatewayLockInstallation(ctx, gatewaydb.GatewayLockInstallationParams{
			InstallationID: installationID,
			OrganizationID: organizationID,
		})
		if err != nil {
			return fmt.Errorf("lock installation: %w", err)
		}
		_, err = q.GatewayGetInstallationRemoval(ctx, installationID)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read installation removal: %w", err)
		}
		owner, err := q.GatewayAddRecipientKey(ctx, gatewaydb.GatewayAddRecipientKeyParams{
			ID:             key.KeyID,
			InstallationID: installationID,
			PublicKey:      offered.PublicKey,
		})
		if err != nil {
			return fmt.Errorf("record recipient key: %w", err)
		}
		if owner != installationID {
			return errors.New("the recipient key belongs to another installation")
		}
		lost, err = q.GatewayRetireLostRecipientKeys(ctx, gatewaydb.GatewayRetireLostRecipientKeysParams{
			InstallationID: installationID,
			HeldIds:        offered.HeldKeyIds,
		})
		if err != nil {
			return fmt.Errorf("retire lost recipient keys: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(lost) > 0 {
		slog.WarnContext(ctx, "cluster no longer holds its recipient keys",
			slog.String("installation_id", installationID.String()), slog.Any("key_ids", lost))
	}
	return nil
}

// retireRecipientKey waits for values encrypted with a replaced key, then has
// the cluster destroy it.
func (s *Service) retireRecipientKey(ctx context.Context, job *river.Job[retireRecipientKeyArgs]) error {
	queued, err := s.db.queries.GatewayCountQueuedForRecipientKey(ctx, gatewaydb.GatewayCountQueuedForRecipientKeyParams{
		InstallationID: job.Args.InstallationID,
		KeyID:          job.Args.KeyID,
	})
	if err != nil {
		return fmt.Errorf("count credentials for recipient key: %w", err)
	}
	if queued > 0 {
		return river.JobSnooze(clusterWait)
	}
	call, cancel := context.WithTimeout(ctx, credentialCallTimeout)
	defer cancel()
	client := runtimepb.NewCredentialsClient(s.clusters.Conn(job.Args.InstallationID))
	_, err = client.RetireRecipient(call, &runtimepb.RetireRecipientRequest{KeyId: job.Args.KeyID})
	if link.Undelivered(err) {
		return river.JobSnooze(clusterWait)
	}
	return err
}

// ApproveClusterEncryptionKey handles POST /api/cluster/{clusterId}/encryption-key/approve.
func (s *Service) ApproveClusterEncryptionKey(w http.ResponseWriter, r *http.Request, clusterID gatewayapi.ClusterIDPath) {
	var req gatewayapi.ClusterEncryptionKeyRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	approve := func(ctx context.Context, tx pgx.Tx, change clusterChange) (bool, error) {
		if change.cluster.ActiveKeyID.String == req.Fingerprint {
			return false, nil
		}
		q := gatewaydb.New(tx)
		pending, err := q.GatewayLockPendingRecipientKey(ctx, clusterID)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && pending != req.Fingerprint {
			return false, errKeyNotPending
		}
		if err != nil {
			return false, fmt.Errorf("lock pending recipient key: %w", err)
		}
		replaced, err := q.GatewayRetireActiveRecipientKey(ctx, clusterID)
		if err != nil {
			return false, fmt.Errorf("retire recipient key: %w", err)
		}
		for _, keyID := range replaced {
			args := retireRecipientKeyArgs{InstallationID: clusterID, KeyID: keyID}
			_, err := s.cleanup.InsertTx(ctx, tx, args, &river.InsertOpts{Queue: clusterQueue})
			if err != nil {
				return false, fmt.Errorf("schedule recipient key retirement: %w", err)
			}
		}
		return true, q.GatewayApproveRecipientKey(ctx, gatewaydb.GatewayApproveRecipientKeyParams{
			ID:         req.Fingerprint,
			ApprovedBy: pgtype.Text{String: claims.UserID, Valid: true},
		})
	}
	cluster, apiErr := s.changeCluster(r.Context(), clusterID, "cluster.approve_encryption_key", approve)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, clusterView(cluster))
}

// ReplaceClusterEncryptionKey handles POST /api/cluster/{clusterId}/encryption-key/replace.
func (s *Service) ReplaceClusterEncryptionKey(w http.ResponseWriter, r *http.Request, clusterID gatewayapi.ClusterIDPath) {
	var req gatewayapi.ClusterEncryptionKeyRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	replace := func(ctx context.Context, tx pgx.Tx, change clusterChange) (bool, error) {
		current := []string{change.cluster.ActiveKeyID.String, change.cluster.PendingKeyID.String}
		if !slices.Contains(current, req.Fingerprint) {
			return false, errKeyNotPending
		}
		return true, s.enqueueRecipientKey(ctx, tx, clusterID, req.Fingerprint)
	}
	cluster, apiErr := s.changeCluster(r.Context(), clusterID, "cluster.replace_encryption_key", replace)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusAccepted, clusterView(cluster))
}

func clusterEncryptionKeys(row gatewaydb.GatewayListClustersRow) *gatewayapi.ClusterEncryptionKeys {
	if !row.ActiveKeyID.Valid && !row.PendingKeyID.Valid {
		return nil
	}
	keys := &gatewayapi.ClusterEncryptionKeys{}
	if row.ActiveKeyID.Valid {
		approver := gatewayapi.ResourceActor{Id: row.ActiveKeyApprovedBy.String}
		if row.ActiveKeyApproverName.Valid {
			approver.Name = &row.ActiveKeyApproverName.String
		}
		if row.ActiveKeyApproverImage.Valid {
			approver.Image = &row.ActiveKeyApproverImage.String
		}
		if row.ActiveKeyApproverEmail.Valid {
			approver.Email = new(openapi_types.Email(row.ActiveKeyApproverEmail.String))
		}
		keys.Active = &gatewayapi.ClusterEncryptionKey{
			Fingerprint: row.ActiveKeyID.String,
			CreatedAt:   row.ActiveKeyProvenAt.Time,
			ApprovedAt:  &row.ActiveKeyApprovedAt.Time,
			ApprovedBy:  &approver,
		}
	}
	if row.PendingKeyID.Valid {
		keys.Pending = &gatewayapi.ClusterEncryptionKey{
			Fingerprint: row.PendingKeyID.String,
			CreatedAt:   row.PendingKeyProvenAt.Time,
		}
	}
	return keys
}
