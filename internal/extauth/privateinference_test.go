package extauth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/inference"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type modelRequest struct{ Model string }

func TestPrivateModelRequest(t *testing.T) {
	const marker = "synthetic-model-request-marker"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.Header.Get("authorization") != "Bearer "+marker {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var input modelRequest
		if json.NewDecoder(r.Body).Decode(&input) != nil || input.Model != "chosen" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer upstream.Close()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "lab")
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   ns,
			Labels: map[string]string{api.WorkspaceNameLabel: ns},
		},
	}
	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "private"},
		Spec: api.InferenceProviderSpec{
			Kind:               api.InferenceProviderKindOpenAICompatible,
			DisplayName:        "Lab",
			CatalogProvider:    "custom",
			CredentialRevision: "bound",
			OpenAICompatible: &api.CompatibleProviderConfig{
				BaseURL:              "http://model.lab.svc.cluster.local:8080",
				AllowPrivateEndpoint: true,
				AuthMode:             api.CompatibleProviderAuthModeAPIKey,
				AuthHeader:           "authorization",
				AuthPrefix:           "Bearer ",
			},
			Models: []api.InferenceModel{{ID: "chosen"}},
		},
	}
	sandbox := &api.Sandbox{ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: ns}}
	sandbox.Spec.Inference.Models = []api.InferenceModelRef{{Scope: api.ResourceScopeWorkspace, Provider: provider.Name, Model: "chosen"}}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespace, provider, sandbox).Build()
	service := Service{kube: kube}
	if err := service.authorizeInferenceTarget(t.Context(), ns, ns, sandbox.Name, "denied", ""); err == nil {
		t.Fatal("unselected provider authorized")
	}
	if err := service.authorizeInferenceTarget(t.Context(), ns, ns, sandbox.Name, provider.Name, ""); err != nil {
		t.Fatal(err)
	}
	target, err := inference.RenderProviderTarget(provider, "chosen")
	if err != nil {
		t.Fatal(err)
	}
	resources, err := inference.RenderRuntime(provider, "store", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	native, err := json.Marshal(sandbox)
	if err != nil || bytes.Contains(native, []byte(marker)) {
		t.Fatal("credential in native sandbox")
	}
	body := `{"model":"chosen","messages":[{"role":"user","content":"hello"}]}`
	if strings.Contains(body, marker) {
		t.Fatal("credential in native request")
	}
	// Exercise the rendered ExternalSecret and backend auth contract against a
	// local HTTP peer. The AgentGateway and ESO controllers are outside this test.
	local, err := inference.CredentialsForCreate(provider.Spec, inference.CredentialValues{APIKey: marker})
	if err != nil {
		t.Fatal(err)
	}
	auth := target.Policies.Auth
	if auth == nil || auth.SecretRef == nil || string(auth.SecretRef.Name) != resources.ExternalSecret.Spec.Target.Name || target.LLM.Host != "model.lab.svc.cluster.local" {
		t.Fatal("incorrect backend binding")
	}
	field := resources.ExternalSecret.Spec.Data[0].RemoteRef
	if field.Key != inference.CredentialPath(ns, provider.Name, provider.Spec.Kind, "bound") {
		t.Fatal("wrong credential revision")
	}
	req, err := http.NewRequestWithContext(t.Context(), "POST", upstream.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	header := auth.Location.Header
	req.Header.Set(string(header.Name), *header.Prefix+local[field.Property].(string))
	resp, err := upstream.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	response, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || !bytes.Contains(response, []byte(`"ok"`)) || bytes.Contains(response, []byte(marker)) {
		t.Fatalf("unexpected model response: status %d, err %v", resp.StatusCode, err)
	}
}
