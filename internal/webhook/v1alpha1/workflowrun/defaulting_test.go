package workflowrun

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type freezeCase struct {
	name      string
	existing  []byte
	want      []string
	wantCalls int32
}

func TestDefaultFreezesSavedWorkflowOnCreate(t *testing.T) {
	t.Parallel()

	saved := gatewayapi.Workflow{
		WorkflowName: "triage",
		Nodes:        []gatewayapi.WorkflowNode{{Name: "collect"}, {Name: "report"}},
		Edges:        []gatewayapi.WorkflowEdge{},
	}
	var calls atomic.Int32
	defaulter := testDefaulter(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		tenant := r.Header.Get("X-AgentZ-Tenant-Namespace")
		if r.URL.Path != "/api/workflow/agent/triage" || tenant != "tenant" {
			http.Error(w, r.URL.Path+" "+tenant, http.StatusTeapot)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(saved)
	})
	frozen := []byte(`{"workflow_name":"triage","nodes":[{"name":"evaluated"}],"edges":[]}`)

	tests := []freezeCase{
		{
			name:      "create freezes saved graph",
			want:      []string{"collect", "report"},
			wantCalls: 1,
		},
		{
			name:     "create keeps evaluation snapshot",
			existing: frozen,
			want:     []string{"evaluated"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls.Store(0)
			run := &agentzv1alpha1.WorkflowRun{}
			run.Namespace = "tenant"
			run.Name = "run"
			run.Spec.AgentName = "agent"
			run.Spec.WorkflowName = "triage"
			run.Spec.Definition.Raw = tt.existing

			if err := defaulter.Default(requestContext(t, admissionv1.Create), run); err != nil {
				t.Fatalf("Default() error = %v", err)
			}

			if calls.Load() != tt.wantCalls {
				t.Fatalf("gateway calls = %d, want %d", calls.Load(), tt.wantCalls)
			}
			var got gatewayapi.Workflow
			if err := json.Unmarshal(run.Spec.Definition.Raw, &got); err != nil {
				t.Fatal(err)
			}
			names := make([]string, len(got.Nodes))
			for i, node := range got.Nodes {
				names[i] = node.Name
			}
			if !slices.Equal(names, tt.want) {
				t.Fatalf("frozen nodes = %v, want %v", names, tt.want)
			}
		})
	}
}

func TestDefaultRejectsRunWhenWorkflowCannotBeFrozen(t *testing.T) {
	t.Parallel()

	defaulter := testDefaulter(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not_found","message":"workflow not found"}`))
	})
	run := &agentzv1alpha1.WorkflowRun{}
	run.Namespace = "tenant"
	run.Spec.AgentName = "agent"
	run.Spec.WorkflowName = "missing"

	if err := defaulter.Default(requestContext(t, admissionv1.Create), run); err == nil {
		t.Fatal("Default() succeeded for a missing workflow")
	}
	if len(run.Spec.Definition.Raw) != 0 {
		t.Fatalf("Definition = %s, want none", run.Spec.Definition.Raw)
	}
}

func TestValidateCreateRequiresFrozenWorkflow(t *testing.T) {
	t.Parallel()

	run := &agentzv1alpha1.WorkflowRun{}
	if _, err := (&Validator{}).ValidateCreate(t.Context(), run); err == nil {
		t.Fatal("ValidateCreate() accepted a run without a frozen workflow")
	}
}

func testDefaulter(t *testing.T, handler http.HandlerFunc) *Defaulter {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := gatewayapi.NewClientWithResponses(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	return NewDefaulter(workflow.GatewayDefinitions{Client: client, TokenPath: tokenPath})
}

func requestContext(t *testing.T, operation admissionv1.Operation) context.Context {
	return admission.NewContextWithRequest(t.Context(), admission.Request{
		AdmissionRequest: admissionv1.AdmissionRequest{Operation: operation},
	})
}

type baselineCase struct {
	name       string
	definition string
	want       string
}

// TestDefaultDropsBaselineOfOtherWork starts a scheduled run without the
// previous observation once its prompt changed, so it reports afresh.
func TestDefaultDropsBaselineOfOtherWork(t *testing.T) {
	t.Parallel()

	defaulter := testDefaulter(t, func(http.ResponseWriter, *http.Request) {})
	old := []byte(`{"nodes":[{"name":"run","instructions":"List issues"}],"edges":[]}`)
	tests := []baselineCase{
		{
			name:       "same work",
			definition: `{"title":"Digest","nodes":[{"name":"run","instructions":"List issues"}],"edges":[]}`,
			want:       "issue #84268",
		},
		{
			name:       "new prompt",
			definition: `{"nodes":[{"name":"run","instructions":"List issues with labels"}],"edges":[]}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			run := &agentzv1alpha1.WorkflowRun{}
			run.Annotations = map[string]string{
				agentzv1alpha1.WorkflowRunAnnotationBaselineKey: workflow.WorkKey(old, nil),
			}
			run.Spec.Definition.Raw = []byte(tc.definition)
			run.Spec.Baseline = "issue #84268"
			if err := defaulter.Default(requestContext(t, admissionv1.Create), run); err != nil {
				t.Fatal(err)
			}
			if run.Spec.Baseline != tc.want {
				t.Fatalf("baseline = %q, want %q", run.Spec.Baseline, tc.want)
			}
		})
	}
}
