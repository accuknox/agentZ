package workflow

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
)

// ErrWorkflowNotFound reports a missing workflow in the requested agent scope.
var ErrWorkflowNotFound = errors.New("workflow not found")

// LockAgent serializes workflow mutations against agent deletion.
func LockAgent(ctx context.Context, tx pgx.Tx, ns, agentName string) error {
	queries := workflowdb.New(tx)
	_, err := queries.WorkflowLockAgent(ctx, workflowdb.WorkflowLockAgentParams{
		TenantNamespace: ns,
		AgentName:       agentName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return apiutil.NotFound("agent not found", err)
	}
	if err != nil {
		return fmt.Errorf("lock workflow agent: %w", err)
	}
	return nil
}

// LockDefinitions locks the selected publications in name order. An empty list selects all.
func LockDefinitions(ctx context.Context, tx pgx.Tx, ns, agentName string, names []string) ([]workflowdb.WorkflowLockDefinitionsRow, error) {
	if err := LockAgent(ctx, tx, ns, agentName); err != nil {
		return nil, err
	}
	return workflowdb.New(tx).WorkflowLockDefinitions(ctx, workflowdb.WorkflowLockDefinitionsParams{
		TenantNamespace: ns,
		AgentName:       agentName,
		WorkflowNames:   names,
	})
}

// LockDefinition keeps schedule and lock edits out of an in-flight publication.
func LockDefinition(ctx context.Context, tx pgx.Tx, ns, agent, name string) (gatewayapi.WorkflowLock, error) {
	rows, err := LockDefinitions(ctx, tx, ns, agent, []string{name})
	if err != nil {
		return gatewayapi.WorkflowLock{}, err
	}
	if len(rows) == 0 {
		return gatewayapi.WorkflowLock{}, apiutil.NotFound("workflow not found", ErrWorkflowNotFound)
	}
	if rows[0].Publishing {
		return gatewayapi.WorkflowLock{}, apiutil.Conflict("This workflow is still being published. Try again once that is done", nil)
	}
	return rows[0].LockState, nil
}

// RequireUnlocked rejects destructive operations before any cleanup begins.
func RequireUnlocked(rows []workflowdb.WorkflowLockDefinitionsRow) error {
	var conflicts []gatewayapi.WorkflowLockConflict
	for _, row := range rows {
		if !row.LockState.Locked {
			continue
		}
		conflicts = append(conflicts, gatewayapi.WorkflowLockConflict{
			AgentName:    row.AgentName,
			WorkflowName: row.WorkflowName,
			Lock:         row.LockState,
		})
	}
	if len(conflicts) == 0 {
		return nil
	}
	err := apiutil.NewError(
		http.StatusLocked,
		"workflow_locked",
		"workflow is locked. Ask a user with Use access to unlock it on the Workflows page before retrying. Agents cannot unlock workflows",
		nil,
	)
	err.LockedWorkflows = conflicts
	return err
}
