package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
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
//
// Work recorded before the agent's OpenCode last started is not in flight:
// OpenCode recovers it on start only when it runs as a service, which Agents
// do not. A job of the stopped process never finishes, and an inbox item
// waits for the next message to wake the session.
func SessionSettled(ctx context.Context, opencode gatewayapi.ClientWithResponsesInterface, pods client.Reader, namespace, agent, session string, editors ...gatewayapi.RequestEditorFn) (bool, error) {
	jobs, err := SessionJobs(ctx, opencode, agent, session, nil, editors...)
	if errors.Is(err, ErrSessionNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	inbox, err := opencode.SessionInboxListWithResponse(ctx, agent, session, editors...)
	if err != nil {
		return false, fmt.Errorf("list session inbox: %w", err)
	}
	if inbox.JSON200 == nil {
		return false, fmt.Errorf("list session inbox returned status %d", inbox.StatusCode())
	}
	recorded := make([]float64, 0, len(jobs)+len(inbox.JSON200.Data))
	for _, job := range jobs {
		recorded = append(recorded, job.Time.Started)
	}
	for _, item := range inbox.JSON200.Data {
		created, err := inboxCreated(item)
		if err != nil {
			return false, err
		}
		recorded = append(recorded, created)
	}
	if len(recorded) > 0 {
		started, err := agentStarted(ctx, pods, namespace, agent)
		if err != nil {
			return false, err
		}
		for _, at := range recorded {
			if at >= float64(started.UnixMilli()) {
				return false, nil
			}
		}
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

// inboxCreated reads when an inbox item was admitted, in milliseconds since
// the Unix epoch.
func inboxCreated(item gatewayapi.OpencodeSessionInboxInfo) (float64, error) {
	raw, err := item.MarshalJSON()
	if err != nil {
		return 0, fmt.Errorf("read session inbox item: %w", err)
	}
	var created struct {
		Time struct {
			Created float64 `json:"created"`
		} `json:"time"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		return 0, fmt.Errorf("read session inbox item: %w", err)
	}
	return created.Time.Created, nil
}

// agentStarted reads when the agent's OpenCode last started: the start of
// the agent container in the Agent's pod.
func agentStarted(ctx context.Context, pods client.Reader, namespace, agent string) (time.Time, error) {
	var list corev1.PodList
	err := pods.List(ctx, &list, client.InNamespace(namespace), client.MatchingLabels{
		"app.kubernetes.io/name":  "agentz-agent",
		agentzv1alpha1.AgentLabel: agent,
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("list agent pods: %w", err)
	}
	var started time.Time
	for _, pod := range list.Items {
		for _, container := range pod.Status.ContainerStatuses {
			if running := container.State.Running; container.Name == "agent" && running != nil && running.StartedAt.After(started) {
				started = running.StartedAt.Time
			}
		}
	}
	if started.IsZero() {
		return time.Time{}, fmt.Errorf("agent %s is not running", agent)
	}
	return started, nil
}
