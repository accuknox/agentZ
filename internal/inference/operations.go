package inference

import (
	"net/http"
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
	FIMCompletions      Operation = "/fim/completions"
	Completions         Operation = "/completions"
	ResponsesCompact    Operation = "/responses/compact"
	ImageGenerations    Operation = "/images/generations"
	ImageEdits          Operation = "/images/edits"
	ImageVariations     Operation = "/images/variations"
	OCR                 Operation = "/ocr"
	AudioTranscriptions Operation = "/audio/transcriptions"
	AudioTranslations   Operation = "/audio/translations"
	AudioSpeech         Operation = "/audio/speech"
)

// routes is how agentgateway parses each operation behind a provider or Pool
// backend. agentgateway matches the longest suffix, so FIM is never parsed as
// chat or legacy completions. Detect forwards the body as-is.
var routes = map[Operation]agentgatewayv1alpha1.RouteType{
	ChatCompletions:     agentgatewayv1alpha1.RouteTypeCompletions,
	Responses:           agentgatewayv1alpha1.RouteTypeResponses,
	Messages:            agentgatewayv1alpha1.RouteTypeMessages,
	AnthropicTokenCount: agentgatewayv1alpha1.RouteTypeAnthropicTokenCount,
	Embeddings:          agentgatewayv1alpha1.RouteTypeEmbeddings,
	Realtime:            agentgatewayv1alpha1.RouteTypeRealtime,
	Models:              agentgatewayv1alpha1.RouteTypeModels,
	FIMCompletions:      agentgatewayv1alpha1.RouteTypeDetect,
	Completions:         agentgatewayv1alpha1.RouteTypeDetect,
	ResponsesCompact:    agentgatewayv1alpha1.RouteTypeDetect,
	ImageGenerations:    agentgatewayv1alpha1.RouteTypeDetect,
	ImageEdits:          agentgatewayv1alpha1.RouteTypeDetect,
	ImageVariations:     agentgatewayv1alpha1.RouteTypeDetect,
	OCR:                 agentgatewayv1alpha1.RouteTypeDetect,
	AudioTranscriptions: agentgatewayv1alpha1.RouteTypeDetect,
	AudioTranslations:   agentgatewayv1alpha1.RouteTypeDetect,
	AudioSpeech:         agentgatewayv1alpha1.RouteTypeDetect,
}

// DelegatedOperations are the operations AgentZ validates and forwards for
// delegated callers, in the order clients see them.
var DelegatedOperations = []Operation{
	ChatCompletions, Responses, Messages, AnthropicTokenCount, Realtime,
	FIMCompletions, Completions, ResponsesCompact, ImageGenerations, ImageEdits, ImageVariations, OCR,
	AudioTranscriptions, AudioTranslations, AudioSpeech,
}

// FormOperations accept multipart/form-data uploads as well as JSON.
var FormOperations = []Operation{AudioTranscriptions, AudioTranslations, ImageEdits, ImageVariations}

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
// agentgateway declares Realtime only for OpenAI. Forwarded operations are not
// gated by agentgateway, so every API-key provider allows them and its upstream
// answers. Subscriptions keep only the operations their tokens are issued for.
func ProviderOperations(kind agentzv1alpha1.InferenceProviderKind) []Operation {
	var operations []Operation
	switch kind {
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
		return []Operation{Messages, AnthropicTokenCount}
	case agentzv1alpha1.InferenceProviderKindOpenAICodex:
		return []Operation{Responses}
	case agentzv1alpha1.InferenceProviderKindAnthropic, agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		operations = []Operation{ChatCompletions, Messages, AnthropicTokenCount}
	case agentzv1alpha1.InferenceProviderKindGemini, agentzv1alpha1.InferenceProviderKindVertexAI:
		operations = []Operation{ChatCompletions}
	case agentzv1alpha1.InferenceProviderKindOpenAI:
		operations = []Operation{ChatCompletions, Responses, Messages, AnthropicTokenCount, Realtime}
	case agentzv1alpha1.InferenceProviderKindOpenAICompatible, agentzv1alpha1.InferenceProviderKindAzure,
		agentzv1alpha1.InferenceProviderKindBedrock:
		operations = []Operation{ChatCompletions, Responses, Messages, AnthropicTokenCount}
	default:
		return nil
	}
	for _, operation := range DelegatedOperations {
		if routes[operation] == agentgatewayv1alpha1.RouteTypeDetect {
			operations = append(operations, operation)
		}
	}
	return operations
}

// BackendRoutes returns a new route map for one provider or Pool backend that
// allows operations. Typed routes always render so agentgateway rejects an
// unsupported conversion instead of parsing an unmatched suffix as chat.
// Forwarded routes render only where allowed: nothing upstream gates them.
func BackendRoutes(operations []Operation) map[string]agentgatewayv1alpha1.RouteType {
	backend := make(map[string]agentgatewayv1alpha1.RouteType, len(routes))
	for operation, route := range routes {
		if route != agentgatewayv1alpha1.RouteTypeDetect || slices.Contains(operations, operation) {
			backend[string(operation)] = route
		}
	}
	return backend
}
