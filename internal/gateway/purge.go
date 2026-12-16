package gateway

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"k8s.io/apimachinery/pkg/types"

	dashboarddb "github.com/accuknox/agentz/internal/gateway/dashboard/db"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
)

const purgeBatchSize = 1000

type deleteAgentArgs struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

func (deleteAgentArgs) Kind() string { return "delete_agent" }

type deleteAgentWorker struct {
	river.WorkerDefaults[deleteAgentArgs]
	service *Service
}

func (s *Service) startCleanup(ctx context.Context) error {
	workers := river.NewWorkers()
	river.AddWorker(workers, &deleteAgentWorker{service: s})
	client, err := river.NewClient(riverpgxv5.New(s.db.pool), &river.Config{
		Workers:              workers,
		Queues:               map[string]river.QueueConfig{"cleanup": {MaxWorkers: 1}},
		JobTimeout:           30 * time.Second,
		RescueStuckJobsAfter: 2 * time.Minute,
		SoftStopTimeout:      15 * time.Second,
		Logger:               slog.Default(),
	})
	if err != nil {
		return err
	}
	s.cleanup = client
	return client.Start(ctx)
}

func (w *deleteAgentWorker) Work(ctx context.Context, job *river.Job[deleteAgentArgs]) error {
	s := w.service
	agent, err := s.db.queries.GatewayGetDeletingAgent(ctx, gatewaydb.GatewayGetDeletingAgentParams{
		TenantNamespace: job.Args.Namespace,
		AgentName:       job.Args.Name,
		JobID:           job.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	pending, err := s.deleteAgentResources(ctx, agent.TenantNamespace, agent.AgentName, types.UID(agent.KubernetesUid))
	if err != nil {
		return err
	}
	if pending {
		return river.JobSnooze(2 * time.Second)
	}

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
			_, err = river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job)
			return err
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
	if err != nil {
		return err
	}
	return recordChange(
		ctx, q,
		gatewaydb.GatewayCreateEventTrailEventParams{
			OrganizationID: scope.OrganizationID,
			WorkspaceID:    pgtype.Text{String: scope.WorkspaceID, Valid: true},
			ActorType:      gatewaydb.EventTrailActorSystem,
			TargetType:     gatewaydb.EventTrailTargetAgent,
			TargetID:       agent.AgentName,
			Category:       "agent",
			Action:         "agent.delete",
			Result:         gatewaydb.EventTrailResultSucceeded,
		},
		[]gatewayapi.EventTrailField{{
			Field: gatewayapi.EventTrailFieldName, Value: agent.AgentName,
		}},
		[]gatewayapi.EventTrailField{},
	)
}
