package workflow

import (
	"context"
	"errors"
	"fmt"
	"time"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// MessageID names an OpenCode message created at at. OpenCode orders
// messages by id. The prefix holds the time, and the suffix tells apart
// messages of the same millisecond.
func MessageID(at time.Time, suffix string) string {
	return fmt.Sprintf("msg_%012x%s", (at.UnixMilli()<<12)&0xffffffffffff, suffix)
}

// RunMetadataKey names the workflow run a session executes, and marks the
// message that starts it. Only AgentZ marks messages with it, so the gateway
// drops it from callers' messages.
const RunMetadataKey = "agentz.dev/workflow-run"

// JudgeAgent is the OpenCode agent that judges workflow executions. It has its
// own system prompt and no tools, so the chat agent's behaviour doesn't shape
// judgments.
const JudgeAgent = "judge"

// ErrSessionNotFound reports an OpenCode session that no longer exists.
var ErrSessionNotFound = errors.New("session not found")

// SessionJobs lists the unconsumed background jobs of a session and its
// descendants, only those with status if it is given.
func SessionJobs(ctx context.Context, opencode gatewayapi.ClientWithResponsesInterface, agent, session string, status *gatewayapi.OpencodeJobStatus, editors ...gatewayapi.RequestEditorFn) ([]gatewayapi.OpencodeJobInfo, error) {
	params := &gatewayapi.ExperimentalJobListParams{
		SessionID:   &session,
		Status:      status,
		Descendants: new(true),
	}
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
// it started have finished. A job reports back by waking its session, which
// marks it active at once, so reading jobs before the session cannot miss
// work in flight. A deleted session returns ErrSessionNotFound.
//
// Inbox items of a settled session wait for its next wake. OpenCode admits
// the notices of background work a restart stopped without one.
func SessionSettled(ctx context.Context, opencode gatewayapi.ClientWithResponsesInterface, agent, session string, editors ...gatewayapi.RequestEditorFn) (bool, error) {
	jobs, err := SessionJobs(ctx, opencode, agent, session, nil, editors...)
	if err != nil || len(jobs) > 0 {
		return false, err
	}
	active, err := opencode.SessionActiveWithResponse(ctx, agent, editors...)
	if err != nil {
		return false, fmt.Errorf("get session status: %w", err)
	}
	if active.JSON200 == nil {
		return false, fmt.Errorf("get session status returned status %d", active.StatusCode())
	}
	if _, running := active.JSON200.Data[session]; running {
		return false, nil
	}
	info, err := opencode.SessionGetWithResponse(ctx, agent, session, editors...)
	if err != nil {
		return false, fmt.Errorf("get session: %w", err)
	}
	if info.JSON404 != nil {
		return false, fmt.Errorf("get session %s: %w", session, ErrSessionNotFound)
	}
	if info.JSON200 == nil {
		return false, fmt.Errorf("get session returned status %d", info.StatusCode())
	}
	return !SessionBusy(info.JSON200.Data), nil
}

// SessionBusy reports whether a session's execution started and has not
// ended. A restart of the agent's OpenCode does not end it, because OpenCode
// resumes it on start.
func SessionBusy(session gatewayapi.OpencodeSessionInfo) bool {
	busy, idle := session.Time.Busy, session.Time.Idle
	return busy != nil && (idle == nil || *busy > *idle)
}
