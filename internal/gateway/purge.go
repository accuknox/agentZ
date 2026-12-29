package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	dashboarddb "github.com/accuknox/agentz/internal/gateway/dashboard/db"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
)

const purgeBatchSize = 1000

type deleteAgentArgs struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// InstallationID wakes the job when its cluster reconnects.
	InstallationID string `json:"installation_id,omitempty"`
}

// Kind identifies the job that deletes one agent.
func (deleteAgentArgs) Kind() string { return "delete_agent" }

type deleteAgentWorker struct {
	river.WorkerDefaults[deleteAgentArgs]
	service *Service
}

func (w *deleteAgentWorker) preparePurge(ctx context.Context, job *river.Job[deleteAgentArgs]) (gatewaydb.Agent, error) {
	s := w.service
	key := agentSecretLock(job.Args.Namespace, job.Args.Name)
	q, release, err := lockGatewayResource(ctx, s.db.locks, key, false)
	if err != nil {
		return gatewaydb.Agent{}, err
	}
	defer release()
	agent, err := q.GatewayGetDeletingAgent(ctx, gatewaydb.GatewayGetDeletingAgentParams{
		TenantNamespace: job.Args.Namespace,
		AgentName:       job.Args.Name,
		JobID:           job.ID,
	})
	if err != nil {
		return gatewaydb.Agent{}, err
	}
	pending, err := s.deleteAgentResources(ctx, agent)
	workerFailed := err != nil && job.Args.InstallationID != ""
	if workerFailed && configurationError(err).Status >= http.StatusInternalServerError {
		// The cluster is away. The deletion stays pending and keeps its slot.
		return gatewaydb.Agent{}, river.JobSnooze(15 * time.Second)
	}
	if err != nil {
		return gatewaydb.Agent{}, err
	}
	if pending {
		return gatewaydb.Agent{}, river.JobSnooze(2 * time.Second)
	}
	return agent, nil
}

// Work removes an agent from its target, then purges its records.
func (w *deleteAgentWorker) Work(ctx context.Context, job *river.Job[deleteAgentArgs]) error {
	abandoned, err := w.service.installationAbandoned(ctx, job.Args.InstallationID)
	if err != nil || abandoned {
		// Nobody can confirm this deletion any more, so the agent's record stays.
		return err
	}
	agent, err := w.preparePurge(ctx, job)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	s := w.service
	deadline := time.Now().Add(5 * time.Second)
	// Seek past deleted index entries during this invocation. Committed
	// deletes are the only progress a retry needs.
	cursor := gatewaydb.GatewayLockPurgeTracesParams{
		TenantNamespace: agent.TenantNamespace,
		AgentName:       agent.AgentName,
		BatchSize:       purgeBatchSize,
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var done bool
		err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
			var err error
			done, err = purgeAgentBatch(ctx, tx, agent, &cursor)
			if err != nil || !done {
				return err
			}
			return completeCleanupJob(ctx, tx, job)
		})
		if err != nil || done {
			return err
		}
		if time.Now().After(deadline) {
			return river.JobSnooze(time.Second)
		}
	}
}

func purgeAgentBatch(ctx context.Context, tx pgx.Tx, agent gatewaydb.Agent, cursor *gatewaydb.GatewayLockPurgeTracesParams) (bool, error) {
	q := gatewaydb.New(tx)
	if err := q.GatewaySetPurgeLockTimeout(ctx); err != nil {
		return false, err
	}
	scope, err := q.GatewayLockPurgeAgent(ctx, gatewaydb.GatewayLockPurgeAgentParams{
		TenantNamespace: agent.TenantNamespace,
		AgentName:       agent.AgentName,
		JobID:           agent.DeletionJobID.Int64,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if scope.WorkspaceID == "" {
		return false, errors.New("agent purge requires a workspace")
	}

	if more, err := purgeTraces(ctx, q, cursor); err != nil || more {
		return false, err
	}
	batch := gatewaydb.GatewayPurgeAgentEventsParams{
		TenantNamespace: agent.TenantNamespace,
		AgentName:       agent.AgentName,
		BatchSize:       purgeBatchSize,
	}
	more, err := q.GatewayPurgeAgentEvents(ctx, batch)
	if err != nil || more {
		return false, err
	}

	more, err = q.GatewayPurgeAgentWorkflowHistory(ctx, gatewaydb.GatewayPurgeAgentWorkflowHistoryParams(batch))
	if err != nil || more {
		return false, err
	}
	wf := workflowdb.New(tx)
	more, err = wf.WorkflowPurgeAgentData(ctx, workflowdb.WorkflowPurgeAgentDataParams(batch))
	if err != nil || more {
		return false, err
	}
	n, err := wf.WorkflowPurgeAgentNodes(ctx, workflowdb.WorkflowPurgeAgentNodesParams(batch))
	if err != nil || n > 0 {
		return false, err
	}
	n, err = wf.WorkflowPurgeAgentDefinitions(ctx, workflowdb.WorkflowPurgeAgentDefinitionsParams(batch))
	if err != nil || n > 0 {
		return false, err
	}

	more, err = dashboarddb.New(tx).DashboardPurgeAgentRecords(ctx, dashboarddb.DashboardPurgeAgentRecordsParams{
		TenantNamespace: agent.TenantNamespace,
		WorkspaceID:     scope.WorkspaceID,
		AgentName:       agent.AgentName,
		BatchSize:       purgeBatchSize,
	})
	if err != nil || more {
		return false, err
	}

	chats := gatewaydb.GatewayPurgeAgentChatDataParams{
		WorkspaceID: scope.WorkspaceID,
		AgentName:   agent.AgentName,
		BatchSize:   purgeBatchSize,
	}
	n, err = q.GatewayPurgeStepDeliveries(ctx, gatewaydb.GatewayPurgeStepDeliveriesParams(chats))
	if err != nil || n > 0 {
		return false, err
	}
	more, err = q.GatewayPurgeAgentChatData(ctx, chats)
	if err != nil || more {
		return false, err
	}
	n, err = q.GatewayDeleteAgentChatSessions(ctx, gatewaydb.GatewayDeleteAgentChatSessionsParams(chats))
	if err != nil || n > 0 {
		return false, err
	}
	return true, finishAgentPurge(ctx, tx, agent, scope)
}

func purgeTraces(ctx context.Context, q *gatewaydb.Queries, cursor *gatewaydb.GatewayLockPurgeTracesParams) (bool, error) {
	rows, err := q.GatewayLockPurgeTraces(ctx, *cursor)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	ids := make([][]byte, len(rows))
	for i, row := range rows {
		ids[i] = row.TraceID
	}
	removed, err := q.GatewayPurgeTraceChildren(ctx, gatewaydb.GatewayPurgeTraceChildrenParams{
		TenantNamespace: cursor.TenantNamespace,
		AgentName:       cursor.AgentName,
		Traces:          ids,
		BatchSize:       cursor.BatchSize,
	})
	if err != nil {
		return false, err
	}
	// The trace foreign keys reference only trace_id. Never cascade into
	// another scope or advance past a trace with more children to drain.
	n, err := q.GatewayPurgeTraces(ctx, gatewaydb.GatewayPurgeTracesParams{
		TenantNamespace: cursor.TenantNamespace,
		AgentName:       cursor.AgentName,
		Traces:          ids,
	})
	if err != nil {
		return false, err
	}
	if n != int64(len(ids)) {
		if !removed {
			return false, errors.New("agent trace has spans or sessions outside its scope")
		}
		return true, nil
	}
	last := rows[len(rows)-1]
	cursor.BeforeTime = pgtype.Timestamptz{Time: last.StartedAt, Valid: true}
	cursor.BeforeTrace = last.TraceID
	return true, nil
}

func finishAgentPurge(ctx context.Context, tx pgx.Tx, agent gatewaydb.Agent, scope gatewaydb.GatewayLockPurgeAgentRow) error {
	q := gatewaydb.New(tx)
	key := gatewaydb.GatewayLockAgentRowParams{
		TenantNamespace: agent.TenantNamespace,
		AgentName:       agent.AgentName,
	}
	if _, err := q.GatewayLockAgentRow(ctx, key); err != nil {
		return err
	}
	remaining, err := q.GatewayHasAgentTraces(ctx, gatewaydb.GatewayHasAgentTracesParams(key))
	if err != nil {
		return err
	}
	if remaining {
		return errors.New("agent traces remain after purge")
	}
	mismatch, err := dashboarddb.New(tx).DashboardHasPurgeScopeMismatch(ctx, dashboarddb.DashboardHasPurgeScopeMismatchParams(key))
	if err != nil {
		return err
	}
	if mismatch {
		return errors.New("dashboard widget belongs to a different tenant")
	}
	err = q.GatewayClearAgentChatPreferences(ctx, gatewaydb.GatewayClearAgentChatPreferencesParams{
		WorkspaceID: scope.WorkspaceID,
		AgentName:   agent.AgentName,
	})
	if err != nil {
		return err
	}
	err = q.GatewayDeleteAgentOwner(ctx, gatewaydb.GatewayDeleteAgentOwnerParams{
		OrganizationID: scope.OrganizationID,
		WorkspaceID:    scope.WorkspaceID,
		AgentName:      agent.AgentName,
	})
	if err != nil {
		return err
	}
	err = q.GatewayDeleteAgent(ctx, gatewaydb.GatewayDeleteAgentParams(key))
	if err != nil {
		return err
	}
	return recordAgentCleanup(ctx, q, scope.OrganizationID, scope.WorkspaceID, agent, "agent.delete")
}

func recordAgentCleanup(ctx context.Context, q *gatewaydb.Queries, organizationID, workspaceID string, agent gatewaydb.Agent, action string) error {
	return recordChange(
		ctx, q,
		gatewaydb.GatewayCreateEventTrailEventParams{
			OrganizationID: organizationID,
			WorkspaceID:    pgtype.Text{String: workspaceID, Valid: true},
			ActorType:      gatewaydb.EventTrailActorSystem,
			TargetType:     gatewaydb.EventTrailTargetAgent,
			TargetID:       agent.AgentName,
			Category:       "agent",
			Action:         action,
			Result:         gatewaydb.EventTrailResultSucceeded,
		},
		[]gatewayapi.EventTrailField{
			{Field: gatewayapi.EventTrailFieldName, Value: agent.AgentName},
			agentIdentity(agent),
		},
		[]gatewayapi.EventTrailField{},
	)
}
