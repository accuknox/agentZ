package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// advisoryLocks grants every advisory lock in place of the lock connection.
type advisoryLocks struct{}

func (advisoryLocks) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (advisoryLocks) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query on the lock connection")
}

func (advisoryLocks) QueryRow(context.Context, string, ...any) pgx.Row { return unlocked{} }

type unlocked struct{}

func (unlocked) Scan(dest ...any) error {
	*dest[0].(*bool) = true
	return nil
}

// deliveryQueries holds one chat thread subscribed to workflow results.
type deliveryQueries struct {
	gatewaydb.Querier
	thread   gatewaydb.ChatSession
	enqueued []gatewaydb.GatewayEnqueueWorkflowSessionParams
}

func (q *deliveryQueries) GatewayChatRoot(context.Context, gatewaydb.GatewayChatRootParams) (gatewaydb.ChatSession, error) {
	return q.thread, nil
}

func (q *deliveryQueries) GatewayGetChatSession(context.Context, gatewaydb.GatewayGetChatSessionParams) (gatewaydb.ChatSession, error) {
	return q.thread, nil
}

func (q *deliveryQueries) GatewayEnqueueWorkflowSession(_ context.Context, arg gatewaydb.GatewayEnqueueWorkflowSessionParams) error {
	q.enqueued = append(q.enqueued, arg)
	return nil
}

// TestWorkflowResultNamesItsRun records which run a delivery reports, so the
// conversation can link to it even if the delivery never becomes a message.
func TestWorkflowResultNamesItsRun(t *testing.T) {
	queries := &deliveryQueries{thread: gatewaydb.ChatSession{
		SessionID: "ses_thread", Kind: gatewaydb.ChatSessionKindChat, Generation: 2,
	}}
	svc := &Service{queries: queries}
	run := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "triage-abc", Namespace: "tenant", UID: "run-uid"},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			AgentName:    "helper",
			WorkflowName: "triage",
			Delivery:     &agentzv1alpha1.WorkflowDelivery{SessionID: "ses_thread", Generation: 2},
		},
		Status: agentzv1alpha1.WorkflowRunStatus{Phase: agentzv1alpha1.WorkflowRunPhaseSucceeded},
	}
	ctx := context.WithValue(t.Context(), gatewayLockKey{}, gatewaydb.New(advisoryLocks{}))
	if err := svc.enqueueWorkflowSession(ctx, resourceAccess{workspaceID: "ws-1"}, run); err != nil {
		t.Fatal(err)
	}
	if len(queries.enqueued) != 1 {
		t.Fatalf("enqueued %d results", len(queries.enqueued))
	}
	got := queries.enqueued[0]
	if got.WorkflowName != "triage" || got.WorkflowRunName != "triage-abc" || got.RunUid.String != "run-uid" || got.SessionID != "ses_thread" {
		t.Fatalf("enqueued %+v", got)
	}
}

// TestChatBackgroundLinksItsRun lists a delivery's run only when one was
// recorded; inputs from before the column existed have none.
func TestChatBackgroundLinksItsRun(t *testing.T) {
	linked := chatBackgroundView(gatewaydb.ChatInput{
		MessageID:       "msg_1",
		Outcome:         gatewaydb.NullChatBackgroundOutcome{ChatBackgroundOutcome: gatewaydb.ChatBackgroundOutcomeFailed, Valid: true},
		WorkflowName:    pgtype.Text{String: "triage", Valid: true},
		WorkflowRunName: pgtype.Text{String: "triage-abc", Valid: true},
	})
	if linked.WorkflowRun == nil || *linked.WorkflowRun != (gatewayapi.ChatBackgroundWorkflowRun{WorkflowName: "triage", Name: "triage-abc"}) ||
		*linked.Outcome != gatewayapi.ChatBackgroundOutcomeFailed {
		t.Fatalf("linked = %+v", linked)
	}
	if legacy := chatBackgroundView(gatewaydb.ChatInput{MessageID: "msg_2"}); legacy.WorkflowRun != nil || legacy.Outcome != nil {
		t.Fatalf("legacy = %+v", legacy)
	}
}

// TestNotificationOutcomeIsTheTurns reads a notification by how its turn
// ended: a step an agent restart interrupted is continued by OpenCode, while
// a failed turn stays failed.
func TestNotificationOutcomeIsTheTurns(t *testing.T) {
	const (
		notified    = `{"type": "synthetic", "id": "msg_n", "time": {"created": 1}, "text": "A subscribed workflow has completed.", "metadata": {"agentz.dev/input-id": "input"}}`
		toolCall    = `{"type": "assistant", "id": "msg_a1", "agent": "build", "model": {"id": "m", "providerID": "p"}, "time": {"created": 2, "completed": 3}, "content": [], "finish": "tool-calls"}`
		interrupted = `{"type": "assistant", "id": "msg_a2", "agent": "build", "model": {"id": "m", "providerID": "p"}, "time": {"created": 4, "completed": 5}, "content": [], "finish": "error", "error": {"type": "aborted", "message": "Step interrupted"}}`
		restarted   = `{"type": "synthetic", "id": "msg_r", "time": {"created": 6}, "text": "The server restarted while you were working.", "description": "Continuing after restart", "metadata": {"notice": "restart"}}`
		reported    = `{"type": "assistant", "id": "msg_a3", "agent": "build", "model": {"id": "m", "providerID": "p"}, "time": {"created": 7, "completed": 8}, "content": [{"type": "text", "text": "The run succeeded."}], "finish": "stop"}`
		refused     = `{"type": "assistant", "id": "msg_a4", "agent": "build", "model": {"id": "m", "providerID": "p"}, "time": {"created": 4, "completed": 5}, "content": [], "finish": "error", "error": {"type": "provider.auth", "message": "Unauthorized"}}`
		succeeded   = `{"type": "idle", "id": "msg_i", "time": {"created": 9}, "outcome": "succeeded"}`
		failed      = `{"type": "idle", "id": "msg_i", "time": {"created": 9}, "outcome": "failed"}`
	)
	tests := []struct {
		name    string
		history []string
		want    notification
	}{
		{
			name:    "continued after a restart",
			history: []string{notified, toolCall, interrupted, restarted, reported, succeeded},
			want:    notification{terminal: true, text: "The run succeeded."},
		},
		{
			name:    "provider failure",
			history: []string{notified, toolCall, refused, failed},
			want:    notification{terminal: true, failed: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var history []gatewayapi.OpencodeSessionMessageInfo
			if err := json.Unmarshal([]byte("["+strings.Join(tt.history, ",")+"]"), &history); err != nil {
				t.Fatal(err)
			}
			got, err := readNotification(history, "msg_n")
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("readNotification = %+v, want %+v", got, tt.want)
			}
		})
	}
}
