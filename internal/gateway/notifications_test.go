package gateway

import (
	"encoding/json"
	"strings"
	"testing"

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
