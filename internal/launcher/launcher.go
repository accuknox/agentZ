// Package launcher connects coding agents to AgentZ through a local relay.
package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/blang/semver/v4"
	"github.com/gofrs/flock"
	"github.com/urfave/cli/v3"
)

var errProfileName = errors.New("--profile requires an AgentZ profile name")

// Run launches coding agents and manages their local relay.
func Run(ctx context.Context, command *cli.Command) error {
	if command.Name == "headers" {
		return writeDesktopHeaders(command.Writer, command.String("profile-directory"))
	}
	// A launched agent shares the terminal and handles interrupts itself.
	if command.Name != "launch" {
		var cancel context.CancelFunc
		ctx, cancel = signal.NotifyContext(ctx, os.Interrupt)
		defer cancel()
	}

	name := command.String("profile")
	if command.IsSet("profile") && name == "" {
		return errProfileName
	}
	provider, args := "", command.Args().Slice()
	if command.Name == "launch" || command.Name == "login" {
		var err error
		provider, name, args, err = parseLaunchArgs(name, args)
		if err != nil {
			return err
		}
	}

	p, err := loadProfile(ctx, command.String("config"), name, provider)
	if err != nil {
		return err
	}
	if err := p.checkArgs(args); err != nil {
		return err
	}

	switch command.Name {
	case "launch", "login":
		return p.launch(ctx, command, args)
	case "serve":
		return p.serve(ctx)
	case "status", "stop":
		response, err := p.controlRelay(ctx, command.Name)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		_, err = io.Copy(command.Writer, response.Body)
		return err
	default:
		return fmt.Errorf("unknown command %q", command.Name)
	}
}

// parseLaunchArgs parses only the launcher prefix. Everything after -- or the
// first native argument belongs to the coding agent, including --profile.
func parseLaunchArgs(name string, args []string) (provider, profileName string, native []string, err error) {
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			args = args[1:]
			break
		}
		if known, ok := parseProvider(arg); ok && provider == "" {
			provider, args = known, args[1:]
			continue
		}

		value, inline := strings.CutPrefix(arg, "--profile=")
		if arg != "--profile" && !inline {
			break
		}
		if name != "" {
			return "", "", nil, errors.New("specify the AgentZ profile only once")
		}
		args = args[1:]
		if !inline {
			if len(args) == 0 || strings.HasPrefix(args[0], "--") {
				return "", "", nil, errProfileName
			}
			value, args = args[0], args[1:]
		}
		if value == "" {
			return "", "", nil, errProfileName
		}
		name = value
	}

	if provider == "" && name == "" && len(args) > 0 {
		return "", "", nil, errors.New(
			"usage: agentz launch [claude|codex|copilot|chatgpt-desktop|claude-desktop|github-copilot-desktop] [--profile NAME] [-- native flags]",
		)
	}
	return provider, name, args, nil
}

// checkArgs rejects native flags that would move a desktop app out of the
// directory that identifies it as belonging to this profile.
func (p *profile) checkArgs(args []string) error {
	var managed string
	switch p.Provider {
	case providerClaudeDesktop, providerChatGPTDesktop:
		managed = "--user-data-dir"
	case providerCopilotDesktop:
		managed = "--config-dir"
	default:
		return nil
	}

	for _, arg := range args {
		if arg == managed || strings.HasPrefix(arg, managed+"=") {
			return errors.New("AgentZ manages the desktop data directory. Use --profile to select an agent")
		}
	}
	return nil
}

func (p *profile) launch(ctx context.Context, command *cli.Command, args []string) error {
	// The OS releases this shared lock even if the launcher is killed.
	owner := flock.New(filepath.Join(p.dir, "relay.lock"))
	defer owner.Close()
	if _, err := owner.TryRLockContext(ctx, 50*time.Millisecond); err != nil {
		return fmt.Errorf("acquire relay ownership: %w", err)
	}

	if err := p.checkVersion(ctx); err != nil {
		return err
	}

	// Claude Desktop checks its models and credentials before it needs a relay.
	if p.Provider == providerClaudeDesktop {
		return p.claudeDesktop(ctx, command, args)
	}
	if err := p.ensureRelay(ctx); err != nil {
		return err
	}

	switch p.Provider {
	case providerCodex, providerChatGPTDesktop:
		return p.codex(ctx, command, args)
	case providerCopilot, providerCopilotDesktop:
		return p.copilot(ctx, command, args)
	}
	if command.Name == "login" {
		return errors.New("run agentz launch claude and complete its gateway sign-in")
	}
	return p.claude(ctx, command, args)
}

// checkVersion requires a native CLI recent enough for the relay's protocols.
func (p *profile) checkVersion(ctx context.Context) error {
	var minimum semver.Version
	switch p.Provider {
	case providerClaude:
		minimum = semver.Version{Major: 2, Minor: 1, Patch: 299}
	case providerCodex, providerChatGPTDesktop:
		minimum = semver.Version{Minor: 162, Patch: 1}
	case providerCopilot:
		minimum = semver.Version{Major: 1, Patch: 106}
	default:
		return nil
	}

	binary := p.cliExecutable
	if _, err := exec.LookPath(binary); err != nil {
		if p.Provider == providerChatGPTDesktop {
			return fmt.Errorf("install codex on PATH for ChatGPT Desktop: %w", err)
		}
		return fmt.Errorf("install %s or set executable in this profile: %w", binary, err)
	}
	output, err := exec.CommandContext(ctx, binary, "--version").Output()
	if err != nil {
		return fmt.Errorf("read %s version: %w", binary, err)
	}

	text, _, _ := strings.Cut(string(output), "\n")
	text = strings.TrimPrefix(text, "codex-cli ")
	text = strings.TrimPrefix(text, "GitHub Copilot CLI ")
	text, _, _ = strings.Cut(strings.TrimSpace(text), " ")
	current, err := semver.Parse(strings.TrimSuffix(text, "."))
	if err != nil {
		return fmt.Errorf("read %s version: %w", binary, err)
	}
	if current.LT(minimum) {
		return fmt.Errorf("AgentZ requires %s %s or later", binary, minimum)
	}
	return nil
}

// runNative runs an agent on the launcher's terminal and exits with its status.
func (p *profile) runNative(ctx context.Context, command *cli.Command, child *exec.Cmd, exitMessage string) error {
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, command.Writer, command.ErrWriter

	err := p.runAgent(ctx, child)
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return cli.Exit(exitMessage, exit.ExitCode())
	}
	return err
}

// environWithout copies the environment without the variables that drop
// matches. Names are upper case on Windows, where they are case-insensitive.
func environWithout(drop func(name string) bool) []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
		}
		return drop(name)
	})
}
