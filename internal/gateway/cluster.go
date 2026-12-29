package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/cenkalti/backoff/v7"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/workloadapi"

	"github.com/accuknox/agentz/internal/enrollment"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

const (
	invitationLifetime = time.Hour
	invitationTimeout  = 15 * time.Second
)

var errNoIdentity = errors.New("gateway has no SPIFFE identity")

// A worker reports these to the cluster administrator. Retrying cannot clear them.
var (
	errEnrollmentRetired = errors.New("this cluster was disconnected from AgentZ or its invitation was replaced. " +
		"Install a new invitation token from an organization superadmin")
	errClusterInUse = errors.New("this cluster already belongs to another AgentZ installation")
	errWrongCluster = errors.New("this AgentZ installation belongs to a different cluster")
)

type retireWorkerIdentityArgs struct {
	EnrollmentID uuid.UUID `json:"enrollment_id"`
}

// Kind identifies the removal of a retired enrollment from SPIRE.
func (retireWorkerIdentityArgs) Kind() string { return "retire_worker_identity" }

// runClusterIdentity serves customer clusters once SPIRE issues the gateway's
// identity. Hosted work does not depend on it.
func (s *Service) runClusterIdentity(ctx context.Context) {
	retryCluster(ctx, "start cluster enrollment", func() error {
		source, err := workloadapi.NewX509Source(ctx, workloadapi.WithClientOptions(workloadapi.WithAddr(s.cfg.SPIFFEWorkloadAPI)))
		if err != nil {
			return fmt.Errorf("obtain gateway identity: %w", err)
		}
		defer func() { _ = source.Close() }()
		authority, err := enrollment.NewAuthority(s.cfg.Enrollment, source)
		if err != nil {
			return err
		}
		defer func() { _ = authority.Close() }()
		s.authority.Store(authority)
		defer s.authority.Store(nil)

		// Keep enrollment available while either listener is down.
		s.serveClusters(ctx, source)
		return nil
	})
}

func retryCluster(ctx context.Context, message string, run func() error) {
	if ctx.Err() != nil {
		return
	}
	delay := backoff.NewExponentialBackOff()
	delay.MaxInterval = 10 * time.Second
	attempt := func() (struct{}, error) { return struct{}{}, run() }
	notify := func(err error, next time.Duration) {
		slog.ErrorContext(ctx, message, slog.Any("err", err), slog.Duration("retry_in", next))
	}
	_, _ = backoff.Retry(ctx, attempt, backoff.WithBackOff(delay), backoff.WithMaxElapsedTime(0), backoff.WithNotify(notify))
}

// ListClusters handles GET /api/cluster.
func (s *Service) ListClusters(w http.ResponseWriter, r *http.Request) {
	rows, apiErr := s.readClusters(r.Context(), pgtype.UUID{})
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	clusters := make([]gatewayapi.Cluster, 0, len(rows))
	for _, row := range rows {
		clusters = append(clusters, clusterView(row))
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListClustersResponse{Clusters: clusters})
}

// GetCluster handles GET /api/cluster/{clusterId}.
func (s *Service) GetCluster(w http.ResponseWriter, r *http.Request, clusterID gatewayapi.ClusterIDPath) {
	rows, apiErr := s.readClusters(r.Context(), pgtype.UUID{Bytes: clusterID, Valid: true})
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if len(rows) == 0 {
		apiutil.WriteError(w, r, clusterNotFound(clusterID))
		return
	}
	view := clusterView(rows[0])
	var err error
	view.Dependencies, err = s.clusterDependencies(r.Context(), clusterID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) clusterDependencies(ctx context.Context, clusterID uuid.UUID) (*gatewayapi.ClusterDependencies, error) {
	dependencies, err := s.db.queries.GatewayInstallationDependencies(ctx, pgtype.UUID{Bytes: clusterID, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("read cluster dependencies: %w", err)
	}
	return &gatewayapi.ClusterDependencies{
		Workspaces:         dependencies.Workspaces,
		DeletingWorkspaces: dependencies.DeletingWorkspaces,
		Agents:             dependencies.Agents,
		PendingCredentials: dependencies.PendingCredentials,
		PendingChanges:     dependencies.PendingChanges,
	}, nil
}

func (s *Service) readClusters(ctx context.Context, clusterID pgtype.UUID) ([]gatewaydb.GatewayListClustersRow, *apiutil.APIError) {
	claims, apiErr := externalWorkspaceClaims(ctx)
	if apiErr != nil {
		return nil, apiErr
	}
	if apiErr = s.authorizeClusterRead(ctx, claims); apiErr != nil {
		return nil, apiErr
	}
	rows, err := s.db.queries.GatewayListClusters(ctx, gatewaydb.GatewayListClustersParams{
		OrganizationID: claims.OrganizationID,
		InstallationID: clusterID,
	})
	if err != nil {
		return nil, apiutil.RequestFailed(fmt.Errorf("read clusters: %w", err))
	}
	return rows, nil
}

func (s *Service) authorizeClusterRead(ctx context.Context, claims gatewayClaims) *apiutil.APIError {
	allowed, err := s.db.queries.GatewayIsActiveSuperadmin(ctx, gatewaydb.GatewayIsActiveSuperadminParams{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		return apiutil.RequestFailed(fmt.Errorf("authorize cluster read: %w", err))
	}
	if !allowed {
		return apiutil.Forbidden("Superadmin authority is required", errors.New("cluster read requires Superadmin authority"))
	}
	return nil
}

// CreateClusterEnrollment handles POST /api/cluster/{clusterId}/enrollment.
func (s *Service) CreateClusterEnrollment(w http.ResponseWriter, r *http.Request, clusterID gatewayapi.ClusterIDPath) {
	authority := s.authority.Load()
	if authority == nil {
		apiutil.WriteError(w, r, enrollmentUnavailable("Cluster enrollment is unavailable. Contact the control plane administrator", errNoIdentity))
		return
	}
	enrollmentID := uuid.New()
	var organizationID string
	invite := func(ctx context.Context, tx pgx.Tx, change clusterChange) (bool, error) {
		if !change.cluster.Joined {
			err := s.checkBYOC(ctx, change.organizationID, "Registering new clusters is turned off for this organization")
			if err != nil {
				return false, err
			}
		}
		if change.cluster.ConfirmedAt.Valid && !change.cluster.RetiredAt.Valid {
			return false, apiutil.Conflict("Disconnect this cluster before creating a new invitation", errors.New("enrollment is active"))
		}
		_, err := s.retireClusterEnrollment(ctx, tx, clusterID, gatewaydb.ClusterEnrollmentRetirementReplaced)
		if err != nil {
			return false, err
		}
		organizationID = change.organizationID
		// The key is read once the cluster connects.
		if err := s.enqueueRecipientKey(ctx, tx, clusterID, ""); err != nil {
			return false, err
		}
		return true, gatewaydb.New(tx).GatewayCreateClusterEnrollment(ctx, gatewaydb.GatewayCreateClusterEnrollmentParams{
			ID:             enrollmentID,
			InstallationID: clusterID,
			ExpiresAt:      time.Now().Add(invitationLifetime),
		})
	}
	cluster, apiErr := s.changeCluster(r.Context(), clusterID, "cluster.invite", invite)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	// If this fails, the next request replaces the enrollment.
	ctx, cancel := context.WithTimeout(r.Context(), invitationTimeout)
	defer cancel()
	invitation, err := authority.Invite(ctx, organizationID, clusterID, enrollmentID, invitationLifetime)
	if err != nil {
		apiutil.WriteError(w, r, enrollmentUnavailable("The invitation could not be created. Try again", err))
		return
	}
	encoded, err := invitation.Encode()
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	apiutil.WriteJSON(w, http.StatusCreated, gatewayapi.CreateClusterEnrollmentResponse{
		Cluster:    clusterView(cluster),
		Invitation: encoded,
	})
}

// DisconnectCluster handles POST /api/cluster/{clusterId}/disconnect.
func (s *Service) DisconnectCluster(w http.ResponseWriter, r *http.Request, clusterID gatewayapi.ClusterIDPath) {
	disconnect := func(ctx context.Context, tx pgx.Tx, _ clusterChange) (bool, error) {
		return s.retireClusterEnrollment(ctx, tx, clusterID, gatewaydb.ClusterEnrollmentRetirementDisconnected)
	}
	cluster, apiErr := s.changeCluster(r.Context(), clusterID, "cluster.disconnect", disconnect)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, clusterView(cluster))
}

type clusterChange struct {
	organizationID string
	actorID        string
	cluster        gatewaydb.GatewayListClustersRow
}

// changeCluster applies and audits an administrator's change, then returns the
// resulting cluster. The organization lock orders it with role changes and
// with a worker's first join. change reports whether it had any effect.
func (s *Service) changeCluster(ctx context.Context, clusterID uuid.UUID, action string, change func(context.Context, pgx.Tx, clusterChange) (bool, error)) (gatewaydb.GatewayListClustersRow, *apiutil.APIError) {
	var none gatewaydb.GatewayListClustersRow
	claims, apiErr := externalWorkspaceClaims(ctx)
	if apiErr != nil {
		return none, apiErr
	}
	tx, err := s.db.pool.Begin(ctx)
	if err != nil {
		return none, apiutil.RequestFailed(fmt.Errorf("begin %s: %w", action, err))
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := gatewaydb.New(tx)
	if _, err := q.GatewayLockOrganization(ctx, claims.OrganizationID); err != nil {
		return none, mapGatewayStoreError(action, err)
	}
	allowed, err := q.GatewayIsActiveSuperadmin(ctx, gatewaydb.GatewayIsActiveSuperadminParams{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		return none, apiutil.RequestFailed(fmt.Errorf("authorize %s: %w", action, err))
	}
	event := gatewaydb.GatewayCreateEventTrailEventParams{
		OrganizationID: claims.OrganizationID,
		ActorType:      gatewaydb.EventTrailActorUser,
		ActorID:        pgtype.Text{String: claims.UserID, Valid: true},
		TargetType:     gatewaydb.EventTrailTargetCluster,
		TargetID:       clusterID.String(),
		Category:       "cluster",
		Action:         action,
		Result:         gatewaydb.EventTrailResultSucceeded,
	}
	if !allowed {
		event.Result = gatewaydb.EventTrailResultDenied
		if err := errors.Join(recordChange(ctx, q, event, nil, nil), tx.Commit(ctx)); err != nil {
			return none, apiutil.RequestFailed(fmt.Errorf("record denied %s: %w", action, err))
		}
		return none, apiutil.Forbidden("Superadmin authority is required", fmt.Errorf("%s requires Superadmin authority", action))
	}

	read := gatewaydb.GatewayListClustersParams{
		OrganizationID: claims.OrganizationID,
		InstallationID: pgtype.UUID{Bytes: clusterID, Valid: true},
	}
	rows, err := q.GatewayListClusters(ctx, read)
	if err != nil {
		return none, apiutil.RequestFailed(fmt.Errorf("read cluster: %w", err))
	}
	if len(rows) == 0 {
		return none, clusterNotFound(clusterID)
	}
	retired := rows[0].RemovalCompletedAt.Valid || rows[0].RemovalAbandonedAt.Valid
	if retired && action != clusterDelete && action != clusterAbandon {
		return none, apiutil.Conflict("This cluster was removed and cannot be changed", errors.New("installation is retired"))
	}
	changed, err := change(ctx, tx, clusterChange{
		organizationID: claims.OrganizationID,
		actorID:        claims.UserID,
		cluster:        rows[0],
	})
	if err != nil {
		return none, mapGatewayStoreError(action, err)
	}
	if !changed {
		return rows[0], nil
	}
	if err := recordChange(ctx, q, event, nil, nil); err != nil {
		return none, apiutil.RequestFailed(err)
	}
	rows, err = q.GatewayListClusters(ctx, read)
	if err != nil {
		return none, apiutil.RequestFailed(fmt.Errorf("read changed cluster: %w", err))
	}
	if err := tx.Commit(ctx); err != nil {
		return none, apiutil.RequestFailed(fmt.Errorf("commit %s: %w", action, err))
	}
	return rows[0], nil
}

// retireClusterEnrollment ends the worker's access when tx commits and reports
// whether there was any. Connected gateways are notified in the same commit.
func (s *Service) retireClusterEnrollment(ctx context.Context, tx pgx.Tx, installationID uuid.UUID, reason gatewaydb.ClusterEnrollmentRetirement) (bool, error) {
	id, err := gatewaydb.New(tx).GatewayRetireClusterEnrollment(ctx, gatewaydb.GatewayRetireClusterEnrollmentParams{
		InstallationID: installationID,
		Retirement: gatewaydb.NullClusterEnrollmentRetirement{
			ClusterEnrollmentRetirement: reason,
			Valid:                       true,
		},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("retire cluster enrollment: %w", err)
	}
	// Waiting lets an invitation that is still being created reach SPIRE first.
	_, err = s.cleanup.InsertTx(ctx, tx, retireWorkerIdentityArgs{EnrollmentID: id}, &river.InsertOpts{
		Queue:       "cleanup",
		ScheduledAt: time.Now().Add(4 * invitationTimeout),
	})
	if err != nil {
		return false, fmt.Errorf("schedule worker identity removal: %w", err)
	}
	return true, nil
}

func (s *Service) retireWorkerIdentity(ctx context.Context, job *river.Job[retireWorkerIdentityArgs]) error {
	authority := s.authority.Load()
	if authority == nil {
		return errNoIdentity
	}
	return authority.Retire(ctx, job.Args.EnrollmentID)
}

// confirmClusterEnrollment admits an authenticated worker. The first call binds
// the installation to the worker's cluster for good. Later calls only read.
func (s *Service) confirmClusterEnrollment(ctx context.Context, peer spiffeid.ID, clusterUID uuid.UUID) error {
	installationID, enrollmentID, err := enrollment.ParseWorkerID(peer)
	if err != nil {
		return err
	}
	current, err := currentClusterEnrollment(ctx, s.db.queries, installationID, enrollmentID, clusterUID)
	if err != nil || current.ConfirmedAt.Valid {
		return err
	}

	tx, err := s.db.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin cluster join: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := gatewaydb.New(tx)
	if _, err := q.GatewayLockOrganization(ctx, current.OrganizationID); err != nil {
		return fmt.Errorf("lock organization for cluster join: %w", err)
	}
	current, err = currentClusterEnrollment(ctx, q, installationID, enrollmentID, clusterUID)
	if err != nil || current.ConfirmedAt.Valid {
		return err
	}

	rejection, err := bindCluster(ctx, tx, installationID, clusterUID)
	if err != nil {
		return err
	}
	event := gatewaydb.GatewayCreateEventTrailEventParams{
		OrganizationID: current.OrganizationID,
		ActorType:      gatewaydb.EventTrailActorSystem,
		TargetType:     gatewaydb.EventTrailTargetCluster,
		TargetID:       installationID.String(),
		Category:       "cluster",
		Action:         "cluster.join",
		Result:         gatewaydb.EventTrailResultSucceeded,
	}
	switch rejection {
	case nil:
		err = q.GatewayConfirmClusterEnrollment(ctx, enrollmentID)
	case errClusterInUse:
		event.Result = gatewaydb.EventTrailResultDenied
		_, err = s.retireClusterEnrollment(ctx, tx, installationID, gatewaydb.ClusterEnrollmentRetirementClusterInUse)
	case errWrongCluster:
		event.Result = gatewaydb.EventTrailResultDenied
		_, err = s.retireClusterEnrollment(ctx, tx, installationID, gatewaydb.ClusterEnrollmentRetirementWrongCluster)
	}
	if err != nil {
		return fmt.Errorf("settle cluster join: %w", err)
	}
	if err := recordChange(ctx, q, event, nil, nil); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit cluster join: %w", err)
	}
	return rejection
}

func currentClusterEnrollment(ctx context.Context, q gatewaydb.Querier, installationID, enrollmentID, clusterUID uuid.UUID) (gatewaydb.GatewayGetCurrentClusterEnrollmentRow, error) {
	row, err := q.GatewayGetCurrentClusterEnrollment(ctx, gatewaydb.GatewayGetCurrentClusterEnrollmentParams{
		ID:             enrollmentID,
		InstallationID: installationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, errEnrollmentRetired
	}
	if err != nil {
		return row, fmt.Errorf("read cluster enrollment: %w", err)
	}
	if row.ConfirmedAt.Valid && row.ClusterUid.Bytes != clusterUID {
		return row, errWrongCluster
	}
	return row, nil
}

// bindCluster returns errClusterInUse or errWrongCluster as a rejection when
// either side already belongs to another. The savepoint keeps tx usable.
func bindCluster(ctx context.Context, tx pgx.Tx, installationID, clusterUID uuid.UUID) (rejection, err error) {
	var bound int64
	err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		var err error
		bound, err = gatewaydb.New(savepoint).GatewayBindCluster(ctx, gatewaydb.GatewayBindClusterParams{
			ClusterUid:     pgtype.UUID{Bytes: clusterUID, Valid: true},
			InstallationID: installationID,
		})
		return err
	})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
		return errClusterInUse, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bind cluster: %w", err)
	}
	if bound == 0 {
		return errWrongCluster, nil
	}
	return nil, nil
}

func clusterView(row gatewaydb.GatewayListClustersRow) gatewayapi.Cluster {
	view := clusterSummary(row)
	view.Availability = placementAvailability(view)
	return view
}

func clusterSummary(row gatewaydb.GatewayListClustersRow) gatewayapi.Cluster {
	return gatewayapi.Cluster{
		PlacementEnabled: row.PlacementEnabled,
		Id:               row.ID,
		Name:             row.Name,
		CreatedAt:        row.CreatedAt.Time,
		Joined:           row.Joined,
		Enrollment:       clusterEnrollment(row),
		Connection:       clusterConnection(row),
		Capacity:         clusterCapacity(row),
		EncryptionKey:    clusterEncryptionKeys(row),
		Removal:          clusterRemoval(row),
	}
}

func clusterEnrollment(row gatewaydb.GatewayListClustersRow) *gatewayapi.ClusterEnrollment {
	if !row.EnrollmentID.Valid {
		return nil
	}
	view := &gatewayapi.ClusterEnrollment{
		Id:        row.EnrollmentID.Bytes,
		CreatedAt: row.EnrollmentCreatedAt.Time,
		ExpiresAt: row.ExpiresAt.Time,
	}
	if row.ConfirmedAt.Valid {
		view.ConfirmedAt = &row.ConfirmedAt.Time
	}
	if row.RetiredAt.Valid {
		view.RetiredAt = &row.RetiredAt.Time
	}
	switch {
	case row.Retirement.ClusterEnrollmentRetirement == gatewaydb.ClusterEnrollmentRetirementClusterInUse:
		view.State = gatewayapi.ClusterEnrollmentRejected
		view.Rejection = new(gatewayapi.ClusterEnrollmentClusterInUse)
	case row.Retirement.ClusterEnrollmentRetirement == gatewaydb.ClusterEnrollmentRetirementWrongCluster:
		view.State = gatewayapi.ClusterEnrollmentRejected
		view.Rejection = new(gatewayapi.ClusterEnrollmentWrongCluster)
	case row.RetiredAt.Valid:
		view.State = gatewayapi.ClusterEnrollmentDisconnected
	case row.ConfirmedAt.Valid:
		view.State = gatewayapi.ClusterEnrollmentActive
	case time.Now().After(row.ExpiresAt.Time):
		view.State = gatewayapi.ClusterEnrollmentExpired
	default:
		view.State = gatewayapi.ClusterEnrollmentPending
	}
	return view
}

func clusterNotFound(id uuid.UUID) *apiutil.APIError {
	return apiutil.NewError(http.StatusNotFound, "cluster_not_found", "Cluster was not found", fmt.Errorf("cluster %s was not found", id))
}

func enrollmentUnavailable(message string, cause error) *apiutil.APIError {
	return apiutil.NewError(http.StatusServiceUnavailable, "cluster_enrollment_unavailable", message, cause)
}
