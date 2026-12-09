package inference

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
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
	runtime := RenderSandboxTarget("organization", "shared", target, agents)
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

type sandboxModelCase struct {
	name, path, body string
	allowed          bool
}

// TestSandboxTargetModelAllowlist evaluates the policy with agentgateway's
// default, json and query semantics: missing values and errors select the fallback.
func TestSandboxTargetModelAllowlist(t *testing.T) {
	target := SandboxTarget{Name: "provider", Backend: "provider", Models: []string{"model"}}
	runtime := RenderSandboxTarget("workspace", "sandbox", target, nil)
	expression := string(runtime.Policy.Spec.Traffic.Authorization.Policy.MatchExpressions[0])
	env, err := cel.NewEnv(
		cel.Variable("request", cel.MapType(cel.StringType, cel.DynType)),
		cel.Function("default", cel.Overload("default_dyn", []*cel.Type{cel.DynType, cel.DynType}, cel.DynType,
			cel.OverloadIsNonStrict(),
			cel.BinaryBinding(func(value, fallback ref.Val) ref.Val {
				if types.IsUnknownOrError(value) {
					return fallback
				}
				return value
			}),
		)),
		cel.Function("json", cel.Overload("json_string", []*cel.Type{cel.StringType}, cel.DynType,
			cel.UnaryBinding(func(body ref.Val) ref.Val {
				var value map[string]any
				if err := json.Unmarshal([]byte(body.(types.String)), &value); err != nil {
					return types.NewErr("%v", err)
				}
				return types.DefaultTypeAdapter.NativeToValue(value)
			}),
		)),
		cel.Function("query", cel.MemberOverload("uri_query", []*cel.Type{cel.StringType, cel.StringType}, cel.ListType(cel.StringType),
			cel.BinaryBinding(func(uri, key ref.Val) ref.Val {
				parsed, err := url.Parse(string(uri.(types.String)))
				values := parsed.Query()[string(key.(types.String))]
				if err != nil || len(values) == 0 {
					return types.NewErr("no such key")
				}
				return types.DefaultTypeAdapter.NativeToValue(values)
			}),
		)),
	)
	if err != nil {
		t.Fatal(err)
	}
	ast, issues := env.Compile(expression)
	if issues.Err() != nil {
		t.Fatal(issues.Err())
	}
	program, err := env.Program(ast)
	if err != nil {
		t.Fatal(err)
	}
	cases := []sandboxModelCase{
		{name: "JSON model", path: "/chat/completions", body: `{"model":"model"}`, allowed: true},
		{name: "other JSON model", path: "/chat/completions", body: `{"model":"other"}`},
		{name: "missing JSON model", path: "/chat/completions", body: `{}`},
		{name: "query model outside Realtime", path: "/chat/completions?model=model"},
		{name: "Realtime model", path: "/realtime?model=model", allowed: true},
		{name: "other Realtime model", path: "/realtime?model=other"},
		{name: "Realtime model choices", path: "/realtime?model=model&model=other"},
		{name: "missing Realtime model", path: "/realtime"},
		{name: "body cannot select a Realtime model", path: "/realtime", body: `{"model":"model"}`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			path, _, _ := strings.Cut(test.path, "?")
			got, _, err := program.Eval(map[string]any{"request": map[string]any{
				"path": path,
				"uri":  "http://inference" + test.path,
				"body": test.body,
			}})
			if err != nil || got != types.Bool(test.allowed) {
				t.Fatalf("allowed = %v, %v; want %v", got, err, test.allowed)
			}
		})
	}
}
