package agent

import (
	"encoding/json"
	"slices"
	"testing"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type permissionCase struct {
	kind     agentzv1alpha1.WorkspaceType
	agent    string
	action   string
	resource string
	want     gatewayapi.OpencodePermissionEffect
}

func render(t *testing.T, agt *agentzv1alpha1.Agent, envCfg sandboxConfig) opencodeConfigFile {
	t.Helper()
	raw, _, err := renderOpencodeConfig(agt, envCfg)
	if err != nil {
		t.Fatal(err)
	}
	var cfg opencodeConfigFile
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// effect evaluates rules the way OpenCode v2 does. The last matching rule wins.
func effect(rules []gatewayapi.OpencodePermissionRule, action, resource string) gatewayapi.OpencodePermissionEffect {
	for _, rule := range slices.Backward(rules) {
		if (rule.Action == "*" || rule.Action == action) && (rule.Resource == "*" || rule.Resource == resource) {
			return rule.Effect
		}
	}
	return gatewayapi.Ask
}

func TestRejectUploadedBrowserTool(t *testing.T) {
	agt := &agentzv1alpha1.Agent{}
	agt.Spec.Tools = []agentzv1alpha1.AgentTool{{Name: "preview_open"}}
	for _, enabled := range []bool{false, true} {
		agt.Spec.Browser.Enabled = enabled
		if _, _, err := renderOpencodeConfig(agt, sandboxConfig{}); err == nil {
			t.Fatalf("accepted reserved tool name with browser enabled = %t", enabled)
		}
	}
}

// TestToolPermissions keeps trusted scripts executable while protecting Plan mode.
func TestToolPermissions(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		Spec: agentzv1alpha1.AgentSpec{
			Tools: []agentzv1alpha1.AgentTool{{Name: "trusted_script"}},
		},
	}
	kinds := []agentzv1alpha1.WorkspaceType{agentzv1alpha1.WorkspaceTypeGeneral, agentzv1alpha1.WorkspaceTypeCoding}
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			cfg := render(t, agt, sandboxConfig{WorkspaceType: kind})
			plan := slices.Concat(cfg.Permissions, cfg.Agents["plan"].Permissions)
			for _, tool := range []string{"trusted_script", "preview_act", "preview_evaluate", "preview_dialog"} {
				if effect(plan, tool, "*") != "deny" {
					t.Fatalf("Plan allows mutation tool %s", tool)
				}
			}
			for _, name := range []string{"build", "general"} {
				permissions := slices.Concat(cfg.Permissions, cfg.Agents[name].Permissions)
				if effect(permissions, "trusted_script", "*") != "allow" {
					t.Fatalf("Plan's restriction leaked into %s", name)
				}
			}
		})
	}
}

// TestPermissionRulesets checks the v2 rulesets each workspace type grants its agents.
func TestPermissionRulesets(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		Spec: agentzv1alpha1.AgentSpec{Memory: agentzv1alpha1.MemoryConfig{Enabled: true}},
	}
	tests := []permissionCase{
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "shell", "ls", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "create_workflow", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "memory", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "set_workflowrun_status", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "run_steps", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "wait_steps", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "artifact_put", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "cancel_steps", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "plan", "run_steps", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "plan", "get_steps", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "general", "run_steps", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "general", "get_steps", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeCoding, "build", "run_steps", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "get_steps", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeCoding, "build", "get_steps", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "skill", "workflow-creator", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "plan", "edit", "/home/agentz/notes.md", "allow"},
		{agentzv1alpha1.WorkspaceTypeCoding, "build", "create_workflow", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeCoding, "build", "memory", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeCoding, "build", "skill", "workflow-creator", "deny"},
		{agentzv1alpha1.WorkspaceTypeCoding, "general", "skill", "dashboard-creator", "deny"},
		{agentzv1alpha1.WorkspaceTypeCoding, "build", "report_progress", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeCoding, "plan", "edit", "/home/agentz/repo/main.go", "deny"},
		{agentzv1alpha1.WorkspaceTypeCoding, "plan", "edit", "~/.opencode/plan/*", "allow"},
		{agentzv1alpha1.WorkspaceTypeCoding, "plan", "subagent", "general", "deny"},
	}
	for _, tt := range tests {
		t.Run(string(tt.kind)+"/"+tt.agent+"/"+tt.action+"/"+tt.resource, func(t *testing.T) {
			t.Parallel()
			cfg := render(t, agt, sandboxConfig{WorkspaceType: tt.kind})
			rules := slices.Concat(cfg.Permissions, cfg.Agents[tt.agent].Permissions)
			if got := effect(rules, tt.action, tt.resource); got != tt.want {
				t.Fatalf("%s %s on %s = %s, want %s", tt.agent, tt.action, tt.resource, got, tt.want)
			}
		})
	}
}

// TestMCPConsent asks before gateway tools that require consent.
func TestMCPConsent(t *testing.T) {
	t.Parallel()
	cfg := render(t, &agentzv1alpha1.Agent{}, sandboxConfig{
		MCPURL: "http://gateway/mcp",
		MCPRefs: []agentzv1alpha1.MCPConnectionRef{{
			ResourceReference: agentzv1alpha1.ResourceReference{Name: "github"},
			Tools:             []agentzv1alpha1.SandboxMCPTool{{Name: "create_issue", RequireConsent: true}},
		}},
	})
	for _, action := range []string{"gateway_github_create_issue", "gateway_create_issue"} {
		if got := effect(cfg.Permissions, action, "*"); got != "ask" {
			t.Fatalf("%s = %s, want ask", action, got)
		}
	}
	if got := effect(cfg.Permissions, "gateway_list_issues", "*"); got != "allow" {
		t.Fatalf("gateway_list_issues = %s, want allow", got)
	}
}
