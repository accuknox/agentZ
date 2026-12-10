package inference

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type importedModel struct {
	endpoints []agentzv1alpha1.InferenceModelEndpoint
	output    int32
}

func TestCatalogImportsModelEndpoints(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"openai":{"npm":"@ai-sdk/openai","models":{
			"gpt":{"id":"gpt","name":"GPT","modalities":{"input":["text"],"output":["text"]},"limit":{"context":400000,"output":128000}},
			"typed-chat":{"id":"typed-chat","type":"chat","name":"Typed chat","modalities":{"input":["text"],"output":["text"]},"limit":{"context":1000,"output":100}},
			"no-output":{"id":"no-output","name":"No output","modalities":{"input":["text"],"output":["text"]},"limit":{"context":1000}},
			"embed":{"id":"embed","type":"embedding","name":"Embed","modalities":{"input":["text"],"output":["text"]},"limit":{"context":8191,"output":1536}},
			"rerank":{"id":"rerank","type":"reranking","name":"Rerank","modalities":{"input":["text"]},"limit":{"context":4096,"output":0}},
			"image":{"id":"image","type":"image","name":"Image","modalities":{"input":["text"],"output":["image"]},"limit":{"context":1000,"output":0}},
			"video":{"id":"video","type":"video","name":"Video","modalities":{"input":["text"],"output":["video"]},"limit":{"context":1000,"output":100}}
		}}}`))
	}))
	defer server.Close()
	catalog := NewCatalog(server.Client())
	catalog.url = server.URL

	models, provenance, err := catalog.Suggestions(t.Context(), "openai", agentzv1alpha1.InferenceProviderKindOpenAI)
	if err != nil || provenance != CatalogProvenanceLive {
		t.Fatalf("Suggestions() provenance = %q, error = %v", provenance, err)
	}
	got := map[string]importedModel{}
	for _, model := range models {
		got[model.ID] = importedModel{endpoints: model.Endpoints, output: model.Limits.Output}
	}
	want := map[string]importedModel{
		"gpt":        {output: 128000},
		"typed-chat": {output: 100},
		"embed":      {endpoints: []agentzv1alpha1.InferenceModelEndpoint{"/embeddings"}},
		"rerank":     {endpoints: []agentzv1alpha1.InferenceModelEndpoint{"/rerank"}},
		"image": {
			endpoints: []agentzv1alpha1.InferenceModelEndpoint{"/images/generations", "/images/edits"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Suggestions() = %+v, want %+v", got, want)
	}
	for _, model := range models {
		issues := ValidateProvider(agentzv1alpha1.InferenceProviderSpec{
			DisplayName:     "Provider",
			Kind:            agentzv1alpha1.InferenceProviderKindOpenAI,
			CatalogProvider: "openai",
			OpenAI:          &agentzv1alpha1.OpenAIProviderConfig{},
			Models:          []agentzv1alpha1.InferenceModel{model},
		})
		if len(issues) > 0 {
			t.Errorf("imported %s is invalid: %v", model.ID, issues)
		}
	}
}
