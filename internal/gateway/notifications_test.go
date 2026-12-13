package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type notificationCase struct {
	name    string
	history []string
	want    notification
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
	tests := []notificationCase{
		{
			name:    "interruption without an idle outcome leaves delivery unconfirmed",
			history: []string{notified, interrupted},
			want:    notification{},
		},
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
			err := json.Unmarshal([]byte("["+strings.Join(tt.history, ",")+"]"), &history)
			if err != nil {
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
