// Package subagent runs a sub-agent step: OpenCode headless on the step's
// prompt, with the step's transcript, final answer and token usage stored as
// its outputs.
package subagent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Config locates a sub-agent step's model, prompt and outputs.
type Config struct {
	Model string
	// Prompt is the file Argo wrote the step's prompt to.
	Prompt string
	// Outputs is the step's outputs directory.
	Outputs string
}

// runEvent is the part of each `opencode run --format json` event Run reads:
// the session it belongs to.
type runEvent struct {
	SessionID string `json:"sessionID"`
}

// Run runs the prompt to completion in a private OpenCode server, then
// exports the session. Permission requests are approved, as in any
// unattended workflow run. Questions cannot be answered, so they are cancelled.
// A failed run still stores its transcript and token usage, then fails the
// step.
func Run(ctx context.Context, cfg Config) error {
	prompt, err := os.Open(cfg.Prompt)
	if err != nil {
		return err
	}
	defer prompt.Close()
	run := exec.CommandContext(ctx, "opencode", "run", "--standalone", "--format", "json", "--auto", "--model", cfg.Model)
	run.Stdin = prompt
	run.Stderr = os.Stderr
	events, err := run.StdoutPipe()
	if err != nil {
		return err
	}
	if err := run.Start(); err != nil {
		return err
	}
	var session string
	lines := bufio.NewScanner(events)
	lines.Buffer(nil, 64<<20)
	for lines.Scan() {
		fmt.Println(lines.Text())
		if session == "" {
			var event runEvent
			if json.Unmarshal(lines.Bytes(), &event) == nil {
				session = event.SessionID
			}
		}
	}
	// A line too long for the scanner stops it, and opencode would then block
	// on a full pipe, so drain the rest into the step's log.
	_, _ = io.Copy(os.Stdout, events)
	runErr := run.Wait()
	if session == "" {
		return errors.Join(errors.New("opencode run started no session"), runErr)
	}

	transcript, err := exec.CommandContext(ctx, "opencode", "session", "export", "--standalone", session).Output()
	if err != nil {
		return errors.Join(runErr, fmt.Errorf("export session %s: %w", session, err))
	}
	err = os.WriteFile(filepath.Join(cfg.Outputs, agentzv1alpha1.StepTranscriptOutput), transcript, 0o644)
	if err != nil {
		return errors.Join(runErr, err)
	}
	answer, tokens, err := summarize(transcript)
	if err != nil {
		return errors.Join(runErr, err)
	}
	err = os.WriteFile(filepath.Join(cfg.Outputs, filepath.Base(agentzv1alpha1.StepResultFile)), []byte(answer), 0o644)
	if err != nil {
		return errors.Join(runErr, err)
	}
	used := strconv.FormatInt(tokens, 10)
	err = os.WriteFile(filepath.Join(cfg.Outputs, filepath.Base(agentzv1alpha1.StepTokensFile)), []byte(used), 0o644)
	return errors.Join(runErr, err)
}

// summarize reads the final answer, the text of the last assistant message,
// and the tokens every assistant message of the session used.
func summarize(transcript []byte) (string, int64, error) {
	var session gatewayapi.OpencodeSessionTransferData
	if err := json.Unmarshal(transcript, &session); err != nil {
		return "", 0, fmt.Errorf("read transcript: %w", err)
	}
	var answer string
	var tokens float64
	for _, message := range session.Messages {
		kind, err := message.Discriminator()
		if err != nil || kind != string(gatewayapi.Assistant) {
			continue
		}
		assistant, err := message.AsOpencodeSessionMessageAssistant()
		if err != nil {
			return "", 0, fmt.Errorf("read transcript: %w", err)
		}
		if used := assistant.Tokens; used != nil {
			tokens += used.Input + used.Output + used.Reasoning + used.Cache.Read + used.Cache.Write
		}
		var text strings.Builder
		for _, item := range assistant.Content {
			kind, err := item.Discriminator()
			if err != nil || kind != string(gatewayapi.OpencodeSessionMessageAssistantTextTypeText) {
				continue
			}
			part, err := item.AsOpencodeSessionMessageAssistantText()
			if err != nil {
				return "", 0, fmt.Errorf("read transcript: %w", err)
			}
			text.WriteString(part.Text)
		}
		if text.Len() > 0 {
			answer = text.String()
		}
	}
	return answer, int64(tokens), nil
}
