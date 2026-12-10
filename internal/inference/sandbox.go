package inference

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// GatewayName is the namespace-local inference Gateway and Service name.
	GatewayName = "inference"
	// ParametersName configures only the inference Gateway deployment.
	ParametersName = "inference-clusterip"
	// SandboxLabel identifies the Sandbox that owns an inference route.
	SandboxLabel = "agentz.accuknox.com/inference-sandbox"
	// SandboxHeader carries controller-owned route identity to extAuth.
	SandboxHeader = "x-agentz-inference-sandbox"
	// SandboxNamespaceHeader binds the route to its source Workspace.
	SandboxNamespaceHeader = "x-agentz-inference-sandbox-namespace"
	// RequestPathMetadata keeps the caller's path, which carries its identity,
	// after the route rewrites forwarded paths.
	RequestPathMetadata = "agentz_request_path"
	// FormModelsExtension gives form admission the target's models as JSON.
	FormModelsExtension = "agentz.form_models"
)

// Gateway returns the isolated namespace-local inference Gateway.
func Gateway(namespace string) *gwv1.Gateway {
	return &gwv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{Name: GatewayName, Namespace: namespace},
		Spec: gwv1.GatewaySpec{
			GatewayClassName: gwv1.ObjectName("agentgateway"),
			Infrastructure: &gwv1.GatewayInfrastructure{
				ParametersRef: &gwv1.LocalParametersReference{
					Group: gwv1.Group("agentgateway.dev"),
					Kind:  gwv1.Kind("AgentgatewayParameters"),
					Name:  ParametersName,
				},
			},
			Listeners: []gwv1.Listener{{
				Name:     gwv1.SectionName("inference-http"),
				Protocol: gwv1.HTTPProtocolType,
				Port:     gwv1.PortNumber(80),
			}},
		},
	}
}

// SandboxTarget describes one logical inference target exposed by a Sandbox.
type SandboxTarget struct {
	Name             string
	Backend          string
	BackendNamespace string
	Path             string
	Models           []string
	Labels           map[string]string
	ExtAuth          bool
	Retries          int
	// VertexAI pins native Vertex paths to the provider's project and location.
	VertexAI *api.VertexAIProviderConfig
}

// SandboxTargetRuntime contains the fail-closed route and authorization policy
// for one Sandbox inference target.
type SandboxTargetRuntime struct {
	Route  *gwv1.HTTPRoute
	Policy *agentgatewayv1alpha1.AgentgatewayPolicy
}

// SandboxProviderRuntimeName returns the bounded stable identity shared by a
// route and its authorization policy.
func SandboxProviderRuntimeName(sandboxName, providerName string) string {
	name := sandboxName + "-" + providerName
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(sum[:])[:10]
	return name[:52] + "-" + suffix
}

// SandboxProviderPath returns the controller-owned OpenAI-compatible prefix
// for one Sandbox/provider pair.
func SandboxProviderPath(sandboxName, providerName string) string {
	return "/sandboxes/" + sandboxName + "/providers/" + providerName
}

// SandboxPoolPath returns the controller-owned prefix for one Sandbox/Pool pair.
func SandboxPoolPath(sandboxName, poolName string) string {
	return "/sandboxes/" + sandboxName + "/pools/" + poolName
}

// AgentRoutePath binds an inference target to the caller's workspace and agent.
// The gateway network policy permits each agent to use only its own prefix.
func AgentRoutePath(namespace, name, path string) string {
	return "/agents/" + namespace + "/" + name + path
}

// RenderSandboxTarget creates a route and fail-closed logical model policy
// whose admission extAuth also checks form uploads.
func RenderSandboxTarget(namespace, sandboxName string, target SandboxTarget, agents []api.Agent, admission agentgatewayv1alpha1.ExtAuth) SandboxTargetRuntime {
	name := SandboxProviderRuntimeName(sandboxName, target.Name)
	pathType := gwv1.PathMatchPathPrefix
	group := gwv1.Group("agentgateway.dev")
	kind := gwv1.Kind("AgentgatewayBackend")
	labels := map[string]string{
		SandboxLabel: sandboxName,
	}
	maps.Copy(labels, target.Labels)
	route := &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels},
		Spec: gwv1.HTTPRouteSpec{
			CommonRouteSpec: gwv1.CommonRouteSpec{
				ParentRefs: []gwv1.ParentReference{{
					Name:        gwv1.ObjectName(GatewayName),
					SectionName: new(gwv1.SectionName("inference-http")),
				}},
			},
			Rules: []gwv1.HTTPRouteRule{{
				BackendRefs: []gwv1.HTTPBackendRef{{
					BackendRef: gwv1.BackendRef{
						BackendObjectReference: gwv1.BackendObjectReference{
							Group: &group,
							Kind:  &kind,
							Name:  gwv1.ObjectName(target.Backend),
						},
					},
				}},
			}},
		},
	}
	if target.BackendNamespace != "" && target.BackendNamespace != namespace {
		backendNamespace := gwv1.Namespace(target.BackendNamespace)
		route.Spec.Rules[0].BackendRefs[0].Namespace = &backendNamespace
	}
	if target.ExtAuth {
		route.Spec.Rules[0].Filters = append(
			[]gwv1.HTTPRouteFilter{{
				Type: gwv1.HTTPRouteFilterRequestHeaderModifier,
				RequestHeaderModifier: &gwv1.HTTPHeaderFilter{
					Set: []gwv1.HTTPHeader{
						{
							Name:  gwv1.HTTPHeaderName(SandboxHeader),
							Value: sandboxName,
						},
						{
							Name:  gwv1.HTTPHeaderName(SandboxNamespaceHeader),
							Value: namespace,
						},
					},
				},
			}},
			route.Spec.Rules[0].Filters...,
		)
	}
	// All callers share the target's policy and backend. Split matches at the
	// Gateway API's per-rule limit rather than duplicating runtime resources.
	rule := route.Spec.Rules[0]
	route.Spec.Rules = nil
	for _, agent := range agents {
		path := AgentRoutePath(agent.Namespace, agent.Name, target.Path)
		rule.Matches = append(rule.Matches, gwv1.HTTPRouteMatch{
			Path: &gwv1.HTTPPathMatch{Type: &pathType, Value: &path},
		})
		if len(rule.Matches) == 64 {
			route.Spec.Rules = append(route.Spec.Rules, rule)
			rule.Matches = nil
		}
	}
	if len(rule.Matches) > 0 {
		route.Spec.Rules = append(route.Spec.Rules, rule)
	}
	suffixes := func(operations ...Operation) string {
		quoted := make([]string, len(operations))
		for i, operation := range operations {
			quoted[i] = strconv.Quote(string(operation))
		}
		return fmt.Sprintf(`[%s].exists(operation, request.path.endsWith(operation))`, strings.Join(quoted, ", "))
	}
	formRequest := suffixes(FormOperations...)
	// Realtime carries its model in the query of a body-less WebSocket upgrade.
	// Repeated query models are refused rather than resolved. A native path
	// model is llm.requestModel; a native path the backend does not route is
	// parsed as chat, which reads the body, so any body model must pass too.
	// Admission parses forms and checks their one model, since json() fails on
	// a form and default() keeps that error. Go's MIME parser reads every
	// Content-Type this pattern matches as a form, or rejects it.
	candidates := fmt.Sprintf(`(
  request.path.endsWith(%q)
    ? [default(size(request.uri.query("model")) == 1 ? request.uri.query("model")[0] : "", "")]
  : %s
    ? [default(llm.requestModel, ""), default(json(request.body).model, llm.requestModel)]
  : %s && default(request.headers["content-type"], "").matches(%q)
    ? []
  : [default(json(request.body).model, "")]
)`,
		Realtime, suffixes(ModelPathOperations...), formRequest, `(?i)^multipart/form-data\s*(;|$)`,
	)
	// A CELExpression holds at most 16,384 characters, fewer than the largest
	// allowlist. Each Require expression checks the candidates that sort into
	// its contiguous range of the sorted allowlist, so together they check
	// every candidate against the whole allowlist exactly once.
	models := slices.Compact(slices.Sorted(slices.Values(target.Models)))
	quoted := make([]string, len(models))
	for i, model := range models {
		quoted[i] = strconv.Quote(model)
	}
	allowed := func(start, end int) agentgatewayv1alpha1.CELExpression {
		var bounds string
		if start > 0 {
			bounds += "model < " + quoted[start] + " || "
		}
		if end < len(models) {
			bounds += "model >= " + quoted[end] + " || "
		}
		return agentgatewayv1alpha1.CELExpression(fmt.Sprintf(
			`%s.all(model, %smodel in [%s])`, candidates, bounds, strings.Join(quoted[start:end], ", "),
		))
	}
	var expressions []agentgatewayv1alpha1.CELExpression
	for start, end := 0, 1; start < len(models); end++ {
		if end == len(models) || len(allowed(start, end+1)) > 16384 {
			expressions = append(expressions, allowed(start, end))
			start = end
		}
	}
	// agentgateway forwards Detect paths as-is, so a canonical forwarded path
	// is rewritten to what a delegated caller forwards: the operation below the
	// provider's API version, or the native model path. Other paths keep the
	// caller's prefix, which no provider serves. Vertex paths name the
	// provider's project and location, never the caller's, and carry no
	// encoded separator an upstream could decode into another project.
	prefix := `^/agents/[^/]+/[^/]+` + regexp.QuoteMeta(target.Path)
	forwarded := func(operations []Operation, marker byte) string {
		var quoted []string
		for _, operation := range operations {
			if routes[operation] == agentgatewayv1alpha1.RouteTypeDetect && operation[0] == marker {
				quoted = append(quoted, regexp.QuoteMeta(string(operation)))
			}
		}
		return strings.Join(quoted, "|")
	}
	rewrites := [][2]string{
		{prefix + `(` + forwarded(DelegatedOperations, '/') + `)$`, "/v1$1"},
		{prefix + `(/model/[^/]+(?:` + forwarded(ModelPathOperations, '/') + `))$`, "$1"},
	}
	if config := target.VertexAI; config != nil {
		rewrites = append(rewrites, [2]string{
			prefix + `/projects/[^/]+/locations/[^/]+(/publishers/[^/%]+/models/[^/%]+(?:` + forwarded(ModelPathOperations, ':') + `))$`,
			strings.ReplaceAll("/v1/projects/"+config.Project+"/locations/"+config.Region, "$", "$$") + "$1",
		})
	}
	path := "request.pathAndQuery"
	for _, rewrite := range slices.Backward(rewrites) {
		pattern, replacement := strconv.Quote(rewrite[0]), strconv.Quote(rewrite[1])
		path = fmt.Sprintf(`request.path.matches(%s) ? request.path.regexReplace(%s, %s) : %s`, pattern, pattern, replacement, path)
	}
	upload, grpc := admission, *admission.GRPC
	formModels, _ := json.Marshal(target.Models)
	grpc.ContextExtensions = map[string]string{FormModelsExtension: string(formModels)}
	maps.Copy(grpc.ContextExtensions, admission.GRPC.ContextExtensions)
	limit := resource.MustParse("32Mi")
	upload.GRPC = &grpc
	upload.ForwardBody = &agentgatewayv1alpha1.ExtAuthBody{
		MaxSize: agentgatewayv1alpha1.ByteSize{Value: &limit},
	}
	policy := &agentgatewayv1alpha1.AgentgatewayPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels},
		Spec: agentgatewayv1alpha1.AgentgatewayPolicySpec{
			TargetRefs: []agentgatewayv1alpha1.LocalPolicyTargetReferenceWithSectionName{{
				LocalPolicyTargetReference: agentgatewayv1alpha1.LocalPolicyTargetReference{
					Group: gwv1.Group("gateway.networking.k8s.io"),
					Kind:  gwv1.Kind("HTTPRoute"),
					Name:  gwv1.ObjectName(name),
				},
			}},
			Traffic: &agentgatewayv1alpha1.Traffic{
				Authorization: &agentgatewayv1alpha1.Authorization{
					Action: agentgatewayv1alpha1.AuthorizationPolicyActionRequire,
					Policy: agentgatewayv1alpha1.AuthorizationPolicy{
						MatchExpressions: expressions,
					},
				},
				ExtAuth: &agentgatewayv1alpha1.ExtAuthOrConditional{
					Conditional: []agentgatewayv1alpha1.ExtAuthConditional{
						{Condition: agentgatewayv1alpha1.CELExpression(formRequest), Policy: upload},
						{Policy: admission},
					},
				},
				Transformation: &agentgatewayv1alpha1.TransformationOrConditional{
					Request: &agentgatewayv1alpha1.Transform{
						Set: []agentgatewayv1alpha1.HeaderTransformation{{
							Name:  ":path",
							Value: agentgatewayv1alpha1.CELExpression(path),
						}},
						Metadata: map[string]agentgatewayv1alpha1.CELExpression{RequestPathMetadata: "request.path"},
					},
				},
			},
		},
	}
	if target.Retries > 0 {
		backoff := gwv1.Duration("50ms")
		policy.Spec.Traffic.Retry = &agentgatewayv1alpha1.Retry{
			HTTPRouteRetry: &gwv1.HTTPRouteRetry{
				Attempts: &target.Retries,
				Backoff:  &backoff,
			},
			Condition: new(retryableResponse),
		}
	}
	return SandboxTargetRuntime{Route: route, Policy: policy}
}
