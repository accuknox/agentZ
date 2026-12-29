package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// TestNotificationOutcome checks delivery boundaries, restart recovery and which replies stay quiet.
func TestNotificationOutcome(t *testing.T) {
	const (
		workflow    = gatewaydb.ChatInputOriginWorkflowResult
		notified    = `{"type":"synthetic","id":"msg_n","metadata":{"agentz.dev/input-id":"input"}}`
		restarted   = `{"type":"synthetic","id":"msg_r","metadata":{"notice":"restart"}}`
		next        = `{"type":"synthetic","id":"msg_next","metadata":{"agentz.dev/input-id":"next"}}`
		interrupted = `{"type":"assistant","time":{"completed":1},"finish":"error"}`
		empty       = `{"type":"assistant","time":{"completed":2},"finish":"stop","content":[]}`
		succeeded   = `{"type":"idle","outcome":"succeeded"}`
		failed      = `{"type":"idle","outcome":"failed"}`
		quiet       = `{"type":"assistant","time":{"completed":2},"finish":"stop",
			"content":[{"type":"text","text":"\nNothing new to report from this run.\n"}]}`
		filtered = `{"type":"assistant","time":{"completed":2},"finish":"content-filter",
			"content":[{"type":"text","text":"NO_UPDATE"}]}`
		legacy = `{"type":"assistant","time":{"completed":2},"finish":"stop","content":[{"type":"text","text":"NO_UPDATE"}]}`
		report = `{"type":"assistant","time":{"completed":2},"finish":"stop",
			"content":[{"type":"text","text":"The retry timed out.\nNO_UPDATE"}]}`
	)
	check := func(origin gatewaydb.ChatInputOrigin, want gatewaydb.ChatBackgroundOutcome, messages ...string) {
		t.Helper()
		var history []gatewayapi.OpencodeSessionMessageInfo
		err := json.Unmarshal([]byte("["+strings.Join(messages, ",")+"]"), &history)
		if err != nil {
			t.Fatal(err)
		}
		got, err := readNotification(history, "msg_n", origin)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s outcome = %q, want %q for %v", origin, got, want, messages)
		}
	}

	check(workflow, "", notified, succeeded)
	check(workflow, "", notified, interrupted)
	check(workflow, gatewaydb.ChatBackgroundOutcomeFailed, notified, interrupted, failed)
	check(workflow, gatewaydb.ChatBackgroundOutcomeFailed, notified, filtered, failed, succeeded)
	check(workflow, gatewaydb.ChatBackgroundOutcomeCanceled, notified, next, quiet)
	check(workflow, gatewaydb.ChatBackgroundOutcomeUpdate, notified, empty, succeeded)
	check(workflow, gatewaydb.ChatBackgroundOutcomeUpdate, notified, interrupted, restarted, report, succeeded)
	check(workflow, gatewaydb.ChatBackgroundOutcomeUpdate, notified, report, quiet)
	check(workflow, gatewaydb.ChatBackgroundOutcomeQuiet, notified, quiet, next, report)
	check(workflow, gatewaydb.ChatBackgroundOutcomeQuiet, notified, legacy)
	check(gatewaydb.ChatInputOriginStepResult, gatewaydb.ChatBackgroundOutcomeUpdate, notified, quiet)
}

type cleanupQueries struct {
	gatewaydb.Querier
	passes  atomic.Int32
	rows    []gatewaydb.GatewayPendingChatCleanupRow
	reached int
	each    func()
}

// GatewayPendingChatCleanup pages rows in key order after the cursor, as the query does.
func (q *cleanupQueries) GatewayPendingChatCleanup(_ context.Context, p gatewaydb.GatewayPendingChatCleanupParams) ([]gatewaydb.GatewayPendingChatCleanupRow, error) {
	q.passes.Add(1)
	page := q.rows
	if p.SessionID != "" {
		for i, row := range page {
			chat := row.ChatSession
			sameAgent := chat.WorkspaceID == p.WorkspaceID && chat.AgentName == p.AgentName
			if sameAgent && chat.SessionID == p.SessionID {
				page = page[i+1:]
				break
			}
		}
	}
	return page[:min(len(page), 128)], nil
}

func (q *cleanupQueries) GatewayChatStop(context.Context, gatewaydb.GatewayChatStopParams) (gatewaydb.ChatInputSession, error) {
	q.reached++
	if q.each != nil {
		q.each()
	}
	return gatewaydb.ChatInputSession{}, nil
}

// TestCleanupWakesAreBounded runs a waiting repair at once, and no more than
// one extra pass per tick whatever readers do.
func TestCleanupWakesAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		q := &cleanupQueries{}
		s := &Service{
			db:   database{queries: q},
			chat: chatWorkers{cleanupWake: make(chan struct{}, 1)},
		}
		go s.runChatCleanup(ctx)
		expect := func(when string, want int32) {
			t.Helper()
			synctest.Wait()
			if got := q.passes.Load(); got != want {
				t.Fatalf("%s: %d passes, want %d", when, got, want)
			}
		}
		expect("start", 1)
		time.Sleep(4 * time.Second)
		nudge(s.chat.cleanupWake)
		expect("first wake", 2)
		nudge(s.chat.cleanupWake)
		expect("second wake before a tick", 2)
		time.Sleep(6 * time.Second)
		expect("tick serves the waiting wake", 3)
		time.Sleep(time.Second)
		nudge(s.chat.cleanupWake)
		expect("wake after the tick", 4)
		time.Sleep(9 * time.Second)
		expect("tick", 5)
		for range 600 {
			nudge(s.chat.cleanupWake)
			time.Sleep(100 * time.Millisecond)
		}
		expect("constant wakes for a minute", 17)
	})
}

// TestCleanupCursor returns to the first chat after a short page, and resumes
// a page that ran out of time.
func TestCleanupCursor(t *testing.T) {
	q := &cleanupQueries{}
	s := &Service{db: database{queries: q}}
	installation := pgtype.UUID{Bytes: uuid.New(), Valid: true}
	add := func(workspace string, from, to int, pending bool) {
		for n := from; n <= to; n++ {
			chat := gatewaydb.ChatSession{
				WorkspaceID: workspace,
				AgentName:   "helper",
				SessionID:   fmt.Sprintf("ses_%04d", n),
			}
			row := gatewaydb.GatewayPendingChatCleanupRow{
				ChatSession:    chat,
				InstallationID: installation,
				Pending:        pending,
			}
			q.rows = append(q.rows, row)
		}
	}
	var cursor gatewaydb.GatewayPendingChatCleanupParams
	pass := func(ctx context.Context, when string, reached int, next string) {
		t.Helper()
		q.reached = 0
		var err error
		cursor, err = s.repairChats(ctx, cursor)
		if err != nil || q.reached != reached || cursor.SessionID != next {
			t.Fatalf("%s: reached %d, cursor %q (%v), want %d and %q", when, q.reached, cursor.SessionID, err, reached, next)
		}
	}

	add("ws", 1, 1, true)
	pass(t.Context(), "short page", 1, "")
	pass(t.Context(), "the same chat on the next tick", 1, "")
	add("ws", 2, 128, true)
	pass(t.Context(), "full page", 128, "ses_0128")
	pass(t.Context(), "nothing after it", 0, "")
	// Chats that are not pending, such as those of a removed workspace, fill the page.
	q.rows = nil
	add("gone", 1, 100, false)
	add("ws", 1, 128, true)
	pass(t.Context(), "skipped chats", 28, "ses_0028")
	pass(t.Context(), "last page", 100, "")

	q.rows = nil
	add("ws", 1, 9, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q.each = func() {
		if q.reached == 4 {
			cancel()
		}
	}
	pass(ctx, "out of time", 4, "ses_0004")
	pass(t.Context(), "the rest", 5, "")
}
