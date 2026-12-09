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
// a provider, natively or by translation. Routes alone do not establish
// support: Responses cannot be translated to Anthropic Messages or Gemini.
// Subscriptions keep only the operations their tokens are issued for.
func ProviderOperations(spec agentzv1alpha1.InferenceProviderSpec) []Operation {
	switch spec.Kind {
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
		return []Operation{Messages, AnthropicTokenCount}
	case agentzv1alpha1.InferenceProviderKindOpenAICodex:
		return []Operation{Responses}
	case agentzv1alpha1.InferenceProviderKindAnthropic:
		return []Operation{ChatCompletions, Messages, AnthropicTokenCount}
	case agentzv1alpha1.InferenceProviderKindGemini, agentzv1alpha1.InferenceProviderKindVertexAI:
		return []Operation{ChatCompletions}
	case agentzv1alpha1.InferenceProviderKindOpenAI, agentzv1alpha1.InferenceProviderKindAzure,
		agentzv1alpha1.InferenceProviderKindBedrock:
		return []Operation{ChatCompletions, Responses, Messages, AnthropicTokenCount}
	case agentzv1alpha1.InferenceProviderKindOpenAICompatible, agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		formats := Formats(spec)
		var operations []Operation
		for _, operation := range DelegatedOperations {
			served := operation == AnthropicTokenCount || slices.ContainsFunc(formats, func(format agentgatewayv1alpha1.ProviderFormatConfig) bool {
				return slices.Contains(customFormats[operation], format.Type)
			})
			if served {
				operations = append(operations, operation)
			}
		}
		return operations
	default:
		return nil
	}
}

// customFormats lists the custom provider formats agentgateway v1.8.1 serves
// each typed operation from: chat operations by CHAT_TRANSLATIONS, the others
// by non_chat_provider_format_for. Token counts need no format because
// agentgateway estimates them locally without AnthropicTokenCount.
var customFormats = map[Operation][]agentgatewayv1alpha1.ProviderFormat{
	ChatCompletions: {agentgatewayv1alpha1.ProviderFormatCompletions, agentgatewayv1alpha1.ProviderFormatMessages},
	Responses:       {agentgatewayv1alpha1.ProviderFormatResponses, agentgatewayv1alpha1.ProviderFormatCompletions},
	Messages: {
		agentgatewayv1alpha1.ProviderFormatMessages,
		agentgatewayv1alpha1.ProviderFormatResponses,
		agentgatewayv1alpha1.ProviderFormatCompletions,
	},
	Embeddings: {agentgatewayv1alpha1.ProviderFormatEmbeddings},
	Realtime:   {agentgatewayv1alpha1.ProviderFormatRealtime},
}

var defaultFormats = map[agentzv1alpha1.InferenceProviderKind][]agentgatewayv1alpha1.ProviderFormatConfig{
	agentzv1alpha1.InferenceProviderKindOpenAICompatible: {{Type: agentgatewayv1alpha1.ProviderFormatCompletions}},
	agentzv1alpha1.InferenceProviderKindAnthropicCompatible: {
		{Type: agentgatewayv1alpha1.ProviderFormatMessages},
		{Type: agentgatewayv1alpha1.ProviderFormatAnthropicTokenCount},
	},
}

// Formats returns the agentgateway formats a compatible provider declares,
// falling back to its kind's formats when unset. Other kinds have none.
func Formats(spec agentzv1alpha1.InferenceProviderSpec) []agentgatewayv1alpha1.ProviderFormatConfig {
	config := spec.OpenAICompatible
	if spec.Kind == agentzv1alpha1.InferenceProviderKindAnthropicCompatible {
		config = spec.AnthropicCompatible
	}
	if config != nil && len(config.Formats) > 0 {
		return config.Formats
	}
	return slices.Clone(defaultFormats[spec.Kind])
}

// BackendRoutes returns a new route map for one provider or Pool backend.
func BackendRoutes() map[string]agentgatewayv1alpha1.RouteType {
	backend := make(map[string]agentgatewayv1alpha1.RouteType, len(routes))
	for operation, route := range routes {
		backend[string(operation)] = route
	}
	return backend
}
