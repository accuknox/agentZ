package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
	corev1 "k8s.io/api/core/v1"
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
	river.AddWorker(workers, river.WorkFunc(s.receivePendingResults))
	river.AddWorker(workers, river.WorkFunc(s.repairConfigurations))
	river.AddWorker(workers, river.WorkFunc(s.sweepDashboards))
	river.AddWorker(workers, river.WorkFunc(s.runDailyRetention))
	river.AddWorker(workers, river.WorkFunc(s.retireWorkerIdentity))
	river.AddWorker(workers, river.WorkFunc(s.retireInstallation))
	river.AddWorker(workers, river.WorkFunc(s.retireOrganization))
	river.AddWorker(workers, river.WorkFunc(s.purgeExternalAgent))
	river.AddWorker(workers, river.WorkFunc(s.provisionWorkerWorkspace))
	river.AddWorker(workers, river.WorkFunc(s.finishInheritance))
	river.AddWorker(workers, river.WorkFunc(s.deliverRunStop))
	river.AddWorker(workers, &credentialWorker{service: s})
	river.AddWorker(workers, river.WorkFunc(s.registerRecipientKey))
	river.AddWorker(workers, river.WorkFunc(s.retireRecipientKey))
	river.AddWorker(workers, river.WorkFunc(s.deliverScheduleRestrictions))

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
	configuration := retention
	configuration.Queue = clusterQueue
	files := retention
	files.Queue = "files"
	onStart := &river.PeriodicJobOpts{RunOnStart: true}
	client, err := river.NewClient(riverpgxv5.New(s.db.pool), &river.Config{
		Workers: workers,
		Queues: map[string]river.QueueConfig{
			"cleanup":    {MaxWorkers: 1},
			"files":      {MaxWorkers: 1},
			clusterQueue: {MaxWorkers: 4},
		},
		PeriodicJobs: []*river.PeriodicJob{
			river.NewPeriodicJob(
				river.PeriodicInterval(10*time.Second),
				func() (river.JobArgs, *river.InsertOpts) {
					return pendingResultsArgs{}, &configuration
				},
				onStart,
			),
			river.NewPeriodicJob(
				river.PeriodicInterval(time.Minute),
				func() (river.JobArgs, *river.InsertOpts) {
					return configurationRepairArgs{}, &configuration
				},
				onStart,
			),
			river.NewPeriodicJob(
				river.PeriodicInterval(time.Minute),
				func() (river.JobArgs, *river.InsertOpts) {
					return dashboardRetentionArgs{}, &retention
				},
				onStart,
			),
			river.NewPeriodicJob(
				river.PeriodicInterval(24*time.Hour),
				func() (river.JobArgs, *river.InsertOpts) {
					return eventTrailRetentionArgs{}, &retention
				},
				onStart,
			),
			river.NewPeriodicJob(
				river.PeriodicInterval(time.Minute),
				func() (river.JobArgs, *river.InsertOpts) {
					return stepFileArgs{}, &files
				},
				onStart,
			),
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
		Kinds(
			pendingResultsArgs{}.Kind(), configurationRepairArgs{}.Kind(), dashboardRetentionArgs{}.Kind(),
			eventTrailRetentionArgs{}.Kind(), stepFileArgs{}.Kind(),
		).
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
		abandoned, abandonErr := s.abandonWorkspaceRemoval(ctx, key.OrganizationID, request.TargetID)
		if abandonErr != nil || abandoned {
			return abandonErr
		}
		err = s.cleanupWorkspace(ctx, key, request.TargetID, request.ActorID)
	case gatewaydb.DestructiveOperationMembershipDisable,
		gatewaydb.DestructiveOperationMembershipRemove,
		gatewaydb.DestructiveOperationTeamDelete,
		gatewaydb.DestructiveOperationRoleReduce,
		gatewaydb.DestructiveOperationAccessRevoke:
		err = s.cleanupRequestAgents(ctx, key, request.CreatedAt.Time, nil)
	default:
		return fmt.Errorf("unsupported cleanup operation %q", request.Operation)
	}
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		if request.Operation == gatewaydb.DestructiveOperationWorkspaceDelete {
			// Abandonment can win while the last worker reply is in flight.
			if _, err := q.GatewayLockOrganization(ctx, key.OrganizationID); err != nil {
				return err
			}
			removal, err := q.GatewayWorkspaceRemoval(ctx, gatewaydb.GatewayWorkspaceRemovalParams{
				WorkspaceID:    request.TargetID,
				OrganizationID: key.OrganizationID,
			})
			if err != nil || removal.Phase == "abandoned" {
				return err
			}
			finish := gatewaydb.GatewayFinishWorkspaceRemovalParams{
				WorkspaceID:    request.TargetID,
				OrganizationID: key.OrganizationID,
			}
			if err := q.GatewayFinishWorkspaceRemoval(ctx, finish); err != nil {
				return err
			}
			event := workspaceEventTrail{
				organizationID: key.OrganizationID,
				workspaceID:    request.TargetID,
				actorType:      gatewaydb.EventTrailActorSystem,
				action:         "workspace.delete",
				result:         gatewaydb.EventTrailResultSucceeded,
			}
			if err := createWorkspaceEventTrail(ctx, q, event); err != nil {
				return err
			}
		}
		_, err := q.GatewayCompleteCleanupRequest(ctx, gatewaydb.GatewayCompleteCleanupRequestParams(key))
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

type cleanupAgent struct {
	Name       string
	UID        string
	ResourceID string    `json:"resource_id"`
	CreatedAt  time.Time `json:"created_at"`
}

type cleanupSnapshot struct {
	Agents []cleanupAgent
}

func (s *Service) cleanupRequestAgents(ctx context.Context, key gatewaydb.GatewayGetCleanupRequestParams, notAfter time.Time, removal *gatewaydb.WorkspaceRemoval) error {
	agents, err := s.db.queries.GatewayListCleanupTargets(ctx, gatewaydb.GatewayListCleanupTargetsParams(key))
	if err != nil || len(agents) == 0 {
		return err
	}

	var original map[string]gatewaydb.Agent
	if removal != nil {
		var frozen cleanupSnapshot
		if err := json.Unmarshal(removal.Evidence, &frozen); err != nil {
			return err
		}
		original = make(map[string]gatewaydb.Agent, len(frozen.Agents))
		for _, a := range frozen.Agents {
			original[a.Name] = gatewaydb.Agent{
				TenantNamespace: removal.Namespace,
				AgentName:       a.Name,
				CreatedAt:       a.CreatedAt,
				KubernetesUid:   a.UID,
				ResourceID:      a.ResourceID,
			}
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	children := make([]int64, 0, len(agents))
	for _, agent := range agents {
		if agent.DeletionJobID.Valid {
			children = append(children, agent.DeletionJobID.Int64)
			continue
		}
		row, known := original[agent.AgentName]
		switch {
		case removal == nil:
			err = s.requestAgentCleanup(ctx, agent.TenantNamespace, agent.AgentName, false, notAfter)
		case !known || row.TenantNamespace != agent.TenantNamespace:
			return errors.New("agent does not belong to the workspace removal")
		default:
			err = s.queueAgentCleanup(ctx, row)
		}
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

func (s *Service) cleanupWorkspace(ctx context.Context, key gatewaydb.GatewayGetCleanupRequestParams, workspaceID, actor string) error {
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
	removal, err := s.db.queries.GatewayWorkspaceRemoval(ctx, gatewaydb.GatewayWorkspaceRemovalParams{
		WorkspaceID:    workspace.ID,
		OrganizationID: key.OrganizationID,
	})
	if err != nil {
		return fmt.Errorf("verify workspace removal identity: %w", err)
	}
	if removal.Phase == "requested" {
		err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
			q := gatewaydb.New(tx)
			err := q.GatewayRevokeWorkspaceCopilotStudioIntegrations(ctx, gatewaydb.GatewayRevokeWorkspaceCopilotStudioIntegrationsParams{
				WorkspaceID:    workspace.ID,
				OrganizationID: key.OrganizationID,
			})
			if err != nil {
				return err
			}
			next := "agents"
			if workspace.InstallationID.Valid {
				err := s.withdrawOwnedCredentials(ctx, tx, workspaceCredentialOwner(workspace, ""))
				if err != nil {
					return err
				}
				next = "work"
			}
			_, err = q.GatewayAdvanceWorkspaceRemoval(ctx, gatewaydb.GatewayAdvanceWorkspaceRemovalParams{
				WorkspaceID: workspace.ID,
				Phase:       removal.Phase,
				NextPhase:   next,
				Uid:         removal.Uid,
			})
			return err
		})
		if err != nil {
			return err
		}
		return river.JobSnooze(time.Second)
	}
	if workspace.InstallationID.Valid {
		if removal.Phase != "agents" {
			return s.removeWorkerWorkspace(ctx, workspace, removal, actor)
		}
		if err := s.cleanupRequestAgents(ctx, key, time.Time{}, &removal); err != nil {
			return err
		}
		_, err = s.db.queries.GatewayAdvanceWorkspaceRemoval(ctx, gatewaydb.GatewayAdvanceWorkspaceRemovalParams{
			WorkspaceID: workspace.ID,
			Phase:       removal.Phase,
			NextPhase:   "resources",
			Uid:         removal.Uid,
		})
		if err != nil {
			return err
		}
		return river.JobSnooze(time.Second)
	}

	var object agentzv1alpha1.Workspace
	err = s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKey{Name: workspace.Namespace}, &object)
	missing := apierrors.IsNotFound(err)
	if err != nil && !missing {
		return fmt.Errorf("get Workspace %q: %w", workspace.Namespace, err)
	}
	same := object.Spec.WorkspaceID == workspace.ID && object.Spec.OrganizationID == workspace.OrganizationID &&
		(removal.Uid == "" || removal.Uid == string(object.UID))
	if !missing && !same {
		return errors.New("workspace resource identity conflicts with database state")
	}

	if !missing && removal.Uid == "" {
		_, err = s.db.queries.GatewayAdvanceWorkspaceRemoval(ctx, gatewaydb.GatewayAdvanceWorkspaceRemovalParams{
			WorkspaceID: workspace.ID,
			Phase:       removal.Phase,
			NextPhase:   removal.Phase,
			Uid:         string(object.UID),
		})
		if err != nil {
			return err
		}
		return river.JobSnooze(time.Second)
	}
	if missing {
		err := s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKey{Name: workspace.Namespace}, &corev1.Namespace{})
		if err == nil {
			return river.JobSnooze(2 * time.Second)
		}
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("verify workspace namespace removal: %w", err)
		}
	}
	if err := s.cleanupRequestAgents(ctx, key, time.Time{}, nil); err != nil || missing {
		return err
	}
	if !object.DeletionTimestamp.IsZero() {
		return river.JobSnooze(2 * time.Second)
	}
	policy := ctrlclient.PropagationPolicy(metav1.DeletePropagationForeground)
	err = s.kube.client.Delete(ctx, &object, ctrlclient.Preconditions{UID: &object.UID}, policy)
	if ctrlclient.IgnoreNotFound(err) != nil {
		return fmt.Errorf("delete Workspace %q: %w", workspace.Namespace, err)
	}
	return river.JobSnooze(2 * time.Second)
}
