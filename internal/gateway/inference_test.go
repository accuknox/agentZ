package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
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
	request.Header.Set("Idempotency-Key", uuid.NewString())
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
		if provider.ResourceVersion != configuration.Revision(&meta) || pool.ResourceVersion != configuration.Revision(&meta) {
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
		err = configuration.Decide(t.Context(), configuration.Target{Reader: live, Writer: live}, current, &pb.ConfigurationChange{
			Name:        "provider",
			Uid:         "uid",
			OperationId: "op",
			Generation:  3,
			Digest:      "intent",
		}, func() error { current.Spec.DisplayName = "edited"; return nil })
		switch {
		case specChanged:
			conflict := status.Code(err) == codes.Aborted
			if !conflict || current.Spec.DisplayName != "concurrent edit" {
				t.Fatalf("concurrent edit: name %q, err %v", current.Spec.DisplayName, err)
			}
		case err != nil || current.Spec.DisplayName != "edited" || current.Status.State != latest.Status.State:
			t.Fatalf("status update: name %q, state %q, err %v", current.Spec.DisplayName, current.Status.State, err)
		}
	}
}

type poolIndexer struct{ builder *fake.ClientBuilder }

// IndexField registers the production pool indexes on the fake client.
func (i poolIndexer) IndexField(_ context.Context, obj ctrlclient.Object, field string, extract ctrlclient.IndexerFunc) error {
	i.builder.WithIndex(obj, field, extract)
	return nil
}

// TestProviderUsageKeepsScope proves a Workspace provider is not charged with
// references to the same-named Organisation provider.
func TestProviderUsageKeepsScope(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ref := func(scope agentzv1alpha1.ResourceScope, provider, model string) agentzv1alpha1.InferenceModelRef {
		return agentzv1alpha1.InferenceModelRef{Scope: scope, Provider: provider, Model: model}
	}
	pool := func(name string, scope agentzv1alpha1.ResourceScope) *agentzv1alpha1.InferencePool {
		return &agentzv1alpha1.InferencePool{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testWorkspaceNS},
			Spec: agentzv1alpha1.InferencePoolSpec{
				Members: []agentzv1alpha1.InferencePoolMember{
					{Scope: scope, Provider: "shared", Model: "m"},
				},
			},
		}
	}
	sandbox := func(name string, models ...agentzv1alpha1.InferenceModelRef) *agentzv1alpha1.Sandbox {
		return &agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testWorkspaceNS},
			Spec: agentzv1alpha1.SandboxSpec{
				Inference: agentzv1alpha1.SandboxInference{Models: models},
			},
		}
	}
	org := agentzv1alpha1.ResourceScopeOrganisation
	ws := agentzv1alpha1.ResourceScopeWorkspace
	workspacePool := ref(ws, agentzv1alpha1.InferencePoolProvider, "workspace-pool")
	builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: testWorkspaceNS},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Kind: agentzv1alpha1.InferenceProviderKindOpenAICodex,
				ResourceAudit: agentzv1alpha1.ResourceAudit{
					CreatedByUserID:      testUserID,
					LastModifiedByUserID: testUserID,
				},
			},
		},
		pool("org-pool", org),
		pool("workspace-pool", ws),
		sandbox("org-direct", ref(org, "shared", "m")),
		sandbox("org-pooled", ref(ws, agentzv1alpha1.InferencePoolProvider, "org-pool")),
		sandbox("workspace-direct", ref(ws, "shared", "m"), workspacePool),
		sandbox("workspace-pooled", workspacePool),
	)
	if err := inference.IndexPools(t.Context(), poolIndexer{builder}); err != nil {
		t.Fatal(err)
	}
	kube := builder.Build()
	svc := &Service{
		db:   database{queries: &sandboxQueries{}},
		kube: kubeClients{client: kube, cache: kube},
	}
	access := resourceAccess{
		userID:         testUserID,
		organizationID: testOrganizationID,
		namespace:      testWorkspaceNS,
		workspaceID:    testWorkspaceID,
	}

	_, usage, apiErr := svc.providerAndUsage(t.Context(), access, "shared")
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	wantPools := []string{"workspace-pool"}
	wantSandboxes := []string{"workspace-direct", "workspace-pooled"}
	if !slices.Equal(usage.pools, wantPools) || !slices.Equal(usage.sandboxes, wantSandboxes) {
		t.Fatalf("detail usage = %+v, want pools %v sandboxes %v", usage, wantPools, wantSandboxes)
	}
	items, err := svc.listInferenceProviderItems(t.Context(), nil, access)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].UsageCount != len(wantSandboxes) {
		t.Fatalf("list usage = %+v, want %d", items, len(wantSandboxes))
	}
}
