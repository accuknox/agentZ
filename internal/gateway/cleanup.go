package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type cleanupJobPayload struct {
	Operation   gatewaydb.DestructiveOperation `json:"operation"`
	OwnedAgents []cleanupAgent                 `json:"owned_agents"`
	WorkspaceID string                         `json:"workspace_id"`
}

type cleanupAgent struct {
	AgentName   string `json:"agent_name"`
	WorkspaceID string `json:"workspace_id"`
}

const (
	cleanupMaxAttempts = 8
	cleanupInterval    = 15 * time.Second
)

func (s *Service) runCleanupJobs(ctx context.Context) {
	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()

	for {
		s.drainCleanupJobs(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) drainCleanupJobs(ctx context.Context) {
	for {
		now := time.Now()
		token := fmt.Sprintf("gateway-%d", now.UnixNano())
		job, err := s.db.queries.GatewayClaimCleanupJob(ctx, gatewaydb.GatewayClaimCleanupJobParams{
			LeaseToken:     pgtype.Text{String: token, Valid: true},
			LeaseExpiresAt: pgtype.Timestamptz{Time: now.Add(2 * time.Minute), Valid: true},
			NowAt:          pgtype.Timestamptz{Time: now, Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "claim cleanup job", slog.Any("err", err))
			return
		}

		pending, err := s.processCleanupJob(ctx, job)
		result := cleanupJobResult(job, pending, err, time.Now())
		updated, err := s.db.queries.GatewayReleaseCleanupJob(ctx, result)
		if err != nil {
			slog.ErrorContext(ctx, "release cleanup job", slog.String("job_id", job.ID), slog.Any("err", err))
			continue
		}
		if updated == 0 {
			slog.WarnContext(ctx, "cleanup job lease lost", slog.String("job_id", job.ID))
		}
	}
}

func cleanupJobResult(job gatewaydb.CleanupJob, pending bool, err error, now time.Time) gatewaydb.GatewayReleaseCleanupJobParams {
	result := gatewaydb.GatewayReleaseCleanupJobParams{
		ID:            job.ID,
		LeaseToken:    job.LeaseToken,
		Attempts:      job.Attempts,
		NextAttemptAt: job.NextAttemptAt,
		UpdatedAt:     pgtype.Timestamptz{Time: now, Valid: true},
	}
	switch {
	case err != nil:
		result.LastError = pgtype.Text{String: err.Error(), Valid: true}
		result.State = gatewaydb.CleanupStateFailed
		if job.Attempts < cleanupMaxAttempts {
			result.State = gatewaydb.CleanupStateRetrying
			next := now.Add(time.Duration(job.Attempts) * time.Minute)
			result.NextAttemptAt = pgtype.Timestamptz{Time: next, Valid: true}
		}
	case pending:
		// Claiming a job increments attempts. Waiting on children is not a failure.
		result.Attempts--
		result.State = gatewaydb.CleanupStatePending
		result.NextAttemptAt = pgtype.Timestamptz{Time: now.Add(cleanupInterval), Valid: true}
	default:
		result.State = gatewaydb.CleanupStateSucceeded
		result.CompletedAt = result.UpdatedAt
	}
	return result
}

func (s *Service) processCleanupJob(ctx context.Context, job gatewaydb.CleanupJob) (bool, error) {
	var payload cleanupJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return false, fmt.Errorf("decode cleanup payload: %w", err)
	}
	if payload.Operation != job.Operation {
		return false, fmt.Errorf("cleanup payload operation %q does not match job operation %q", payload.Operation, job.Operation)
	}
	switch job.Operation {
	case gatewaydb.DestructiveOperationWorkspaceDelete:
		return s.processWorkspaceCleanup(ctx, job, payload)
	case gatewaydb.DestructiveOperationMembershipDisable,
		gatewaydb.DestructiveOperationMembershipRemove,
		gatewaydb.DestructiveOperationTeamDelete,
		gatewaydb.DestructiveOperationRoleReduce,
		gatewaydb.DestructiveOperationAccessRevoke:
	default:
		return false, fmt.Errorf("unsupported cleanup operation %q", job.Operation)
	}

	pending := false
	for _, agent := range payload.OwnedAgents {
		workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
			ID:             agent.WorkspaceID,
			OrganizationID: job.OrganizationID,
		})
		if err != nil {
			return false, fmt.Errorf("get workspace %q for cleanup: %w", agent.WorkspaceID, err)
		}
		wait, err := s.requestAgentCleanup(ctx, workspace.Namespace, agent.AgentName, false, job.CreatedAt.Time)
		if err != nil {
			return false, fmt.Errorf("queue Agent %q cleanup: %w", agent.AgentName, err)
		}
		pending = pending || wait
	}
	return pending, nil
}

func (s *Service) processWorkspaceCleanup(ctx context.Context, job gatewaydb.CleanupJob, payload cleanupJobPayload) (bool, error) {
	if payload.WorkspaceID == "" || payload.WorkspaceID != job.TargetID {
		return false, errors.New("workspace cleanup payload does not match its target")
	}
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             payload.WorkspaceID,
		OrganizationID: job.OrganizationID,
	})
	if err != nil {
		return false, fmt.Errorf("get Workspace %q for cleanup: %w", payload.WorkspaceID, err)
	}
	if !workspace.DeletedAt.Valid {
		return false, errors.New("cannot clean up an active workspace")
	}
	revoke := gatewaydb.GatewayRevokeWorkspaceCopilotStudioIntegrationsParams{
		WorkspaceID:    workspace.ID,
		OrganizationID: job.OrganizationID,
	}
	err = s.db.queries.GatewayRevokeWorkspaceCopilotStudioIntegrations(ctx, revoke)
	if err != nil {
		return false, fmt.Errorf("revoke Workspace %q integrations: %w", workspace.ID, err)
	}

	var object agentzv1alpha1.Workspace
	err = s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKey{Name: workspace.Namespace}, &object)
	missing := apierrors.IsNotFound(err)
	if err != nil && !missing {
		return false, fmt.Errorf("get Workspace %q: %w", workspace.Namespace, err)
	}
	if !missing && (object.Spec.WorkspaceID != workspace.ID || object.Spec.OrganizationID != workspace.OrganizationID) {
		return false, errors.New("workspace resource identity conflicts with database state")
	}

	agents, err := s.db.queries.GatewayListCleanupAgents(ctx, workspace.Namespace)
	if err != nil {
		return false, fmt.Errorf("list Workspace %q Agents: %w", workspace.Namespace, err)
	}
	for _, agent := range agents {
		if agent.Deleting {
			continue
		}
		_, err := s.requestAgentCleanup(ctx, workspace.Namespace, agent.AgentName, false, time.Time{})
		if err != nil {
			return false, fmt.Errorf("queue Agent %q cleanup: %w", agent.AgentName, err)
		}
	}
	if len(agents) > 0 {
		return true, nil
	}

	if missing {
		return false, nil
	}
	if !object.DeletionTimestamp.IsZero() {
		return true, nil
	}
	policy := ctrlclient.PropagationPolicy(metav1.DeletePropagationForeground)
	err = s.kube.client.Delete(ctx, &object, ctrlclient.Preconditions{UID: &object.UID}, policy)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("delete Workspace %q: %w", workspace.Namespace, err)
	}
	return true, nil
}
