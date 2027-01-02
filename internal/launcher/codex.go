package launcher

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/cli/browser"
	"github.com/pelletier/go-toml/v2"
	"github.com/sourcegraph/jsonrpc2"
	"github.com/urfave/cli/v3"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// Codex's generic instructions are fetched alongside its pinned protocol.
// Known models retain their version-matched instructions from the binary.
//
//go:embed codex_prompt.gen.md
var codexInstructions string

// codexTransport joins the app-server pipes for the JSON-RPC client.
type codexTransport struct {
	io.Reader
	io.WriteCloser
}

type codexTables struct {
	Providers map[string]any `toml:"model_providers"`
	Servers   map[string]any `toml:"mcp_servers"`
}

type codexCatalog struct {
	Models []json.RawMessage `json:"models"`
}

type codexReasoningLevel struct {
	Effort      string `json:"effort"`
	Description string `json:"description"`
}

type codexTruncation struct {
	Mode  string `json:"mode"`
	Limit int    `json:"limit"`
}

// Unknown models follow Codex's model_info_from_slug fallback.
// Codex fills in omitted fields. Apps usage must be false to match its
// fallback, since deserialization otherwise enables it.
type codexModel struct {
	Slug                         string                `json:"slug"`
	DisplayName                  string                `json:"display_name"`
	SupportedReasoningLevels     []codexReasoningLevel `json:"supported_reasoning_levels"`
	ShellType                    string                `json:"shell_type"`
	Visibility                   string                `json:"visibility"`
	SupportedInAPI               bool                  `json:"supported_in_api"`
	Priority                     int32                 `json:"priority"`
	SupportVerbosity             bool                  `json:"support_verbosity"`
	IncludeAppsUsageInstructions bool                  `json:"include_apps_usage_instructions"`
	TruncationPolicy             codexTruncation       `json:"truncation_policy"`
	ExperimentalSupportedTools   []string              `json:"experimental_supported_tools"`
	ContextWindow                int64                 `json:"context_window"`
	MaxContextWindow             int64                 `json:"max_context_window"`
	BaseInstructions             string                `json:"base_instructions"`
}

func (p *profile) codex(ctx context.Context, command *cli.Command, args []string) error {
	chatGPT := p.Provider == providerChatGPTDesktop
	if chatGPT && command.Name == "login" && slices.Equal(args, []string{"--mcp"}) {
		args = []string{"mcp", "login", "agentz"}
	}
	// MCP owns a separate OAuth grant and does not need an inference login.
	mcp := len(args) > 0 && args[0] == "mcp"

	home := filepath.Join(p.dir, "codex")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	environment := environWithout(func(name string) bool {
		return name == "CODEX_HOME" || name == "CODEX_API_KEY" || strings.HasPrefix(name, "OPENAI_")
	})
	environment = append(environment, "CODEX_HOME="+home)

	overrides := p.codexOverrides()
	if !mcp {
		approved, err := p.approvedCodexModels(ctx, command, overrides, environment)
		if err != nil {
			return err
		}
		modelFile := filepath.Join(home, "models.json")
		model, err := p.writeCodexModels(ctx, approved, modelFile, environment)
		if err != nil {
			return err
		}
		if command.Name == "login" {
			message := "Codex is connected."
			if chatGPT {
				message = "ChatGPT Desktop is connected."
			}
			fmt.Fprintln(command.Writer, message)
			return nil
		}
		overrides = append(overrides, "model="+tomlString(model), "model_catalog_json="+tomlString(modelFile))
	}

	if !chatGPT || mcp {
		args = append(codexFlags(overrides), args...)
		child := exec.CommandContext(ctx, p.cliExecutable, args...)
		child.Env = environment
		return p.runNative(ctx, command, child, "Codex exited.")
	}

	if err := writeCodexConfig(filepath.Join(home, "config.toml"), overrides); err != nil {
		return err
	}
	binary := p.desktopExecutable
	if binary == "" {
		binary = "chatgpt"
		if runtime.GOOS == "darwin" {
			binary = "/Applications/ChatGPT.app/Contents/MacOS/ChatGPT"
		}
	}
	executable, err := exec.LookPath(binary)
	if err != nil {
		return fmt.Errorf("install ChatGPT Desktop or set executable in this profile: %w", err)
	}

	args = append([]string{"--user-data-dir=" + filepath.Join(p.dir, "chatgpt")}, args...)
	child := exec.CommandContext(ctx, executable, args...)
	child.Env = environment
	return p.runNative(ctx, command, child, "ChatGPT Desktop exited.")
}

// codexOverrides returns the TOML assignments that route Codex through AgentZ.
func (p *profile) codexOverrides() []string {
	upstream := p.upstream.String()
	client := tomlString(p.ClientID)
	resource := tomlString(upstream + "/api/inference/v1")

	provider := fmt.Sprintf(`model_providers.agentz={
		name="AgentZ",
		base_url=%s,
		wire_api="responses",
		request_max_retries=0,
		stream_max_retries=0,
		requires_openai_auth=false,
		supports_websockets=false,
		gateway_oauth={
			authorization_url=%s,
			token_url=%s,
			client_id=%s,
			resource=%s,
			scopes=["openid","profile","email","offline_access","inference:use"],
			redirect_port=8766,
			delivery={kind="header",name="X-AgentZ-Authorization",scheme="Bearer"}
		}
	}`,
		resource,
		tomlString(upstream+"/api/auth/oauth2/authorize?prompt=consent"),
		tomlString(p.address+"/oauth/token"),
		client,
		resource,
	)
	mcp := fmt.Sprintf(`mcp_servers.agentz={
		url=%s,
		scopes=["mcp:use","offline_access"],
		oauth={
			client_id=%s,
			callback_port=8767,
			callback_url="http://127.0.0.1:8767/callback"
		}
	}`, tomlString(upstream+"/api/mcp"), client)

	return []string{
		`model_provider="agentz"`,
		`web_search="disabled"`,
		"mcp_oauth_callback_port=8767",
		provider,
		mcp,
	}
}

// tomlString quotes a value. JSON strings are valid TOML basic strings,
// including Windows paths.
func tomlString(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func codexFlags(overrides []string) []string {
	flags := make([]string, 0, 2*len(overrides))
	for _, override := range overrides {
		flags = append(flags, "-c", override)
	}
	return flags
}

// approvedCodexModels returns the approved models that the relay cached at sign-in.
// They let normal launches skip the login controller, because Codex refreshes
// its own credentials.
func (p *profile) approvedCodexModels(ctx context.Context, command *cli.Command, overrides, environment []string) (gatewayapi.DelegationCatalog, error) {
	var approved gatewayapi.DelegationCatalog

	cache := filepath.Join(p.dir, "codex-catalog.json")
	data, err := os.ReadFile(cache)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return approved, fmt.Errorf("read approved models: %w", err)
	}
	if err != nil || command.Name == "login" {
		if err := p.codexLogin(ctx, command, overrides, environment); err != nil {
			return approved, err
		}
		data, err = os.ReadFile(cache)
	}
	if err != nil {
		return approved, fmt.Errorf("read approved models: %w\nRun 'agentz login %s' with the same --profile", err, p.Provider)
	}

	if err := json.Unmarshal(data, &approved); err != nil {
		return approved, fmt.Errorf("read approved models: %w", err)
	}
	return approved, nil
}

// codexLogin drives Codex's own OAuth flow through its app server.
func (p *profile) codexLogin(ctx context.Context, command *cli.Command, overrides, environment []string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	args := append([]string{"app-server", "--strict-config"}, codexFlags(overrides)...)
	child := exec.CommandContext(ctx, p.cliExecutable, args...)
	child.Env, child.Stderr = environment, command.ErrWriter
	input, err := child.StdinPipe()
	if err != nil {
		return err
	}
	output, err := child.StdoutPipe()
	if err != nil {
		input.Close()
		return err
	}
	if err := child.Start(); err != nil {
		input.Close()
		output.Close()
		return err
	}
	defer func() {
		input.Close()
		cancel()
		child.Wait()
	}()
	defer output.Close()

	handler := jsonrpc2.HandlerWithError(func(_ context.Context, _ *jsonrpc2.Conn, request *jsonrpc2.Request) (any, error) {
		if request.Method != "account/gatewayOAuth/changed" || request.Params == nil {
			return nil, nil
		}
		var changed GatewayOAuthChangedNotification
		if err := json.Unmarshal(*request.Params, &changed); err != nil {
			return nil, err
		}
		if changed.AuthUrl == nil {
			return nil, nil
		}

		fmt.Fprintln(command.Writer, "Sign in to AgentZ in your browser:", *changed.AuthUrl)
		// SSH users can open the printed URL on their own machine.
		if runtime.GOOS != "linux" || os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" {
			// Opening can block for as long as the browser runs, so it must not
			// hold up the connection and may outlive the sign-in.
			go func() { browser.OpenURL(*changed.AuthUrl) }()
		}
		return nil, nil
	})
	stream := jsonrpc2.NewPlainObjectStream(codexTransport{Reader: output, WriteCloser: input})
	conn := jsonrpc2.NewConn(ctx, stream, handler)
	defer conn.Close()

	// Codex accepts a JSON-RPC version field but leaves it out of replies.
	// The JSON-RPC client supports both forms.
	initialize := InitializeParams{
		ClientInfo: ClientInfo{Name: "agentz", Version: command.Root().Version},
		Capabilities: &InitializeParamsCapabilities{
			ExperimentalApi:      true,
			ExplicitGatewayOauth: new(true),
		},
	}
	if err := conn.Call(ctx, "initialize", initialize, nil); err != nil {
		return err
	}
	if err := conn.Notify(ctx, "initialized", nil); err != nil {
		return err
	}
	var state GatewayOAuthReadResponse
	if err := conn.Call(ctx, "account/gatewayOAuth/read", nil, &state); err != nil {
		return err
	}
	if !state.Required {
		return errors.New("codex did not select the AgentZ OAuth provider")
	}
	return conn.Call(ctx, "account/gatewayOAuth/login", nil, nil)
}

// writeCodexModels writes a catalog of the approved models that Codex can use
// and returns the ID of the first one.
func (p *profile) writeCodexModels(ctx context.Context, approved gatewayapi.DelegationCatalog, path string, environment []string) (string, error) {
	child := exec.CommandContext(ctx, p.cliExecutable, "debug", "models", "--bundled")
	child.Env = environment
	data, err := child.Output()
	if err != nil {
		return "", fmt.Errorf("read Codex's version-matched model catalog: %w", err)
	}
	var bundled codexCatalog
	if err := json.Unmarshal(data, &bundled); err != nil {
		return "", err
	}

	first := ""
	var catalog codexCatalog
	for _, model := range approved.Models {
		tools := model.ModelInfo != nil && model.ModelInfo.Capabilities.ToolCall
		if !tools || !supportsAPI(model, gatewayapi.Responses, true) {
			continue
		}
		entry, err := codexEntry(model, bundled)
		if err != nil {
			return "", err
		}
		catalog.Models = append(catalog.Models, entry)
		if first == "" {
			first = model.Id
		}
	}
	if first == "" {
		return "", fmt.Errorf(
			"no approved model supports native Responses and tools. Run 'agentz login %s' with the same --profile and select a compatible model",
			p.Provider,
		)
	}

	data, err = json.Marshal(catalog)
	if err != nil {
		return "", err
	}
	return first, writeProfileFile(path, data)
}

// codexEntry describes an approved model, keeping Codex's own settings for the
// models it knows.
func codexEntry(approved gatewayapi.DelegationModel, bundled codexCatalog) (json.RawMessage, error) {
	for _, raw := range bundled.Models {
		var native codexModel
		if err := json.Unmarshal(raw, &native); err != nil {
			return nil, err
		}
		if native.Slug != approved.Model {
			continue
		}

		// Change only the routing ID, and show models that Codex hides.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
		slug, err := json.Marshal(approved.Id)
		if err != nil {
			return nil, err
		}
		fields["slug"] = slug
		fields["visibility"] = json.RawMessage(`"list"`)
		return json.Marshal(fields)
	}

	return json.Marshal(codexModel{
		Slug:                       approved.Id,
		DisplayName:                approved.ModelDisplayName,
		SupportedReasoningLevels:   []codexReasoningLevel{},
		ShellType:                  "unified_exec",
		Visibility:                 "list",
		SupportedInAPI:             true,
		Priority:                   99,
		TruncationPolicy:           codexTruncation{Mode: "bytes", Limit: 10000},
		ExperimentalSupportedTools: []string{},
		ContextWindow:              272000,
		MaxContextWindow:           272000,
		BaseInstructions:           codexInstructions,
	})
}

// writeCodexConfig merges overrides into the configuration file that the
// desktop app reads. Other settings, providers and MCP servers are preserved.
func writeCodexConfig(path string, overrides []string) error {
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	config := make(map[string]any)
	tables := codexTables{Providers: make(map[string]any), Servers: make(map[string]any)}
	if len(existing) != 0 {
		if err := toml.Unmarshal(existing, &config); err != nil {
			return fmt.Errorf("read desktop configuration: %w", err)
		}
		if err := toml.Unmarshal(existing, &tables); err != nil {
			return err
		}
	}

	// TOML 1.0 inline tables must stay on one line.
	inline := strings.NewReplacer("\n", " ", "\t", " ")
	for _, override := range overrides {
		assignment := []byte(inline.Replace(override))
		update := make(map[string]any)
		if err := toml.Unmarshal(assignment, &update); err != nil {
			return err
		}
		var managed codexTables
		if err := toml.Unmarshal(assignment, &managed); err != nil {
			return err
		}
		maps.Copy(tables.Providers, managed.Providers)
		maps.Copy(tables.Servers, managed.Servers)
		maps.Copy(config, update)
	}
	config["model_providers"], config["mcp_servers"] = tables.Providers, tables.Servers

	data, err := toml.Marshal(config)
	if err != nil {
		return err
	}
	return writeProfileFile(path, data)
}
