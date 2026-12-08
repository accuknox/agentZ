package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// transcripts fakes an agent's session messages, one page per entry.
type transcripts struct {
	gatewayapi.ClientWithResponsesInterface
	pages map[string][]string
}

func (f transcripts) SessionMessageListWithResponse(_ context.Context, _ string, session gatewayapi.OpencodeSessionID, params *gatewayapi.SessionMessageListParams, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionMessageListResp, error) {
	pages, ok := f.pages[session]
	if !ok {
		return &gatewayapi.SessionMessageListResp{
			HTTPResponse: &http.Response{StatusCode: http.StatusNotFound},
			JSON404:      &gatewayapi.OpencodeSessionNotFoundErrorEncoded{},
		}, nil
	}
	index := 0
	if params.Cursor != nil {
		index = int((*params.Cursor)[0] - '0')
	}
	page := &gatewayapi.OpencodeSessionMessagesResponse{}
	if err := json.Unmarshal([]byte(pages[index]), &page.Data); err != nil {
		return nil, err
	}
	if index+1 < len(pages) {
		page.Cursor.Next = new(string(rune('0' + index + 1)))
	}
	return &gatewayapi.SessionMessageListResp{
		HTTPResponse: &http.Response{StatusCode: http.StatusOK},
		JSON200:      page,
	}, nil
}

const (
	assistant = `{"type":"assistant","id":%q,"agent":"build","model":{"id":"m","providerID":"p"},"time":{"created":%d,"completed":%d},
 "tokens":{"input":%d,"output":1,"reasoning":0,"cache":{"read":0,"write":0}},"content":[%s]}`
	subagentCall = `{"type":"tool","id":"call","name":"subagent","state":{"status":"completed","input":{},"content":[],"metadata":{"sessionID":%q}}}`
)

func TestReadExecution(t *testing.T) {
	t.Parallel()
	child := fmt.Sprintf(subagentCall, "ses_child")
	calls := child + "," + fmt.Sprintf(subagentCall, "ses_resumed")
	first := `[{"type":"user","id":"msg_1","text":"go","time":{"created":1000}},` + fmt.Sprintf(assistant, "msg_2", 1100, 2000, 9, calls) + "]"
	second := "[" + fmt.Sprintf(assistant, "msg_3", 4600, 5000, 4, child) + "]"
	started := fmt.Sprintf(subagentCall, "ses_earlier")
	earlier := fmt.Sprintf(assistant, "msg_5", 500, 900, 100, started)
	resumed := fmt.Sprintf(assistant, "msg_6", 3000, 3500, 2, "")
	agent := transcripts{pages: map[string][]string{
		"ses_run":   {first, second},
		"ses_child": {"[" + fmt.Sprintf(assistant, "msg_4", 2200, 4000, 6, "") + "]"},
		// A resumed sub-agent's earlier history, and what it started then, is
		// evidence but not this execution's work.
		"ses_resumed": {"[" + earlier + "," + resumed + "]"},
		"ses_earlier": {"[" + fmt.Sprintf(assistant, "msg_7", 400, 450, 1000, "") + "]"},
	}}

	got, err := ReadExecution(t.Context(), agent, "agent", "ses_run")
	if err != nil {
		t.Fatal(err)
	}
	sessions := make([]string, 0, len(got.Sessions))
	for _, session := range got.Sessions {
		sessions = append(sessions, session.ID)
	}
	if !slices.Equal(sessions, []string{"ses_run", "ses_child", "ses_resumed"}) {
		t.Fatalf("sessions = %v", sessions)
	}
	if len(got.Sessions[0].Messages) != 3 || len(got.Sessions[2].Messages) != 2 {
		t.Fatal("transcripts are incomplete")
	}
	if got.Tokens != 10+5+7+3 || got.Started != 1000 || got.Completed != 5000 {
		t.Fatalf("execution = %v tokens, %v to %v", got.Tokens, got.Started, got.Completed)
	}
}

func TestReadExecutionOfDeletedSession(t *testing.T) {
	t.Parallel()
	_, err := ReadExecution(t.Context(), transcripts{}, "agent", "ses_gone")
	if !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("err = %v, want ErrSessionNotFound", err)
	}
}

func TestReadExecutionSkipsDeletedSubagentSession(t *testing.T) {
	t.Parallel()
	calls := fmt.Sprintf(subagentCall, "ses_gone") + "," + fmt.Sprintf(subagentCall, "ses_child")
	agent := transcripts{pages: map[string][]string{
		"ses_run":   {"[" + fmt.Sprintf(assistant, "msg_1", 1100, 2000, 9, calls) + "]"},
		"ses_child": {"[" + fmt.Sprintf(assistant, "msg_2", 2200, 4000, 6, "") + "]"},
	}}
	got, err := ReadExecution(t.Context(), agent, "agent", "ses_run")
	if err != nil {
		t.Fatal(err)
	}
	if got.Tokens != 10+7 || len(got.Sessions) != 2 || !slices.Equal(got.Missing, []string{"ses_gone"}) {
		t.Fatalf("execution = %v tokens over %d sessions, missing %v", got.Tokens, len(got.Sessions), got.Missing)
	}
}
