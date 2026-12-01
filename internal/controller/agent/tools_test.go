package agent

import (
	"encoding/json"
	"slices"
	"testing"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type renderedRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

type renderedConfig struct {
	Agents map[string]struct {
		System      string         `json:"system"`
		Permissions []renderedRule `json:"permissions"`
	} `json:"agents"`
	Permissions []renderedRule `json:"permissions"`
	Skills      []string       `json:"skills"`
}

func render(t *testing.T, agt *agentzv1alpha1.Agent, envCfg sandboxConfig) renderedConfig {
	t.Helper()
	raw, _, err := renderOpencodeConfig(agt, envCfg)
	if err != nil {
		t.Fatal(err)
	}
	var cfg renderedConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// effect evaluates rules the way OpenCode v2 does: the last matching rule wins.
func effect(rules []renderedRule, action, resource string) string {
	for _, rule := range slices.Backward(rules) {
		if (rule.Action == "*" || rule.Action == action) && (rule.Resource == "*" || rule.Resource == resource) {
			return rule.Effect
		}
	}
	return "ask"
}

// TestToolPermissions keeps trusted scripts executable while protecting Plan mode.
func TestToolPermissions(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{
		Spec: agentzv1alpha1.AgentSpec{
			Tools: []agentzv1alpha1.AgentTool{{Name: "trusted_script"}},
		},
	}
	for _, kind := range []agentzv1alpha1.WorkspaceType{agentzv1alpha1.WorkspaceTypeGeneral, agentzv1alpha1.WorkspaceTypeCoding} {
		t.Run(string(kind), func(t *testing.T) {
			cfg := render(t, agt, sandboxConfig{WorkspaceType: kind})
			plan := slices.Concat(cfg.Permissions, cfg.Agents["plan"].Permissions)
			for _, tool := range []string{"trusted_script", "preview_act", "preview_evaluate", "preview_dialog"} {
				if effect(plan, tool, "*") != "deny" {
					t.Fatalf("Plan allows mutation tool %s", tool)
				}
			}
			for _, name := range []string{"build", "general"} {
				if effect(slices.Concat(cfg.Permissions, cfg.Agents[name].Permissions), "trusted_script", "*") != "allow" {
					t.Fatalf("Plan's restriction leaked into %s", name)
				}
			}
		})
	}
}

// TestPermissionRulesets checks the v2 rulesets each workspace type grants its agents.
func TestPermissionRulesets(t *testing.T) {
	t.Parallel()
	agt := &agentzv1alpha1.Agent{Spec: agentzv1alpha1.AgentSpec{Memory: agentzv1alpha1.MemoryConfig{Enabled: true}}}
	tests := []struct {
		kind     agentzv1alpha1.WorkspaceType
		agent    string
		action   string
		resource string
		want     string
	}{
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "shell", "ls", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "create_workflow", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "memory", "*", "allow"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "set_workflowrun_status", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "submit_steps", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "wait_for_steps", "*", "deny"},
		{agentzv1alpha1.WorkspaceTypeGeneral, "build", "artifact_put", "*", "deny"},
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
		MCPURL:                  "http://gateway/mcp",
		MCPConsentPermissionIDs: []string{"github_create_issue"},
		MCPRefs:                 []mcpRefConfig{{Name: "github"}},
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

// TestToolSourceTriggersRollout prevents script replacements from reusing a cached runtime.
func TestToolSourceTriggersRollout(t *testing.T) {
	t.Parallel()
	tools := []agentzv1alpha1.AgentTool{{Name: "trusted_script", Script: "echo before"}}
	before, err := configHash(nil, nil, nil, sandboxConfig{}, tools)
	if err != nil {
		t.Fatal(err)
	}
	tools[0].Script = "echo after"
	after, err := configHash(nil, nil, nil, sandboxConfig{}, tools)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("replacing tool source did not change the rollout hash")
	}
}
