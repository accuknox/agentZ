package agent

import (
	"encoding/json"
	"slices"
	"testing"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/tool"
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
		actionMatches := rule.Action == "*" || rule.Action == action
		resourceMatches := rule.Resource == "*" || rule.Resource == resource
		if actionMatches && resourceMatches {
			return rule.Effect
		}
	}
	return gatewayapi.Ask
}

// TestRejectUploadedBrowserTool reserves browser tool names whether or not the
// browser is enabled.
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
	kinds := []agentzv1alpha1.WorkspaceType{
		agentzv1alpha1.WorkspaceTypeGeneral,
		agentzv1alpha1.WorkspaceTypeCoding,
	}
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			cfg := render(t, agt, sandboxConfig{WorkspaceType: kind})
			plan := slices.Concat(cfg.Permissions, cfg.Agents["plan"].Permissions)
			mutations := []string{
				"trusted_script", "preview_click", "preview_type", "preview_scroll", "preview_steps",
				"preview_act", "preview_login", "preview_dialog",
				"preview_recording_start", "preview_recording_stop",
			}
			for _, tool := range mutations {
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

// TestBrowserPermissions keeps routine browsing quiet and asks before a submission.
func TestBrowserPermissions(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		Spec: agentzv1alpha1.AgentSpec{Browser: agentzv1alpha1.BrowserConfig{Enabled: true}},
	}
	kinds := []agentzv1alpha1.WorkspaceType{
		agentzv1alpha1.WorkspaceTypeGeneral,
		agentzv1alpha1.WorkspaceTypeCoding,
	}
	for _, kind := range kinds {
		cfg := render(t, agt, sandboxConfig{WorkspaceType: kind})
		if got := effect(cfg.Permissions, "browser.submit", "shop.example"); got != gatewayapi.Ask {
			t.Errorf("%s browser.submit = %s, want ask", kind, got)
		}
		for _, action := range tool.BrowserNames() {
			if got := effect(cfg.Permissions, action, "*"); got != gatewayapi.Allow {
				t.Errorf("%s %s = %s, want allow", kind, action, got)
			}
		}
	}
}

// TestPermissionRulesets checks the v2 rulesets each workspace type grants its agents.
func TestPermissionRulesets(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		Spec: agentzv1alpha1.AgentSpec{Memory: agentzv1alpha1.MemoryConfig{Enabled: true}},
	}
	general, coding := agentzv1alpha1.WorkspaceTypeGeneral, agentzv1alpha1.WorkspaceTypeCoding
	tests := []permissionCase{
		{general, "build", "shell", "ls", "allow"},
		{general, "build", "delete_workflows", "daily-report", "ask"},
		{general, "build", "delete_workflow_schedule", "fridays", "ask"},
		{general, "build", "dashboard.delete", "sales", "ask"},
		{general, "build", "dashboard.update", "sales", "ask"},
		{general, "build", "query_dashboard", "*", "allow"},
		{coding, "build", "query_dashboard", "*", "deny"},
		{coding, "build", "update_dashboard", "*", "deny"},
		{coding, "build", "delete_workflows", "daily-report", "deny"},
		{coding, "build", "delete_workflow_schedule", "fridays", "deny"},
		{general, "build", "create_workflow", "*", "allow"},
		{general, "build", "memory", "*", "allow"},
		{general, "build", "set_workflowrun_status", "*", "deny"},
		{general, "build", "run_steps", "*", "allow"},
		{general, "plan", "run_steps", "*", "deny"},
		{general, "plan", "get_steps", "*", "allow"},
		{general, "general", "run_steps", "*", "deny"},
		{general, "general", "get_steps", "*", "deny"},
		{general, "judge", "shell", "ls", "deny"},
		{general, "judge", "report_progress", "*", "deny"},
		{general, "judge", "skill", "workflow-creator", "deny"},
		{coding, "build", "run_steps", "*", "deny"},
		{coding, "build", "get_steps", "*", "deny"},
		{general, "build", "skill", "workflow-creator", "allow"},
		{general, "plan", "edit", "/home/agentz/notes.md", "allow"},
		{coding, "build", "create_workflow", "*", "deny"},
		{coding, "build", "memory", "*", "deny"},
		{coding, "build", "skill", "workflow-creator", "deny"},
		{coding, "general", "skill", "dashboard-creator", "deny"},
		{coding, "build", "report_progress", "*", "allow"},
		{coding, "plan", "edit", "/home/agentz/repo/main.go", "deny"},
		{coding, "plan", "edit", "~/.opencode/plan/*", "allow"},
		{coding, "plan", "subagent", "general", "deny"},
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
