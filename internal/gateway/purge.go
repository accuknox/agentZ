package gateway

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dashboarddb "github.com/accuknox/agentz/internal/gateway/dashboard/db"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
)

const purgeBatchSize = 1000

// PurgeAgent removes data for an agent whose writers have been stopped.
// Retries must use the original row, even after an ambiguous commit.
func PurgeAgent(ctx context.Context, pool *pgxpool.Pool, agent gatewaydb.Agent) error {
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
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			done, err = purgeAgentBatch(ctx, tx, agent, &cursor)
			return err
		})
		if err != nil || done {
			return err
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
		CreatedAt:       agent.CreatedAt,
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
	mismatch, err := dashboarddb.New(tx).DashboardHasPurgeScopeMismatch(ctx, dashboarddb.DashboardHasPurgeScopeMismatchParams{
		TenantNamespace: agent.TenantNamespace,
		AgentName:       agent.AgentName,
		WorkspaceID:     scope.WorkspaceID,
	})
	if err != nil {
		return err
	}
	if mismatch {
		return errors.New("agent dashboard belongs to a different workspace")
	}
	err = q.GatewayClearAgentChatPreferences(ctx, gatewaydb.GatewayClearAgentChatPreferencesParams{
		WorkspaceID: scope.WorkspaceID,
		AgentName:   agent.AgentName,
	})
	if err != nil {
		return err
	}
	_, err = q.GatewayDeleteAgentOwner(ctx, gatewaydb.GatewayDeleteAgentOwnerParams{
		OrganizationID: scope.OrganizationID,
		WorkspaceID:    scope.WorkspaceID,
		AgentName:      agent.AgentName,
	})
	if err != nil {
		return err
	}
	_, err = q.GatewayDeleteAgent(ctx, gatewaydb.GatewayDeleteAgentParams(key))
	return err
}
