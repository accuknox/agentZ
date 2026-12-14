package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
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
	err = json.Unmarshal(response.Body.Bytes(), &got)
	if err != nil || got.Errors == nil || len(*got.Errors) != 1 {
		t.Fatalf("HTTP %d: %s", response.Code, response.Body)
	}
	if field := (*got.Errors)[0]; field.Field != "provider.openai_compatible.formats" {
		t.Fatalf("contract error = %+v", field)
	}
}

func TestInferenceAPIVersionsIgnoreStatus(t *testing.T) {
	meta := metav1.ObjectMeta{UID: "uid", Generation: 3, ResourceVersion: "12"}
	for _, rv := range []string{"12", "13"} {
		meta.ResourceVersion = rv
		provider, err := providerToAPI(&agentzv1alpha1.InferenceProvider{
			ObjectMeta: meta,
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Kind: agentzv1alpha1.InferenceProviderKindOpenAICodex,
			},
		}, 0, resourceAccess{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		pool := poolToAPI(&agentzv1alpha1.InferencePool{ObjectMeta: meta}, 0, resourceAccess{})
		if provider.ResourceVersion != "uid:3" || pool.ResourceVersion != "uid:3" {
			t.Fatalf("versions after resourceVersion %s: provider %q, pool %q", rv, provider.ResourceVersion, pool.ResourceVersion)
		}
	}
}

func TestUpdateInferenceSpecOnConflict(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	for _, specChanged := range []bool{false, true} {
		current := &agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "provider",
				Namespace:       testWorkspaceNS,
				UID:             "uid",
				Generation:      3,
				ResourceVersion: "12",
			},
		}
		live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(current).WithStatusSubresource(current).Build()
		latest := current.DeepCopy()
		var err error
		switch {
		case specChanged:
			latest.Generation++
			latest.Spec.DisplayName = "concurrent edit"
			err = live.Update(t.Context(), latest)
		default:
			latest.Status.State = agentzv1alpha1.InferenceProviderStateReady
			err = live.Status().Update(t.Context(), latest)
		}
		if err != nil {
			t.Fatal(err)
		}
		kube := &kubeClients{client: live, live: live}
		err = updateInferenceSpec(t.Context(), kube, current, "uid:3", func(provider *agentzv1alpha1.InferenceProvider) {
			provider.Spec.DisplayName = "edited"
		})
		switch {
		case specChanged:
			conflict := err != nil && mapKubeHTTPError("update provider", err).Status == http.StatusConflict
			if !conflict || current.Spec.DisplayName != "concurrent edit" {
				t.Fatalf("concurrent edit: name %q, err %v", current.Spec.DisplayName, err)
			}
		case err != nil || current.Spec.DisplayName != "edited" || current.Status.State != latest.Status.State:
			t.Fatalf("status update: name %q, state %q, err %v", current.Spec.DisplayName, current.Status.State, err)
		}
	}
}
