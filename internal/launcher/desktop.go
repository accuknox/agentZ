package launcher

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"text/template"
	"unicode"

	"github.com/shirou/gopsutil/v4/process"
	"github.com/urfave/cli/v3"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

//go:embed instructions/*.tmpl
var desktopInstructionFiles embed.FS

var desktopInstructions = template.Must(template.ParseFS(desktopInstructionFiles, "instructions/*.tmpl"))

type desktopInstructionData struct {
	Path string
	MCP  bool
}

type desktopConnection struct {
	SchemaVersion int              `json:"$schemaVersion"`
	Inference     desktopInference `json:"inference"`
	Models        desktopModels    `json:"models"`
	Workspace     desktopWorkspace `json:"workspace"`
	MCP           *desktopMCP      `json:"mcp,omitempty"`
}

type desktopInference struct {
	Provider             string            `json:"provider"`
	BaseURL              string            `json:"baseUrl"`
	AutoModeServerChecks bool              `json:"autoModeServerChecks"`
	Credential           desktopCredential `json:"credential"`
}

type desktopCredential struct {
	Kind       string `json:"kind"`
	APIKey     string `json:"apiKey"`
	AuthScheme string `json:"authScheme"`
}

type desktopModels struct {
	DiscoveryEnabled bool           `json:"discoveryEnabled"`
	List             []desktopModel `json:"list"`
}

type desktopModel struct {
	Name          string `json:"name"`
	LabelOverride string `json:"labelOverride"`
	BehavesAs     string `json:"behavesAs"`
}

type desktopWorkspace struct {
	AutoModeEnabled bool `json:"autoModeEnabled"`
}

type desktopMCP struct {
	ManagedServers []desktopServer `json:"managedServers"`
}

type desktopServer struct {
	Name              string   `json:"name"`
	Transport         string   `json:"transport"`
	URL               string   `json:"url"`
	HeadersHelper     string   `json:"headersHelper"`
	HeadersHelperArgs []string `json:"headersHelperArgs"`
}

func (p *profile) claudeDesktop(ctx context.Context, command *cli.Command, args []string) error {
	if command.Name == "login" {
		resource := "inference"
		if slices.Equal(args, []string{"--mcp"}) {
			resource, args = "mcp", nil
		}
		if len(args) != 0 {
			return errors.New("desktop login accepts only --mcp")
		}
		return p.loginDevice(ctx, command, resource)
	}

	models, err := p.claudeDesktopModels(ctx)
	if err != nil {
		return err
	}
	mcp, err := p.claudeDesktopMCP(ctx)
	if err != nil {
		return err
	}
	if err := p.ensureRelay(ctx); err != nil {
		return err
	}

	credential := desktopCredential{
		Kind:       "static",
		APIKey:     p.clientKey,
		AuthScheme: "bearer",
	}
	connection := desktopConnection{
		SchemaVersion: 2,
		Inference: desktopInference{
			Provider:   "gateway",
			BaseURL:    p.address,
			Credential: credential,
		},
		Models: desktopModels{List: models},
		MCP:    mcp,
	}
	data, err := json.MarshalIndent(connection, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(p.dir, "desktop-connection.json")
	if err := writeProfileFile(path, data); err != nil {
		return err
	}
	instructions := desktopInstructionData{Path: path, MCP: mcp != nil}
	err = desktopInstructions.ExecuteTemplate(command.Writer, "claude_desktop.tmpl", instructions)
	if err != nil {
		return err
	}

	binary := p.DesktopExecutable
	if binary == "" {
		switch runtime.GOOS {
		case "darwin":
			binary = "/Applications/Claude.app/Contents/MacOS/Claude"
		case "windows":
			binary = "Claude.exe"
		default:
			binary = "claude-desktop"
		}
	}
	executable, err := exec.LookPath(binary)
	if err != nil {
		return fmt.Errorf("install Claude Desktop or set desktopExecutable in this profile: %w", err)
	}

	args = append([]string{"--user-data-dir=" + filepath.Join(p.dir, "claude")}, args...)
	child := exec.CommandContext(ctx, executable, args...)
	// Native prompt IDs correlate every model/tool cycle of a user turn.
	child.Env = append(os.Environ(), "CLAUDE_CODE_GATEWAY_HINT_HEADERS=1")
	return p.runNative(ctx, command, child, "Claude Desktop exited.")
}

func (p *profile) claudeDesktopModels(ctx context.Context) ([]desktopModel, error) {
	catalog, err := p.modelCatalog(ctx)
	if err != nil {
		return nil, err
	}

	var models []desktopModel
	for _, model := range catalog.Models {
		tools := model.ModelInfo != nil && model.ModelInfo.Capabilities.ToolCall
		if !tools || !strings.HasPrefix(model.Model, "claude-") {
			continue
		}
		if !supportsAPI(model, gatewayapi.Messages, false) {
			continue
		}
		models = append(models, desktopModel{
			Name:          model.Id,
			LabelOverride: model.ModelDisplayName,
			BehavesAs:     model.Model,
		})
	}
	if len(models) == 0 {
		return nil, errors.New("approve a tool-capable Claude model with Messages API support, then reconnect")
	}
	return models, nil
}

// claudeDesktopMCP returns nil when the user has not connected MCP tools.
func (p *profile) claudeDesktopMCP(ctx context.Context) (*desktopMCP, error) {
	_, err := os.Stat(p.credentialPath("mcp"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := p.accessToken(ctx, "mcp", ""); err != nil {
		return nil, err
	}

	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(p.dir)
	if err != nil {
		return nil, err
	}
	// Claude rejects these characters in helper arguments on every platform.
	if strings.ContainsAny(dir, "\"%") || strings.ContainsFunc(dir, unicode.IsControl) {
		return nil, errors.New("profile paths for Claude Desktop cannot contain quotes, percent signs or control characters")
	}

	server := desktopServer{
		Name:              "AgentZ",
		Transport:         "http",
		URL:               p.address + "/mcp",
		HeadersHelper:     executable,
		HeadersHelperArgs: []string{"relay", "headers", "--profile-directory", dir},
	}
	return &desktopMCP{ManagedServers: []desktopServer{server}}, nil
}

func writeDesktopHeaders(w io.Writer, dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("--profile-directory must be an absolute AgentZ profile directory")
	}
	key, err := os.ReadFile(filepath.Join(dir, "relay.key"))
	if err != nil {
		return err
	}
	if len(key) < 32 {
		return errors.New("invalid AgentZ relay key")
	}
	return json.NewEncoder(w).Encode(map[string]string{
		"Authorization": "Bearer " + clientKey(key),
	})
}

// desktopRunning finds this profile's desktop app by its data directory, which
// survives native process replacement and launcher exits.
func (p *profile) desktopRunning(ctx context.Context) (bool, error) {
	app, desktop := strings.CutSuffix(p.Provider, "-desktop")
	if !desktop {
		return false, nil
	}
	processes, err := process.ProcessesWithContext(ctx)
	if err != nil {
		return false, err
	}

	copilot := p.Provider == providerCopilotDesktop
	flag := `--user-data-dir=`
	if copilot {
		app, flag = "copilot", `--config-dir(?:=|\s+)`
	}
	// Electron rewrites argv into its process title, so argv boundaries may
	// disappear. Match the complete native flag, including quoted paths.
	directory := regexp.QuoteMeta(filepath.Join(p.dir, app))
	marker := regexp.MustCompile(`(?:^|\s|")` + flag + `"?` + directory + `"?(?:\s|$)`)

	for _, candidate := range processes {
		cmdline, err := candidate.CmdlineWithContext(ctx)
		if err != nil || !marker.MatchString(cmdline) {
			continue
		}
		// Copilot's SDK worker shares the directory flag but does not own the app.
		worker := copilot && strings.Contains(cmdline, " --server ")
		// Electron's helper processes carry a type. The app itself does not.
		helper := strings.Contains(cmdline, " --type=")
		if !worker && !helper {
			return true, nil
		}
	}
	return false, nil
}
