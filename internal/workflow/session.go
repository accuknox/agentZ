package workflow

import (
	"context"
	"errors"
	"fmt"
	"time"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// MessageID names an OpenCode message created at at. OpenCode orders
// messages by id: the prefix holds the time, the suffix tells apart messages
// of the same millisecond.
func MessageID(at time.Time, suffix string) string {
	return fmt.Sprintf("msg_%012x%s", (at.UnixMilli()<<12)&0xffffffffffff, suffix)
}

// ErrSessionNotFound reports an OpenCode session that no longer exists.
var ErrSessionNotFound = errors.New("session not found")

// SessionJobs lists the unconsumed background jobs of a session and its
// descendants, only those with status if it is given.
func SessionJobs(ctx context.Context, opencode gatewayapi.ClientWithResponsesInterface, agent, session string, status *gatewayapi.OpencodeJobStatus, editors ...gatewayapi.RequestEditorFn) ([]gatewayapi.OpencodeJobInfo, error) {
	params := &gatewayapi.ExperimentalJobListParams{SessionID: &session, Status: status, Descendants: new(true)}
	jobs, err := opencode.ExperimentalJobListWithResponse(ctx, agent, params, editors...)
	if err != nil {
		return nil, fmt.Errorf("list background jobs: %w", err)
	}
	if jobs.JSON404 != nil {
		return nil, fmt.Errorf("list background jobs of %s: %w", session, ErrSessionNotFound)
	}
	if jobs.JSON200 == nil {
		return nil, fmt.Errorf("list background jobs returned status %d", jobs.StatusCode())
	}
	return jobs.JSON200.Data, nil
}

// SessionSettled reports whether an OpenCode session and the background work
// it started have finished. Work moves from a job to the session's inbox to
// its execution, so reading them in that order cannot miss work in flight.
// A deleted session runs nothing.
func SessionSettled(ctx context.Context, opencode gatewayapi.ClientWithResponsesInterface, agent, session string, editors ...gatewayapi.RequestEditorFn) (bool, error) {
	jobs, err := SessionJobs(ctx, opencode, agent, session, nil, editors...)
	if errors.Is(err, ErrSessionNotFound) {
		return true, nil
	}
	if err != nil || len(jobs) > 0 {
		return false, err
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
