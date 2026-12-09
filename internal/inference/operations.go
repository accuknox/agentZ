package inference

import (
	"slices"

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
var DelegatedOperations = []Operation{ChatCompletions, Responses, Messages, AnthropicTokenCount}

// ProviderOperations returns the delegated operations agentgateway serves for
// a provider kind, natively or by translation. Routes alone do not establish
// support: Responses cannot be translated to Anthropic Messages or Gemini.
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
	case agentzv1alpha1.InferenceProviderKindOpenAI, agentzv1alpha1.InferenceProviderKindOpenAICompatible,
		agentzv1alpha1.InferenceProviderKindAzure, agentzv1alpha1.InferenceProviderKindBedrock:
		return []Operation{ChatCompletions, Responses, Messages, AnthropicTokenCount}
	default:
		return nil
	}
}

// chatOperations are the operations a chat model serves.
var chatOperations = []Operation{ChatCompletions, Responses, Messages}

// ChatModel reports whether model serves chat. Following agentgateway's
// catalog, a model without endpoints is a chat model.
func ChatModel(model agentzv1alpha1.InferenceModel) bool {
	return len(model.Endpoints) == 0 || slices.ContainsFunc(model.Endpoints, func(endpoint agentzv1alpha1.InferenceModelEndpoint) bool {
		return slices.Contains(chatOperations, Operation(endpoint))
	})
}

// PreferredEndpoints returns the operations a model's provider allows among
// the model's endpoints, or among chat operations when it lists none. Like
// agentgateway's preferred_endpoints it is a hint that nothing enforces.
func PreferredEndpoints(kind agentzv1alpha1.InferenceProviderKind, model agentzv1alpha1.InferenceModel) []Operation {
	return slices.DeleteFunc(ProviderOperations(kind), func(operation Operation) bool {
		if len(model.Endpoints) == 0 {
			return !slices.Contains(chatOperations, operation)
		}
		return !slices.Contains(model.Endpoints, agentzv1alpha1.InferenceModelEndpoint(operation))
	})
}

// BackendRoutes returns a new route map for one provider or Pool backend.
func BackendRoutes() map[string]agentgatewayv1alpha1.RouteType {
	backend := make(map[string]agentgatewayv1alpha1.RouteType, len(routes))
	for operation, route := range routes {
		backend[string(operation)] = route
	}
	return backend
}
