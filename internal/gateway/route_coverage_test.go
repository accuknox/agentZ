package gateway

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
)

type routeListener struct {
	router    http.Handler
	anyMethod []string
}

// The inference catalog and traces have both manual and generated registrations.
func TestGatewayRouteCoverage(t *testing.T) {
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{openAPI: spec}
	s.cfg.DelegationNamespace = "delegation"
	s.cfg.CopilotStudioAudience = "studio"

	published, err := openapi3.NewLoader().LoadFromFile("../../openapi/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	operations := map[string]string{}
	for path, item := range published.Paths.Map() {
		for method, op := range item.Operations() {
			operations[method+" "+path] = op.OperationID
		}
	}
	check := func(route, id string) {
		if operations[route] != id {
			t.Errorf("%s serves %q, published as %q", route, id, operations[route])
		}
		delete(operations, route)
	}
	expected := map[string]int{}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			// The embedded management spec uses the exported Go method name.
			id := op.OperationID
			check(method+" "+path, strings.ToLower(id[:1])+id[1:])
			expected[method+" "+path]++
		}
	}
	for _, route := range opencodeRoutes {
		check(route.Method+" "+route.Path, route.ID)
	}
	for route, id := range operations {
		t.Errorf("%s (%s) is published but has no handler", route, id)
	}
	inferenceRoutes := []string{
		"GET /api/inference/v1/models", "GET /api/inference/v1/catalog", "POST /api/inference/v1/traces",
		"OPTIONS /api/inference/v1/models", "OPTIONS /api/inference/v1/catalog",
		"POST /api/inference/v1/*", "OPTIONS /api/inference/v1/*",
		"POST /api/inference/v2/rerank", "OPTIONS /api/inference/v2/rerank",
		"GET /api/downloads", "POST /internal/step-artifacts", "POST /internal/guardrails/completion",
		"POST /api/copilot-studio/webhooks/{integrationId}/validate",
		"POST /api/copilot-studio/webhooks/{integrationId}/analyze-tool-execution",
	}
	for _, route := range inferenceRoutes {
		expected[route]++
	}
	suffixes := []string{
		"chat/completions", "responses", "messages", "messages/count_tokens", "embeddings",
		"rerank", "decisions", "systemone", "realtime", "fim/completions", "completions",
		"responses/compact", "images/generations", "images/edits", "images/variations",
		"ocr", "audio/transcriptions", "audio/translations", "audio/speech",
	}
	for _, suffix := range suffixes {
		method := "POST"
		if suffix == "realtime" {
			method = "GET"
		}
		expected[method+" /api/inference/v1/"+suffix]++
		expected["OPTIONS /api/inference/v1/"+suffix]++
	}
	models := []inference.Operation{
		":generateContent", ":streamGenerateContent", ":countTokens", ":rawPredict", ":streamRawPredict",
		"/invoke", "/invoke-with-response-stream", "/converse", "/converse-stream",
	}
	if !slices.Equal(inference.ModelPathOperations, models) {
		t.Errorf("review model routes: %v", inference.ModelPathOperations)
	}
	listeners := []routeListener{
		{s.routes(), []string{"/api/opencode/{agentName}", "/api/opencode/{agentName}/*", "/api/mcp"}},
		{s.openCodeRoutes(), []string{"/*"}},
	}
	for _, listener := range listeners {
		for _, path := range listener.anyMethod {
			for _, method := range strings.Fields("CONNECT DELETE GET HEAD OPTIONS PATCH POST PUT QUERY TRACE") {
				expected[method+" "+path]++
			}
		}
		err := chi.Walk(listener.router.(chi.Routes), func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			expected[method+" "+path]--
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for route, n := range expected {
		if n != 0 {
			t.Errorf("unclassified or missing route %s (delta %d)", route, n)
		}
	}
}
