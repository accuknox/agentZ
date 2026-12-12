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

const cleanupMaxAttempts = 8

func (s *Service) runCleanupJobs(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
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

		if err := s.processCleanupJob(ctx, job); err != nil {
			now = time.Now()
			if job.Attempts >= cleanupMaxAttempts {
				updated, failErr := s.db.queries.GatewayFailCleanupJob(ctx, gatewaydb.GatewayFailCleanupJobParams{
					FailedAt:   pgtype.Timestamptz{Time: now, Valid: true},
					LastError:  pgtype.Text{String: err.Error(), Valid: true},
					ID:         job.ID,
					LeaseToken: job.LeaseToken,
				})
				if failErr != nil {
					slog.ErrorContext(ctx, "fail cleanup job", slog.String("job_id", job.ID), slog.Any("err", failErr))
					continue
				}
				if updated == 0 {
					slog.WarnContext(ctx, "cleanup job lease lost", slog.String("job_id", job.ID))
				}
				continue
			}

			next := now.Add(time.Duration(job.Attempts) * time.Minute)
			updated, retryErr := s.db.queries.GatewayRetryCleanupJob(ctx, gatewaydb.GatewayRetryCleanupJobParams{
				NextAttemptAt: pgtype.Timestamptz{Time: next, Valid: true},
				LastError:     pgtype.Text{String: err.Error(), Valid: true},
				UpdatedAt:     pgtype.Timestamptz{Time: now, Valid: true},
				ID:            job.ID,
				LeaseToken:    job.LeaseToken,
			})
			if retryErr != nil {
				slog.ErrorContext(ctx, "retry cleanup job", slog.String("job_id", job.ID), slog.Any("err", retryErr))
				continue
			}
			if updated == 0 {
				slog.WarnContext(ctx, "cleanup job lease lost", slog.String("job_id", job.ID))
			}
			continue
		}

		updated, err := s.db.queries.GatewayCompleteCleanupJob(ctx, gatewaydb.GatewayCompleteCleanupJobParams{
			CompletedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
			ID:          job.ID,
			LeaseToken:  job.LeaseToken,
		})
		if err != nil {
			slog.ErrorContext(ctx, "complete cleanup job", slog.String("job_id", job.ID), slog.Any("err", err))
			continue
		}
		if updated == 0 {
			slog.WarnContext(ctx, "cleanup job lease lost", slog.String("job_id", job.ID))
		}
	}
}

func (s *Service) processCleanupJob(ctx context.Context, job gatewaydb.CleanupJob) error {
	var payload cleanupJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return fmt.Errorf("decode cleanup payload: %w", err)
	}
	if payload.Operation != job.Operation {
		return fmt.Errorf("cleanup payload operation %q does not match job operation %q", payload.Operation, job.Operation)
	}
	if job.Operation == gatewaydb.DestructiveOperationWorkspaceDelete {
		return s.processWorkspaceCleanup(ctx, job, payload)
	}
	switch job.Operation {
	case gatewaydb.DestructiveOperationMembershipDisable,
		gatewaydb.DestructiveOperationMembershipRemove,
		gatewaydb.DestructiveOperationTeamDelete,
		gatewaydb.DestructiveOperationRoleReduce,
		gatewaydb.DestructiveOperationAccessRevoke:
	default:
		return fmt.Errorf("unsupported cleanup operation %q", job.Operation)
	}

	for _, agent := range payload.OwnedAgents {
		workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
			ID:             agent.WorkspaceID,
			OrganizationID: job.OrganizationID,
		})
		if err != nil {
			return fmt.Errorf("get workspace %q for cleanup: %w", agent.WorkspaceID, err)
		}

		inNamespace := ctrlclient.InNamespace(workspace.Namespace)
		schedules := &agentzv1alpha1.WorkflowScheduleList{}
		if err := s.kube.client.List(ctx, schedules, inNamespace); err != nil {
			return fmt.Errorf("list Agent %q WorkflowSchedules: %w", agent.AgentName, err)
		}
		for i := range schedules.Items {
			if schedules.Items[i].Spec.AgentName != agent.AgentName {
				continue
			}
			err = s.kube.client.Delete(ctx, &schedules.Items[i], ctrlclient.PropagationPolicy(metav1.DeletePropagationBackground))
			if err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete Agent %q WorkflowSchedule %q: %w", agent.AgentName, schedules.Items[i].Name, err)
			}
		}

		runs := &agentzv1alpha1.WorkflowRunList{}
		if err := s.kube.client.List(ctx, runs, inNamespace); err != nil {
			return fmt.Errorf("list Agent %q WorkflowRuns: %w", agent.AgentName, err)
		}
		for i := range runs.Items {
			if runs.Items[i].Spec.AgentName != agent.AgentName {
				continue
			}
			err = s.kube.client.Delete(ctx, &runs.Items[i], ctrlclient.PropagationPolicy(metav1.DeletePropagationBackground))
			if err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete Agent %q WorkflowRun %q: %w", agent.AgentName, runs.Items[i].Name, err)
			}
		}

		agentObject := &agentzv1alpha1.Agent{}
		agentObject.Namespace, agentObject.Name = workspace.Namespace, agent.AgentName
		err = s.kube.client.Delete(ctx, agentObject, ctrlclient.PropagationPolicy(metav1.DeletePropagationForeground))
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete Agent %q: %w", agent.AgentName, err)
		}
		err = s.deleteAgentSecretResources(ctx, workspace.Namespace, agent.AgentName)
		if err != nil {
			return fmt.Errorf("delete Agent %q secrets: %w", agent.AgentName, err)
		}

		schedules = &agentzv1alpha1.WorkflowScheduleList{}
		if err := s.kube.client.List(ctx, schedules, inNamespace); err != nil {
			return fmt.Errorf("confirm Agent %q WorkflowSchedule cleanup: %w", agent.AgentName, err)
		}
		for i := range schedules.Items {
			if schedules.Items[i].Spec.AgentName == agent.AgentName {
				return fmt.Errorf("agent %q WorkflowSchedule %q cleanup is pending", agent.AgentName, schedules.Items[i].Name)
			}
		}

		runs = &agentzv1alpha1.WorkflowRunList{}
		if err := s.kube.client.List(ctx, runs, inNamespace); err != nil {
			return fmt.Errorf("confirm Agent %q WorkflowRun cleanup: %w", agent.AgentName, err)
		}
		for i := range runs.Items {
			if runs.Items[i].Spec.AgentName == agent.AgentName {
				return fmt.Errorf("agent %q WorkflowRun %q cleanup is pending", agent.AgentName, runs.Items[i].Name)
			}
		}

		err = s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKeyFromObject(agentObject), agentObject)
		if err == nil {
			return fmt.Errorf("agent %q cleanup is pending", agent.AgentName)
		}
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("confirm Agent %q cleanup: %w", agent.AgentName, err)
		}

		secrets, err := s.listAgentSecrets(ctx, workspace.Namespace, agent.AgentName)
		if err != nil {
			return fmt.Errorf("confirm Agent %q secret cleanup: %w", agent.AgentName, err)
		}
		if len(secrets) != 0 {
			return fmt.Errorf("agent %q secret cleanup is pending", agent.AgentName)
		}

		_, err = s.db.queries.GatewayDeleteAgent(ctx, gatewaydb.GatewayDeleteAgentParams{
			TenantNamespace: workspace.Namespace,
			AgentName:       agent.AgentName,
		})
		if err != nil {
			return fmt.Errorf("delete Agent %q row: %w", agent.AgentName, err)
		}
	}
	return nil
}

func (s *Service) processWorkspaceCleanup(ctx context.Context, job gatewaydb.CleanupJob, payload cleanupJobPayload) error {
	if payload.WorkspaceID == "" || payload.WorkspaceID != job.TargetID {
		return errors.New("workspace cleanup payload does not match its target")
	}
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             payload.WorkspaceID,
		OrganizationID: job.OrganizationID,
	})
	if err != nil {
		return fmt.Errorf("get Workspace %q for cleanup: %w", payload.WorkspaceID, err)
	}
	revoke := gatewaydb.GatewayRevokeWorkspaceCopilotStudioIntegrationsParams{
		WorkspaceID:    workspace.ID,
		OrganizationID: job.OrganizationID,
	}
	err = s.db.queries.GatewayRevokeWorkspaceCopilotStudioIntegrations(ctx, revoke)
	if err != nil {
		return fmt.Errorf("revoke Workspace %q integrations: %w", workspace.ID, err)
	}
	workspaceObject := &agentzv1alpha1.Workspace{}
	workspaceObject.Name = workspace.Namespace
	err = s.kube.client.Delete(ctx, workspaceObject, ctrlclient.PropagationPolicy(metav1.DeletePropagationForeground))
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete Workspace %q: %w", workspace.Namespace, err)
	}
	err = s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKeyFromObject(workspaceObject), workspaceObject)
	if err == nil {
		return fmt.Errorf("workspace %q cleanup is pending", workspace.Namespace)
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("confirm Workspace %q cleanup: %w", workspace.Namespace, err)
	}
	_, err = s.db.queries.GatewayDeleteWorkspaceAgents(ctx, workspace.Namespace)
	if err != nil {
		return fmt.Errorf("delete Workspace %q Agent rows: %w", workspace.Namespace, err)
	}
	return nil
}
