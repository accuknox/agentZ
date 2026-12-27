package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type agentModelCatalogTest struct {
	name      string
	model     agentzv1alpha1.InferenceModelRef
	providers []string
}

func TestAgentModelCatalog(t *testing.T) {
	s := sandboxTestService(t, nil)
	org := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, testOrganizationID)
	var inherited agentzv1alpha1.InferenceProvider
	key := client.ObjectKey{Namespace: org, Name: "provider"}
	err := s.kube.client.Get(t.Context(), key, &inherited)
	if err != nil {
		t.Fatal(err)
	}
	inherited.Spec.CatalogProvider = "openai"
	if err := s.kube.client.Update(t.Context(), &inherited); err != nil {
		t.Fatal(err)
	}
	local := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "provider", Namespace: testWorkspaceNS},
		Spec:       agentzv1alpha1.InferenceProviderSpec{CatalogProvider: "anthropic"},
	}
	if err := s.kube.client.Create(t.Context(), local); err != nil {
		t.Fatal(err)
	}
	pool := &agentzv1alpha1.InferencePool{
		ObjectMeta: metav1.ObjectMeta{Name: "mixed", Namespace: testWorkspaceNS},
		Spec: agentzv1alpha1.InferencePoolSpec{
			Members: []agentzv1alpha1.InferencePoolMember{
				{
					Scope:    agentzv1alpha1.ResourceScopeOrganisation,
					Provider: "provider",
					Model:    "first",
				},
				{
					Scope:    agentzv1alpha1.ResourceScopeWorkspace,
					Provider: "provider",
					Model:    "second",
				},
				{
					Scope:    agentzv1alpha1.ResourceScopeOrganisation,
					Provider: "provider",
					Model:    "third",
				},
			},
		},
	}
	if err := s.kube.client.Create(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	inheritedPool := &agentzv1alpha1.InferencePool{
		ObjectMeta: metav1.ObjectMeta{Name: "inherited", Namespace: org},
		Spec: agentzv1alpha1.InferencePoolSpec{
			Members: []agentzv1alpha1.InferencePoolMember{
				{
					Scope:    agentzv1alpha1.ResourceScopeOrganisation,
					Provider: "provider",
					Model:    "first",
				},
			},
		},
	}
	if err := s.kube.client.Create(t.Context(), inheritedPool); err != nil {
		t.Fatal(err)
	}
	tests := []agentModelCatalogTest{
		{
			name: "inherited provider",
			model: agentzv1alpha1.InferenceModelRef{
				Scope:    agentzv1alpha1.ResourceScopeOrganisation,
				Provider: "provider",
				Model:    "model",
			},
			providers: []string{"openai"},
		},
		{
			name: "pool members retain scope and deduplicate brands",
			model: agentzv1alpha1.InferenceModelRef{
				Scope:    agentzv1alpha1.ResourceScopeWorkspace,
				Provider: agentzv1alpha1.InferencePoolProvider,
				Model:    "mixed",
			},
			providers: []string{"openai", "anthropic"},
		},
		{
			name: "inherited pool",
			model: agentzv1alpha1.InferenceModelRef{
				Scope:    agentzv1alpha1.ResourceScopeOrganisation,
				Provider: agentzv1alpha1.InferencePoolProvider,
				Model:    "inherited",
			},
			providers: []string{"openai"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sandbox := &agentzv1alpha1.Sandbox{
				ObjectMeta: metav1.ObjectMeta{Namespace: testWorkspaceNS},
				Spec: agentzv1alpha1.SandboxSpec{
					Inference: agentzv1alpha1.SandboxInference{
						Models: []agentzv1alpha1.InferenceModelRef{tt.model},
					},
				},
			}
			got, err := runtime.AgentModelCatalog(t.Context(), s.kube.client, sandbox)
			if err != nil {
				t.Fatal(err)
			}
			want := []gatewayapi.AgentModelCatalogEntry{{
				ProviderId: tt.model.Provider,
				ModelId:    tt.model.Model,
				Providers:  tt.providers,
			}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("catalog = %#v, want %#v", got, want)
			}
		})
	}
	t.Run("unselected organization provider", func(t *testing.T) {
		var workspace agentzv1alpha1.Workspace
		key := client.ObjectKey{Name: testWorkspaceNS}
		err := s.kube.client.Get(t.Context(), key, &workspace)
		if err != nil {
			t.Fatal(err)
		}
		workspace.Spec.SelectedOrganizationResources.InferenceProviders = nil
		if err := s.kube.client.Update(t.Context(), &workspace); err != nil {
			t.Fatal(err)
		}
		sandbox := &agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Namespace: testWorkspaceNS},
			Spec: agentzv1alpha1.SandboxSpec{
				Inference: agentzv1alpha1.SandboxInference{
					Models: []agentzv1alpha1.InferenceModelRef{{
						Scope:    agentzv1alpha1.ResourceScopeOrganisation,
						Provider: "provider",
						Model:    "model",
					}},
				},
			},
		}
		if _, err := runtime.AgentModelCatalog(t.Context(), s.kube.client, sandbox); err == nil {
			t.Fatal("catalog exposed an organization provider not selected by the workspace")
		}
	})
}

func TestCreateAgentQuotaDenial(t *testing.T) {
	t.Parallel()
	const reason = "The organisation's free tier allows 2 Agents"
	denied := apierrors.NewForbidden(agentzv1alpha1.Resource("agents"), "third", errors.New(reason))
	denied.ErrStatus.Details.Causes = []metav1.StatusCause{{Type: agentzv1alpha1.AgentQuotaExceededCause, Message: reason}}
	denied.ErrStatus.Message = `admission webhook "vagent-v1alpha1.kb.io" denied the request: ` + denied.ErrStatus.Message

	rec := httptest.NewRecorder()
	apiutil.WriteError(rec, httptest.NewRequest(http.MethodPost, "/", nil), mapKubeHTTPError("create agent", denied))
	var body gatewayapi.Error
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusConflict || body.Code != "quota_exceeded" || body.Message != reason {
		t.Fatalf("response = %d %+v, want 409 quota_exceeded %q", rec.Code, body, reason)
	}

	other := apierrors.NewForbidden(agentzv1alpha1.Resource("agents"), "third", errors.New("namespace is terminating"))
	if got := mapKubeHTTPError("create agent", other); got.Code == "quota_exceeded" {
		t.Fatalf("a Forbidden without %s mapped to quota_exceeded", agentzv1alpha1.AgentQuotaExceededCause)
	}
}

func TestAgentMutationDenialIsRecorded(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"agent.modify", "agent.delete"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			queries := &sandboxQueries{}
			svc := sandboxTestService(t, queries)
			rec := httptest.NewRecorder()
			switch action {
			case "agent.modify":
				body := strings.NewReader(`{"browser":{"enabled":true}}`)
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/agent/agent", body)
				req.Header.Set("X-AgentZ-Workspace-ID", testWorkspaceID)
				sandboxTestRouter(svc).ServeHTTP(rec, req)
			case "agent.delete":
				req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/agent/agent?created_at=2026-01-01T00:00:00Z", nil)
				req.Header.Set("X-AgentZ-Workspace-ID", testWorkspaceID)
				gatewayapi.HandlerWithOptions(svc, gatewayapi.ChiServerOptions{
					Middlewares: []gatewayapi.MiddlewareFunc{sandboxTestAuth, requireAgentBoundAccess(svc)},
				}).ServeHTTP(rec, req)
			}

			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body)
			}
			if len(queries.events) != 1 {
				t.Fatalf("events = %+v, want one denial", queries.events)
			}
			got := queries.events[0]
			recorded := got.TargetType == gatewaydb.EventTrailTargetAgent && got.TargetID == "agent" &&
				got.Action == action && got.Result == gatewaydb.EventTrailResultDenied
			if !recorded || got.WorkspaceID.String != testWorkspaceID {
				t.Fatalf("event = %+v, want a denied %s of agent", got, action)
			}
		})
	}
}
