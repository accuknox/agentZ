package inference

import (
	"net/http"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Operation is an inference API operation, named by its path suffix below an
// inference base URL.
type Operation string

const (
	ChatCompletions     Operation = "/chat/completions"
	Responses           Operation = "/responses"
	Messages            Operation = "/messages"
	AnthropicTokenCount Operation = "/messages/count_tokens"
	Embeddings          Operation = "/embeddings"
	Realtime            Operation = "/realtime"
	Models              Operation = "/models"
)

// routes is how agentgateway parses each operation behind a provider or Pool
// backend.
var routes = map[Operation]agentgatewayv1alpha1.RouteType{
	ChatCompletions:     agentgatewayv1alpha1.RouteTypeCompletions,
	Responses:           agentgatewayv1alpha1.RouteTypeResponses,
	Messages:            agentgatewayv1alpha1.RouteTypeMessages,
	AnthropicTokenCount: agentgatewayv1alpha1.RouteTypeAnthropicTokenCount,
	Embeddings:          agentgatewayv1alpha1.RouteTypeEmbeddings,
	Realtime:            agentgatewayv1alpha1.RouteTypeRealtime,
	Models:              agentgatewayv1alpha1.RouteTypeModels,
}

// DelegatedOperations are the operations AgentZ validates and forwards for
// delegated callers, in the order clients see them.
var DelegatedOperations = []Operation{ChatCompletions, Responses, Messages, AnthropicTokenCount, Realtime}

// Method is the HTTP method that opens the operation. Realtime is a WebSocket
// upgrade.
func (operation Operation) Method() string {
	if operation == Realtime {
		return http.MethodGet
	}
	return http.MethodPost
}

// ProviderOperations returns the delegated operations agentgateway serves for
// a provider kind, natively or by translation. Routes alone do not establish
// support: Responses cannot be translated to Anthropic Messages or Gemini, and
// agentgateway declares Realtime only for OpenAI.
// Subscriptions keep only the operations their tokens are issued for.
func ProviderOperations(kind agentzv1alpha1.InferenceProviderKind) []Operation {
	switch kind {
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
		return []Operation{Messages, AnthropicTokenCount}
	case agentzv1alpha1.InferenceProviderKindOpenAICodex:
		return []Operation{Responses}
	case agentzv1alpha1.InferenceProviderKindAnthropic, agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		return []Operation{ChatCompletions, Messages, AnthropicTokenCount}
	case agentzv1alpha1.InferenceProviderKindGemini, agentzv1alpha1.InferenceProviderKindVertexAI:
		return []Operation{ChatCompletions}
	case agentzv1alpha1.InferenceProviderKindOpenAI:
		return []Operation{ChatCompletions, Responses, Messages, AnthropicTokenCount, Realtime}
	case agentzv1alpha1.InferenceProviderKindOpenAICompatible, agentzv1alpha1.InferenceProviderKindAzure,
		agentzv1alpha1.InferenceProviderKindBedrock:
		return []Operation{ChatCompletions, Responses, Messages, AnthropicTokenCount}
	default:
		return nil
	}
}

// BackendRoutes returns a new route map for one provider or Pool backend.
func BackendRoutes() map[string]agentgatewayv1alpha1.RouteType {
	backend := make(map[string]agentgatewayv1alpha1.RouteType, len(routes))
	for operation, route := range routes {
		backend[string(operation)] = route
	}
	return backend
}
