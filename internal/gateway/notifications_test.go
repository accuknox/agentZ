package gateway

import (
	"context"
	"errors"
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
