package workflowrun

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	admissionv1 "k8s.io/api/admission/v1"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestDefaultPinsPublishedRevision permits only evaluations to select a prior revision.
func TestDefaultPinsPublishedRevision(t *testing.T) {
	t.Parallel()
	defaulter := testDefaulter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workflow/agent/triage" || r.Header.Get("X-AgentZ-Tenant-Namespace") != "tenant" {
			t.Error("wrong workflow scope")
		}
		id := r.Header.Get(workflow.RevisionHeader)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(gatewayapi.Workflow{Nodes: []gatewayapi.WorkflowNode{{Name: id}}})
	})
	for _, evaluation := range []bool{false, true} {
		run := &agentzv1alpha1.WorkflowRun{}
		run.Namespace = "tenant"
		run.Spec.AgentName = "agent"
		run.Spec.WorkflowName = "triage"
		run.Spec.Revision = "earlier"
		want := "current"
		if evaluation {
			run.Labels = map[string]string{agentzv1alpha1.WorkflowRunLabelEvaluation: "eval"}
			want = "earlier"
		}
		if err := defaulter.Default(requestContext(t, admissionv1.Create), run); err != nil {
			t.Fatal(err)
		}
		if run.Spec.Revision != want || run.Spec.WorkflowUID != "workflow" || !slices.Equal(run.Spec.NodeNames, []string{want}) {
			t.Fatalf("wrong snapshot: %+v", run.Spec)
		}
	}
}

// TestDefaultRejectsUnavailableRevision covers both storage outages and stale owners.
func TestDefaultRejectsUnavailableRevision(t *testing.T) {
	t.Parallel()
	defaulter := testDefaulter(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	run := &agentzv1alpha1.WorkflowRun{}
	run.Namespace = "tenant"
	run.Spec.AgentName = "agent"
	run.Spec.WorkflowName = "triage"
	ctx := requestContext(t, admissionv1.Create)
	if err := defaulter.Default(ctx, run); !apierrors.IsInternalError(err) {
		t.Fatalf("unavailable revision: %v", err)
	}
	run.Spec.WorkflowUID = "previous"
	if err := defaulter.Default(ctx, run); !apierrors.IsInvalid(err) {
		t.Fatalf("stale workflow UID: %v", err)
	}
	if run.Spec.Revision != "" {
		t.Fatal("pinned an unavailable revision")
	}
}

// TestValidateCreateRequiresPinnedWorkflow rejects a run that bypassed defaulting.
func TestValidateCreateRequiresPinnedWorkflow(t *testing.T) {
	t.Parallel()

	run := &agentzv1alpha1.WorkflowRun{}
	if _, err := (&Validator{}).ValidateCreate(t.Context(), run); err == nil {
		t.Fatal("ValidateCreate() accepted a run without a pinned workflow")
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
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	current := &agentzv1alpha1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tenant", Name: "agent.triage", UID: "workflow"},
		Spec: agentzv1alpha1.WorkflowSpec{
			AgentName:    "agent",
			WorkflowName: "triage",
			Revision:     "current",
		},
	}
	return NewDefaulter(workflow.Definitions{
		Reader: fake.NewClientBuilder().WithScheme(scheme).WithObjects(current).Build(),
		Read:   workflow.GatewayReader(client, tokenPath),
	})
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

	old := &gatewayapi.Workflow{
		Nodes: []gatewayapi.WorkflowNode{{Name: "run", Instructions: "List issues"}},
		Edges: []gatewayapi.WorkflowEdge{},
	}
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
			run.Namespace = "tenant"
			run.Spec.AgentName = "agent"
			run.Spec.WorkflowName = "triage"
			run.Spec.ScheduleRef = &corev1.LocalObjectReference{Name: "daily"}
			defaulter := testDefaulter(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.definition))
			})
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
