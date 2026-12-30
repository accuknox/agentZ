package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"
)

func (p *profile) claude(ctx context.Context, command *cli.Command, args []string) error {
	home := filepath.Join(p.dir, "claude")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if err := p.writeClaudeSettings(filepath.Join(home, "settings.json")); err != nil {
		return err
	}

	environment := environWithout(func(name string) bool {
		switch name {
		case "CLAUDE_CONFIG_DIR", "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY", "CLAUDE_CODE_GATEWAY_HINT_HEADERS",
			"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
			"CLAUDE_CODE_USE_MANTLE":
			return true
		}
		return strings.HasPrefix(name, "ANTHROPIC_")
	})

	child := exec.CommandContext(ctx, p.cliExecutable, args...)
	child.Env = append(environment,
		"CLAUDE_CONFIG_DIR="+home,
		"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY=1",
		"CLAUDE_CODE_GATEWAY_HINT_HEADERS=1",
	)
	return p.runNative(ctx, command, child, "Claude exited")
}

// writeClaudeSettings keeps native preferences and credentials while enforcing
// gateway selection and supported modes. Models arrive through authenticated
// managed settings.
func (p *profile) writeClaudeSettings(path string) error {
	settings := make(map[string]json.RawMessage)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if err := json.Unmarshal(data, &settings); err != nil {
			return fmt.Errorf("read Claude settings: %w", err)
		}
		if settings == nil {
			return errors.New("expected a JSON object in Claude settings")
		}
	}

	env := make(map[string]json.RawMessage)
	if raw := settings["env"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &env); err != nil {
			return fmt.Errorf("read Claude environment settings: %w", err)
		}
		if env == nil {
			env = make(map[string]json.RawMessage)
		}
	}
	// Persist correlation hints so native sessions that reuse this profile
	// also supply prompt IDs when started without the launcher environment.
	env["CLAUDE_CODE_GATEWAY_HINT_HEADERS"] = json.RawMessage(`"1"`)

	settings["env"], err = json.Marshal(env)
	if err != nil {
		return err
	}
	settings["forceLoginGatewayUrl"], err = json.Marshal(p.address)
	if err != nil {
		return err
	}
	settings["forceLoginMethod"] = json.RawMessage(`"gateway"`)
	settings["disableAutoMode"] = json.RawMessage(`"disable"`)

	data, err = json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return writeProfileFile(path, data)
}
