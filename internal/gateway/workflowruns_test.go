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

	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestWatchWorkflowRunsSkipsOtherRuns follows one run while the cluster
// changes others: only the run's own changes reach the stream, and none
// costs a read.
func TestWatchWorkflowRunsSkipsOtherRuns(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperUser)
	g.svc.resolver = &resolver{runWatchers: map[chan workflowRunWatchEvent]struct{}{}}
	g.svc.ctx = t.Context()
	var reads atomic.Int32
	g.svc.k8sClient = interceptor.NewClient(g.k8s, interceptor.Funcs{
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
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/workflow/helper/triage/run/watch", strings.NewReader(`{"run_names":["triage-1"]}`))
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

	if _, runs := next(); len(runs) != 1 || runs[0].Name != "triage-1" || runs[0].Status != gatewayapi.WorkflowRunStatusRunning {
		t.Fatalf("first event = %+v", runs)
	}

	run := &agentzv1alpha1.WorkflowRun{}
	if err := g.k8s.Get(t.Context(), ctrlclient.ObjectKey{Namespace: testWorkspaceNS, Name: "triage-1"}, run); err != nil {
		t.Fatal(err)
	}
	reads.Store(0)
	for _, mutate := range []func(*agentzv1alpha1.WorkflowRun){
		func(other *agentzv1alpha1.WorkflowRun) { other.Namespace = "other-tenant" },
		func(other *agentzv1alpha1.WorkflowRun) { other.Spec.WorkflowName = "digest" },
		func(other *agentzv1alpha1.WorkflowRun) { other.Name = "triage-2" },
	} {
		other := run.DeepCopy()
		other.Status.Phase = agentzv1alpha1.WorkflowRunPhaseFailed
		mutate(other)
		g.svc.resolver.broadcastWorkflowRunEvent(workflowRunWatchEventChanged, other)
	}
	finished := run.DeepCopy()
	finished.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
	g.svc.resolver.broadcastWorkflowRunEvent(workflowRunWatchEventChanged, finished)

	if event, runs := next(); event != "" || len(runs) != 1 || runs[0].Name != "triage-1" || runs[0].Status != gatewayapi.WorkflowRunStatusSucceeded {
		t.Fatalf("second event = %q %+v, want triage-1 Succeeded", event, runs)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("stream made %d reads for events it already carried", n)
	}

	g.svc.resolver.broadcastWorkflowRunEvent(workflowRunWatchEventDeleted, finished)
	if event, runs := next(); event != "DELETE" || len(runs) != 1 || runs[0].Name != "triage-1" {
		t.Fatalf("third event = %q %+v, want triage-1 deleted", event, runs)
	}
}

// TestWatchWorkflowRunsAnswersWithoutRuns opens a stream with nothing to
// report yet: the response starts at once rather than with the first run.
func TestWatchWorkflowRunsAnswersWithoutRuns(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperUser)
	g.svc.resolver = &resolver{runWatchers: map[chan workflowRunWatchEvent]struct{}{}}
	g.svc.ctx = t.Context()
	server := httptest.NewServer(g.router)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/workflow/helper/triage/run/watch", strings.NewReader(`{"run_names":["triage-9"]}`))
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

// TestGetWorkflowRunDefinition reads the workflow a run froze, not the saved one.
func TestGetWorkflowRunDefinition(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperUser)
	code, body := g.do(t, http.MethodGet, "definition", "")
	if code != http.StatusOK {
		t.Fatalf("status = %d: %s", code, body)
	}
	var definition gatewayapi.Workflow
	if err := json.Unmarshal([]byte(body), &definition); err != nil {
		t.Fatal(err)
	}
	if len(definition.Nodes) != 2 || definition.Nodes[0].Name != "collect" || definition.Nodes[1].Name != "report" {
		t.Fatalf("nodes = %+v, want the frozen collect, report", definition.Nodes)
	}
}
