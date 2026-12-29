package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	clusterDelete  = "cluster.delete_requested"
	clusterAbandon = "cluster.abandon"

	retirementCallTimeout = 20 * time.Second
)

type retireInstallationArgs struct {
	InstallationID uuid.UUID `json:"installation_id"`
}

// Kind identifies the job that ends one installation.
func (retireInstallationArgs) Kind() string { return "retire_installation" }

type retireOrganizationArgs struct {
	OrganizationID string `json:"organization_id"`
}

// Kind identifies the job that web enqueues to delete an organization.
func (retireOrganizationArgs) Kind() string { return "retire_organization" }

// DeleteCluster handles DELETE /api/cluster/{clusterId}.
func (s *Service) DeleteCluster(w http.ResponseWriter, r *http.Request, id gatewayapi.ClusterIDPath) {
	remove := func(ctx context.Context, tx pgx.Tx, change clusterChange) (bool, error) {
		if change.cluster.RemovalRequestedAt.Valid {
			return false, nil
		}
		// Creating a workspace takes the same organization lock.
		dependencies, err := gatewaydb.New(tx).GatewayInstallationDependencies(ctx, pgtype.UUID{Bytes: id, Valid: true})
		if err != nil {
			return false, fmt.Errorf("read cluster dependencies: %w", err)
		}
		if dependencies.Workspaces > 0 {
			return false, apiutil.Conflict("Delete this cluster's workspaces first", errors.New("cluster has active workspaces"))
		}
		return true, s.requestInstallationRemoval(ctx, tx, change.organizationID, id, change.actorID)
	}
	row, apiErr := s.changeCluster(r.Context(), id, clusterDelete, remove)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusAccepted, clusterView(row))
}

// AbandonCluster handles POST /api/cluster/{clusterId}/abandon.
func (s *Service) AbandonCluster(w http.ResponseWriter, r *http.Request, id gatewayapi.ClusterIDPath) {
	abandon := func(ctx context.Context, tx pgx.Tx, change clusterChange) (bool, error) {
		switch {
		case change.cluster.RemovalAbandonedAt.Valid:
			return false, nil
		case change.cluster.RemovalCompletedAt.Valid:
			return false, apiutil.Conflict("This cluster was already deleted", errors.New("cluster removal is confirmed"))
		case !change.cluster.Joined:
			return false, apiutil.Conflict(
				"This cluster never joined, so there is nothing to abandon. Delete it instead",
				errors.New("cluster never joined"),
			)
		}
		q := gatewaydb.New(tx)
		err := freezeInstallation(ctx, q, change.organizationID, id, change.actorID, true)
		if err != nil {
			return false, err
		}
		err = q.GatewayAbandonInstallation(ctx, gatewaydb.GatewayAbandonInstallationParams{
			InstallationID: id,
			OrganizationID: change.organizationID,
		})
		if err != nil {
			return false, fmt.Errorf("abandon installation: %w", err)
		}
		_, err = s.retireClusterEnrollment(ctx, tx, id, gatewaydb.ClusterEnrollmentRetirementDisconnected)
		if err != nil {
			return false, err
		}
		return true, s.enqueueRetirement(ctx, tx, id)
	}
	row, apiErr := s.changeCluster(r.Context(), id, clusterAbandon, abandon)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, clusterView(row))
}

func freezeInstallation(ctx context.Context, q *gatewaydb.Queries, organizationID string, id uuid.UUID, actorID string, abandon bool) error {
	_, err := q.GatewayLockInstallation(ctx, gatewaydb.GatewayLockInstallationParams{
		InstallationID: id,
		OrganizationID: organizationID,
	})
	if err != nil {
		return fmt.Errorf("lock installation: %w", err)
	}
	frozen, err := q.GatewayFreezeInstallation(ctx, gatewaydb.GatewayFreezeInstallationParams{
		InstallationID: id,
		OrganizationID: organizationID,
		ActorID:        actorID,
		Abandon:        abandon,
	})
	if err != nil {
		return fmt.Errorf("freeze installation: %w", err)
	}
	if frozen == 0 {
		return errors.New("installation removal has already ended")
	}
	return nil
}

// requestInstallationRemoval closes the installation to anything new. Its
// enrollment stays, because only the cluster can confirm the cleanup.
func (s *Service) requestInstallationRemoval(ctx context.Context, tx pgx.Tx, organizationID string, id uuid.UUID, actorID string) error {
	q := gatewaydb.New(tx)
	if err := freezeInstallation(ctx, q, organizationID, id, actorID, false); err != nil {
		return err
	}
	err := q.GatewaySetClusterPlacement(ctx, gatewaydb.GatewaySetClusterPlacementParams{
		ID:             id,
		OrganizationID: organizationID,
	})
	if err != nil {
		return fmt.Errorf("withdraw placement: %w", err)
	}
	owned := gatewaydb.GatewayWithdrawOwnedCredentialsParams{
		OrganizationID: organizationID,
		InstallationID: id,
	}
	if err := s.withdrawOwnedCredentials(ctx, tx, owned); err != nil {
		return err
	}
	return s.enqueueRetirement(ctx, tx, id)
}

func (s *Service) enqueueRetirement(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := s.cleanup.InsertTx(ctx, tx, retireInstallationArgs{InstallationID: id}, &river.InsertOpts{Queue: clusterQueue})
	if err != nil {
		return fmt.Errorf("schedule installation removal: %w", err)
	}
	return nil
}

func (s *Service) retireInstallation(ctx context.Context, job *river.Job[retireInstallationArgs]) error {
	id := job.Args.InstallationID
	removal, err := s.db.queries.GatewayGetInstallationRemoval(ctx, id)
	if err != nil {
		return fmt.Errorf("read installation removal: %w", err)
	}
	if removal.CompletedAt.Valid || removal.AbandonedAt.Valid {
		return s.dropInstallationJobs(ctx, id)
	}
	problem, delay, err := s.removeInstallation(ctx, removal)
	if err != nil {
		return err
	}
	err = s.db.queries.GatewaySetInstallationRemovalProblem(ctx, gatewaydb.GatewaySetInstallationRemovalProblemParams{
		InstallationID: id,
		Problem:        problem,
	})
	if err != nil {
		return fmt.Errorf("record installation removal progress: %w", err)
	}
	return river.JobSnooze(delay)
}

type retiredCredential struct {
	ID  uuid.UUID
	UID string
}

type retirementSnapshot struct {
	Resources   []*runtimepb.OwnedResource
	Credentials []retiredCredential
}

// removeInstallation takes the next step and explains what the removal waits
// for. Every step repeats safely.
func (s *Service) removeInstallation(ctx context.Context, removal gatewaydb.GatewayGetInstallationRemovalRow) (string, time.Duration, error) {
	const (
		offline     = "Waiting for the cluster to connect. Local work may continue until it does."
		conflict    = "Cleanup paused. Ask the cluster administrator to check for resources created outside this installation."
		credentials = "Waiting for the cluster to confirm the removal of its credentials."
	)
	id := removal.InstallationID
	dependencies, err := s.db.queries.GatewayInstallationDependencies(ctx, pgtype.UUID{Bytes: id, Valid: true})
	if err != nil {
		return "", 0, fmt.Errorf("read cluster dependencies: %w", err)
	}
	if dependencies.Workspaces+dependencies.DeletingWorkspaces > 0 {
		return "Waiting for its workspaces to be deleted.", credentialRetry, nil
	}
	if !removal.ClusterUid.Valid {
		return "", time.Second, s.finishInstallationRemoval(ctx, removal)
	}
	if !removal.Admitted {
		return "Rejoin this cluster to finish its cleanup.", clusterWait, nil
	}
	var frozen retirementSnapshot
	if err := json.Unmarshal(removal.Evidence, &frozen); err != nil {
		return "", 0, fmt.Errorf("decode installation evidence: %w", err)
	}
	// Retire closes staging. A lost Stage reply must be resolved first,
	// even if its UID has since been learned outside the frozen evidence.
	check := gatewaydb.GatewayInstallationCredentialStatusParams{InstallationID: id}
	for _, c := range frozen.Credentials {
		if c.UID == "" {
			check.Unbound = append(check.Unbound, c.ID)
		}
	}
	pending, err := s.db.queries.GatewayInstallationCredentialStatus(ctx, check)
	if err != nil {
		return "", 0, fmt.Errorf("read installation credentials: %w", err)
	}
	if pending.Unbound {
		return credentials, credentialRetry, nil
	}

	call, cancel := context.WithTimeout(ctx, retirementCallTimeout)
	defer cancel()
	complete, err := s.retireOnCluster(call, removal, frozen.Resources)
	switch {
	case err == nil && !complete:
		return "Removing organization resources from the cluster.", 2 * time.Second, nil
	case err == nil && pending.Unsettled:
		// Retire removes dependents that can block credential removal.
		// Close may also have discovered a previously lost activation.
		err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
			return s.withdrawOwnedCredentials(ctx, tx, gatewaydb.GatewayWithdrawOwnedCredentialsParams{
				OrganizationID: removal.OrganizationID,
				InstallationID: id,
			})
		})
		return credentials, credentialRetry, err
	case err == nil:
		return "", time.Second, s.finishInstallationRemoval(ctx, removal)
	case link.Undelivered(err) && status.Code(err) == codes.FailedPrecondition, status.Code(err) == codes.Unimplemented:
		return "Update the worker on this cluster to finish its cleanup.", clusterWait, nil
	case link.Undelivered(err):
		return offline, clusterWait, nil
	}
	switch status.Code(err) {
	case codes.PermissionDenied, codes.FailedPrecondition, codes.NotFound, codes.DataLoss:
		return conflict, clusterWait, nil
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled, codes.Aborted, codes.Unknown, codes.Internal:
		return "The cluster hasn't confirmed cleanup yet. The control plane will retry. Local work may continue.", credentialRetry, nil
	default:
		return "", 0, fmt.Errorf("retire installation %s: %w", id, err)
	}
}

func (s *Service) retireOnCluster(ctx context.Context, removal gatewaydb.GatewayGetInstallationRemovalRow, resources []*runtimepb.OwnedResource) (bool, error) {
	conn := s.clusters.Conn(removal.InstallationID)
	owner := &runtimepb.WorkspaceRef{
		OrganizationId: removal.OrganizationID,
		InstallationId: removal.InstallationID.String(),
	}
	retired, err := runtimepb.NewInstallationsClient(conn).Retire(ctx, &runtimepb.InstallationRetirement{
		Owner:     owner,
		ActorId:   removal.RequestedBy,
		Resources: resources,
	})
	if err != nil || !retired.Complete {
		return false, err
	}
	delegates, err := s.clusterServes(ctx, removal.InstallationID, "Delegations")
	if err != nil {
		return false, err
	}
	if delegates {
		// An empty snapshot removes access the cluster still grants to external apps.
		err := sendGrants(ctx, runtimepb.NewDelegationsClient(conn), &runtimepb.DelegationProjection{Owner: owner}, nil)
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

// clusterServes reports whether the connected worker offers an optional
// service, at any version.
func (s *Service) clusterServes(ctx context.Context, id uuid.UUID, service string) (bool, error) {
	route, err := s.db.queries.GatewayGetClusterRoute(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && route.Status == nil {
		return false, status.Error(codes.Unavailable, "the cluster has not reported its features")
	}
	if err != nil {
		return false, fmt.Errorf("read cluster route: %w", err)
	}
	reported, err := link.UnmarshalStatus(route.Status)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(reported.Features, func(feature *runtimepb.Feature) bool { return feature.Name == service }), nil
}

func (s *Service) finishInstallationRemoval(ctx context.Context, removal gatewaydb.GatewayGetInstallationRemovalRow) error {
	id := removal.InstallationID
	return pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		if _, err := q.GatewayLockOrganization(ctx, removal.OrganizationID); err != nil {
			return fmt.Errorf("lock organization: %w", err)
		}
		current, err := q.GatewayGetInstallationRemoval(ctx, id)
		if err != nil {
			return fmt.Errorf("read installation removal: %w", err)
		}
		// A worker can join for the first time until this lock is held.
		if current.ClusterUid != removal.ClusterUid {
			return nil
		}
		finished, err := q.GatewayFinishInstallationRemoval(ctx, id)
		if err != nil || finished == 0 {
			return err
		}
		_, err = s.retireClusterEnrollment(ctx, tx, id, gatewaydb.ClusterEnrollmentRetirementDisconnected)
		if err != nil {
			return err
		}
		return recordChange(ctx, q, gatewaydb.GatewayCreateEventTrailEventParams{
			OrganizationID: removal.OrganizationID,
			ActorType:      gatewaydb.EventTrailActorSystem,
			TargetType:     gatewaydb.EventTrailTargetCluster,
			TargetID:       id.String(),
			Category:       "cluster",
			Action:         "cluster.delete",
			Result:         gatewaydb.EventTrailResultSucceeded,
		}, nil, nil)
	})
}

// dropInstallationJobs removes work that waits for a cluster which will never
// connect again. A running job is skipped until it stops.
func (s *Service) dropInstallationJobs(ctx context.Context, id uuid.UUID) error {
	const scope = "args->>'installation_id' = @installation AND kind <> @self"
	args := river.NamedArgs{
		"installation": id.String(),
		"self":         retireInstallationArgs{}.Kind(),
	}
	waiting := []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}
	_, err := s.cleanup.JobDeleteMany(
		ctx, river.NewJobDeleteManyParams().Queues(clusterQueue).States(waiting...).Where(scope, args).First(1000),
	)
	if err != nil {
		return fmt.Errorf("drop jobs of a retired installation: %w", err)
	}
	left, err := s.cleanup.JobList(ctx, river.NewJobListParams().Queues(clusterQueue).
		States(append(waiting, rivertype.JobStateRunning)...).Where(scope, args).First(1))
	if err != nil {
		return fmt.Errorf("list jobs of a retired installation: %w", err)
	}
	if len(left.Jobs) > 0 {
		return river.JobSnooze(30 * time.Second)
	}
	return nil
}

// installationAbandoned accepts an empty ID, which names Hosted.
func (s *Service) installationAbandoned(ctx context.Context, installationID string) (bool, error) {
	if installationID == "" {
		return false, nil
	}
	id, err := uuid.Parse(installationID)
	if err != nil {
		return false, fmt.Errorf("parse installation: %w", err)
	}
	removal, err := s.db.queries.GatewayGetInstallationRemoval(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read installation removal: %w", err)
	}
	return removal.AbandonedAt.Valid, nil
}

// abandonWorkspaceRemoval reports whether the workspace's cluster was
// abandoned. Its deletion then ends without being recorded as confirmed.
func (s *Service) abandonWorkspaceRemoval(ctx context.Context, organizationID, workspaceID string) (bool, error) {
	ended, err := s.db.queries.GatewayAbandonWorkspaceRemoval(ctx, gatewaydb.GatewayAbandonWorkspaceRemovalParams{
		WorkspaceID:    workspaceID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return false, fmt.Errorf("abandon workspace removal: %w", err)
	}
	return len(ended) > 0, nil
}

// hostedOrganizationResources are the kinds an organization shares from its
// own hosted namespace.
func hostedOrganizationResources() []ctrlclient.ObjectList {
	return []ctrlclient.ObjectList{
		&agentzv1alpha1.SandboxList{}, &agentzv1alpha1.GuardrailPolicyList{}, &agentzv1alpha1.SkillList{},
		&agentzv1alpha1.MCPConnectionList{}, &agentzv1alpha1.InferenceProviderList{}, &agentzv1alpha1.GuardrailConnectionList{},
	}
}

// retireOrganization removes hosted resources and every cluster side by side,
// so an offline cluster delays only its own cleanup. The Tenant goes last,
// because superadmins need it to rejoin or abandon a cluster.
func (s *Service) retireOrganization(ctx context.Context, job *river.Job[retireOrganizationArgs]) error {
	org := job.Args.OrganizationID
	removal, err := s.db.queries.GatewayGetOrganizationRemoval(ctx, org)
	if err != nil {
		return fmt.Errorf("read organization removal: %w", err)
	}
	if removal.CompletedAt.Valid {
		return nil
	}
	if err := s.retireOrganizationClusters(ctx, removal); err != nil {
		return err
	}
	left, err := s.db.queries.GatewayOrganizationObligations(ctx, org)
	if err != nil {
		return fmt.Errorf("read organization obligations: %w", err)
	}
	wait := func(problem string, delay time.Duration) error {
		err := s.db.queries.GatewaySetOrganizationRemovalProblem(ctx, gatewaydb.GatewaySetOrganizationRemovalProblemParams{
			OrganizationID: org,
			Problem:        problem,
		})
		if err != nil {
			return fmt.Errorf("record organization removal progress: %w", err)
		}
		return river.JobSnooze(delay)
	}
	if left.HostedWorkspaces > 0 {
		return wait("Deleting hosted workspaces.", credentialRetry)
	}
	tenant, empty, err := s.removeHostedOrganization(ctx, org)
	if err != nil {
		return err
	}
	if !empty {
		return wait("Deleting hosted organization resources.", 5*time.Second)
	}
	if left.Installations > 0 {
		return wait("Waiting for clusters. Rejoin or abandon any that cannot connect.", credentialRetry)
	}
	if tenant != nil {
		if tenant.DeletionTimestamp.IsZero() {
			err := s.kube.client.Delete(
				ctx, tenant, ctrlclient.Preconditions{UID: &tenant.UID},
				ctrlclient.PropagationPolicy(metav1.DeletePropagationForeground),
			)
			if err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete tenant: %w", err)
			}
		}
		return wait("Deleting the hosted environment.", 5*time.Second)
	}
	return pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		finished, err := q.GatewayFinishOrganizationRemoval(ctx, org)
		if err != nil {
			return fmt.Errorf("finish organization removal: %w", err)
		}
		if finished > 0 {
			err := recordChange(ctx, q, gatewaydb.GatewayCreateEventTrailEventParams{
				OrganizationID: org,
				ActorType:      gatewaydb.EventTrailActorSystem,
				TargetType:     gatewaydb.EventTrailTargetOrganization,
				TargetID:       org,
				Category:       "organization",
				Action:         "organization.delete",
				Result:         gatewaydb.EventTrailResultSucceeded,
			}, nil, nil)
			if err != nil {
				return err
			}
		}
		return completeCleanupJob(ctx, tx, job)
	})
}

func (s *Service) retireOrganizationClusters(ctx context.Context, removal gatewaydb.OrganizationRemoval) error {
	installations, err := s.db.queries.GatewayListInstallationsToRetire(ctx, removal.OrganizationID)
	if err != nil || len(installations) == 0 {
		return err
	}
	return pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		if _, err := q.GatewayLockOrganization(ctx, removal.OrganizationID); err != nil {
			return fmt.Errorf("lock organization: %w", err)
		}
		installations, err := q.GatewayListInstallationsToRetire(ctx, removal.OrganizationID)
		if err != nil {
			return err
		}
		for _, id := range installations {
			err := s.requestInstallationRemoval(ctx, tx, removal.OrganizationID, id, removal.RequestedBy)
			if err != nil {
				return err
			}
			err = recordChange(ctx, q, gatewaydb.GatewayCreateEventTrailEventParams{
				OrganizationID: removal.OrganizationID,
				ActorType:      gatewaydb.EventTrailActorUser,
				ActorID:        pgtype.Text{String: removal.RequestedBy, Valid: true},
				TargetType:     gatewaydb.EventTrailTargetCluster,
				TargetID:       id.String(),
				Category:       "cluster",
				Action:         clusterDelete,
				Result:         gatewaydb.EventTrailResultSucceeded,
			}, nil, nil)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// removeHostedOrganization deletes what the organization shares on Hosted. It
// returns the Tenant while it exists, and whether nothing is left inside it.
func (s *Service) removeHostedOrganization(ctx context.Context, organizationID string) (*agentzv1alpha1.Tenant, bool, error) {
	name := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
	reader := s.kube.authorityReader()
	var tenant agentzv1alpha1.Tenant
	err := reader.Get(ctx, ctrlclient.ObjectKey{Name: name}, &tenant)
	if apierrors.IsNotFound(err) {
		var namespace corev1.Namespace
		err := reader.Get(ctx, ctrlclient.ObjectKey{Name: name}, &namespace)
		return nil, apierrors.IsNotFound(err), ctrlclient.IgnoreNotFound(err)
	}
	if err != nil {
		return nil, false, fmt.Errorf("get tenant: %w", err)
	}
	if tenant.Spec.OrganizationID != organizationID {
		return nil, false, errors.New("tenant identity conflicts with database state")
	}
	if !tenant.DeletionTimestamp.IsZero() {
		return &tenant, true, nil
	}
	empty := true
	for _, list := range hostedOrganizationResources() {
		err := reader.List(ctx, list, ctrlclient.InNamespace(name), ctrlclient.Limit(64))
		if err != nil {
			return nil, false, fmt.Errorf("list organization resources: %w", err)
		}
		if apimeta.LenList(list) == 0 {
			continue
		}
		empty = false
		err = apimeta.EachListItem(list, func(raw kruntime.Object) error {
			obj := raw.(ctrlclient.Object)
			if !obj.GetDeletionTimestamp().IsZero() {
				return nil
			}
			uid := obj.GetUID()
			return ctrlclient.IgnoreNotFound(s.kube.client.Delete(ctx, obj, ctrlclient.Preconditions{UID: &uid}))
		})
		if err != nil {
			return nil, false, fmt.Errorf("delete organization resources: %w", err)
		}
	}
	return &tenant, empty, nil
}

// abandonedReads are the only POST routes that serve a workspace on an
// abandoned cluster. They read what the control plane stores and never call the
// cluster, unlike every other watch.
var abandonedReads = map[string]bool{
	"POST /api/agent/{agentName}/dashboard/{dashboardName}/query": true,
	"POST /api/event-trail-event":                                 true,
	"POST /api/workspace/health/watch":                            true,
}

// refuseRetired keeps the history of a deleted organization or an abandoned
// cluster read-only. Superadmins can still settle the clusters.
func (s *Service) refuseRetired(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, ok := requestAuthState(r.Context())
		reads := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
		if !ok || reads || auth.actorType == requestActorSystem || tenantRoute(r) {
			next.ServeHTTP(w, r)
			return
		}
		scope := gatewaydb.GatewayRetiredScopeParams{
			OrganizationID: auth.organizationID,
			WorkspaceID:    auth.workspaceID,
		}
		if auth.claims != nil {
			scope.OrganizationID, scope.WorkspaceID = auth.claims.OrganizationID, auth.claims.WorkspaceID
		}
		retired, err := s.db.queries.GatewayRetiredScope(r.Context(), scope)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("read retirement: %w", err)))
			return
		}
		route := chi.RouteContext(r.Context()).RoutePattern()
		switch {
		case retired.Organization && !strings.HasPrefix(route, "/api/cluster/"):
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "organization_deleted",
				"This organization is being deleted", errors.New("organization removal was requested")))
		case retired.Installation && !abandonedReads[r.Method+" "+route]:
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "cluster_abandoned",
				"This workspace's cluster was abandoned. Its history is read-only", errors.New("installation was abandoned")))
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func clusterRemoval(row gatewaydb.GatewayListClustersRow) *gatewayapi.ClusterRemoval {
	if !row.RemovalRequestedAt.Valid {
		return nil
	}
	view := &gatewayapi.ClusterRemoval{
		State:       gatewayapi.ClusterRemovalPending,
		RequestedAt: row.RemovalRequestedAt.Time,
	}
	switch {
	case row.RemovalCompletedAt.Valid:
		view.State = gatewayapi.ClusterRemovalDeleted
		view.FinishedAt = &row.RemovalCompletedAt.Time
	case row.RemovalAbandonedAt.Valid:
		view.State = gatewayapi.ClusterRemovalAbandoned
		view.FinishedAt = &row.RemovalAbandonedAt.Time
	case row.RemovalProblem.String != "":
		view.Message = &row.RemovalProblem.String
	}
	return view
}
