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

// fakeOpenCode records how it was run and plays a session that ends with
// exit code exit.
func fakeOpenCode(t *testing.T, exit int) (string, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "export.json"), []byte(export), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$1" in
run)
  echo "$@" > "` + dir + `/run-args"
  cat > "` + dir + `/prompt"
  echo '{"type":"step_start","timestamp":1,"sessionID":"ses_1","part":{}}'
  echo '{"type":"text","timestamp":2,"sessionID":"ses_1","part":{"text":"Three sources agree."}}'
  exit ` + string(rune('0'+exit)) + `
  ;;
session)
  echo "$@" > "` + dir + `/export-args"
  cat "` + dir + `/export.json"
  ;;
esac
`
	bin := filepath.Join(dir, "opencode")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, dir
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

// TestRun stores the transcript, final answer and token usage of a headless
// OpenCode run as the step's outputs.
func TestRun(t *testing.T) {
	t.Parallel()
	bin, dir := fakeOpenCode(t, 0)
	prompt := filepath.Join(t.TempDir(), "prompt")
	if err := os.WriteFile(prompt, []byte("summarise the sources"), 0o600); err != nil {
		t.Fatal(err)
	}
	outputs := t.TempDir()
	if err := Run(t.Context(), Config{OpenCode: bin, Model: "pool/fast", Prompt: prompt, Outputs: outputs}); err != nil {
		t.Fatal(err)
	}

	if got := read(t, filepath.Join(dir, "run-args")); got != "run --standalone --format json --auto --model pool/fast" {
		t.Fatalf("run args = %q", got)
	}
	if got := read(t, filepath.Join(dir, "prompt")); got != "summarise the sources" {
		t.Fatalf("prompt = %q", got)
	}
	if got := read(t, filepath.Join(dir, "export-args")); got != "session export --standalone ses_1" {
		t.Fatalf("export args = %q", got)
	}
	if got := read(t, filepath.Join(outputs, "transcript")); got != export {
		t.Fatalf("transcript = %s", got)
	}
	if got := read(t, filepath.Join(outputs, "result.json")); got != "Three sources agree." {
		t.Fatalf("result = %q, want the final answer", got)
	}
	if got := read(t, filepath.Join(outputs, "tokens.json")); got != "415" {
		t.Fatalf("tokens = %q, want 415", got)
	}
}

// TestRunFailure keeps a failed run's transcript and token usage and fails
// the step.
func TestRunFailure(t *testing.T) {
	t.Parallel()
	bin, _ := fakeOpenCode(t, 3)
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
