package inference

import (
	"cmp"
	"net/http"
	"slices"
	"strings"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Operation is an inference API operation, named by its path suffix below an
// inference base URL.
type Operation string

// Operations follow an inference base URL, or a model in the path of a native
// Gemini, Vertex or Bedrock API.
const (
	ChatCompletions     Operation = "/chat/completions"
	Responses           Operation = "/responses"
	Messages            Operation = "/messages"
	AnthropicTokenCount Operation = "/messages/count_tokens"
	Embeddings          Operation = "/embeddings"
	Rerank              Operation = "/rerank"
	Decisions           Operation = "/decisions"
	SystemOne           Operation = "/systemone"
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

	GenerateContent       Operation = ":generateContent"
	StreamGenerateContent Operation = ":streamGenerateContent"
	GeminiCountTokens     Operation = ":countTokens"
	RawPredict            Operation = ":rawPredict"
	StreamRawPredict      Operation = ":streamRawPredict"
	BedrockInvoke         Operation = "/invoke"
	BedrockInvokeStream   Operation = "/invoke-with-response-stream"
	BedrockConverse       Operation = "/converse"
	BedrockConverseStream Operation = "/converse-stream"
)

// routes is how agentgateway parses each operation behind a provider or Pool
// backend. agentgateway matches the longest suffix, so FIM is never parsed as
// chat or legacy completions, and Rerank serves both /v1 and /v2 rerank.
// Detect forwards the body as-is.
var routes = map[Operation]agentgatewayv1alpha1.RouteType{
	ChatCompletions:     agentgatewayv1alpha1.RouteTypeCompletions,
	Responses:           agentgatewayv1alpha1.RouteTypeResponses,
	Messages:            agentgatewayv1alpha1.RouteTypeMessages,
	AnthropicTokenCount: agentgatewayv1alpha1.RouteTypeAnthropicTokenCount,
	Embeddings:          agentgatewayv1alpha1.RouteTypeEmbeddings,
	Rerank:              agentgatewayv1alpha1.RouteTypeRerank,
	Decisions:           agentgatewayv1alpha1.RouteTypeDecisions,
	SystemOne:           agentgatewayv1alpha1.RouteTypeSystemOne,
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

	GenerateContent:       agentgatewayv1alpha1.RouteTypeGenerateContent,
	StreamGenerateContent: agentgatewayv1alpha1.RouteTypeGenerateContent,
	GeminiCountTokens:     agentgatewayv1alpha1.RouteTypeGeminiCountTokens,
	RawPredict:            agentgatewayv1alpha1.RouteTypeDetect,
	StreamRawPredict:      agentgatewayv1alpha1.RouteTypeDetect,
	BedrockInvoke:         agentgatewayv1alpha1.RouteTypeDetect,
	BedrockInvokeStream:   agentgatewayv1alpha1.RouteTypeDetect,
	BedrockConverse:       agentgatewayv1alpha1.RouteTypeDetect,
	BedrockConverseStream: agentgatewayv1alpha1.RouteTypeDetect,
}

// DelegatedOperations are the operations AgentZ validates and forwards for
// delegated callers at their own path, in the order clients see them.
var DelegatedOperations = []Operation{
	ChatCompletions, Responses, Messages, AnthropicTokenCount, Embeddings, Rerank, Decisions, SystemOne, Realtime,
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

// ModelPathOperations are the delegated operations of native Gemini, Vertex
// and Bedrock APIs, which carry the model in the path before the operation.
var ModelPathOperations = []Operation{
	GenerateContent, StreamGenerateContent, GeminiCountTokens, RawPredict, StreamRawPredict,
	BedrockInvoke, BedrockInvokeStream, BedrockConverse, BedrockConverseStream,
}

// ProviderOperations returns the delegated operations agentgateway v1.8.1
// serves for a provider, natively or by translation, as its supported_formats
// and CHAT_TRANSLATIONS declare. Where agentgateway decides by model, as for
// Vertex Claude, Gemini and other publishers or Bedrock's endpoints, an
// operation that some model of the provider serves is allowed, and
// agentgateway refuses the model it cannot convert. Responses cannot be
// translated to Anthropic Messages, agentgateway declares Realtime only for
// OpenAI and for compatible providers that declare it, a provider with either
// Decisions or SystemOne serves both, and agentgateway estimates Anthropic
// token counts for providers without a native count. Native Gemini routes
// serve Gemini models on Vertex; native Vertex and Bedrock paths belong to
// their own provider's API. Other forwarded operations are not gated by
// agentgateway, so every API-key provider allows them and its upstream
// answers. Subscriptions keep only the operations their tokens are issued for.
func ProviderOperations(spec agentzv1alpha1.InferenceProviderSpec) []Operation {
	var operations []Operation
	switch spec.Kind {
	case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
		return []Operation{Messages, AnthropicTokenCount}
	case agentzv1alpha1.InferenceProviderKindOpenAICodex:
		return []Operation{Responses}
	case agentzv1alpha1.InferenceProviderKindAnthropic:
		operations = []Operation{ChatCompletions, Messages, AnthropicTokenCount}
	case agentzv1alpha1.InferenceProviderKindGemini:
		operations = []Operation{
			ChatCompletions, Responses, Messages, AnthropicTokenCount, Embeddings, Decisions, SystemOne,
			GenerateContent, StreamGenerateContent, GeminiCountTokens,
		}
	case agentzv1alpha1.InferenceProviderKindVertexAI:
		operations = []Operation{
			ChatCompletions, Responses, Messages, AnthropicTokenCount, Embeddings, Rerank,
			GenerateContent, StreamGenerateContent, GeminiCountTokens, RawPredict, StreamRawPredict,
		}
	case agentzv1alpha1.InferenceProviderKindBedrock:
		operations = []Operation{
			ChatCompletions, Responses, Messages, AnthropicTokenCount, Embeddings, Rerank,
			BedrockInvoke, BedrockInvokeStream, BedrockConverse, BedrockConverseStream,
		}
	case agentzv1alpha1.InferenceProviderKindOpenAI:
		operations = []Operation{
			ChatCompletions, Responses, Messages, AnthropicTokenCount, Embeddings, Rerank, Decisions, SystemOne, Realtime,
		}
	case agentzv1alpha1.InferenceProviderKindAzure:
		operations = []Operation{
			ChatCompletions, Responses, Messages, AnthropicTokenCount, Embeddings, Rerank, Decisions, SystemOne,
		}
	case agentzv1alpha1.InferenceProviderKindOpenAICompatible, agentzv1alpha1.InferenceProviderKindAnthropicCompatible:
		formats := Formats(spec)
		for _, operation := range DelegatedOperations {
			served := operation == AnthropicTokenCount
			for _, format := range formats {
				if slices.Contains(customFormats[operation], format.Type) {
					served = true
					break
				}
			}
			if served {
				operations = append(operations, operation)
			}
		}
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
	Rerank:     {agentgatewayv1alpha1.ProviderFormatRerank},
	Decisions:  {agentgatewayv1alpha1.ProviderFormatDecisions, agentgatewayv1alpha1.ProviderFormatSystemOne},
	SystemOne:  {agentgatewayv1alpha1.ProviderFormatSystemOne, agentgatewayv1alpha1.ProviderFormatDecisions},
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

// chatEndpoints are the endpoints a chat model serves.
var chatEndpoints = []agentzv1alpha1.InferenceModelEndpoint{"/chat/completions", "/responses", "/messages"}

// AcceptsImages reports whether a model can inspect attached images.
func AcceptsImages(capabilities agentzv1alpha1.InferenceModelCapabilities, modalities agentzv1alpha1.InferenceModelModalities) bool {
	return capabilities.Attachment && slices.Contains(modalities.Input, agentzv1alpha1.InferenceModelModalityImage)
}

// ChatModel reports whether model serves chat. Following agentgateway's
// catalog, a model without endpoints is a chat model.
func ChatModel(model agentzv1alpha1.InferenceModel) bool {
	if len(model.Endpoints) == 0 {
		return true
	}
	for _, endpoint := range model.Endpoints {
		if slices.Contains(chatEndpoints, endpoint) {
			return true
		}
	}
	return false
}

// PreferredEndpoints returns the operations a model's provider allows among
// the model's endpoints, or among chat endpoints when it lists none. Like
// agentgateway's preferred_endpoints it is a hint that nothing enforces.
func PreferredEndpoints(spec agentzv1alpha1.InferenceProviderSpec, model agentzv1alpha1.InferenceModel) []Operation {
	endpoints := model.Endpoints
	if len(endpoints) == 0 {
		endpoints = chatEndpoints
	}
	return slices.DeleteFunc(ProviderOperations(spec), func(operation Operation) bool {
		return !slices.Contains(endpoints, agentzv1alpha1.InferenceModelEndpoint(operation))
	})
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

// ModelPath is the operation of a request path and, for native Gemini, Vertex
// and Bedrock paths, the model it carries, read as agentgateway reads it: a
// Vertex path's model follows its publisher.
type ModelPath struct {
	Operation Operation
	Publisher string
	Model     string
}

// ParseModelPath reads a decoded path that ends in a model path operation.
// Vertex raw predictions name their publisher.
func ParseModelPath(path string) (ModelPath, bool) {
	for _, operation := range ModelPathOperations {
		rest, found := strings.CutSuffix(path, string(operation))
		if !found {
			continue
		}
		parsed := ModelPath{Operation: operation}
		marker := "/model/"
		if operation[0] == ':' {
			marker = "/models/"
			if _, scoped, vertex := strings.Cut(rest, "/publishers/"); vertex {
				parsed.Publisher, _, _ = strings.Cut(scoped, "/")
				rest = scoped
			}
		}
		_, parsed.Model, found = strings.Cut(rest, marker)
		prediction := operation == RawPredict || operation == StreamRawPredict
		if found && parsed.Model != "" && (parsed.Publisher != "" || !prediction) {
			return parsed, true
		}
		return ModelPath{}, false
	}
	return ModelPath{}, false
}

// Path returns the path below an inference base URL that forwards p to
// provider. Vertex paths name the provider's project and location, never the
// caller's, so a grant cannot spend the owner's credentials elsewhere.
func (p ModelPath) Path(provider *agentzv1alpha1.InferenceProvider) string {
	switch vertex := provider.Spec.VertexAI; {
	case p.Operation[0] == '/':
		return "/model/" + p.Model + string(p.Operation)
	case p.Publisher != "" && vertex != nil:
		return "/projects/" + vertex.Project + "/locations/" + cmp.Or(vertex.Region, "global") +
			"/publishers/" + p.Publisher + "/models/" + p.Model + string(p.Operation)
	default:
		return "/models/" + p.Model + string(p.Operation)
	}
}
