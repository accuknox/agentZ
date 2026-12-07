package subagent

import "testing"

const export = `{"info":{"id":"ses_1"},"messages":[
{"type":"user","id":"msg_1","text":"summarise"},
{"type":"assistant","id":"msg_2","content":[{"type":"text","text":"Checking the sources."},{"type":"tool","id":"call_1","name":"gateway_search"}],
 "tokens":{"input":100,"output":20,"reasoning":5,"cache":{"read":50,"write":0}}},
{"type":"assistant","id":"msg_3","content":[{"type":"reasoning","text":"done"},{"type":"text","text":"Three sources "},{"type":"text","text":"agree."}],
 "tokens":{"input":200,"output":30,"reasoning":0,"cache":{"read":0,"write":10}}},
{"type":"idle","id":"msg_4","outcome":"succeeded"}]}`

// TestSummarize answers with the last assistant message's text and counts
// every assistant message's tokens.
func TestSummarize(t *testing.T) {
	t.Parallel()
	answer, tokens, err := summarize([]byte(export))
	if err != nil {
		t.Fatal(err)
	}
	if answer != "Three sources agree." || tokens != 415 {
		t.Fatalf("summarize() = %q, %d, want the final answer and 415 tokens", answer, tokens)
	}
}
