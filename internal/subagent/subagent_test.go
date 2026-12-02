package subagent

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const export = `{"info":{"id":"ses_1"},"messages":[
{"type":"user","id":"msg_1","text":"summarise"},
{"type":"assistant","id":"msg_2","content":[{"type":"text","text":"Checking the sources."},{"type":"tool","id":"call_1","name":"gateway_search"}],
 "tokens":{"input":100,"output":20,"reasoning":5,"cache":{"read":50,"write":0}}},
{"type":"assistant","id":"msg_3","content":[{"type":"reasoning","text":"done"},{"type":"text","text":"Three sources "},{"type":"text","text":"agree."}],
 "tokens":{"input":200,"output":30,"reasoning":0,"cache":{"read":0,"write":10}}},
{"type":"idle","id":"msg_4","outcome":"succeeded"}]}`

// fakeOpenCode plays a session that ends with exit code exit.
func fakeOpenCode(t *testing.T, exit int) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "export.json"), []byte(export), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$1" in
run)
  cat > /dev/null
  echo '{"type":"step_start","timestamp":1,"sessionID":"ses_1","part":{}}'
  echo '{"type":"text","timestamp":2,"sessionID":"ses_1","part":{"text":"Three sources agree."}}'
  exit ` + string(rune('0'+exit)) + `
  ;;
session)
  cat "` + dir + `/export.json"
  ;;
esac
`
	bin := filepath.Join(dir, "opencode")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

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

// TestRunFailure keeps a failed run's transcript and token usage and fails
// the step.
func TestRunFailure(t *testing.T) {
	t.Parallel()
	bin := fakeOpenCode(t, 3)
	prompt := filepath.Join(t.TempDir(), "prompt")
	if err := os.WriteFile(prompt, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	outputs := t.TempDir()
	err := Run(t.Context(), Config{OpenCode: bin, Model: "pool/fast", Prompt: prompt, Outputs: outputs})
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("Run() = %v, want exit code 3", err)
	}
	if got := read(t, filepath.Join(outputs, "transcript")); got != export {
		t.Fatalf("transcript = %s", got)
	}
	if got := read(t, filepath.Join(outputs, "tokens.json")); got != "415" {
		t.Fatalf("tokens = %q, want 415", got)
	}
}
