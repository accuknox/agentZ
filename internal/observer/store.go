package observer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	observerdb "github.com/accuknox/agentz/internal/observer/db"
	"github.com/jackc/pgx/v5"
	"github.com/tidwall/gjson"
	"k8s.io/apimachinery/pkg/types"
)

type dbStore struct {
	// db is a pool, or a transaction whose savepoints isolate each batch.
	db interface {
		Begin(context.Context) (pgx.Tx, error)
	}
}

// recordError identifies a source event only when its statement is known.
// COPY and aggregate failures are isolated by the sink instead.
type recordError struct {
	error
	index int
	stage string
}

// Unwrap exposes the database error for SQLSTATE classification.
func (e *recordError) Unwrap() error { return e.error }

func (s *dbStore) insertBatch(ctx context.Context, b *batch) error {
	if b.count() == 0 {
		return nil
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)
	q := observerdb.New(tx)
	if err := b.filterAgentEvents(ctx, q); err != nil {
		return fmt.Errorf("lock active agents: %w", err)
	}

	if len(b.processes) > 0 {
		if _, err := q.InsertProcessEvents(ctx, b.processes); err != nil {
			return fmt.Errorf("copy process events: %w", err)
		}
	}

	if len(b.files) > 0 {
		if _, err := q.InsertFileEvents(ctx, b.files); err != nil {
			return fmt.Errorf("copy file events: %w", err)
		}
	}

	if len(b.networks) > 0 {
		if _, err := q.InsertNetworkEvents(ctx, b.networks); err != nil {
			return fmt.Errorf("copy network events: %w", err)
		}
	}

	offset := len(b.processes) + len(b.files) + len(b.networks)
	if len(b.traces) > 0 {
		if err := insertTraceEventBatch(ctx, tx, b.traces); err != nil {
			if record, ok := errors.AsType[*recordError](err); ok {
				record.index += offset
			}
			return err
		}
	}
	offset += len(b.traces)

	if len(b.apps) > 0 {
		if err := insertAppOperationBatch(ctx, q, b.apps); err != nil {
			if record, ok := errors.AsType[*recordError](err); ok {
				record.index += offset
			}
			return err
		}
	}
	offset += len(b.apps)
	guardrailScopes := make(map[string]observerdb.GetGuardrailSubjectScopeRow)
	duplicateChanged := false
	for i, ev := range b.guardrails {
		row := ev.row
		scope, ok := guardrailScopes[ev.namespace]
		if !ok {
			scope, err = q.GetGuardrailSubjectScope(ctx, ev.namespace)
			if errors.Is(err, pgx.ErrNoRows) {
				slog.WarnContext(ctx, "discard guardrail event for deleted scope")
				continue
			}
			if err != nil {
				return fmt.Errorf("resolve guardrail event scope: %w", err)
			}
			guardrailScopes[ev.namespace] = scope
		}
		wrongOrganization := row.OrganizationID != "" && row.OrganizationID != scope.OrganizationID
		wrongWorkspace := row.WorkspaceID != "" && row.WorkspaceID != scope.WorkspaceID
		if wrongOrganization || wrongWorkspace {
			slog.WarnContext(ctx, "discard guardrail event with mismatched scope")
			continue
		}
		row.OrganizationID = scope.OrganizationID
		row.WorkspaceID = scope.WorkspaceID
		row.ExpiresAt = row.OccurredAt.Add(30 * 24 * time.Hour)
		inserted, err := q.InsertGuardrailEvent(ctx, row)
		if err != nil {
			return &recordError{
				error: err,
				index: offset + i,
				stage: "insert guardrail event",
			}
		}
		if len(ev.request) > 0 {
			err = q.InsertGuardrailRequest(ctx, observerdb.InsertGuardrailRequestParams{
				TraceID:   row.TraceID,
				SpanID:    row.SpanID,
				ExpiresAt: row.ExpiresAt,
				Body:      ev.request,
			})
			if err != nil {
				return &recordError{
					error: err,
					index: offset + i,
					stage: "insert guardrail request",
				}
			}
		}
		if inserted == 0 && !duplicateChanged {
			duplicateChanged, err = q.GuardrailEventChanged(ctx, observerdb.GuardrailEventChangedParams{
				ID:         row.ID,
				Evaluation: row.Evaluation,
				Revision:   row.Revision,
			})
			if err != nil {
				return fmt.Errorf("compare duplicate guardrail event: %w", err)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	if duplicateChanged {
		slog.WarnContext(ctx, "guardrail replay changed existing evidence")
	}
	return nil
}

// Deletion takes FOR UPDATE before marking an agent. Lock all active agents
// once per batch and compact in place so recordError indexes still match retries.
func (b *batch) filterAgentEvents(ctx context.Context, q observerdb.Querier) error {
	agents := make(map[types.NamespacedName]observerdb.LockActiveAgentsRow)
	var keys observerdb.LockActiveAgentsParams
	add := func(namespace, name string) {
		key := types.NamespacedName{Namespace: namespace, Name: name}
		if _, ok := agents[key]; ok {
			return
		}
		agents[key] = observerdb.LockActiveAgentsRow{}
		keys.Namespaces = append(keys.Namespaces, namespace)
		keys.Names = append(keys.Names, name)
	}
	for _, event := range b.processes {
		add(event.TenantNamespace, event.AgentName)
	}
	for _, event := range b.files {
		add(event.TenantNamespace, event.AgentName)
	}
	for _, event := range b.networks {
		add(event.TenantNamespace, event.AgentName)
	}
	for _, event := range b.traces {
		add(event.span.TenantNamespace, event.span.AgentName)
	}
	if len(agents) == 0 {
		return nil
	}
	rows, err := q.LockActiveAgents(ctx, keys)
	if err != nil {
		return err
	}
	for _, row := range rows {
		agents[types.NamespacedName{Namespace: row.TenantNamespace, Name: row.AgentName}] = row
	}
	stale := func(namespace, name string, at time.Time) bool {
		agent := agents[types.NamespacedName{Namespace: namespace, Name: name}]
		return agent.AgentName == "" || at.Before(agent.CreatedAt)
	}
	b.processes = slices.DeleteFunc(b.processes, func(e observerdb.InsertProcessEventsParams) bool {
		return stale(e.TenantNamespace, e.AgentName, e.EventTime)
	})
	b.files = slices.DeleteFunc(b.files, func(e observerdb.InsertFileEventsParams) bool {
		return stale(e.TenantNamespace, e.AgentName, e.EventTime)
	})
	b.networks = slices.DeleteFunc(b.networks, func(e observerdb.InsertNetworkEventsParams) bool {
		return stale(e.TenantNamespace, e.AgentName, e.EventTime)
	})
	b.traces = slices.DeleteFunc(b.traces, func(e traceSpanEvent) bool {
		span := e.span
		if stale(span.TenantNamespace, span.AgentName, span.StartTime) {
			return true
		}
		// The separate gateway listener and agents predating UID capture
		// do not provide a native agent generation.
		agent := agents[types.NamespacedName{Namespace: span.TenantNamespace, Name: span.AgentName}]
		return !e.mcpGateway && agent.KubernetesUid != "" && agent.KubernetesUid != e.agentUID
	})
	return nil
}

func insertTraceEventBatch(ctx context.Context, tx pgx.Tx, traces []traceSpanEvent) error {
	q := observerdb.New(tx)
	spans := make([]observerdb.InsertTraceSpanParams, 0, len(traces))
	payloads := make([]observerdb.InsertTraceSpanPayloadParams, 0, len(traces))
	payloadIndex := make([]int, 0, len(traces))
	mcpInvocations := make([]observerdb.InsertMCPToolInvocationParams, 0, len(traces))
	mcpTraceIndex := make([]int, 0, len(traces))
	traceIDs := make([][]byte, 0, len(traces))
	traceSessions := make([]observerdb.RefreshTraceSessionSummaryParams, 0, len(traces))
	seenTraceIDs := make(map[string]struct{}, len(traces))
	seenTraceSessions := make(map[string]struct{}, len(traces))
	for i, ev := range traces {
		spans = append(spans, ev.span)
		// A cluster that holds the content sends none.
		if !ev.span.InstallationID.Valid {
			payloads = append(payloads, ev.payload)
			payloadIndex = append(payloadIndex, i)
		}
		if ev.mcpToolCall != nil {
			mcpInvocations = append(mcpInvocations, *ev.mcpToolCall)
			mcpTraceIndex = append(mcpTraceIndex, i)
		}

		traceKey := string(ev.span.TraceID)
		if _, ok := seenTraceIDs[traceKey]; !ok {
			seenTraceIDs[traceKey] = struct{}{}
			traceIDs = append(traceIDs, ev.span.TraceID)
		}

		sessionKey := traceKey + "\x00" + ev.span.SessionID
		if _, ok := seenTraceSessions[sessionKey]; ok {
			continue
		}
		seenTraceSessions[sessionKey] = struct{}{}
		traceSessions = append(traceSessions, observerdb.RefreshTraceSessionSummaryParams{
			TraceID:   ev.span.TraceID,
			SessionID: ev.span.SessionID,
		})
	}

	var batchErr error
	q.InsertTraceSpan(ctx, spans).Exec(func(i int, err error) {
		if err != nil && batchErr == nil {
			batchErr = &recordError{error: err, index: i, stage: "trace span"}
		}
	})
	if batchErr != nil {
		return fmt.Errorf("insert trace spans: %w", batchErr)
	}

	q.InsertTraceSpanPayload(ctx, payloads).Exec(func(i int, err error) {
		if err != nil && batchErr == nil {
			batchErr = &recordError{error: err, index: payloadIndex[i], stage: "trace payload"}
		}
	})
	if batchErr != nil {
		return fmt.Errorf("insert trace span payloads: %w", batchErr)
	}

	if len(mcpInvocations) > 0 {
		q.InsertMCPToolInvocation(ctx, mcpInvocations).Exec(func(i int, err error) {
			if err != nil && batchErr == nil {
				batchErr = &recordError{error: err, index: mcpTraceIndex[i], stage: "MCP invocation"}
			}
		})
		if batchErr != nil {
			return fmt.Errorf("insert mcp tool invocations: %w", batchErr)
		}
	}

	q.RefreshTraceSummary(ctx, traceIDs).Exec(func(_ int, err error) {
		if err != nil && batchErr == nil {
			batchErr = err
		}
	})
	if batchErr != nil {
		return fmt.Errorf("upsert trace summaries: %w", batchErr)
	}

	q.RefreshTraceSessionSummary(ctx, traceSessions).Exec(func(_ int, err error) {
		if err != nil && batchErr == nil {
			batchErr = err
		}
	})
	if batchErr != nil {
		return fmt.Errorf("upsert trace session summaries: %w", batchErr)
	}

	return nil
}

// appInvocation is the authenticated scope of a model-visible invocation. Session
// is deliberately absent because Claude MCP requests do not supply it.
type appInvocation struct {
	OrganizationID string `json:"organization_id"`
	WorkspaceID    string `json:"workspace_id"`
	ClientID       string `json:"client_id"`
	UserID         string `json:"user_id"`
	CallID         string `json:"call_id"`
}

func insertAppOperationBatch(ctx context.Context, q *observerdb.Queries, operations []observerdb.InsertAppOperationParams) error {
	var invocations []appInvocation
	var lockKeys []string
	seen := make(map[appInvocation]bool)
	for _, op := range operations {
		ids := []string{op.ToolCallID}
		for _, id := range gjson.GetBytes(op.OutputMessages, "tool_calls.#.id").Array() {
			ids = append(ids, id.Str)
		}
		inputPaths := []string{
			`messages.#(role=="user")#.content.#(type=="tool_result")#.tool_use_id|@flatten`,
			`input.#(type=="function_call_output")#.call_id`,
			`input.#(type=="custom_tool_call_output")#.call_id`,
			`messages.#(role=="tool")#.tool_call_id`,
		}
		for _, path := range inputPaths {
			for _, id := range gjson.GetBytes(op.InputMessages, path).Array() {
				ids = append(ids, id.Str)
			}
		}
		for _, id := range ids {
			if id == "" || len(id) > 512 {
				continue
			}
			invocation := appInvocation{
				OrganizationID: op.OrganizationID,
				WorkspaceID:    op.WorkspaceID,
				ClientID:       op.ClientID,
				UserID:         op.UserID,
				CallID:         id,
			}
			if seen[invocation] {
				continue
			}
			seen[invocation] = true
			invocations = append(invocations, invocation)
			key, err := json.Marshal(invocation)
			if err != nil {
				return fmt.Errorf("encode invocation lock key: %w", err)
			}
			lockKeys = append(lockKeys, string(key))
		}
	}
	// Every writer takes the same ordered transaction locks before inserting any
	// affected observations. Repair statements then see the preceding commit.
	if len(lockKeys) > 0 {
		if err := q.LockAppInvocationKeys(ctx, lockKeys); err != nil {
			return fmt.Errorf("lock app invocations: %w", err)
		}
	}
	// Root upserts follow the same order even when batches have no invocation IDs.
	slices.SortStableFunc(operations, func(a, b observerdb.InsertAppOperationParams) int {
		return cmp.Or(
			cmp.Compare(a.OrganizationID, b.OrganizationID),
			cmp.Compare(a.WorkspaceID, b.WorkspaceID),
			cmp.Compare(a.ClientID, b.ClientID),
			cmp.Compare(a.UserID, b.UserID),
			cmp.Compare(a.SessionID, b.SessionID),
			cmp.Compare(a.TurnID, b.TurnID),
		)
	})
	ids := make([]int64, 0, len(operations))
	var batchErr error
	q.InsertAppOperation(ctx, operations).QueryRow(func(i int, id int64, err error) {
		if err != nil && batchErr == nil {
			batchErr = &recordError{error: err, index: i, stage: "app operation"}
		}
		if id != 0 {
			ids = append(ids, id)
		}
	})
	if batchErr != nil {
		return fmt.Errorf("insert app operations: %w", batchErr)
	}
	if len(ids) == 0 {
		return nil
	}
	if err := q.AssignAppRuns(ctx, ids); err != nil {
		return fmt.Errorf("assign app turns: %w", err)
	}
	if err := q.AssignAppToolRuns(ctx, ids); err != nil {
		return fmt.Errorf("assign emitted tools: %w", err)
	}
	if len(invocations) == 0 {
		return nil
	}
	keys, err := json.Marshal(invocations)
	if err != nil {
		return fmt.Errorf("encode app invocations: %w", err)
	}
	if err := q.RefreshAppRunCorrelations(ctx, keys); err != nil {
		return fmt.Errorf("correlate app MCP calls: %w", err)
	}
	if err := q.RefreshAppToolResults(ctx, keys); err != nil {
		return fmt.Errorf("correlate app tool results: %w", err)
	}
	params := observerdb.RefreshAppRunStatusesParams{OperationIds: ids, Invocations: keys}
	err = q.RefreshAppRunStatuses(ctx, params)
	if err != nil {
		return fmt.Errorf("refresh app turn status: %w", err)
	}
	return nil
}
