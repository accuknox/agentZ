package workflow

import (
	"context"
	"fmt"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// SessionSettled reports whether an OpenCode session and the background work
// it started have finished. Work moves from a job to the session's inbox to
// its execution, so reading them in that order cannot miss work in flight.
func SessionSettled(ctx context.Context, opencode gatewayapi.ClientWithResponsesInterface, agent, session string, editors ...gatewayapi.RequestEditorFn) (bool, error) {
	jobs, err := opencode.ExperimentalJobListWithResponse(
		ctx, agent,
		&gatewayapi.ExperimentalJobListParams{SessionID: &session, Descendants: new("true")},
		editors...,
	)
	if err != nil {
		return false, fmt.Errorf("list background jobs: %w", err)
	}
	if jobs.JSON200 == nil {
		return false, fmt.Errorf("list background jobs returned status %d", jobs.StatusCode())
	}
	if len(jobs.JSON200.Data) > 0 {
		return false, nil
	}
	inbox, err := opencode.SessionInboxListWithResponse(ctx, agent, session, editors...)
	if err != nil {
		return false, fmt.Errorf("list session inbox: %w", err)
	}
	if inbox.JSON200 == nil {
		return false, fmt.Errorf("list session inbox returned status %d", inbox.StatusCode())
	}
	if len(inbox.JSON200.Data) > 0 {
		return false, nil
	}
	active, err := opencode.SessionActiveWithResponse(ctx, agent, editors...)
	if err != nil {
		return false, fmt.Errorf("get session status: %w", err)
	}
	if active.JSON200 == nil {
		return false, fmt.Errorf("get session status returned status %d", active.StatusCode())
	}
	_, running := active.JSON200.Data[session]
	return !running, nil
}
