package gateway

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type handOffCase struct {
	attempts   []gatewayapi.RunStep
	claims     map[string]gatewaydb.ChatStepDeliveryState
	continued  map[string][]string
	suppressed []string
	waiting    bool
}

// TestHandOffCoalescesPerParticipant returns each participant's results in
// one continuation once their work is done, surfaces a failure early once
// related failures had time to arrive, and never reports stopped work.
func TestHandOffCoalescesPerParticipant(t *testing.T) {
	alice := gatewaydb.GatewayStepSubmittersRow{BatchID: "a", ID: uuid.New(), AuthorID: "alice"}
	bob := gatewaydb.GatewayStepSubmittersRow{BatchID: "b", ID: uuid.New(), AuthorID: "bob"}
	stopped := gatewaydb.GatewayStepSubmittersRow{BatchID: "s", ID: uuid.New(), AuthorID: "alice", Stopped: true}
	submitters := []gatewaydb.GatewayStepSubmittersRow{alice, bob, stopped}
	attempt := func(batch, id string, status gatewayapi.StepStatus, ago time.Duration) gatewayapi.RunStep {
		step := gatewayapi.RunStep{BatchId: batch, Id: id, Status: status}
		if status != gatewayapi.StepStatusRunning {
			step.CompletedAt = new(time.Now().Add(-ago))
		}
		return step
	}
	cases := map[string]handOffCase{
		"held while the participant's work runs": {
			attempts: []gatewayapi.RunStep{
				attempt("a", "a.1", gatewayapi.StepStatusSucceeded, time.Minute),
				attempt("a", "a.2", gatewayapi.StepStatusRunning, 0),
			},
		},
		"one continuation once all of it finished": {
			attempts: []gatewayapi.RunStep{
				attempt("a", "a.1", gatewayapi.StepStatusSucceeded, time.Minute),
				attempt("a", "a.2", gatewayapi.StepStatusFailed, 0),
			},
			continued: map[string][]string{"alice": {"a.1", "a.2"}},
		},
		"a fresh failure waits for related failures": {
			attempts: []gatewayapi.RunStep{
				attempt("a", "a.1", gatewayapi.StepStatusFailed, time.Second),
				attempt("a", "a.2", gatewayapi.StepStatusRunning, 0),
			},
		},
		"an overdue failure is surfaced early": {
			attempts: []gatewayapi.RunStep{
				attempt("a", "a.1", gatewayapi.StepStatusFailed, time.Minute),
				attempt("a", "a.2", gatewayapi.StepStatusSucceeded, time.Minute),
				attempt("a", "a.3", gatewayapi.StepStatusRunning, 0),
			},
			continued: map[string][]string{"alice": {"a.1", "a.2"}},
		},
		"participants never share a continuation": {
			attempts: []gatewayapi.RunStep{
				attempt("a", "a.1", gatewayapi.StepStatusSucceeded, time.Minute),
				attempt("b", "b.1", gatewayapi.StepStatusSucceeded, time.Minute),
				attempt("b", "b.2", gatewayapi.StepStatusRunning, 0),
			},
			continued: map[string][]string{"alice": {"a.1"}},
		},
		"stopped work is suppressed": {
			attempts: []gatewayapi.RunStep{
				attempt("s", "s.1", gatewayapi.StepStatusCanceled, time.Minute),
				attempt("s", "s.2", gatewayapi.StepStatusRunning, 0),
				attempt("a", "a.1", gatewayapi.StepStatusSucceeded, time.Minute),
			},
			continued:  map[string][]string{"alice": {"a.1"}},
			suppressed: []string{"s.1"},
		},
		"claimed results stay claimed": {
			attempts: []gatewayapi.RunStep{
				attempt("a", "a.1", gatewayapi.StepStatusSucceeded, time.Minute),
				attempt("a", "a.2", gatewayapi.StepStatusSucceeded, time.Minute),
				attempt("a", "a.3", gatewayapi.StepStatusSucceeded, time.Minute),
			},
			claims: map[string]gatewaydb.ChatStepDeliveryState{
				"a.1": gatewaydb.ChatStepDeliveryStateReceiving,
				"a.2": gatewaydb.ChatStepDeliveryStateContinued,
			},
			continued: map[string][]string{"alice": {"a.3"}},
			waiting:   true,
		},
		"work without a known submitter reports nowhere": {
			attempts: []gatewayapi.RunStep{attempt("x", "x.1", gatewayapi.StepStatusSucceeded, time.Minute)},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			plan := planHandOff(tc.attempts, submitters, tc.claims)
			continued := map[string][]string{}
			for _, results := range plan.continued {
				continued[results.author.AuthorID] = results.steps
			}
			if !maps.EqualFunc(continued, tc.continued, slices.Equal[[]string]) {
				t.Fatalf("continued = %v, want %v", continued, tc.continued)
			}
			if got := plan.suppressed[stopped.ID]; !slices.Equal(got, tc.suppressed) {
				t.Fatalf("suppressed = %v, want %v", got, tc.suppressed)
			}
			if plan.waiting != tc.waiting {
				t.Fatalf("waiting = %t, want %t", plan.waiting, tc.waiting)
			}
		})
	}
}

// TestStepResultSpeaksForItsParticipant continues the chat as the participant
// who started the work, never as AgentZ or the Agent owner, and names the
// steps it carries.
func TestStepResultSpeaksForItsParticipant(t *testing.T) {
	service := &Service{db: database{queries: &chatQueries{}}}
	agent := &v2Agent{messages: map[string]string{}}
	input := chatInputRow(t, gatewaydb.ChatInputOriginStepResult)
	input.Content = []byte(`{"text":"Report ready","step_ids":["batch.a","batch.b"]}`)
	row, err := service.admitChatInput(t.Context(), agent, input, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(agent.prompts) != 0 || len(agent.synthetic) != 1 || row.State != string(gatewayapi.ChatInputStateDelivered) {
		t.Fatalf("prompts = %d, synthetic = %d, state = %s", len(agent.prompts), len(agent.synthetic), row.State)
	}
	result := agent.synthetic[0]
	if result.Text != "Report ready" || *result.Delivery != gatewayapi.OpencodeSessionInboxDeliveryQueue {
		t.Fatalf("synthetic = %q via %v", result.Text, *result.Delivery)
	}
	actor := messageActor(t, *result.Metadata)
	if actor.Type != requestActorUser || actor.Id != input.AuthorID {
		t.Fatalf("continuation actor = %+v, want participant %s", actor, input.AuthorID)
	}
	metadata := *result.Metadata
	if metadata[opencodeInputMetadataKey] != input.ID.String() || !slices.Equal(metadata["agentz.dev/steps"].([]string), []string{"batch.a", "batch.b"}) {
		t.Fatalf("metadata = %v", metadata)
	}
}

type receiptAgent struct {
	gatewayapi.ClientWithResponsesInterface
	message string
}

func (a receiptAgent) SessionMessageGetWithResponse(context.Context, string, gatewayapi.OpencodeSessionID, gatewayapi.OpencodeSessionMessageID, ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionMessageGetResp, error) {
	if a.message == "" {
		return &gatewayapi.SessionMessageGetResp{HTTPResponse: &http.Response{StatusCode: http.StatusNotFound}}, nil
	}
	resp := &gatewayapi.SessionMessageGetResp{HTTPResponse: &http.Response{StatusCode: http.StatusOK}}
	resp.JSON200 = &struct {
		Data gatewayapi.OpencodeSessionMessageInfo `json:"data"`
	}{}
	err := json.Unmarshal([]byte(a.message), &resp.JSON200.Data)
	return resp, err
}

type receiptCase struct {
	message  string
	received []string
	done     bool
}

// TestInlineReceiptNeedsTheRecordedToolResult confirms an inline delivery
// only from the steps the tool call recorded once it completed.
func TestInlineReceiptNeedsTheRecordedToolResult(t *testing.T) {
	assistant := func(completed bool, tools ...string) string {
		message := `{"type":"assistant","id":"msg_a","agent":"build","model":{"id":"m","providerID":"p"},"time":{"created":1`
		if completed {
			message += `,"completed":2},"finish":"stop"`
		} else {
			message += `}`
		}
		return message + `,"content":[` + strings.Join(tools, ",") + `]}`
	}
	tool := func(id, state string) string {
		return `{"type":"tool","id":"` + id + `","name":"wait_steps","time":{"created":1},"state":` + state + `}`
	}
	completed := `{"status":"completed","input":{},"content":[],"metadata":{"receivedSteps":["b.1","b.2"]}}`
	cases := map[string]receiptCase{
		"completed call":         {message: assistant(true, tool("call_1", completed)), received: []string{"b.1", "b.2"}, done: true},
		"failed call":            {message: assistant(true, tool("call_1", `{"status":"error","input":{},"error":{"type":"aborted","message":"Stopped"}}`)), done: true},
		"running call":           {message: assistant(false, tool("call_1", `{"status":"running","input":{},"metadata":{}}`))},
		"message without call":   {message: assistant(true, tool("call_2", completed)), done: true},
		"message being written":  {message: assistant(false)},
		"message not stored yet": {},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			received, done, err := toolReceipt(t.Context(), receiptAgent{message: tc.message}, "agent", "ses", "msg_a", "call_1")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(received, tc.received) || done != tc.done {
				t.Fatalf("receipt = %v, done %t; want %v, done %t", received, done, tc.received, tc.done)
			}
		})
	}
}

// TestReceivingChatStepsNeedsTheToolCall refuses an inline claim it could
// never confirm.
func TestReceivingChatStepsNeedsTheToolCall(t *testing.T) {
	service := &Service{}
	_, apiErr := service.receiveChatSteps(t.Context(), stepTarget{input: uuid.New()}, []string{"b.1"}, new("msg_a"), nil)
	if apiErr == nil || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("error = %v, want 400", apiErr)
	}
}
