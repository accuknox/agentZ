package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// Execution is the work a run's session did since its first prompt.
type Execution struct {
	// Sessions are the run's session and the native sub-agent sessions it
	// started, root first, with every message they hold.
	Sessions []ExecutionSession
	// Missing are the sub-agent sessions that no longer exist.
	Missing []string
	// Tokens is zero when the provider reported no usage: the native runtime
	// substitutes zero for it.
	Tokens float64
	// Started and Completed bound the execution, in Unix milliseconds.
	Started, Completed float64
}

// ExecutionSession is one session of an Execution.
type ExecutionSession struct {
	ID       string
	Messages []gatewayapi.OpencodeSessionMessageInfo
}

// subagentMetadata follows the native subagent tool's metadata contract.
type subagentMetadata struct {
	SessionID string `json:"sessionID"`
}

// ReadExecution reads the execution of a run's session.
func ReadExecution(ctx context.Context, opencode gatewayapi.ClientWithResponsesInterface, agent, session string, editors ...gatewayapi.RequestEditorFn) (Execution, error) {
	var execution Execution
	seen := map[string]bool{session: true}
	queue := []string{session}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		root := id == session
		messages, err := SessionMessages(ctx, opencode, agent, id, editors...)
		if !root && errors.Is(err, ErrSessionNotFound) {
			execution.Missing = append(execution.Missing, id)
			continue
		}
		if err != nil {
			return Execution{}, err
		}
		execution.Sessions = append(execution.Sessions, ExecutionSession{ID: id, Messages: messages})
		for _, message := range messages {
			kind, err := message.Discriminator()
			if err != nil {
				return Execution{}, err
			}
			if kind == "user" && root {
				user, err := message.AsOpencodeSessionMessageUser()
				if err != nil {
					return Execution{}, err
				}
				if execution.Started == 0 || user.Time.Created < execution.Started {
					execution.Started = user.Time.Created
				}
			}
			if kind != "assistant" {
				continue
			}
			info, err := message.AsOpencodeSessionMessageAssistant()
			if err != nil {
				return Execution{}, err
			}
			// A resumed sub-agent can have earlier history. Keep it as evidence
			// without charging this execution for work done before its first prompt.
			if info.Time.Created < execution.Started {
				continue
			}
			if info.Time.Completed != nil {
				execution.Completed = max(execution.Completed, *info.Time.Completed)
			}
			if usage := info.Tokens; usage != nil {
				execution.Tokens += usage.Input + usage.Output + usage.Reasoning + usage.Cache.Read + usage.Cache.Write
			}
			children, err := subagentSessions(info)
			if err != nil {
				return Execution{}, err
			}
			for _, child := range children {
				if !seen[child] {
					seen[child] = true
					queue = append(queue, child)
				}
			}
		}
	}
	return execution, nil
}

// subagentSessions lists the sessions a message's completed subagent calls started.
func subagentSessions(message gatewayapi.OpencodeSessionMessageAssistant) ([]string, error) {
	var sessions []string
	for _, content := range message.Content {
		kind, err := content.Discriminator()
		if err != nil {
			return nil, err
		}
		if kind != "tool" {
			continue
		}
		tool, err := content.AsOpencodeSessionMessageAssistantTool()
		if err != nil {
			return nil, err
		}
		state, err := tool.State.Discriminator()
		if err != nil {
			return nil, err
		}
		if tool.Name != "subagent" || state != "completed" {
			continue
		}
		completed, err := tool.State.AsOpencodeSessionMessageToolStateCompleted()
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(completed.Metadata)
		if err != nil {
			return nil, err
		}
		var metadata subagentMetadata
		if err = json.Unmarshal(raw, &metadata); err != nil {
			return nil, err
		}
		if metadata.SessionID != "" {
			sessions = append(sessions, metadata.SessionID)
		}
	}
	return sessions, nil
}

// SessionMessages reads every message of a session, oldest first.
func SessionMessages(ctx context.Context, opencode gatewayapi.ClientWithResponsesInterface, agent, session string, editors ...gatewayapi.RequestEditorFn) ([]gatewayapi.OpencodeSessionMessageInfo, error) {
	var messages []gatewayapi.OpencodeSessionMessageInfo
	params := gatewayapi.SessionMessageListParams{Order: new("asc")}
	for {
		page, err := opencode.SessionMessageListWithResponse(ctx, agent, session, &params, editors...)
		if err != nil {
			return nil, err
		}
		if page.JSON404 != nil {
			return nil, fmt.Errorf("read transcript of %s: %w", session, ErrSessionNotFound)
		}
		if page.JSON200 == nil {
			return nil, fmt.Errorf("read transcript: %s", page.Status())
		}
		messages = append(messages, page.JSON200.Data...)
		// The last page still links to a next one.
		if len(page.JSON200.Data) == 0 || page.JSON200.Cursor.Next == nil {
			return messages, nil
		}
		params = gatewayapi.SessionMessageListParams{Cursor: page.JSON200.Cursor.Next}
	}
}
