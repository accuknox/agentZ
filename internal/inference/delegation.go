package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	kjson "sigs.k8s.io/json"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// DelegatedRequest contains validated inference input for a delegated model.
type DelegatedRequest struct {
	operation          Operation
	nativeTools        bool
	Model              string               `json:"model"`
	Stream             bool                 `json:"stream"`
	Store              *bool                `json:"store"`
	Background         bool                 `json:"background"`
	PreviousResponseID string               `json:"previous_response_id"`
	Conversation       json.RawMessage      `json:"conversation"`
	Prompt             json.RawMessage      `json:"prompt"`
	WebSearchOptions   json.RawMessage      `json:"web_search_options"`
	Tools              []inferenceTool      `json:"tools"`
	Input              json.RawMessage      `json:"input"`
	Messages           []inferenceInputItem `json:"messages"`
}

// ValidateProvider checks the selected provider before forwarding a validated
// request to an upstream whose errors must remain private.
func (input *DelegatedRequest) ValidateProvider(kind agentzv1alpha1.InferenceProviderKind) error {
	operations := ProviderOperations(kind)
	if len(operations) == 0 {
		return errors.New("this model has no supported inference endpoint")
	}
	if !slices.Contains(operations, input.operation) {
		supported := make([]string, len(operations))
		for i, operation := range operations {
			supported[i] = string(operation)
		}
		return fmt.Errorf("this model supports %s; choose a supported endpoint", strings.Join(supported, ", "))
	}
	nativeResponses := kind == agentzv1alpha1.InferenceProviderKindOpenAI ||
		kind == agentzv1alpha1.InferenceProviderKindAzure || kind == agentzv1alpha1.InferenceProviderKindOpenAICodex
	if input.nativeTools && !nativeResponses {
		return errors.New("custom, namespaced and search tools require a native Responses provider")
	}
	if kind != agentzv1alpha1.InferenceProviderKindOpenAICodex {
		return nil
	}
	if !input.Stream {
		return errors.New("this Codex model requires stream:true")
	}
	return nil
}

type inferenceTool struct {
	Type      string          `json:"type"`
	Execution string          `json:"execution"`
	Tools     []inferenceTool `json:"tools"`
}

type inferenceInputItem struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Content   json.RawMessage `json:"content"`
	Output    json.RawMessage `json:"output"`
	Audio     json.RawMessage `json:"audio"`
	Execution string          `json:"execution"`
	Tools     []inferenceTool `json:"tools"`
}

type inferenceContentPart struct {
	FileID string         `json:"file_id"`
	File   *inferenceFile `json:"file"`
}

type inferenceFile struct {
	FileID string `json:"file_id"`
}

// ValidateDelegated validates a delegated request body for its operation.
func ValidateDelegated(operation Operation, body []byte) (*DelegatedRequest, error) {
	switch operation {
	case ChatCompletions, Responses, ResponsesCompact:
		return ValidateDelegatedRequest(body, operation)
	case Messages, AnthropicTokenCount:
		return ValidateDelegatedMessages(body, operation == AnthropicTokenCount)
	case FIMCompletions, Completions, ImageGenerations, ImageVariations, OCR:
		var input forwardedRequest
		strictErrors, err := kjson.UnmarshalStrict(body, &input, kjson.DisallowDuplicateFields)
		if err != nil || len(strictErrors) != 0 || input.Model == "" {
			return nil, errors.New("provide a valid JSON request with a model and no duplicate fields")
		}
		if input.Document.Type == "file" || input.Document.FileID != "" {
			return nil, errors.New("stored provider files are unavailable; provide inline content or a URL")
		}
		return &DelegatedRequest{Model: input.Model, Stream: input.Stream, operation: operation}, nil
	case GenerateContent, StreamGenerateContent, GeminiCountTokens, RawPredict, StreamRawPredict,
		BedrockInvoke, BedrockInvokeStream, BedrockConverse, BedrockConverseStream:
		if err := validateNativeFields(body); err != nil {
			return nil, err
		}
		if operation != GenerateContent && operation != StreamGenerateContent {
			return &DelegatedRequest{operation: operation}, nil
		}
		var input struct {
			Tools []map[string]json.RawMessage `json:"tools"`
		}
		if err := json.Unmarshal(body, &input); err != nil {
			return nil, errors.New("provide a valid JSON request")
		}
		for _, tool := range input.Tools {
			for name := range tool {
				if name != "functionDeclarations" && name != "function_declarations" {
					return nil, errors.New("use client-side function tools; provider hosted tools are unavailable")
				}
			}
		}
		return &DelegatedRequest{operation: operation}, nil
	default:
		return nil, fmt.Errorf("%s is not delegated", operation)
	}
}

// nativeStoredFields reference the owner's cached content, uploaded files or
// buckets in native Gemini, Vertex and Bedrock bodies, which agentgateway
// forwards with unknown fields. Google accepts both JSON spellings.
var nativeStoredFields = []string{"cachedContent", "cached_content", "fileData", "file_data", "s3Location"}

// validateNativeFields walks a native body once: one JSON object with no
// duplicate fields, so AgentZ and the provider read the same request, and no
// stored provider resources at any depth.
func validateNativeFields(body []byte) error {
	invalid := errors.New("provide a valid JSON request with no duplicate fields")
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return invalid
	}
	// The keys of each open object; arrays are nil.
	open := []map[string]bool{{}}
	key := true
	for len(open) > 0 {
		token, err := decoder.Token()
		if err != nil {
			return invalid
		}
		switch token {
		case json.Delim('{'):
			open, key = append(open, map[string]bool{}), true
			continue
		case json.Delim('['):
			open, key = append(open, nil), false
			continue
		case json.Delim('}'), json.Delim(']'):
			open = open[:len(open)-1]
		default:
			if name, ok := token.(string); ok && key {
				keys := open[len(open)-1]
				if keys[name] {
					return invalid
				}
				if slices.Contains(nativeStoredFields, name) {
					return errors.New("stored provider files are unavailable; provide inline content")
				}
				keys[name], key = true, false
				continue
			}
		}
		key = len(open) > 0 && open[len(open)-1] != nil
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return invalid
	}
	return nil
}

// forwardedRequest holds what AgentZ enforces on a body agentgateway forwards
// as-is: the model, and no reference to the owner's stored OCR documents.
type forwardedRequest struct {
	Model    string `json:"model"`
	Stream   bool   `json:"stream"`
	Document struct {
		Type   string `json:"type"`
		FileID string `json:"file_id"`
	} `json:"document"`
}

// ValidateDelegatedRequest validates the resource-bearing portions of the OpenAI
// request. Case-sensitive decoding matches the upstream contract, while strict
// duplicate detection prevents two parsers from authorizing different values.
func ValidateDelegatedRequest(body []byte, operation Operation) (*DelegatedRequest, error) {
	input := DelegatedRequest{operation: operation}
	responses := operation != ChatCompletions
	strictErrors, err := kjson.UnmarshalStrict(body, &input, kjson.DisallowDuplicateFields)
	if err != nil || len(strictErrors) != 0 || input.Model == "" {
		return nil, errors.New("provide a valid inference request with a model and no duplicate fields")
	}
	// Responses default to store:true; compaction returns its result unstored.
	defaultStore := input.Store == nil && operation == Responses
	storedResponse := responses && (defaultStore || input.Background || input.PreviousResponseID != "")
	conversation := len(input.Conversation) != 0 && string(input.Conversation) != "null"
	if input.Store != nil && *input.Store || storedResponse || responses && conversation {
		return nil, errors.New("use store:false and explicit conversation input; stored and background responses are unavailable")
	}
	// A model grant never authorizes the owner's stored data or hosted tools.
	storedPrompt := len(input.Prompt) != 0 && string(input.Prompt) != "null"
	hostedSearch := !responses && len(input.WebSearchOptions) != 0 && string(input.WebSearchOptions) != "null"
	if storedPrompt || hostedSearch {
		return nil, errors.New("use inline prompts and client-side function tools; provider account resources are unavailable")
	}
	items := input.Messages
	if responses {
		items = nil
		// Responses input has a documented string/array union.
		if len(input.Input) != 0 && input.Input[0] == '[' {
			strictErrors, err = kjson.UnmarshalStrict(input.Input, &items, kjson.DisallowDuplicateFields)
			if err != nil || len(strictErrors) != 0 {
				return nil, errors.New("invalid response input")
			}
		}
	}
	tools := slices.Clone(input.Tools)
	for _, item := range items {
		if !responses && len(item.Audio) != 0 && string(item.Audio) != "null" {
			return nil, errors.New("stored audio is unavailable; provide inline audio input")
		}
		// ItemReference permits omitting its type; explicit messages with IDs
		// carry type:"message" in the Responses input contract.
		implicitReference := responses && item.Type == "" && item.ID != ""
		if item.Type == "item_reference" || implicitReference {
			return nil, errors.New("stored input items are unavailable; provide explicit input")
		}
		var content []inferenceContentPart
		if len(item.Content) != 0 && item.Content[0] == '[' {
			strictErrors, err = kjson.UnmarshalStrict(item.Content, &content, kjson.DisallowDuplicateFields)
			if err != nil || len(strictErrors) != 0 {
				return nil, errors.New("invalid message content")
			}
		}
		if responses {
			switch item.Type {
			case "function_call_output", "custom_tool_call_output":
				// Function output is text or an array of text, images, and files.
				if len(item.Output) != 0 && item.Output[0] == '[' {
					var output []inferenceContentPart
					strictErrors, err = kjson.UnmarshalStrict(item.Output, &output, kjson.DisallowDuplicateFields)
					if err != nil || len(strictErrors) != 0 {
						return nil, errors.New("invalid function output")
					}
					content = append(content, output...)
				}
			case "tool_search_output":
				if item.Execution != "client" && item.Execution != "server" {
					return nil, errors.New("tool search output requires client or server execution")
				}
				input.nativeTools = true
				tools = append(tools, item.Tools...)
			case "computer_call_output":
				var screenshot inferenceContentPart
				strictErrors, err = kjson.UnmarshalStrict(item.Output, &screenshot, kjson.DisallowDuplicateFields)
				if err != nil || len(strictErrors) != 0 {
					return nil, errors.New("invalid computer output")
				}
				content = append(content, screenshot)
			}
		}
		for _, part := range content {
			if part.FileID != "" || part.File != nil && part.File.FileID != "" {
				return nil, errors.New("stored provider files are unavailable; provide inline content or a URL")
			}
		}
	}
	for len(tools) > 0 {
		tool := tools[len(tools)-1]
		tools = tools[:len(tools)-1]
		switch tool.Type {
		case "function":
			continue
		case "tool_search":
			valid := tool.Execution == "" || tool.Execution == "server" || tool.Execution == "client"
			if responses && valid {
				// Server search loads only the inline tools validated here.
				// It does not grant access to stored provider resources.
				input.nativeTools = true
				continue
			}
		case "custom", "namespace":
			if responses {
				input.nativeTools = true
				tools = append(tools, tool.Tools...)
				continue
			}
		}
		return nil, errors.New("use client-side tools; provider account resources are unavailable")
	}
	return &input, nil
}

type anthropicRequest struct {
	Model      string               `json:"model"`
	Stream     bool                 `json:"stream"`
	Container  json.RawMessage      `json:"container"`
	MCPServers json.RawMessage      `json:"mcp_servers"`
	Thread     json.RawMessage      `json:"thread"`
	Tools      []inferenceTool      `json:"tools"`
	Messages   []inferenceInputItem `json:"messages"`
	System     json.RawMessage      `json:"system"`
}

type anthropicToolDefinition struct {
	Type       string        `json:"type"`
	Definition inferenceTool `json:"definition"`
}

type anthropicContent struct {
	Tool    *anthropicToolDefinition `json:"tool"`
	Type    string                   `json:"type"`
	FileID  string                   `json:"file_id"`
	Source  *anthropicSource         `json:"source"`
	Content json.RawMessage          `json:"content"`
}

type anthropicSource struct {
	Type    string          `json:"type"`
	FileID  string          `json:"file_id"`
	Content json.RawMessage `json:"content"`
}

// ValidateDelegatedMessages admits inline Anthropic input and tools. A model
// grant never authorizes provider files, containers or hosted MCP.
func ValidateDelegatedMessages(body []byte, countTokens bool) (*DelegatedRequest, error) {
	var input anthropicRequest
	strictErrors, err := kjson.UnmarshalStrict(body, &input, kjson.DisallowDuplicateFields)
	if err != nil || len(strictErrors) != 0 || input.Model == "" {
		return nil, errors.New("provide a valid Messages request with a model and no duplicate fields")
	}
	container := len(input.Container) != 0 && string(input.Container) != "null"
	hostedMCP := len(input.MCPServers) != 0 && string(input.MCPServers) != "null"
	thread := len(input.Thread) != 0 && string(input.Thread) != "null"
	if container || hostedMCP || thread {
		return nil, errors.New("provider containers, stored threads and hosted MCP servers are unavailable")
	}
	contents := []json.RawMessage{input.System}
	for _, message := range input.Messages {
		contents = append(contents, message.Content)
	}
	for len(contents) > 0 {
		content := contents[len(contents)-1]
		contents = contents[:len(contents)-1]
		if len(content) == 0 || content[0] != '[' {
			continue
		}
		var parts []anthropicContent
		strictErrors, err = kjson.UnmarshalStrict(content, &parts, kjson.DisallowDuplicateFields)
		if err != nil || len(strictErrors) != 0 {
			return nil, errors.New("invalid Messages content")
		}
		for _, part := range parts {
			storedSource := part.Source != nil && (part.Source.Type == "file" || part.Source.FileID != "")
			if part.Type == "file" || part.Type == "container_upload" || part.FileID != "" || storedSource {
				return nil, errors.New("provider files are unavailable; provide inline content or a URL")
			}
			if part.Type == "tool_addition" {
				if part.Tool == nil || part.Tool.Type != "tool_definition" {
					return nil, errors.New("invalid inline tool definition")
				}
				input.Tools = append(input.Tools, part.Tool.Definition)
			}
			contents = append(contents, part.Content)
			if part.Source != nil {
				contents = append(contents, part.Source.Content)
			}
		}
	}
	for _, tool := range input.Tools {
		switch tool.Type {
		case "tool_search_tool_regex_20251119", "tool_search_tool_bm25_20251119":
			// Anthropic tool search only discovers definitions in this request.
			// Every deferred definition still goes through the same checks.
			continue
		}
		clientTool := tool.Type == "" || tool.Type == "custom"
		builtIn := strings.HasPrefix(tool.Type, "computer_") || strings.HasPrefix(tool.Type, "bash_") ||
			strings.HasPrefix(tool.Type, "text_editor_")
		if !clientTool && !builtIn {
			return nil, errors.New("use client-side tools; provider hosted tools are unavailable")
		}
	}
	operation := Messages
	if countTokens {
		operation = AnthropicTokenCount
	}
	return &DelegatedRequest{Model: input.Model, Stream: input.Stream, operation: operation}, nil
}
