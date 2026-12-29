package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// DeleteAgent reserves the name until Kubernetes and PostgreSQL cleanup finish.
func (s *Service) DeleteAgent(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.DeleteAgentParams) {
	name, apiErr := validAgentName(agentName, "agentName")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ctx := r.Context()
	access, apiErr := s.resolveAgentAccess(ctx, name, authorization.OperationDeleteAgent)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	err := s.requestAgentDeletion(ctx, access, name, params.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errAgentNotFound
	}
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("delete agent", err))
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Service) requestAgentDeletion(ctx context.Context, access resourceAccess, name string, createdAt time.Time) error {
	agent, err := s.agentDeletionTarget(ctx, access.namespace, name, false)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db.workflows, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		locked, err := lockDeletionTarget(ctx, q, agent)
		if err != nil {
			return err
		}
		if locked.WorkspaceID != access.workspaceID || locked.OrganizationID != access.organizationID {
			return errAgentNotFound
		}
		if !locked.Agent.CreatedAt.Equal(createdAt) {
			return apiutil.Conflict("Agent was replaced. Refresh before deleting it", nil)
		}
		if locked.Agent.DeletingAt.Valid {
			return s.retryAgentDeletion(ctx, tx, locked)
		}
		workflows, err := workflowdb.New(tx).WorkflowLockDefinitions(ctx, workflowdb.WorkflowLockDefinitionsParams{
			TenantNamespace: access.namespace,
			AgentName:       name,
		})
		if err != nil {
			return err
		}
		if err := workflowstore.RequireUnlocked(workflows); err != nil {
			return err
		}
		blocked, err := q.GatewayHasLockedAgentChats(ctx, gatewaydb.GatewayHasLockedAgentChatsParams{
			WorkspaceID: access.workspaceID,
			AgentName:   name,
		})
		if err != nil {
			return err
		}
		if blocked {
			return apiutil.NewError(http.StatusConflict, "thread_locked", "Unlock this agent's chats before deleting it", nil)
		}
		owner, err := q.GatewayLockAgentOwner(ctx, gatewaydb.GatewayLockAgentOwnerParams{
			OrganizationID: access.organizationID,
			WorkspaceID:    access.workspaceID,
			AgentName:      name,
		})
		if err != nil {
			return err
		}
		auth, _ := requestAuthState(ctx)
		if auth.actorType != requestActorSystem {
			effective, err := authorization.New(q).Resolve(ctx, authorization.Subject{
				UserID:         access.userID,
				OrganizationID: access.organizationID,
			})
			if err != nil {
				return err
			}
			owned := authorization.Agent{Name: name, OwnerUserID: owner.OwnerUserID}
			capabilities, err := effective.AgentCapabilities(access.scope(), owned)
			if err != nil {
				return err
			}
			if !capabilities.Delete || !capabilities.Use {
				return resourceForbidden(errors.New("effective Agent permission is missing"))
			}
		}
		if err := s.enqueueAgentDeletion(ctx, tx, agent, locked); err != nil {
			return err
		}
		return createAgentEventTrail(ctx, q, agentEvent{
			access: access,
			name:   name,
			action: "agent.delete_requested",
			before: []gatewayapi.EventTrailField{
				{Field: gatewayapi.EventTrailFieldName, Value: name},
				{Field: gatewayapi.EventTrailFieldUserID, Value: owner.OwnerUserID},
				agentIdentity(agent),
			},
		})
	})
}

// Read the SQL generation before the live GET, then lock that same generation.
// A delete followed by a recreate between the two reads must not retarget a job.
func (s *Service) agentDeletionTarget(ctx context.Context, namespace, name string, missingOnly bool) (gatewaydb.Agent, error) {
	agent, err := s.db.queries.GatewayGetAgentForDeletion(ctx, gatewaydb.GatewayGetAgentForDeletionParams{
		TenantNamespace: namespace,
		AgentName:       name,
	})
	if err != nil || agent.DeletingAt.Valid {
		return agent, err
	}
	if missingOnly && agent.ResourceID != "" && agent.KubernetesUid == "" {
		// Its creation is still being resolved.
		return agent, pgx.ErrNoRows
	}
	if !missingOnly && agent.ResourceID != "" {
		// The row already names one agent, so its target need not be reachable.
		return agent, nil
	}
	var obj agentzv1alpha1.Agent
	key := client.ObjectKey{Namespace: namespace, Name: name}
	err = s.kube.authorityReader().Get(ctx, key, &obj)
	if apierrors.IsNotFound(err) {
		return agent, nil
	}
	if err != nil {
		return agent, err
	}
	if missingOnly {
		return agent, pgx.ErrNoRows
	}
	if obj.UID == "" || agent.KubernetesUid != "" && string(obj.UID) != agent.KubernetesUid {
		return agent, fmt.Errorf("cannot confirm agent %s identity", key)
	}
	agent.KubernetesUid = string(obj.UID)
	return agent, nil
}

func lockDeletionTarget(ctx context.Context, q *gatewaydb.Queries, agent gatewaydb.Agent) (gatewaydb.GatewayLockAgentDeletionRow, error) {
	return q.GatewayLockAgentDeletion(ctx, gatewaydb.GatewayLockAgentDeletionParams{
		TenantNamespace: agent.TenantNamespace,
		AgentName:       agent.AgentName,
		CreatedAt:       agent.CreatedAt,
	})
}

func (s *Service) requestAgentCleanup(ctx context.Context, namespace, name string, missingOnly bool, notAfter time.Time) error {
	agent, err := s.agentDeletionTarget(ctx, namespace, name, missingOnly)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !notAfter.IsZero() && agent.CreatedAt.After(notAfter) {
		return nil
	}
	if agent.DeletingAt.Valid {
		return nil
	}
	err = pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		locked, err := lockDeletionTarget(ctx, q, agent)
		if err != nil || locked.Agent.DeletingAt.Valid {
			return err
		}
		if !notAfter.IsZero() {
			// Membership cleanup removes ownership before scheduling this job.
			_, err = q.GatewayLockAgentOwner(ctx, gatewaydb.GatewayLockAgentOwnerParams{
				OrganizationID: locked.OrganizationID,
				WorkspaceID:    locked.WorkspaceID,
				AgentName:      name,
			})
			if err == nil {
				return pgx.ErrNoRows
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if err := s.enqueueAgentDeletion(ctx, tx, agent, locked); err != nil {
			return err
		}
		return recordAgentCleanup(ctx, q, locked.OrganizationID, locked.WorkspaceID, agent, "agent.delete_requested")
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// enqueueAgentDeletion records the deletion before its target hears of it. The
// row keeps the agent's slot until the job confirms its removal.
func (s *Service) enqueueAgentDeletion(ctx context.Context, tx pgx.Tx, agent gatewaydb.Agent, locked gatewaydb.GatewayLockAgentDeletionRow) error {
	args := deleteAgentArgs{Namespace: agent.TenantNamespace, Name: agent.AgentName}
	opts := &river.InsertOpts{Queue: "cleanup"}
	if locked.InstallationID.Valid {
		args.InstallationID = uuid.UUID(locked.InstallationID.Bytes).String()
		opts.Queue = clusterQueue
	}
	result, err := s.cleanup.InsertTx(ctx, tx, args, opts)
	if err != nil {
		return err
	}
	q := gatewaydb.New(tx)
	// A write that is still in flight can no longer activate the agent.
	err = q.GatewayRejectAgentChanges(ctx, gatewaydb.GatewayRejectAgentChangesParams{
		OrganizationID: locked.OrganizationID,
		WorkspaceID:    locked.WorkspaceID,
		Name:           agent.AgentName,
	})
	if err != nil {
		return err
	}
	if locked.InstallationID.Valid {
		access := resourceAccess{
			organizationID: locked.OrganizationID,
			workspaceID:    locked.WorkspaceID,
			installationID: args.InstallationID,
			userID:         "system",
		}
		if err := s.deleteWorkflowSchedules(ctx, tx, access, agent.AgentName, ""); err != nil {
			return err
		}
	}
	// The agent can have been bound since it was read.
	uid := cmp.Or(locked.Agent.KubernetesUid, agent.KubernetesUid)
	// An unbound agent has no credentials, and an empty UID would select those
	// of the whole workspace.
	if locked.InstallationID.Valid && uid != "" {
		err := s.withdrawOwnedCredentials(ctx, tx, gatewaydb.GatewayWithdrawOwnedCredentialsParams{
			OrganizationID: locked.OrganizationID,
			InstallationID: locked.InstallationID.Bytes,
			WorkspaceID:    locked.WorkspaceID,
			AgentUid:       pgtype.Text{String: uid, Valid: true},
		})
		if err != nil {
			return err
		}
	}
	return q.GatewayMarkAgentDeleting(ctx, gatewaydb.GatewayMarkAgentDeletingParams{
		Uid:             uid,
		JobID:           result.Job.ID,
		TenantNamespace: agent.TenantNamespace,
		AgentName:       agent.AgentName,
	})
}

// queueAgentCleanup deletes exactly the agent row describes.
func (s *Service) queueAgentCleanup(ctx context.Context, row gatewaydb.Agent) error {
	err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		locked, err := lockDeletionTarget(ctx, q, row)
		if err != nil || locked.Agent.DeletingAt.Valid {
			return err
		}
		replaced := row.KubernetesUid != "" && row.KubernetesUid != locked.Agent.KubernetesUid ||
			row.ResourceID != "" && row.ResourceID != locked.Agent.ResourceID
		if replaced {
			return errors.New("agent identity changed during cleanup")
		}
		if err := s.enqueueAgentDeletion(ctx, tx, row, locked); err != nil {
			return err
		}
		return recordAgentCleanup(ctx, q, locked.OrganizationID, locked.WorkspaceID, locked.Agent, "agent.delete_requested")
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

func (s *Service) retryAgentDeletion(ctx context.Context, tx pgx.Tx, locked gatewaydb.GatewayLockAgentDeletionRow) error {
	job, err := s.cleanup.JobGetTx(ctx, tx, locked.Agent.DeletionJobID.Int64)
	if errors.Is(err, rivertype.ErrNotFound) {
		return s.enqueueAgentDeletion(ctx, tx, locked.Agent, locked)
	}
	if err != nil {
		return err
	}
	if job.State == rivertype.JobStateDiscarded || job.State == rivertype.JobStateCancelled {
		_, err = s.cleanup.JobRetryTx(ctx, tx, job.ID)
	}
	return err
}

// unboundAgentWait outlasts any write that could still create an agent whose
// UID the control plane never learned.
const unboundAgentWait = time.Minute

// deleteAgentResources reports whether the agent's target still has to confirm
// its removal.
func (s *Service) deleteAgentResources(ctx context.Context, agent gatewaydb.Agent) (bool, error) {
	workspace, err := s.db.queries.GatewayGetNamespaceWorkspace(ctx, agent.TenantNamespace)
	if err != nil {
		return false, fmt.Errorf("get workspace of agent: %w", err)
	}
	access := placedAgentAccess(workspace)
	target, err := s.agentTarget(access)
	if err != nil {
		return false, err
	}
	call, cancel := context.WithTimeout(ctx, agentCallTimeout)
	defer cancel()
	deletion, err := target.Delete(call, &pb.AgentRef{
		Scope:      access.configurationScope(),
		Name:       agent.AgentName,
		Uid:        agent.KubernetesUid,
		ResourceId: agent.ResourceID,
	})
	if err != nil {
		return false, err
	}
	if agent.KubernetesUid == "" {
		waiting := agent.ResourceID != "" && time.Since(agent.CreatedAt) < unboundAgentWait
		return !deletion.Complete || waiting, nil
	}
	if !deletion.Complete || access.installationID == "" {
		return !deletion.Complete, nil
	}
	settled, err := s.credentialsSettled(ctx, workspace, agent.KubernetesUid)
	return !settled, err
}
