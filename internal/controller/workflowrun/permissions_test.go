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

type sessionPermissionCase struct {
	name   string
	action string
	want   gatewayapi.OpencodePermissionEffect
}

// TestSessionPermissions checks what a workflow run session may do on top of the Agent's rules.
func TestSessionPermissions(t *testing.T) {
	t.Parallel()
	refs := []agentzv1alpha1.MCPConnectionRef{{
		ResourceReference: agentzv1alpha1.ResourceReference{Name: "github"},
		Tools: []agentzv1alpha1.SandboxMCPTool{
			{Name: "create_issue", RequireConsent: true},
			{Name: "list_issues"},
		},
	}}
	allow, deny := gatewayapi.Allow, gatewayapi.Deny
	tests := []sessionPermissionCase{
		{"no questions", "question", deny},
		{"reports its own outcome", "set_workflowrun_status", allow},
		{"no runs started from a run", "start_workflow_run", deny},
		{"frozen definition only", "get_workflow", deny},
		{"consented MCP tool preapproved", "gateway_github_create_issue", allow},
		{"unattended workflow deletion", "delete_workflows", allow},
		{"unattended schedule deletion", "delete_workflow_schedule", allow},
		{"unattended dashboard deletion", "dashboard.delete", allow},
		{"unattended dashboard update", "dashboard.update", allow},
		{"single connection alias", "gateway_create_issue", allow},
		{"no unqualified grant", "github_create_issue", ""},
		{"other MCP tool untouched", "gateway_github_list_issues", ""},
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
