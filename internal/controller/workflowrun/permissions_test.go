package workflowrun

import (
	"slices"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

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
	plain := &agentzv1alpha1.WorkflowRun{}
	allow, deny := gatewayapi.Allow, gatewayapi.Deny
	tests := []permissionCase{
		{"status tool enabled", plain, "set_workflowrun_status", allow},
		{"steps submittable", plain, "submit_steps", allow},
		{"steps inspectable", plain, "get_steps", allow},
		{"steps awaitable", plain, "wait_for_steps", allow},
		{"run files downloadable", plain, "artifact_get", allow},
		{"run files uploadable", plain, "artifact_put", allow},
		{"no questions", plain, "question", deny},
		{"saved definition readable", plain, "get_workflow", ""},
		{"frozen definition only", frozen, "get_workflow", deny},
		{"consented MCP tool preapproved", plain, "github_create_issue", allow},
		{"other MCP tool untouched", plain, "github_list_issues", ""},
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
