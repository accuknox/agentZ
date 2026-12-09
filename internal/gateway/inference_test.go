package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// TestInferenceProviderContractErrorNamesField proves a contract violation
// inside the kind-discriminated provider names its field, not the provider.
func TestInferenceProviderContractErrorNamesField(t *testing.T) {
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	formats := strings.Repeat(`{"type":"Completions"},`, 7)
	body := `{"provider":{"kind":"OpenAICompatible","catalog_provider":"custom","display_name":"Custom",` +
		`"models":[{"id":"m","display_name":"M","capabilities":{"attachment":false,"reasoning":false,"temperature":true,"tool_call":true},` +
		`"modalities":{"input":["text"],"output":["text"]},"limits":{"context":1,"output":1}}],` +
		`"openai_compatible":{"base_url":"https://llm.example","auth_mode":"None","formats":[` + strings.TrimSuffix(formats, ",") + `]},` +
		`"credentials":{}}}`
	request := httptest.NewRequest(http.MethodPost, "/api/inference/provider", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	(&Service{openAPI: spec}).routes().ServeHTTP(response, request)
	var got gatewayapi.Error
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || got.Errors == nil || len(*got.Errors) != 1 {
		t.Fatalf("HTTP %d: %s", response.Code, response.Body)
	}
	field := (*got.Errors)[0]
	if field.Field != "provider.openai_compatible.formats" || field.Message != "maximum number of items is 6" {
		t.Fatalf("contract error = %+v", field)
	}
}
