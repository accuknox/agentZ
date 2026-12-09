package inference

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestSandboxTargetCallerRoutes(t *testing.T) {
	// The same agent name can exist in multiple workspaces while both use an
	// organization-owned Sandbox. Each match must retain the full identity.
	agents := make([]api.Agent, 65)
	for i := range agents {
		agents[i].ObjectMeta = metav1.ObjectMeta{
			Namespace: fmt.Sprintf("workspace-%d", i),
			Name:      "billy",
		}
	}
	target := SandboxTarget{
		Name:    "provider",
		Backend: "provider",
		Path:    SandboxProviderPath("shared", "provider"),
		Models:  []string{"model"},
		ExtAuth: true,
	}
	runtime := RenderSandboxTarget("organization", "shared", target, agents, agentgatewayv1alpha1.ExtAuth{})
	if len(runtime.Route.Spec.Rules) != 2 {
		t.Fatalf("route did not split agent matches at the rule limit: %d", len(runtime.Route.Spec.Rules))
	}
	count := 0
	for _, rule := range runtime.Route.Spec.Rules {
		if len(rule.Matches) == 0 || len(rule.Matches) > 64 || len(rule.Filters) != 1 {
			t.Fatal("caller matching lost route limits or authorization context")
		}
		for _, match := range rule.Matches {
			path := *match.Path.Value
			parts := strings.Split(path, "/")
			if parts[2] != agents[count].Namespace || parts[3] != "billy" || parts[5] != "shared" || parts[7] != "provider" {
				t.Fatalf("caller or resource identity was lost: %s", path)
			}
			count++
		}
	}
	if count != len(agents) {
		t.Fatalf("lost caller matches: %d of %d", count, len(agents))
	}
}

func TestSandboxTargetModelAllowlist(t *testing.T) {
	target := SandboxTarget{Name: "provider", Backend: "provider", Path: SandboxProviderPath("shared", "provider"), Models: []string{"a", "b"}}
	agents := []api.Agent{{ObjectMeta: metav1.ObjectMeta{Namespace: "workspace", Name: "billy"}}}
	admission := agentgatewayv1alpha1.ExtAuth{GRPC: &agentgatewayv1alpha1.AgentExtAuthGRPC{
		ContextExtensions: map[string]string{"agentz.guardrail_revision": "1"},
	}}
	traffic := RenderSandboxTarget("organization", "shared", target, agents, admission).Policy.Spec.Traffic
	forms := `["/audio/transcriptions", "/audio/translations", "/images/edits", "/images/variations"].exists(form, request.path.endsWith(form))`
	want := `default(json(request.body).model, "") in ["a", "b"] || ` + forms + ` && default(llm.requestModel, "") in ["a", "b"]`
	if got := traffic.Authorization.Policy.MatchExpressions; len(got) != 1 || string(got[0]) != want {
		t.Fatalf("allowlist = %v, want %s", got, want)
	}

	// Admission checks every form that the allowlist reads a model from.
	conditional := traffic.ExtAuth.Conditional
	if len(conditional) != 2 || string(conditional[0].Condition) != forms || conditional[1].Condition != "" {
		t.Fatalf("admission conditions = %v", conditional)
	}
	upload, other := conditional[0].Policy, conditional[1].Policy
	if upload.ForwardBody == nil || upload.ForwardBody.MaxSize.Value.String() != "32Mi" || other.ForwardBody != nil {
		t.Fatalf("form bodies are not forwarded to admission alone: %v, %v", upload.ForwardBody, other.ForwardBody)
	}
	upload.ForwardBody = nil
	if !reflect.DeepEqual(upload, admission) || !reflect.DeepEqual(other, admission) {
		t.Fatalf("admission changed: %v, %v", upload, other)
	}
}
