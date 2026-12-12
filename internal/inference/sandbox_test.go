package inference

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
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
		agents[i].ObjectMeta = metav1.ObjectMeta{Namespace: fmt.Sprintf("workspace-%d", i), Name: "billy"}
	}
	target := SandboxTarget{
		Name:    "provider",
		Backend: "provider",
		Path:    SandboxProviderPath("shared", "provider"),
		Models:  []string{"model"},
		ExtAuth: true,
	}
	admission := agentgatewayv1alpha1.ExtAuth{GRPC: &agentgatewayv1alpha1.AgentExtAuthGRPC{}}
	runtime := RenderSandboxTarget("organization", "shared", target, agents, admission)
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
			caller := parts[2] == agents[count].Namespace && parts[3] == "billy"
			resource := parts[5] == "shared" && parts[7] == "provider"
			if !caller || !resource {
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
	name, path, contentType, body, requestModel string
	allowed                                     bool
}

// TestSandboxTargetModelAllowlist evaluates the policy with agentgateway's
// default, json and query semantics: only missing values select the fallback,
// and any error denies.
func TestSandboxTargetModelAllowlist(t *testing.T) {
	target := SandboxTarget{
		Name:    "provider",
		Backend: "provider",
		Path:    SandboxProviderPath("shared", "provider"),
		Models:  []string{"model"},
	}
	agents := []api.Agent{{ObjectMeta: metav1.ObjectMeta{Namespace: "workspace", Name: "billy"}}}
	admission := agentgatewayv1alpha1.ExtAuth{GRPC: &agentgatewayv1alpha1.AgentExtAuthGRPC{
		ContextExtensions: map[string]string{"agentz.guardrail_revision": "1"},
	}}
	traffic := RenderSandboxTarget("organization", "shared", target, agents, admission).Policy.Spec.Traffic
	if expressions := traffic.Authorization.Policy.MatchExpressions; len(expressions) != 1 {
		t.Fatalf("allowlist = %v", expressions)
	}
	// The largest selection the API admits still fits agentgateway's
	// 16,384-character CELExpression limit by splitting the allowlist.
	largest := SandboxTarget{
		Name:    "provider",
		Backend: "provider",
		Path:    target.Path,
		Models:  []string{"model"},
	}
	for i := range 499 {
		largest.Models = append(largest.Models, fmt.Sprintf("%s%03d", strings.Repeat(string(rune('a'+i%26)), 509), i))
	}
	env, err := cel.NewEnv(
		cel.Variable("request", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("llm", cel.MapType(cel.StringType, cel.DynType)),
		cel.Function("default", cel.Overload("default_dyn", []*cel.Type{cel.DynType, cel.DynType}, cel.DynType,
			cel.OverloadIsNonStrict(),
			cel.BinaryBinding(func(value, fallback ref.Val) ref.Val {
				err, ok := value.(*types.Err)
				if ok && strings.HasPrefix(err.Error(), "no such key") {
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
				if err != nil {
					return types.NewErr("%v", err)
				}
				values := parsed.Query()[string(key.(types.String))]
				if len(values) == 0 {
					return types.NewErr("no such key")
				}
				return types.DefaultTypeAdapter.NativeToValue(values)
			}),
		)),
	)
	if err != nil {
		t.Fatal(err)
	}
	const multipart = "multipart/form-data; boundary=b"
	form := "--b\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nother\r\n--b--\r\n"
	cases := []sandboxModelCase{
		{
			name:    "JSON model",
			path:    "/chat/completions",
			body:    `{"model":"model"}`,
			allowed: true,
		},
		{name: "other JSON model", path: "/chat/completions", body: `{"model":"other"}`},
		{name: "missing JSON model", path: "/chat/completions", body: `{}`},
		{name: "query model outside Realtime", path: "/chat/completions?model=model"},
		{
			name: "other rerank model",
			path: "/v2/rerank",
			body: `{"model":"other","query":"q","documents":[]}`,
		},
		{name: "Realtime model", path: "/realtime?model=model", allowed: true},
		{name: "other Realtime model", path: "/realtime?model=other"},
		{name: "Realtime model choices", path: "/realtime?model=model&model=other"},
		{name: "missing Realtime model", path: "/realtime"},
		{
			name: "body cannot select a Realtime model",
			path: "/realtime",
			body: `{"model":"model"}`,
		},
		{
			name:         "request model cannot select a Realtime model",
			path:         "/realtime",
			requestModel: "model",
		},
		{
			name:        "form left to admission",
			path:        "/audio/transcriptions",
			contentType: multipart,
			body:        form,
			allowed:     true,
		},
		{
			name:        "form with parameter spacing",
			path:        "/images/edits",
			contentType: "multipart/form-data ; boundary=b",
			body:        form,
			allowed:     true,
		},
		{
			name:        "form under a mixed-case media type",
			path:        "/audio/transcriptions",
			contentType: "Multipart/Form-Data; boundary=b",
			body:        form,
			allowed:     true,
		},
		{
			name:         "form outside form operations",
			path:         "/images/generations",
			contentType:  multipart,
			body:         form,
			requestModel: "model",
		},
		{
			name:         "form under another media type",
			path:         "/images/variations",
			contentType:  "multipart/form-datax; boundary=b",
			body:         form,
			requestModel: "model",
		},
		{
			name:         "unlabelled form",
			path:         "/audio/translations",
			body:         form,
			requestModel: "model",
		},
		{
			name:        "JSON model on a form operation",
			path:        "/images/variations",
			contentType: "application/json",
			body:        `{"model":"model"}`,
			allowed:     true,
		},
		{
			name:         "other JSON model on a form operation",
			path:         "/audio/translations",
			body:         `{"model":"other"}`,
			requestModel: "model",
		},
		{
			name:         "request model outside path operations",
			path:         "/chat/completions",
			body:         `{}`,
			requestModel: "model",
		},
		{
			name:         "Gemini path model",
			path:         "/v1beta/models/model:streamGenerateContent?alt=sse",
			body:         `{"contents":[]}`,
			requestModel: "model",
			allowed:      true,
		},
		{
			name:         "other Gemini path model",
			path:         "/v1beta/models/other:generateContent",
			body:         `{"contents":[]}`,
			requestModel: "other",
		},
		{
			name:         "Vertex path model",
			path:         "/projects/p/locations/l/publishers/anthropic/models/model:rawPredict",
			body:         `{"messages":[]}`,
			requestModel: "model",
			allowed:      true,
		},
		{
			name:         "Bedrock path model",
			path:         "/model/model/converse-stream",
			body:         `{"messages":[]}`,
			requestModel: "model",
			allowed:      true,
		},
		{
			name:         "allowed body model on another path model",
			path:         "/model/other/invoke",
			body:         `{"model":"model"}`,
			requestModel: "other",
		},
		{
			name:         "path model with another body model",
			path:         "/model/model/converse",
			body:         `{"model":"other"}`,
			requestModel: "model",
		},
		{
			name:         "path model with an allowed body model",
			path:         "/projects/p/locations/l/publishers/mistralai/models/model:rawPredict",
			body:         `{"model":"model"}`,
			requestModel: "model",
			allowed:      true,
		},
		{
			name: "unread path model",
			path: "/v1beta/models/model:countTokens",
			body: `{"contents":[]}`,
		},
		{
			name:         "path model outside native operations",
			path:         "/models/model/chat/completions",
			body:         `{}`,
			requestModel: "model",
		},
		{
			name:         "path model cannot select a Realtime model",
			path:         "/realtime?model=other",
			requestModel: "model",
		},
	}
	for name, target := range map[string]SandboxTarget{"one model": target, "largest selection": largest} {
		policy := RenderSandboxTarget("organization", "shared", target, agents, admission).Policy
		expressions := policy.Spec.Traffic.Authorization.Policy.MatchExpressions
		if len(expressions) > 256 {
			t.Fatalf("%s: %d expressions", name, len(expressions))
		}
		programs := make([]cel.Program, len(expressions))
		for i, expression := range expressions {
			if len(expression) > 16384 {
				t.Fatalf("%s: expression %d has %d characters", name, i, len(expression))
			}
			ast, issues := env.Compile(string(expression))
			if issues.Err() != nil {
				t.Fatal(issues.Err())
			}
			if programs[i], err = env.Program(ast); err != nil {
				t.Fatal(err)
			}
		}
		for _, test := range cases {
			t.Run(name+"/"+test.name, func(t *testing.T) {
				path, _, _ := strings.Cut(test.path, "?")
				llm := map[string]any{}
				if test.requestModel != "" {
					llm["requestModel"] = test.requestModel
				}
				headers := map[string]string{}
				if test.contentType != "" {
					headers["content-type"] = test.contentType
				}
				allowed := true
				for _, program := range programs {
					got, _, err := program.Eval(map[string]any{
						"request": map[string]any{
							"path":    target.Path + path,
							"uri":     "http://inference" + target.Path + test.path,
							"headers": headers,
							"body":    test.body,
						},
						"llm": llm,
					})
					allowed = allowed && err == nil && got == types.True
				}
				if allowed != test.allowed {
					t.Fatalf("allowed = %v; want %v", allowed, test.allowed)
				}
			})
		}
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
	want := map[string]string{"agentz.guardrail_revision": "1", FormModelsExtension: `["model"]`}
	if !reflect.DeepEqual(upload.GRPC.ContextExtensions, want) {
		t.Fatalf("form admission extensions = %v, want %v", upload.GRPC.ContextExtensions, want)
	}
	upload.ForwardBody, upload.GRPC = nil, admission.GRPC
	if !reflect.DeepEqual(upload, admission) || !reflect.DeepEqual(other, admission) || len(admission.GRPC.ContextExtensions) != 1 {
		t.Fatalf("admission changed: %v, %v", upload, other)
	}
}

type forwardedPathCase struct {
	name, path string
	forwarded  string
	vertex     *api.VertexAIProviderConfig
}

// TestSandboxTargetForwardedPaths evaluates the route's path rewrite with
// agentgateway's regexReplace semantics. agentgateway forwards Detect paths
// as-is, so a native caller's canonical path must reach the provider exactly
// as a delegated caller's does, and nothing else may change.
func TestSandboxTargetForwardedPaths(t *testing.T) {
	agents := []api.Agent{{ObjectMeta: metav1.ObjectMeta{Namespace: "workspace", Name: "billy"}}}
	replace := func(args ...ref.Val) ref.Val {
		pattern := regexp.MustCompile(string(args[1].(types.String)))
		return types.String(pattern.ReplaceAllString(string(args[0].(types.String)), string(args[2].(types.String))))
	}
	arguments := []*cel.Type{cel.StringType, cel.StringType, cel.StringType}
	env, err := cel.NewEnv(
		cel.Variable("request", cel.MapType(cel.StringType, cel.DynType)),
		cel.Function("regexReplace", cel.MemberOverload("regex_replace", arguments, cel.StringType, cel.FunctionBinding(replace))),
	)
	if err != nil {
		t.Fatal(err)
	}
	vertex := &api.VertexAIProviderConfig{Project: "owner", Region: "us-east5"}
	cases := []forwardedPathCase{
		{name: "legacy completions", path: "/completions", forwarded: "/v1/completions"},
		{name: "FIM", path: "/fim/completions", forwarded: "/v1/fim/completions"},
		{
			name:      "Responses compaction",
			path:      "/responses/compact",
			forwarded: "/v1/responses/compact",
		},
		{name: "image edits", path: "/images/edits", forwarded: "/v1/images/edits"},
		{name: "OCR", path: "/ocr", forwarded: "/v1/ocr"},
		{name: "speech", path: "/audio/speech", forwarded: "/v1/audio/speech"},
		{
			name:      "Bedrock",
			path:      "/model/us.anthropic.claude-v1%3A0/converse-stream",
			forwarded: "/model/us.anthropic.claude-v1%3A0/converse-stream",
		},
		{
			name:      "Vertex names the provider's project and location",
			path:      "/projects/caller/locations/elsewhere/publishers/anthropic/models/claude@1:streamRawPredict",
			forwarded: "/v1/projects/owner/locations/us-east5/publishers/anthropic/models/claude@1:streamRawPredict",
			vertex:    vertex,
		},
		{name: "typed chat", path: "/chat/completions"},
		{name: "typed Responses", path: "/responses"},
		{name: "Realtime keeps its query", path: "/realtime?model=model"},
		{
			name: "typed Gemini keeps its query",
			path: "/v1beta/models/model:streamGenerateContent?alt=sse",
		},
		{
			name: "Vertex path without a Vertex provider",
			path: "/projects/p/locations/l/publishers/google/models/m:rawPredict",
		},
		{name: "operation below another path", path: "/v1/images/generations"},
		{name: "Bedrock model with a path", path: "/model/a/b/invoke"},
		{
			name:   "Vertex model with a path",
			path:   "/projects/p/locations/l/publishers/google/models/a/../b:rawPredict",
			vertex: vertex,
		},
		{
			name:   "Vertex publisher with an encoded path",
			path:   "/projects/p/locations/l/publishers/..%2F..%2Fprojects%2Fother/models/m:rawPredict",
			vertex: vertex,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			target := SandboxTarget{
				Name:     "provider",
				Backend:  "provider",
				Path:     SandboxProviderPath("shared", "provider"),
				Models:   []string{"model"},
				VertexAI: test.vertex,
			}
			admission := agentgatewayv1alpha1.ExtAuth{GRPC: &agentgatewayv1alpha1.AgentExtAuthGRPC{}}
			policy := RenderSandboxTarget("organization", "shared", target, agents, admission).Policy
			transform := policy.Spec.Traffic.Transformation.Request
			if len(transform.Set) != 1 || transform.Set[0].Name != ":path" {
				t.Fatalf("path rewrite = %v", transform.Set)
			}
			prefix := AgentRoutePath("workspace", "billy", target.Path)
			path, _, _ := strings.Cut(test.path, "?")
			request := map[string]any{"path": prefix + path, "pathAndQuery": prefix + test.path}
			forwarded := cmp.Or(test.forwarded, prefix+test.path)
			expressions := map[agentgatewayv1alpha1.CELExpression]string{
				transform.Set[0].Value:                  forwarded,
				transform.Metadata[RequestPathMetadata]: prefix + path,
			}
			for expression, want := range expressions {
				ast, issues := env.Compile(string(expression))
				if issues.Err() != nil {
					t.Fatal(issues.Err())
				}
				program, err := env.Program(ast)
				if err != nil {
					t.Fatal(err)
				}
				got, _, err := program.Eval(map[string]any{"request": request})
				if err != nil {
					t.Fatal(err)
				}
				if got != types.String(want) {
					t.Fatalf("%s = %v, want %s", expression, got, want)
				}
			}
		})
	}
}
