package workflowrun

import (
	"slices"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// effect evaluates a session ruleset the way OpenCode v2 does: the last matching rule wins.
func effect(rules gatewayapi.OpencodePermissionRuleset, action string) gatewayapi.OpencodePermissionEffect {
	for _, rule := range slices.Backward(rules) {
		if rule.Action == "*" || rule.Action == action {
			return rule.Effect
		}
	}
	return ""
}

type permissionCase struct {
	name   string
	run    *agentzv1alpha1.WorkflowRun
	action string
	want   gatewayapi.OpencodePermissionEffect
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
	frozen := &agentzv1alpha1.WorkflowRun{
		Spec: agentzv1alpha1.WorkflowRunSpec{
			Definition: &apiextensionsv1.JSON{Raw: []byte(`{}`)},
		},
	}
	tests := []permissionCase{
		{"status tool enabled", &agentzv1alpha1.WorkflowRun{}, "set_workflowrun_status", gatewayapi.Allow},
		{"steps submittable", &agentzv1alpha1.WorkflowRun{}, "submit_steps", gatewayapi.Allow},
		{"steps inspectable", &agentzv1alpha1.WorkflowRun{}, "get_steps", gatewayapi.Allow},
		{"steps awaitable", &agentzv1alpha1.WorkflowRun{}, "wait_for_steps", gatewayapi.Allow},
		{"run files downloadable", &agentzv1alpha1.WorkflowRun{}, "artifact_get", gatewayapi.Allow},
		{"run files uploadable", &agentzv1alpha1.WorkflowRun{}, "artifact_put", gatewayapi.Allow},
		{"no questions", &agentzv1alpha1.WorkflowRun{}, "question", gatewayapi.Deny},
		{"saved definition readable", &agentzv1alpha1.WorkflowRun{}, "get_workflow", ""},
		{"frozen definition only", frozen, "get_workflow", gatewayapi.Deny},
		{"consented MCP tool preapproved", &agentzv1alpha1.WorkflowRun{}, "github_create_issue", gatewayapi.Allow},
		{"other MCP tool untouched", &agentzv1alpha1.WorkflowRun{}, "github_list_issues", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := effect(sessionPermissions(tt.run, refs), tt.action); got != tt.want {
				t.Fatalf("%s = %q, want %q", tt.action, got, tt.want)
			}
		})
	}
}
