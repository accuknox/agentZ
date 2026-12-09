package inference

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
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

type sandboxModelCase struct {
	name, path, body, requestModel string
	allowed                        bool
}

// TestSandboxTargetModelAllowlist evaluates the policy with agentgateway's
// default, json and query semantics: missing values and errors select the fallback.
func TestSandboxTargetModelAllowlist(t *testing.T) {
	target := SandboxTarget{Name: "provider", Backend: "provider", Path: SandboxProviderPath("shared", "provider"), Models: []string{"model"}}
	agents := []api.Agent{{ObjectMeta: metav1.ObjectMeta{Namespace: "workspace", Name: "billy"}}}
	admission := agentgatewayv1alpha1.ExtAuth{GRPC: &agentgatewayv1alpha1.AgentExtAuthGRPC{
		ContextExtensions: map[string]string{"agentz.guardrail_revision": "1"},
	}}
	traffic := RenderSandboxTarget("organization", "shared", target, agents, admission).Policy.Spec.Traffic
	expressions := traffic.Authorization.Policy.MatchExpressions
	if len(expressions) != 1 {
		t.Fatalf("allowlist = %v", expressions)
	}
	env, err := cel.NewEnv(
		cel.Variable("request", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("llm", cel.MapType(cel.StringType, cel.DynType)),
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
	ast, issues := env.Compile(string(expressions[0]))
	if issues.Err() != nil {
		t.Fatal(issues.Err())
	}
	program, err := env.Program(ast)
	if err != nil {
		t.Fatal(err)
	}
	form := "--b\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nmodel\r\n--b--\r\n"
	cases := []sandboxModelCase{
		{name: "JSON model", path: "/chat/completions", body: `{"model":"model"}`, allowed: true},
		{name: "other JSON model", path: "/chat/completions", body: `{"model":"other"}`},
		{name: "missing JSON model", path: "/chat/completions", body: `{}`},
		{name: "query model outside Realtime", path: "/chat/completions?model=model"},
		{name: "embeddings model", path: "/embeddings", body: `{"model":"model","input":"a"}`, allowed: true},
		{name: "other rerank model", path: "/v2/rerank", body: `{"model":"other","query":"q","documents":[]}`},
		{name: "Realtime model", path: "/realtime?model=model", allowed: true},
		{name: "other Realtime model", path: "/realtime?model=other"},
		{name: "Realtime model choices", path: "/realtime?model=model&model=other"},
		{name: "missing Realtime model", path: "/realtime"},
		{name: "body cannot select a Realtime model", path: "/realtime", body: `{"model":"model"}`},
		{name: "request model cannot select a Realtime model", path: "/realtime", requestModel: "model"},
		{name: "form model", path: "/audio/transcriptions", body: form, requestModel: "model", allowed: true},
		{name: "other form model", path: "/images/edits", body: form, requestModel: "other"},
		{name: "JSON model on a form operation", path: "/images/variations", body: `{"model":"model"}`, requestModel: "model", allowed: true},
		{name: "request model outside form operations", path: "/chat/completions", body: `{}`, requestModel: "model"},
		{name: "form model outside form operations", path: "/images/generations", body: form, requestModel: "model"},
		{name: "form model with another JSON model", path: "/audio/translations", body: `{"model":"other"}`, requestModel: "model"},
		{name: "Gemini path model", path: "/v1beta/models/model:streamGenerateContent?alt=sse", body: `{"contents":[]}`, requestModel: "model", allowed: true},
		{name: "other Gemini path model", path: "/v1beta/models/other:generateContent", body: `{"contents":[]}`, requestModel: "other"},
		{name: "Vertex path model", path: "/projects/p/locations/l/publishers/anthropic/models/model:rawPredict", body: `{"messages":[]}`, requestModel: "model", allowed: true},
		{name: "Bedrock path model", path: "/model/model/converse-stream", body: `{"messages":[]}`, requestModel: "model", allowed: true},
		{name: "allowed body model on another path model", path: "/model/other/invoke", body: `{"model":"model"}`, requestModel: "other"},
		{name: "path model with another body model", path: "/model/model/converse", body: `{"model":"other"}`, requestModel: "model"},
		{name: "path model with an allowed body model", path: "/projects/p/locations/l/publishers/mistralai/models/model:rawPredict", body: `{"model":"model"}`, requestModel: "model", allowed: true},
		{name: "unread path model", path: "/v1beta/models/model:countTokens", body: `{"contents":[]}`},
		{name: "path model outside native operations", path: "/models/model/chat/completions", body: `{}`, requestModel: "model"},
		{name: "path model cannot select a Realtime model", path: "/realtime?model=other", requestModel: "model"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			path, _, _ := strings.Cut(test.path, "?")
			llm := map[string]any{}
			if test.requestModel != "" {
				llm["requestModel"] = test.requestModel
			}
			got, _, err := program.Eval(map[string]any{
				"request": map[string]any{
					"path": target.Path + path,
					"uri":  "http://inference" + target.Path + test.path,
					"body": test.body,
				},
				"llm": llm,
			})
			if err != nil || got != types.Bool(test.allowed) {
				t.Fatalf("allowed = %v, %v; want %v", got, err, test.allowed)
			}
		})
	}

	// Admission checks every form that the allowlist reads a model from.
	forms := `["/audio/transcriptions", "/audio/translations", "/images/edits", "/images/variations"].exists(operation, request.path.endsWith(operation))`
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
