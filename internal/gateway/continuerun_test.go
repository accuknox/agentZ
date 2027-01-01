package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestHostedRunContinuesNamedRun continues a failed run once, however often it
// is asked to, and refuses a run it cannot continue.
func TestHostedRunContinuesNamedRun(t *testing.T) {
	t.Parallel()
	failed := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "triage-failed", Namespace: testWorkspaceNS},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			AgentName:    "helper",
			WorkflowName: "triage",
			WorkflowUID:  "workflow",
			Inputs:       apiextensionsv1.JSON{Raw: []byte(`{"what":"wf"}`)},
		},
		Status: agentzv1alpha1.WorkflowRunStatus{
			Phase:     agentzv1alpha1.WorkflowRunPhaseFailed,
			SessionID: "ses_run",
		},
	}
	agent := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: testWorkspaceNS},
	}
	g := newStepsGateway(t, helperUser, failed, agent, &agentzv1alpha1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "helper.triage",
			Namespace: testWorkspaceNS,
			UID:       "workflow",
		},
		Spec: agentzv1alpha1.WorkflowSpec{AgentName: "helper", WorkflowName: "triage"},
	})
	start := func(key, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/workflow/helper/triage/run", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		res := httptest.NewRecorder()
		g.router.ServeHTTP(res, req)
		return res
	}
	refused := start("click-1", `{"continue_run":"triage-9"}`)
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "continue_run") {
		t.Fatalf("unknown run = %d %s", refused.Code, refused.Body)
	}
	names := make([]string, 3)
	for i, key := range []string{"click-2", "click-2", "click-3"} {
		res := start(key, `{"continue_run":"triage-failed"}`)
		var got gatewayapi.WorkflowRunSummary
		err := json.Unmarshal(res.Body.Bytes(), &got)
		if err != nil || res.Code != http.StatusAccepted {
			t.Fatalf("continue = %d %s", res.Code, res.Body)
		}
		names[i] = got.Name
	}
	if names[0] != names[1] || names[0] != names[2] {
		t.Fatalf("one failed run was continued by %v", names)
	}
	run := &agentzv1alpha1.WorkflowRun{}
	err := g.k8s.Get(t.Context(), client.ObjectKey{Namespace: testWorkspaceNS, Name: names[0]}, run)
	if err != nil {
		t.Fatal(err)
	}
	named := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationContinues] == failed.Name
	if !named || string(run.Spec.Inputs.Raw) != `{"what":"wf"}` {
		t.Fatalf("continued run has annotations %v and inputs %s", run.Annotations, run.Spec.Inputs.Raw)
	}
}
