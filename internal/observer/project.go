package observer

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	tracev1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

const (
	// attrDetailExpiresAt marks a projected span whose content stays on its
	// cluster until this Unix time.
	attrDetailExpiresAt  = "agentz.detail_expires_at"
	attrGuardrailRequest = "agentz.guardrail_request"

	// maxText bounds each indexed string. Longer errors are kept as detail.
	maxText = 2 << 10
	// maxCallID is the longest call ID that InsertAppOperation correlates.
	maxCallID = 512
	// maxResults bounds the encoded tool results that one operation repeats.
	maxResults = 64 << 10
)

// indexedAttributes are the ones that normalization reads. Everything else a
// span carries stays on its cluster.
var indexedAttributes = map[string]bool{
	"service.name":                  true,
	attrServiceNamespace:            true,
	attrK8sNamespaceName:            true,
	attrAgentZAgentName:             true,
	attrAgentZAgentUID:              true,
	attrAgentZTenantNamespace:       true,
	attrSessionID:                   true,
	attrSpanKind:                    true,
	attrMCPMethodName:               true,
	attrMCPSessionID:                true,
	attrMCPConnectionName:           true,
	attrMCPDefaultTarget:            true,
	attrMCPToolName:                 true,
	"mcp.error.code":                true,
	"mcp.error.message":             true,
	attrLLMModelName:                true,
	attrLLMTokenPrompt:              true,
	attrLLMTokenCompletion:          true,
	attrLLMTokenCacheRead:           true,
	attrLLMTokenCacheWrite:          true,
	attrLLMCostTotal:                true,
	attrLLMFinishReason:             true,
	attrGenAIToolName:               true,
	attrGenAIRequestModel:           true,
	attrGenAIResponseModel:          true,
	attrGenAIInputTokens:            true,
	attrGenAIOutputTokens:           true,
	attrGenAICacheRead:              true,
	attrGenAICacheWrite:             true,
	"gen_ai.usage.reasoning_tokens": true,
	"gen_ai.operation.name":         true,
	"gen_ai.tool.call.id":           true,
	"agw.ai.usage.cost.total":       true,
	"http.response.status_code":     true,
	attrToolName:                    true,
	attrErrorType:                   true,
	attrErrorMessage:                true,
	attrError:                       true,
	"agentz.organization_id":        true,
	"agentz.workspace_id":           true,
	"agentz.client_id":              true,
	"agentz.app_name":               true,
	"agentz.grant_id":               true,
	"agentz.api_key_id":             true,
	"agentz.user_id":                true,
	"agentz.resource_kind":          true,
	"agentz.resource_namespace":     true,
	"agentz.resource_name":          true,
	"agentz.resource_uid":           true,
	"agentz.target_id":              true,
	"agentz.agent_kind":             true,
	"agentz.turn_id":                true,
	"agentz.sandbox_name":           true,
	"agentz.guardrail_revision":     true,
}

// eachSpan normalizes one span at a time, so that a span can be stored and
// reported as a unit. It returns how many the listener's contract rejects.
func eachSpan(req *tracev1.ExportTraceServiceRequest, app bool, visit func(*resourcepb.Resource, *tracepb.Span, []event)) int {
	rejected := 0
	for _, resource := range req.GetResourceSpans() {
		for _, scope := range resource.GetScopeSpans() {
			for _, span := range scope.GetSpans() {
				events, invalid := traceEventsFromOTLPRequest(&tracev1.ExportTraceServiceRequest{
					ResourceSpans: []*tracepb.ResourceSpans{{
						Resource:   resource.GetResource(),
						ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span}}},
					}},
				}, app)
				rejected += invalid
				// An unsupported operation can still carry guardrail evidence.
				if len(events) > 0 {
					visit(resource.GetResource(), span, events)
				}
			}
		}
	}
	return rejected
}

// projectSpan returns the part of a span that the control plane indexes.
// Normalizing it yields the same records, without their content.
func projectSpan(resource *resourcepb.Resource, span *tracepb.Span, events []event, extra ...*commonpb.KeyValue) *tracepb.ResourceSpans {
	attrs := append(indexed(span.GetAttributes()), extra...)
	for _, ev := range events {
		switch {
		case ev.app != nil:
			attrs = appendJSON(attrs, attrLLMOutputMessages, outputSkeleton(ev.app.OutputMessages))
			attrs = appendJSON(attrs, attrLLMInputMessages, inputSkeleton(ev.app.InputMessages))
			if gjson.GetBytes(ev.app.ToolResult, "isError").Bool() {
				attrs = appendJSON(attrs, attrOutputValue, mcpToolResult{IsError: true})
			}
			if hasPayloadValue(ev.app.ToolError) {
				attrs = appendJSON(attrs, attrToolError, true)
			}
		case ev.trace != nil && ev.trace.mcpToolCall != nil && ev.trace.mcpToolCall.Failed:
			attrs = appendJSON(attrs, attrToolError, true)
		case ev.guardrail != nil && len(ev.guardrail.request) > 0:
			attrs = setAttribute(attrs, attrGuardrailRequest, "{}")
		}
	}
	for _, attr := range span.GetAttributes() {
		if attr.GetKey() != attrGuardrailEvaluations {
			continue
		}
		// The generated type drops inspected content and unknown provider fields.
		var evaluations []gatewayapi.GuardrailRuntimeEvaluation
		raw := []byte(attr.GetValue().GetStringValue())
		if json.Unmarshal(raw, &evaluations) == nil && len(evaluations) > 0 {
			attrs = appendJSON(attrs, attrGuardrailEvaluations, evaluations)
		}
	}
	return &tracepb.ResourceSpans{
		Resource: &resourcepb.Resource{Attributes: indexed(resource.GetAttributes())},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Spans: []*tracepb.Span{{
				TraceId:           span.GetTraceId(),
				SpanId:            span.GetSpanId(),
				ParentSpanId:      span.GetParentSpanId(),
				Name:              shorten(span.GetName()),
				Kind:              span.GetKind(),
				StartTimeUnixNano: span.GetStartTimeUnixNano(),
				EndTimeUnixNano:   span.GetEndTimeUnixNano(),
				Status: &tracepb.Status{
					Code:    span.GetStatus().GetCode(),
					Message: shorten(span.GetStatus().GetMessage()),
				},
				Attributes: attrs,
			}},
		}},
	}
}

func indexed(attrs []*commonpb.KeyValue) []*commonpb.KeyValue {
	out := make([]*commonpb.KeyValue, 0, len(attrs))
	for _, attr := range attrs {
		if !indexedAttributes[attr.GetKey()] {
			continue
		}
		if text, ok := attr.GetValue().GetValue().(*commonpb.AnyValue_StringValue); ok {
			out = setAttribute(out, attr.Key, shorten(text.StringValue))
			continue
		}
		out = append(out, attr)
	}
	return out
}

func shorten(text string) string {
	if len(text) <= maxText {
		return text
	}
	return strings.ToValidUTF8(text[:maxText], "") + "..."
}

func setAttribute(attrs []*commonpb.KeyValue, key, value string) []*commonpb.KeyValue {
	return append(attrs, &commonpb.KeyValue{
		Key:   key,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: value}},
	})
}

func appendJSON(attrs []*commonpb.KeyValue, key string, value any) []*commonpb.KeyValue {
	encoded := marshalJSON(value)
	if !hasPayloadValue(encoded) {
		return attrs
	}
	return setAttribute(attrs, key, string(encoded))
}

type toolCall struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// outputSkeleton keeps the identity of each tool call a model made.
func outputSkeleton(output []byte) any {
	var calls []toolCall
	for _, call := range gjson.GetBytes(output, "tool_calls").Array() {
		id, name := call.Get("id").String(), call.Get("name").String()
		if id != "" && len(id) <= maxCallID && name != "" {
			calls = append(calls, toolCall{ID: id, Name: shorten(name)})
		}
	}
	if len(calls) == 0 {
		return nil
	}
	return map[string]any{"tool_calls": calls}
}

// toolResults visits each tool result in a request, in the order and with the
// positions InsertAppOperation gives them.
func toolResults(input []byte, visit func(protocol string, ordinal int64, block gjson.Result)) {
	var messages, responses, chat int64
	for _, message := range gjson.GetBytes(input, "messages").Array() {
		switch message.Get("role").String() {
		case "tool":
			chat++
			visit("chat", chat, message)
		case "user":
			for _, block := range message.Get("content").Array() {
				if block.Get("type").String() == "tool_result" {
					messages++
					visit("messages", messages, block)
				}
			}
		}
	}
	for _, item := range gjson.GetBytes(input, "input").Array() {
		switch item.Get("type").String() {
		case "function_call_output", "custom_tool_call_output":
			responses++
			visit("responses", responses, item)
		}
	}
}

// skeletonBlock is a tool result without its value.
type skeletonBlock map[string]any

type skeletonResult struct {
	size int
	fill func()
}

// inputSkeleton keeps the identity and position of each tool result a request
// carries. Clients repeat their history, so the oldest results of a very long
// one become placeholders. Earlier requests have already reported them.
func inputSkeleton(input []byte) any {
	// A block without its value is counted but not correlated.
	var content, items, messages []skeletonBlock
	var results []skeletonResult
	toolResults(input, func(protocol string, _ int64, value gjson.Result) {
		var shell skeletonBlock
		var idKey, valueKey string
		switch protocol {
		case "messages":
			shell, idKey, valueKey = skeletonBlock{"type": "tool_result"}, "tool_use_id", "content"
			content = append(content, shell)
		case "responses":
			shell, idKey, valueKey = skeletonBlock{"type": "function_call_output"}, "call_id", "output"
			items = append(items, shell)
		case "chat":
			shell, idKey, valueKey = skeletonBlock{"role": "tool"}, "tool_call_id", "content"
			messages = append(messages, shell)
		}
		id := value.Get(idKey).String()
		if id == "" || len(id) > maxCallID || !value.Get(valueKey).Exists() {
			return
		}
		failed := value.Get("is_error").Type == gjson.True
		results = append(results, skeletonResult{
			size: len(id) + 64,
			fill: func() {
				shell[idKey], shell[valueKey] = id, nil
				if failed {
					shell["is_error"] = true
				}
			},
		})
	})
	budget := maxResults
	for _, kept := range slices.Backward(results) {
		if budget -= kept.size; budget < 0 {
			break
		}
		kept.fill()
	}
	if len(content)+len(items)+len(messages) == 0 {
		return nil
	}
	if len(content) > 0 {
		messages = append(messages, skeletonBlock{"role": "user", "content": content})
	}
	return map[string]any{"messages": messages, "input": items}
}
