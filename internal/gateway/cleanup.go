package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type dashboardRetentionArgs struct{}
type eventTrailRetentionArgs struct{}

// Kind identifies the minute dashboard sweep.
func (dashboardRetentionArgs) Kind() string { return "dashboard_retention" }

// Kind identifies the daily event trail sweep.
func (eventTrailRetentionArgs) Kind() string { return "event_trail_retention" }

func (s *Service) startCleanup(ctx context.Context) error {
	workers := river.NewWorkers()
	river.AddWorker(workers, &deleteAgentWorker{service: s})
	river.AddWorker(workers, &cleanupRequestWorker{service: s})
	river.AddWorker(workers, river.WorkFunc(s.sweepStepFiles))
	river.AddWorker(workers, river.WorkFunc(func(ctx context.Context, _ *river.Job[dashboardRetentionArgs]) error {
		return s.sweepDashboards(ctx)
	}))
	river.AddWorker(workers, river.WorkFunc(s.runDailyRetention))

	// A new sweep can replace a missed tick. Keep retries and snoozed work unique across leader changes.
	retention := river.InsertOpts{
		Queue:       "cleanup",
		MaxAttempts: 5,
		UniqueOpts: river.UniqueOpts{
			ByState: []rivertype.JobState{
				rivertype.JobStateAvailable,
				rivertype.JobStatePending,
				rivertype.JobStateRunning,
				rivertype.JobStateRetryable,
				rivertype.JobStateScheduled,
			},
		},
	}
	files := retention
	files.Queue = "files"
	onStart := &river.PeriodicJobOpts{RunOnStart: true}
	client, err := river.NewClient(riverpgxv5.New(s.db.pool), &river.Config{
		Workers: workers,
		Queues: map[string]river.QueueConfig{
			"cleanup": {MaxWorkers: 1},
			"files":   {MaxWorkers: 1},
		},
		PeriodicJobs: []*river.PeriodicJob{
			river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) {
				return dashboardRetentionArgs{}, &retention
			}, onStart),
			river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour), func() (river.JobArgs, *river.InsertOpts) {
				return eventTrailRetentionArgs{}, &retention
			}, onStart),
			river.NewPeriodicJob(river.PeriodicInterval(time.Minute), func() (river.JobArgs, *river.InsertOpts) {
				return stepFileArgs{}, &files
			}, onStart),
		},
		JobTimeout:           30 * time.Second,
		RescueStuckJobsAfter: 2 * time.Minute,
		SoftStopTimeout:      15 * time.Second,
		Logger:               slog.Default(),
		// Incomplete requests and deleting agents keep their job IDs for operator retries.
		CancelledJobRetentionPeriod: -1,
		DiscardedJobRetentionPeriod: -1,
	})
	if err != nil {
		return err
	}
	s.cleanup = client
	return client.Start(ctx)
}

func (s *Service) runDailyRetention(ctx context.Context, _ *river.Job[eventTrailRetentionArgs]) error {
	// Keep deletion jobs for operator retries. One batch covers a day of failed minute sweeps.
	expired := river.NewJobDeleteManyParams().
		Kinds(dashboardRetentionArgs{}.Kind(), eventTrailRetentionArgs{}.Kind(), stepFileArgs{}.Kind()).
		States(rivertype.JobStateCancelled, rivertype.JobStateDiscarded).
		Where("finalized_at < @cutoff", river.NamedArgs{"cutoff": time.Now().Add(-7 * 24 * time.Hour)}).
		First(3000)
	_, jobsErr := s.cleanup.JobDeleteMany(ctx, expired)
	eventsErr := s.sweepEventTrail(ctx)
	return errors.Join(jobsErr, eventsErr)
}

type cleanupRequestArgs struct {
	OrganizationID string `json:"organization_id"`
	RequestID      string `json:"request_id"`
}

// Kind identifies the cleanup requests submitted by web.
func (cleanupRequestArgs) Kind() string { return "cleanup_request" }

type cleanupRequestWorker struct {
	river.WorkerDefaults[cleanupRequestArgs]
	service *Service
}

// Work completes a request only after every affected agent has been purged.
func (w *cleanupRequestWorker) Work(ctx context.Context, job *river.Job[cleanupRequestArgs]) error {
	s := w.service
	key := gatewaydb.GatewayGetCleanupRequestParams{
		ID:             job.Args.RequestID,
		OrganizationID: job.Args.OrganizationID,
		JobID:          job.ID,
	}
	request, err := s.db.queries.GatewayGetCleanupRequest(ctx, key)
	if err != nil {
		return fmt.Errorf("load cleanup request %q: %w", key.ID, err)
	}
	if request.CompletedAt.Valid {
		return nil
	}

	switch request.Operation {
	case gatewaydb.DestructiveOperationWorkspaceDelete:
		err = s.cleanupWorkspace(ctx, key, request.TargetID)
	case gatewaydb.DestructiveOperationMembershipDisable,
		gatewaydb.DestructiveOperationMembershipRemove,
		gatewaydb.DestructiveOperationTeamDelete,
		gatewaydb.DestructiveOperationRoleReduce,
		gatewaydb.DestructiveOperationAccessRevoke:
		err = s.cleanupRequestAgents(ctx, key, request.CreatedAt.Time)
	default:
		return fmt.Errorf("unsupported cleanup operation %q", request.Operation)
	}
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		_, err := gatewaydb.New(tx).GatewayCompleteCleanupRequest(ctx, gatewaydb.GatewayCompleteCleanupRequestParams(key))
		if err != nil {
			return err
		}
		return completeCleanupJob(ctx, tx, job)
	})
}

func completeCleanupJob[T river.JobArgs](ctx context.Context, tx pgx.Tx, job *river.Job[T]) error {
	// River can return the unchanged row if a rescue ended this attempt.
	completed, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job)
	if err != nil {
		return err
	}
	if completed.State != rivertype.JobStateCompleted || completed.Attempt != job.Attempt {
		return fmt.Errorf("cleanup job %d lost attempt %d", job.ID, job.Attempt)
	}
	return nil
}

func (s *Service) cleanupRequestAgents(ctx context.Context, key gatewaydb.GatewayGetCleanupRequestParams, notAfter time.Time) error {
	agents, err := s.db.queries.GatewayListCleanupTargets(ctx, gatewaydb.GatewayListCleanupTargetsParams(key))
	if err != nil || len(agents) == 0 {
		return err
	}

	deadline := time.Now().Add(5 * time.Second)
	children := make([]int64, 0, len(agents))
	for _, agent := range agents {
		if agent.DeletionJobID.Valid {
			children = append(children, agent.DeletionJobID.Int64)
			continue
		}
		err := s.requestAgentCleanup(ctx, agent.TenantNamespace, agent.AgentName, false, notAfter)
		if err != nil {
			return fmt.Errorf("queue agent %q cleanup: %w", agent.AgentName, err)
		}
		if time.Now().After(deadline) {
			return river.JobSnooze(time.Second)
		}
	}

	if len(children) > 0 {
		params := river.NewJobListParams().IDs(children...).States(rivertype.JobStateDiscarded, rivertype.JobStateCancelled).First(1)
		failed, err := s.cleanup.JobList(ctx, params)
		if err != nil {
			return err
		}
		if len(failed.Jobs) > 0 {
			return fmt.Errorf("agent deletion job %d is %s", failed.Jobs[0].ID, failed.Jobs[0].State)
		}
	}
	// The children share this queue's single worker slot.
	return river.JobSnooze(2 * time.Second)
}

func (s *Service) cleanupWorkspace(ctx context.Context, key gatewaydb.GatewayGetCleanupRequestParams, workspaceID string) error {
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             workspaceID,
		OrganizationID: key.OrganizationID,
	})
	if err != nil {
		return fmt.Errorf("get Workspace %q for cleanup: %w", workspaceID, err)
	}
	if !workspace.DeletedAt.Valid {
		return errors.New("cannot clean up an active workspace")
	}
	revoke := gatewaydb.GatewayRevokeWorkspaceCopilotStudioIntegrationsParams{
		WorkspaceID:    workspace.ID,
		OrganizationID: key.OrganizationID,
	}
	err = s.db.queries.GatewayRevokeWorkspaceCopilotStudioIntegrations(ctx, revoke)
	if err != nil {
		return fmt.Errorf("revoke Workspace %q integrations: %w", workspace.ID, err)
	}

	var object agentzv1alpha1.Workspace
	err = s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKey{Name: workspace.Namespace}, &object)
	missing := apierrors.IsNotFound(err)
	if err != nil && !missing {
		return fmt.Errorf("get Workspace %q: %w", workspace.Namespace, err)
	}
	if !missing && (object.Spec.WorkspaceID != workspace.ID || object.Spec.OrganizationID != workspace.OrganizationID) {
		return errors.New("workspace resource identity conflicts with database state")
	}

	if err := s.cleanupRequestAgents(ctx, key, time.Time{}); err != nil {
		return err
	}
	if missing {
		return nil
	}
	if !object.DeletionTimestamp.IsZero() {
		return river.JobSnooze(2 * time.Second)
	}
	policy := ctrlclient.PropagationPolicy(metav1.DeletePropagationForeground)
	err = s.kube.client.Delete(ctx, &object, ctrlclient.Preconditions{UID: &object.UID}, policy)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete Workspace %q: %w", workspace.Namespace, err)
	}
	return river.JobSnooze(2 * time.Second)
}
