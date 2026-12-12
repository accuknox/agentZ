package workflowrun

import (
	"slices"
	"testing"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// effect evaluates a session ruleset the way OpenCode v2 does. The last matching rule wins.
func effect(rules gatewayapi.OpencodePermissionRuleset, action string) gatewayapi.OpencodePermissionEffect {
	for _, rule := range slices.Backward(rules) {
		if rule.Action == "*" || rule.Action == action {
			return rule.Effect
		}
	}
	return ""
}

// TestSessionPermissions checks what a workflow run session may do on top of the Agent's rules.
func TestSessionPermissions(t *testing.T) {
	t.Parallel()
	refs := []agentzv1alpha1.MCPConnectionRef{{
		Name: "github",
		Tools: []agentzv1alpha1.SandboxMCPTool{
			{Name: "create_issue", RequireConsent: true},
			{Name: "list_issues"},
		},
	}}
	allow, deny := gatewayapi.Allow, gatewayapi.Deny
	tests := []struct {
		name   string
		action string
		want   gatewayapi.OpencodePermissionEffect
	}{
		{"no questions", "question", deny},
		{"no runs started from a run", "start_workflow_run", deny},
		{"frozen definition only", "get_workflow", deny},
		{"consented MCP tool preapproved", "github_create_issue", allow},
		{"other MCP tool untouched", "github_list_issues", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := effect(sessionPermissions(refs), tt.action); got != tt.want {
				t.Fatalf("%s = %q, want %q", tt.action, got, tt.want)
			}
		})
	}
}
