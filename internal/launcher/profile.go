package launcher

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/cenkalti/backoff/v7"
	"go.yaml.in/yaml/v3"
)

const (
	providerClaude         = "claude"
	providerCodex          = "codex"
	providerCopilot        = "github-copilot-cli"
	providerClaudeDesktop  = "claude-desktop"
	providerChatGPTDesktop = "chatgpt-desktop"
	providerCopilotDesktop = "github-copilot-desktop"
)

type configuration struct {
	ServerURL      string                     `yaml:"serverURL"`
	ExternalAgents []map[string]externalAgent `yaml:"externalAgents"`
}

type externalAgent struct {
	Provider          string `yaml:"provider"`
	ServerURL         string `yaml:"serverUrl,omitempty"`
	ClientID          string `yaml:"clientID"`
	Executable        string `yaml:"executable,omitempty"`
	DesktopExecutable string `yaml:"desktopExecutable,omitempty"`
}

// profile is a configured external agent together with its local state
// directory and the identity of the relay that serves it.
type profile struct {
	Provider          string
	ClientID          string
	cliExecutable     string
	desktopExecutable string
	name              string
	configPath        string
	dir               string
	address           string
	ownerKey          string
	clientKey         string
	upstream          *url.URL
}

// loadProfile selects an agent by profile name, by provider, or as the first
// one configured, and prepares its state directory.
func loadProfile(ctx context.Context, configPath, name, provider string) (*profile, error) {
	root, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	if configPath == "" {
		configPath = filepath.Join(root, "agentz", "config.yaml")
	}
	configPath, err = filepath.Abs(configPath)
	if err != nil {
		return nil, err
	}

	config, err := readConfiguration(configPath)
	if err != nil {
		return nil, err
	}
	name, agent, err := config.selectAgent(name, provider)
	if err != nil {
		return nil, err
	}

	if agent.ServerURL == "" {
		agent.ServerURL = config.ServerURL
	}
	upstream, err := parseOrigin(agent.ServerURL)
	if err != nil {
		return nil, err
	}
	if agent.ClientID == "" || strings.ContainsAny(agent.ClientID, "\r\n\t ") {
		return nil, errors.New("clientID must be the OAuth client ID from your agent setup")
	}

	// The server and client select the state directory and the relay port, so
	// every launcher of the same agent finds the same relay.
	digest := sha256.Sum256([]byte(upstream.String() + "\x00" + agent.ClientID))
	port := 20000 + (int(digest[0])<<8|int(digest[1]))%30000
	dir := filepath.Join(root, "agentz", "profiles", hex.EncodeToString(digest[:8]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	ownerKey, err := loadOwnerKey(ctx, filepath.Join(dir, "relay.key"))
	if err != nil {
		return nil, err
	}

	p := &profile{
		Provider:   agent.Provider,
		ClientID:   agent.ClientID,
		name:       name,
		configPath: configPath,
		dir:        dir,
		address:    "http://127.0.0.1:" + strconv.Itoa(port),
		ownerKey:   string(ownerKey),
		clientKey:  clientKey(ownerKey),
		upstream:   upstream,
	}
	switch agent.Provider {
	case providerClaude, providerCodex:
		p.cliExecutable = cmp.Or(agent.Executable, agent.Provider)
	case providerCopilot:
		p.cliExecutable = cmp.Or(agent.Executable, "copilot")
	default:
		p.desktopExecutable = cmp.Or(agent.Executable, agent.DesktopExecutable)
		if agent.Provider == providerChatGPTDesktop {
			// ChatGPT Desktop uses a separate Codex CLI for sign-in and model discovery.
			p.cliExecutable = "codex"
		}
	}
	return p, nil
}

func readConfiguration(path string) (configuration, error) {
	var config configuration

	file, err := os.Open(path)
	if err != nil {
		return config, fmt.Errorf("read %s: %w\nAdd serverURL and externalAgents from your agent setup instructions", path, err)
	}
	defer file.Close()

	decoder := yaml.NewDecoder(io.LimitReader(file, 64<<10))
	decoder.KnownFields(true)
	if err := decoder.Decode(&config); err != nil {
		return config, fmt.Errorf("read AgentZ configuration: %w", err)
	}
	if err := decoder.Decode(new(configuration)); !errors.Is(err, io.EOF) {
		return config, errors.New("AgentZ configuration must contain one YAML document")
	}
	return config, nil
}

// selectAgent validates every entry, including those it does not select.
func (config configuration) selectAgent(profileName, provider string) (string, externalAgent, error) {
	var selected externalAgent

	if len(config.ExternalAgents) == 0 {
		return "", selected, errors.New("externalAgents must contain at least one named agent")
	}

	selectedName := ""
	names := make(map[string]bool, len(config.ExternalAgents))
	for index, entry := range config.ExternalAgents {
		if len(entry) != 1 {
			return "", selected, fmt.Errorf("externalAgents entry %d must contain exactly one named agent", index+1)
		}

		for name, agent := range entry {
			if strings.TrimSpace(name) == "" || strings.ContainsFunc(name, unicode.IsControl) {
				return "", selected, errors.New("external agent profile names must not be empty or contain control characters")
			}
			if names[name] {
				return "", selected, fmt.Errorf("duplicate external agent profile %q", name)
			}
			names[name] = true

			known, ok := parseProvider(agent.Provider)
			if !ok {
				return "", selected, fmt.Errorf("profile %q: unsupported external agent provider %q", name, agent.Provider)
			}
			agent.Provider = known

			matches := name == profileName
			if profileName == "" {
				matches = provider == "" || provider == agent.Provider
			}
			if matches && selectedName == "" {
				selected, selectedName = agent, name
			}
		}
	}

	if selectedName == "" && profileName != "" {
		return "", selected, fmt.Errorf("external agent profile %q was not found", profileName)
	}
	if selectedName == "" {
		return "", selected, fmt.Errorf("no external agent profile is configured for %s", provider)
	}
	if provider != "" && provider != selected.Provider {
		return "", selected, fmt.Errorf("profile %q uses %s, not %s", selectedName, selected.Provider, provider)
	}
	return selectedName, selected, nil
}

// parseProvider resolves a provider name, accepting copilot as a shorthand.
func parseProvider(name string) (string, bool) {
	switch name {
	case "copilot":
		return providerCopilot, true
	case providerClaude, providerCodex, providerCopilot,
		providerClaudeDesktop, providerChatGPTDesktop, providerCopilotDesktop:
		return name, true
	}
	return "", false
}

func parseOrigin(server string) (*url.URL, error) {
	origin, err := url.Parse(server)
	if err != nil {
		return nil, fmt.Errorf("invalid serverURL: %w", err)
	}

	host := origin.Hostname()
	loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	secure := origin.Scheme == "https" || origin.Scheme == "http" && loopback
	bare := origin.User == nil && origin.RawQuery == "" && origin.Fragment == ""
	rootPath := origin.Path == "" || origin.Path == "/"
	if origin.Host == "" || !bare || !rootPath || !secure {
		return nil, errors.New("serverURL must be an HTTPS origin. HTTP is allowed on loopback addresses for local development")
	}

	origin.Path = ""
	return origin, nil
}

// loadOwnerKey returns the secret that authenticates launchers and the relay
// to each other, creating it on first use.
func loadOwnerKey(ctx context.Context, path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err == nil {
		_, writeErr := file.WriteString(hex.EncodeToString([]byte(rand.Text())))
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return nil, err
		}
	}

	// Another launcher may still be writing the key.
	read := func() ([]byte, error) {
		key, err := os.ReadFile(path)
		if err != nil {
			return nil, backoff.Permanent(err)
		}
		if len(key) < 32 {
			return nil, errors.New("relay identity file is incomplete. Remove it and launch again")
		}
		return key, nil
	}
	interval := backoff.NewConstantBackOff(25 * time.Millisecond)
	return backoff.Retry(ctx, read, backoff.WithMaxTries(20), backoff.WithBackOff(interval))
}

// clientKey derives the local credential native clients present to the relay
// from the relay's owner key, so it never reveals the owner key itself.
func clientKey(ownerKey []byte) string {
	capability := sha256.Sum256(append([]byte("agentz-local-client\x00"), ownerKey...))
	return hex.EncodeToString(capability[:])
}

// writeProfileFile replaces a file by renaming, so concurrent launches and
// native apps never read a truncated one.
func writeProfileFile(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".agentz-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())

	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
