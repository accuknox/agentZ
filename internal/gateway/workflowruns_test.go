package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestWatchWorkflowRunsSkipsOtherRuns follows one run while the cluster
// changes others: only the run's own changes reach the stream, and none
// costs a read.
func TestWatchWorkflowRunsSkipsOtherRuns(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperUser)
	g.svc.kube.resolver = &resolver{}
	g.svc.streams.resetAuthority(t.Context())
	g.svc.ctx = t.Context()
	var reads atomic.Int32
	g.svc.kube.client = interceptor.NewClient(g.k8s, interceptor.Funcs{
		Get: func(ctx context.Context, c ctrlclient.WithWatch, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
			reads.Add(1)
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c ctrlclient.WithWatch, list ctrlclient.ObjectList, opts ...ctrlclient.ListOption) error {
			reads.Add(1)
			return c.List(ctx, list, opts...)
		},
	})
	server := httptest.NewServer(g.router)
	defer server.Close()
	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		server.URL+"/api/workflow/helper/triage/run/watch",
		strings.NewReader(`{"run_names":["triage-1"]}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	lines := bufio.NewScanner(res.Body)
	next := func() (string, []gatewayapi.WorkflowRunDetail) {
		t.Helper()
		name := ""
		for lines.Scan() {
			if event, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
				name = event
			}
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				var event gatewayapi.WatchWorkflowRunsEvent
				if err := json.Unmarshal([]byte(data), &event); err != nil {
					t.Fatal(err)
				}
				return name, event.WorkflowRuns
			}
		}
		t.Fatalf("stream ended: %v", lines.Err())
		return "", nil
	}

	_, runs := next()
	if len(runs) != 1 || runs[0].Name != "triage-1" || runs[0].Status != gatewayapi.WorkflowRunStatusRunning {
		t.Fatalf("first event = %+v", runs)
	}

	run := &agentzv1alpha1.WorkflowRun{}
	err = g.k8s.Get(t.Context(), ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: "triage-1"}, run)
	if err != nil {
		t.Fatal(err)
	}
	reads.Store(0)
	elsewhere := []func(*agentzv1alpha1.WorkflowRun){
		func(other *agentzv1alpha1.WorkflowRun) { other.Namespace = "other-tenant" },
		func(other *agentzv1alpha1.WorkflowRun) { other.Spec.WorkflowName = "digest" },
		func(other *agentzv1alpha1.WorkflowRun) { other.Name = "triage-2" },
	}
	for _, mutate := range elsewhere {
		other := run.DeepCopy()
		other.Status.Phase = agentzv1alpha1.WorkflowRunPhaseFailed
		mutate(other)
		g.svc.kube.resolver.runs.publish(other, false)
	}
	finished := run.DeepCopy()
	finished.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
	g.svc.kube.resolver.runs.publish(finished, false)

	event, runs := next()
	succeeded := len(runs) == 1 && runs[0].Name == "triage-1" && runs[0].Status == gatewayapi.WorkflowRunStatusSucceeded
	if event != "" || !succeeded {
		t.Fatalf("second event = %q %+v, want triage-1 Succeeded", event, runs)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("stream made %d reads for events it already carried", n)
	}

	g.svc.kube.resolver.runs.publish(finished, true)
	if event, runs := next(); event != "DELETE" || len(runs) != 1 || runs[0].Name != "triage-1" {
		t.Fatalf("third event = %q %+v, want triage-1 deleted", event, runs)
	}
}

// TestWatchWorkflowRunsAnswersWithoutRuns opens a stream with nothing to
// report yet: the response starts at once rather than with the first run.
func TestWatchWorkflowRunsAnswersWithoutRuns(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperUser)
	g.svc.kube.resolver = &resolver{}
	g.svc.streams.resetAuthority(t.Context())
	g.svc.ctx = t.Context()
	server := httptest.NewServer(g.router)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		server.URL+"/api/workflow/helper/triage/run/watch",
		strings.NewReader(`{"run_names":["triage-9"]}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("no response before the first run: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
}

type retriedRunRoute struct {
	path    string
	key     string
	timeout int32
}

// TestRetriedRunSkipsEditedInputContract retries starts whose response was
// lost after the workflow's inputs changed. Each retry gets the run its first
// attempt created without validating against the current definition, which
// this gateway has no database to read.
func TestRetriedRunSkipsEditedInputContract(t *testing.T) {
	t.Parallel()
	agent := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", Namespace: testWorkspaceNS},
	}
	g := newStepsGateway(t, helperUser, agent, &agentzv1alpha1.Workflow{
		Spec: agentzv1alpha1.WorkflowSpec{AgentName: "helper", WorkflowName: "triage"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "helper.triage",
			Namespace: testWorkspaceNS,
			UID:       "workflow",
		},
	})
	routes := []retriedRunRoute{
		{path: "run", key: "\nclick-1", timeout: defaultRunTimeoutSeconds},
		{
			path:    "webhook?timeout_seconds=120",
			key:     helperUser.apiKeyID + "\nclick-1",
			timeout: 120,
		},
	}
	inputs := []byte(`{"what":"wf"}`)
	for _, route := range routes {
		direct := workflow.DirectRun(testWorkspaceNS, "helper", "triage", inputs, route.timeout, "", route.key, nil)
		first, err := workflow.CreateDirectRun(t.Context(), g.k8s, direct, "")
		if err != nil {
			t.Fatal(err)
		}
		body := `{"what":"wf"}`
		if route.path == "run" {
			body = `{"inputs":{"what":"wf"}}`
		}
		req := httptest.NewRequest(http.MethodPost, "/api/workflow/helper/triage/"+route.path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "click-1")
		res := httptest.NewRecorder()
		g.router.ServeHTTP(res, req)
		var got gatewayapi.WorkflowRunSummary
		err = json.Unmarshal(res.Body.Bytes(), &got)
		if err != nil || res.Code != http.StatusAccepted || got.Name != first.Name {
			t.Fatalf("%s retry = %d %s, want 202 %s", route.path, res.Code, res.Body, first.Name)
		}
	}
}
