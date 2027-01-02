package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/gofrs/flock"
	"github.com/tailscale/hujson"
	"github.com/tmaxmax/go-sse"
	"github.com/urfave/cli/v3"
	"gomodules.xyz/jsonpatch/v2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type copilotProvider struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	BaseURL   string `json:"baseUrl"`
	APIKey    string `json:"apiKey"`
	WireAPI   string `json:"wireApi,omitempty"`
	Transport string `json:"transport"`
}

type copilotModel struct {
	ID                     string              `json:"id"`
	Provider               string              `json:"provider"`
	Name                   string              `json:"name"`
	WireModel              string              `json:"wireModel"`
	ModelID                string              `json:"modelId"`
	MaxPromptTokens        *int32              `json:"maxPromptTokens,omitempty"`
	MaxContextWindowTokens int32               `json:"maxContextWindowTokens,omitempty"`
	MaxOutputTokens        int32               `json:"maxOutputTokens,omitempty"`
	Capabilities           copilotCapabilities `json:"capabilities"`
}

type copilotCapabilities struct {
	Supports copilotSupport `json:"supports"`
	Limits   copilotLimits  `json:"limits"`
}

type copilotLimits struct {
	Prompt  *int32 `json:"max_prompt_tokens,omitempty"`
	Context int32  `json:"max_context_window_tokens,omitempty"`
	Output  int32  `json:"max_output_tokens,omitempty"`
}

type copilotSupport struct {
	Vision    bool `json:"vision"`
	ToolCalls bool `json:"toolCalls"`
	Streaming bool `json:"streaming"`
}

type copilotRegistry struct {
	Providers []copilotProvider `json:"providers"`
	Models    []copilotModel    `json:"models"`
}

type copilotServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Tools   []string          `json:"tools"`
}

type copilotOutput struct {
	OutputIndex int               `json:"output_index"`
	Item        json.RawMessage   `json:"item"`
	Response    copilotCompletion `json:"response"`
}

type copilotCompletion struct {
	Output []json.RawMessage `json:"output"`
}

// copilotStream retains completed items when subscription backends omit them
// from response.completed. Copilot renders deltas but its native telemetry
// reads the completed response. Only observed output items are restored.
type copilotStream struct {
	io.ReadCloser
	next  func() (sse.Event, error, bool)
	stop  func()
	data  []byte
	items map[int]json.RawMessage
	size  int
}

// Read preserves streamed events and retains items for the terminal response.
func (s *copilotStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(s.data) == 0 {
		if err := s.advance(); err != nil {
			return 0, err
		}
	}
	n := copy(p, s.data)
	s.data = s.data[n:]
	return n, nil
}

// advance encodes the next upstream event into data.
func (s *copilotStream) advance() error {
	event, err, ok := s.next()
	if err != nil {
		return err
	}
	if !ok {
		return io.EOF
	}

	switch event.Type {
	case "response.output_item.done":
		err = s.retain(event.Data)
	case "response.completed":
		event.Data, err = s.restore(event.Data)
	}
	if err != nil {
		return err
	}

	var message sse.Message
	message.AppendData(event.Data)
	message.Type, err = sse.NewType(event.Type)
	if err != nil {
		return err
	}
	message.ID, err = sse.NewID(event.LastEventID)
	if err != nil {
		return err
	}
	s.data, err = message.MarshalText()
	return err
}

func (s *copilotStream) retain(data string) error {
	var output copilotOutput
	if err := json.Unmarshal([]byte(data), &output); err != nil {
		return err
	}
	s.size += len(output.Item) - len(s.items[output.OutputIndex])
	if s.size > 32<<20 {
		return errors.New("response exceeds the Copilot relay limit")
	}
	s.items[output.OutputIndex] = output.Item
	return nil
}

// restore adds the retained items to a completed response that has no output.
func (s *copilotStream) restore(data string) (string, error) {
	var completed copilotOutput
	if err := json.Unmarshal([]byte(data), &completed); err != nil {
		return "", err
	}
	if len(completed.Response.Output) > 0 || len(s.items) == 0 {
		return data, nil
	}

	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(data), &envelope); err != nil {
		return "", err
	}
	var response map[string]json.RawMessage
	if err := json.Unmarshal(envelope["response"], &response); err != nil {
		return "", err
	}
	if response == nil {
		return "", errors.New("missing completed Copilot response")
	}

	items := make([]json.RawMessage, 0, len(s.items))
	for _, index := range slices.Sorted(maps.Keys(s.items)) {
		items = append(items, s.items[index])
	}
	output, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	response["output"] = output
	envelope["response"], err = json.Marshal(response)
	if err != nil {
		return "", err
	}
	restored, err := json.Marshal(envelope)
	return string(restored), err
}

// Close releases the upstream body and the suspended SSE iterator.
func (s *copilotStream) Close() error {
	err := s.ReadCloser.Close()
	s.stop()
	return err
}

func (p *profile) copilot(ctx context.Context, command *cli.Command, args []string) error {
	if command.Name == "login" {
		resource := "inference"
		if slices.Equal(args, []string{"--mcp"}) {
			resource, args = "mcp", nil
		}
		if len(args) != 0 {
			return fmt.Errorf("usage: agentz login %s [--profile NAME] [--mcp]", p.Provider)
		}
		return p.loginDevice(ctx, command, resource)
	}

	desktop := p.Provider == providerCopilotDesktop
	home := filepath.Join(p.dir, "copilot")
	providersPath := filepath.Join(home, "providers.json")
	binary := p.cliExecutable
	if desktop {
		providersPath = filepath.Join(p.dir, "desktop-connection.json")
		binary = p.desktopExecutable
		if binary == "" {
			switch runtime.GOOS {
			case "darwin":
				binary = "/Applications/GitHub Copilot.app/Contents/MacOS/github"
			case "windows":
				binary = "github.exe"
			default:
				binary = "copilot-desktop"
			}
		}
		if _, err := exec.LookPath(binary); err != nil {
			return fmt.Errorf("install GitHub Copilot Desktop or set executable in this profile: %w", err)
		}
		lock, err := p.lockCopilotDesktop(ctx)
		if err != nil {
			return err
		}
		defer lock.Close()
	}

	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	var registry copilotRegistry
	if desktop || !copilotManagement(args) {
		_, err := os.Stat(p.credentialPath("inference"))
		if errors.Is(err, os.ErrNotExist) {
			if err := p.loginDevice(ctx, command, "inference"); err != nil {
				return err
			}
		}
		registry, err = p.copilotModels(ctx)
		if err != nil {
			return err
		}
		data, err := json.MarshalIndent(registry, "", "  ")
		if err != nil {
			return err
		}
		if err := writeProfileFile(providersPath, data); err != nil {
			return err
		}
	}
	if _, err := os.Stat(p.credentialPath("mcp")); err == nil {
		if err := p.writeCopilotMCP(filepath.Join(home, "mcp-config.json")); err != nil {
			return err
		}
	}

	environment := p.copilotEnvironment(home)
	if desktop {
		instructions := desktopInstructionData{Path: providersPath}
		err := desktopInstructions.ExecuteTemplate(command.Writer, "copilot_desktop.tmpl", instructions)
		if err != nil {
			return err
		}
		args = append([]string{"--config-dir", home}, args...)
	}
	if !desktop {
		environment = append(environment, "COPILOT_PROVIDERS_CONFIG="+providersPath)
		if len(registry.Models) > 0 {
			model, err := copilotModelOverride(ctx, binary, registry, environment)
			if err != nil {
				return err
			}
			if model != "" {
				environment = append(environment, "COPILOT_MODEL="+model)
			}
		}
		args = append([]string{"--disable-builtin-mcps"}, args...)
	}

	child := exec.CommandContext(ctx, binary, args...)
	child.Env = environment
	return p.runNative(ctx, command, child, "Copilot exited.")
}

// lockCopilotDesktop admits one desktop app per profile. The lock serializes
// cold launches, when neither process may be visible to the other yet.
func (p *profile) lockCopilotDesktop(ctx context.Context) (*flock.Flock, error) {
	lock := flock.New(filepath.Join(p.dir, "desktop.lock"))
	locked, err := lock.TryLock()
	if err != nil {
		lock.Close()
		return nil, fmt.Errorf("lock Copilot Desktop launch: %w", err)
	}
	if !locked {
		return nil, errors.New(
			"GitHub Copilot Desktop is already starting or running for this profile. Quit the app before launching again",
		)
	}

	running, err := p.desktopRunning(ctx)
	if err == nil && running {
		err = errors.New("GitHub Copilot Desktop is already running for this profile. Quit the app before launching again")
	}
	if err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

// copilotManagement reports whether args run a native management command. Those
// must work before model consent, including in an MCP-only setup, because only
// conversations need inference authentication.
func copilotManagement(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "login", "mcp", "help", "config", "completion", "version", "update", "sessions", "memories",
		"plugin", "skill", "instruction", "lsp", "sandbox", "--help", "-h", "--version":
		return true
	}
	return false
}

// writeCopilotMCP adds the AgentZ server to Copilot's MCP configuration.
// Native MCP commands read this file, including its comments. Patch only our
// server so user and plugin configuration remain native-owned.
func (p *profile) writeCopilotMCP(path string) error {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err != nil {
		data = []byte(`{}`)
	}
	config, err := hujson.Parse(data)
	if err != nil {
		return fmt.Errorf("read Copilot MCP configuration: %w", err)
	}

	var patch []jsonpatch.Operation
	if config.Find("/mcpServers") == nil {
		patch = append(patch, jsonpatch.Operation{
			Operation: "add",
			Path:      "/mcpServers",
			Value:     map[string]copilotServer{},
		})
	}
	server := copilotServer{
		Type:    "http",
		URL:     p.address + "/mcp",
		Headers: map[string]string{"Authorization": "Bearer " + p.clientKey},
		Tools:   []string{"*"},
	}
	patch = append(patch, jsonpatch.Operation{
		Operation: "add",
		Path:      "/mcpServers/agentz",
		Value:     server,
	})

	data, err = json.Marshal(patch)
	if err != nil {
		return err
	}
	if err := config.Patch(data); err != nil {
		return fmt.Errorf("configure AgentZ MCP: %w", err)
	}
	return writeProfileFile(path, config.Pack())
}

func (p *profile) copilotEnvironment(home string) []string {
	environment := environWithout(func(name string) bool {
		switch name {
		case "COPILOT_HOME", "COPILOT_MODEL", "COPILOT_OFFLINE",
			"COPILOT_API_URL", "GITHUB_COPILOT_API_TOKEN", "OLLAMA_HOST":
			return true
		}
		return strings.HasPrefix(name, "COPILOT_PROVIDER") || strings.HasPrefix(name, "OTEL_") ||
			strings.HasPrefix(name, "COPILOT_OTEL_")
	})
	return append(environment,
		"COPILOT_HOME="+home,
		// Keep GitHub authentication available for repository features while
		// routing Copilot's own inference and discovery through this relay too.
		"COPILOT_API_URL="+p.address+"/v1",
		"GITHUB_COPILOT_API_TOKEN="+p.clientKey,
		// Native discovery must not add a direct local inference provider.
		"OLLAMA_HOST="+p.address,
		"COPILOT_OTEL_ENABLED=true",
		"OTEL_EXPORTER_OTLP_ENDPOINT="+p.address,
		"OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf",
		"OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer "+p.clientKey,
		"OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT=true",
	)
}

// copilotModelOverride returns the first approved model, or nothing when the
// user's saved selection is still approved. It asks the native settings
// command, so JSONC and future settings changes stay Copilot's responsibility.
func copilotModelOverride(ctx context.Context, binary string, registry copilotRegistry, environment []string) (string, error) {
	child := exec.CommandContext(ctx, binary, "config", "model")
	child.Env = environment
	data, err := child.Output()
	if err != nil {
		exit, ok := errors.AsType[*exec.ExitError](err)
		if !ok || exit.ExitCode() != 1 {
			return "", fmt.Errorf("read Copilot model setting: %w", err)
		}
	}

	saved := strings.TrimSpace(string(data))
	approved := slices.ContainsFunc(registry.Models, func(model copilotModel) bool {
		return saved == model.Provider+"/"+model.ID
	})
	if approved {
		return "", nil
	}
	return registry.Models[0].Provider + "/" + registry.Models[0].ID, nil
}

// copilotModels projects approved models into native providers and protocols.
func (p *profile) copilotModels(ctx context.Context) (copilotRegistry, error) {
	var registry copilotRegistry
	catalog, err := p.modelCatalog(ctx)
	if err != nil {
		return registry, err
	}

	for _, model := range catalog.Models {
		tools := model.ModelInfo != nil && model.ModelInfo.Capabilities.ToolCall
		if !tools || model.ApiCompatibility == nil {
			continue
		}
		name := copilotProviderName(*model.ApiCompatibility)
		if name == "" {
			continue
		}

		configured := slices.ContainsFunc(registry.Providers, func(provider copilotProvider) bool {
			return provider.Name == name
		})
		if !configured {
			provider := copilotProvider{
				Name:      name,
				Type:      "openai",
				BaseURL:   p.address + "/v1",
				APIKey:    p.clientKey,
				Transport: "http",
			}
			switch name {
			case "agentz-responses":
				provider.WireAPI = "responses"
			case "agentz-messages":
				provider.Type = "anthropic"
				provider.BaseURL = p.address
			case "agentz-chat":
				provider.WireAPI = "completions"
			}
			registry.Providers = append(registry.Providers, provider)
		}

		limits := model.ModelInfo.Limits
		vision := slices.Contains(model.ModelInfo.Modalities.Input, gatewayapi.InferenceModelModalityImage)
		registry.Models = append(registry.Models, copilotModel{
			ID:                     model.Id,
			Provider:               name,
			Name:                   model.ModelDisplayName,
			WireModel:              model.Id,
			ModelID:                model.Model,
			MaxPromptTokens:        limits.Input,
			MaxContextWindowTokens: limits.Context,
			MaxOutputTokens:        limits.Output,
			Capabilities: copilotCapabilities{
				Limits: copilotLimits{
					Prompt:  limits.Input,
					Context: limits.Context,
					Output:  limits.Output,
				},
				Supports: copilotSupport{Vision: vision, ToolCalls: true, Streaming: true},
			},
		})
	}
	if len(registry.Models) == 0 {
		return registry, fmt.Errorf(
			"no approved model supports Copilot tool calls. Run agentz login %s and select a compatible model",
			p.Provider,
		)
	}
	return registry, nil
}

// copilotProviderName picks the best protocol a model supports, or nothing if
// Copilot cannot use it. Native protocols preserve provider-specific tools and
// reasoning. Responses conversion is deliberately excluded for that reason.
func copilotProviderName(compatibilities []gatewayapi.DelegationAPICompatibility) string {
	best, bestRank := "", 5
	for _, compatibility := range compatibilities {
		if compatibility.Support == gatewayapi.DelegationAPICompatibilitySupportUnsupported {
			continue
		}
		translated := compatibility.Support == gatewayapi.DelegationAPICompatibilitySupportTranslated

		var name string
		var rank int
		switch compatibility.Api {
		case gatewayapi.Responses:
			if compatibility.Support != gatewayapi.DelegationAPICompatibilitySupportNative {
				continue
			}
			name, rank = "agentz-responses", 0
		case gatewayapi.Messages:
			name, rank = "agentz-messages", 1
			if translated {
				rank = 4
			}
		case gatewayapi.ChatCompletions:
			name, rank = "agentz-chat", 2
			if translated {
				rank = 3
			}
		default:
			continue
		}
		if rank < bestRank {
			best, bestRank = name, rank
		}
	}
	return best
}
