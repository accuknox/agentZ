package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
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
			return s.retryAgentDeletion(ctx, tx, locked.Agent)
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
			scope := authorization.Scope{
				OrganizationID: access.organizationID,
				WorkspaceID:    access.workspaceID,
			}
			capabilities, err := effective.AgentCapabilities(scope, authorization.Agent{Name: name, OwnerUserID: owner.OwnerUserID})
			if err != nil {
				return err
			}
			if !capabilities.Delete || !capabilities.Use {
				return resourceForbidden(errors.New("effective Agent permission is missing"))
			}
		}
		if err := s.enqueueAgentDeletion(ctx, tx, agent); err != nil {
			return err
		}
		return createAgentEventTrail(ctx, q, agentEvent{
			access: access,
			name:   name,
			action: "agent.delete_requested",
			before: []gatewayapi.EventTrailField{
				{Field: gatewayapi.EventTrailFieldName, Value: name},
				{Field: gatewayapi.EventTrailFieldUserID, Value: owner.OwnerUserID},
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

func (s *Service) requestAgentCleanup(ctx context.Context, namespace, name string, missingOnly bool, notAfter time.Time) (bool, error) {
	agent, err := s.agentDeletionTarget(ctx, namespace, name, missingOnly)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !notAfter.IsZero() && agent.CreatedAt.After(notAfter) {
		return false, nil
	}
	if agent.DeletingAt.Valid {
		return true, nil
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
		if err := s.enqueueAgentDeletion(ctx, tx, agent); err != nil {
			return err
		}
		return recordAgentCleanup(ctx, q, locked.OrganizationID, locked.WorkspaceID, name, "agent.delete_requested")
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) enqueueAgentDeletion(ctx context.Context, tx pgx.Tx, agent gatewaydb.Agent) error {
	args := deleteAgentArgs{Namespace: agent.TenantNamespace, Name: agent.AgentName}
	result, err := s.cleanup.InsertTx(ctx, tx, args, &river.InsertOpts{Queue: "cleanup"})
	if err != nil {
		return err
	}
	return gatewaydb.New(tx).GatewayMarkAgentDeleting(ctx, gatewaydb.GatewayMarkAgentDeletingParams{
		Uid:             agent.KubernetesUid,
		JobID:           result.Job.ID,
		TenantNamespace: agent.TenantNamespace,
		AgentName:       agent.AgentName,
	})
}

func (s *Service) retryAgentDeletion(ctx context.Context, tx pgx.Tx, agent gatewaydb.Agent) error {
	job, err := s.cleanup.JobGetTx(ctx, tx, agent.DeletionJobID.Int64)
	if errors.Is(err, rivertype.ErrNotFound) {
		return s.enqueueAgentDeletion(ctx, tx, agent)
	}
	if err != nil {
		return err
	}
	if job.State == rivertype.JobStateDiscarded || job.State == rivertype.JobStateCancelled {
		_, err = s.cleanup.JobRetryTx(ctx, tx, job.ID)
	}
	return err
}

// deleteAgentResources reports whether Kubernetes cleanup is still pending.
func (s *Service) deleteAgentResources(ctx context.Context, namespace, name string, uid types.UID) (bool, error) {
	live := s.kube.authorityReader()
	scope := client.InNamespace(namespace)

	// Secrets belong to the Tenant and reference the Agent by name. Snapshot
	// their UIDs before checking the Agent so a retry cannot follow a replacement.
	secrets, err := listAgentSecrets(ctx, live, namespace, name)
	if err != nil {
		return false, err
	}
	var agent agentzv1alpha1.Agent
	key := client.ObjectKey{Namespace: namespace, Name: name}
	err = live.Get(ctx, key, &agent)
	if err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}
	pending := err == nil
	if pending {
		if uid == "" || agent.UID != uid {
			return false, fmt.Errorf("agent %s has a different UID", key)
		}
		if agent.DeletionTimestamp.IsZero() {
			policy := client.PropagationPolicy(metav1.DeletePropagationForeground)
			err = s.kube.client.Delete(ctx, &agent, client.Preconditions{UID: &uid}, policy)
			if err != nil && !apierrors.IsNotFound(err) {
				return false, err
			}
		}
	}
	for i := range secrets {
		secret := &secrets[i]
		pending = true
		// Older Secrets need the controller to attach its OpenBao cleanup finalizer first.
		if !secret.DeletionTimestamp.IsZero() || !slices.Contains(secret.Finalizers, agentzv1alpha1.SecretFinalizer) {
			continue
		}
		err = s.kube.client.Delete(ctx, secret, client.Preconditions{UID: &secret.UID})
		if err != nil && !apierrors.IsNotFound(err) {
			return false, err
		}
	}
	if pending {
		return true, nil
	}

	// Schedules and runs have controller references. An Agent deleted outside
	// the gateway can disappear before garbage collection reaches its children.
	var schedules agentzv1alpha1.WorkflowScheduleList
	if err := live.List(ctx, &schedules, scope); err != nil {
		return false, err
	}
	for i := range schedules.Items {
		if schedules.Items[i].Spec.AgentName == name {
			return true, nil
		}
	}
	var runs agentzv1alpha1.WorkflowRunList
	if err := live.List(ctx, &runs, scope); err != nil {
		return false, err
	}
	for i := range runs.Items {
		if runs.Items[i].Spec.AgentName == name {
			return true, nil
		}
	}
	return false, nil
}
