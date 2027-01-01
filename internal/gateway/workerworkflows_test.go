package gateway

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/workflow"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestWorkerWorkflowsOffline serves an agent's workflows with no control plane:
// the service has no database, so any use of one panics.
func TestWorkerWorkflowsOffline(t *testing.T) {
	g := localStepsGateway(t)
	ctx := t.Context()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, testWorkspaceID)
	agent := &api.Agent{}
	if err := g.k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: "helper"}, agent); err != nil {
		t.Fatal(err)
	}
	revision := uuid.New()
	graph := gatewayapi.Workflow{
		AgentName:    "helper",
		WorkflowName: "digest",
		Title:        "Digest",
		Nodes:        []gatewayapi.WorkflowNode{{Name: "collect"}},
		Edges:        []gatewayapi.WorkflowEdge{},
	}
	g.svc.worker.readRevision = func(_ context.Context, key workflow.Revision) (*gatewayapi.Workflow, error) {
		if key.ID != revision.String() || key.Namespace != ns || key.UID != "definition-uid" {
			t.Fatalf("unexpected revision: %+v", key)
		}
		return &graph, nil
	}
	published := &api.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            "helper.digest",
			UID:             "definition-uid",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))},
		},
		Spec: api.WorkflowSpec{
			AgentName:    "helper",
			WorkflowName: "digest",
			Revision:     revision.String(),
			Title:        graph.Title,
		},
	}
	staged := published.DeepCopy()
	staged.Name, staged.UID, staged.Spec.WorkflowName = "helper.draft", "draft-uid", "draft"
	staged.Annotations = map[string]string{"agentz.accuknox.com/stage": "op.digest"}
	for _, obj := range []client.Object{published, staged} {
		if err := g.k8s.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path, body string, want int, headers map[string]string) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer pod-uid")
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		for name, value := range headers {
			r.Header.Set(name, value)
		}
		w := httptest.NewRecorder()
		g.router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body, want)
		}
		return w.Body.String()
	}

	workflow := decode[gatewayapi.Workflow](t, []byte(call("GET", "/api/workflow/helper/digest", "", 200, nil)))
	if workflow.Title != "Digest" || *workflow.Publication.ActiveRevision != revision {
		t.Fatalf("workflow = %+v", workflow)
	}
	call("GET", "/api/workflow/helper/draft", "", 404, nil)
	list := decode[[]gatewayapi.WorkflowSummary](t, []byte(call("GET", "/api/workflow/helper", "", 200, nil)))
	if len(list) != 1 {
		t.Fatalf("listed workflows = %+v, want only the active one", list)
	}

	native := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/model") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var body gatewayapi.SessionPromptJSONRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"id": body.Id, "sessionID": "ses_root", "payload": body},
		})
	}))
	defer native.Close()
	local := g.svc.execution()
	local.Open = func(context.Context, agentexec.Target) (gatewayapi.ClientWithResponsesInterface, error) {
		return gatewayapi.NewClientWithResponses(native.URL)
	}
	turn := agentexec.Input{
		Target: agentexec.Target{
			WorkspaceID: testWorkspaceID,
			Namespace:   ns,
			Agent:       "helper",
			AgentUID:    string(agent.UID),
			Session:     "ses_root",
			Generation:  3,
		},
		ID:               uuid.New(),
		DispatchID:       1,
		MessageID:        "msg_first",
		SessionCreatedAt: 1234,
		Actor:            gatewayapi.MessageActor{Id: "alice", Type: gatewayapi.EventTrailActorTypeUser},
	}
	turn.Content.Text = "run the digest"
	if code, err := local.Admit(ctx, turn); err != nil || code != http.StatusOK {
		t.Fatalf("admit: %d %v", code, err)
	}

	const runs = "/api/workflow/helper/digest/run"
	const chat = `{"inputs":{},"delivery":{"session_id":"ses_root"}}`
	call("POST", runs, chat, 403, map[string]string{"Idempotency-Key": "call-1"})
	call("POST", runs, chat, 403, map[string]string{
		"Idempotency-Key":   "call-1",
		"X-AgentZ-Input-ID": uuid.NewString(),
	})
	key := map[string]string{
		"Idempotency-Key":   "call-1",
		"X-AgentZ-Input-ID": turn.ID.String(),
	}
	started := decode[gatewayapi.WorkflowRunSummary](t, []byte(call("POST", runs, chat, 202, key)))
	again := decode[gatewayapi.WorkflowRunSummary](t, []byte(call("POST", runs, chat, 202, key)))
	if again.Name != started.Name {
		t.Fatalf("repeated tool call started %s and %s", started.Name, again.Name)
	}
	run := &api.WorkflowRun{}
	if err := g.k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: started.Name}, run); err != nil {
		t.Fatal(err)
	}
	want := api.WorkflowDelivery{
		ActorID:          "alice",
		AgentUID:         string(agent.UID),
		WorkspaceUID:     "ws",
		SessionID:        "ses_root",
		Generation:       3,
		SessionCreatedAt: 1234,
	}
	delivered := run.Spec.Delivery != nil && *run.Spec.Delivery == want
	if !delivered || !metav1.IsControlledBy(run, published) {
		t.Fatalf("run delivery %+v owned by %+v, want %+v owned by the workflow", run.Spec.Delivery, run.OwnerReferences, want)
	}
	call("GET", runs+"/"+started.Name, "", 200, nil)

	failed := run.DeepCopy()
	failed.ObjectMeta = metav1.ObjectMeta{Namespace: ns, Name: "digest-failed"}
	failed.Spec.WorkflowUID = string(published.UID)
	failed.Spec.Inputs.Raw = []byte(`{"cinema":"north"}`)
	failed.Status = api.WorkflowRunStatus{
		Phase:     api.WorkflowRunPhaseFailed,
		SessionID: "ses_failed",
	}
	if err := g.k8s.Create(ctx, failed); err != nil {
		t.Fatal(err)
	}
	key["Idempotency-Key"] = "call-2"
	call("POST", runs, `{"continue_run":"digest-failed"}`, 400, key)
	const continuation = `{"continue_run":"digest-failed","delivery":{"session_id":"ses_root"}}`
	continued := decode[gatewayapi.WorkflowRunSummary](t, []byte(call("POST", runs, continuation, 202, key)))
	err := g.k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: continued.Name}, run)
	if err != nil {
		t.Fatal(err)
	}
	named := run.Annotations[api.WorkflowRunAnnotationContinues] == failed.Name
	if !named || string(run.Spec.Inputs.Raw) != `{"cinema":"north"}` {
		t.Fatalf("continued run has annotations %v and inputs %s", run.Annotations, run.Spec.Inputs.Raw)
	}

	const node = "/api/workflow/helper/triage/run/triage-1/nodes/collect/status"
	call("PATCH", node, `{"phase":"Running"}`, 403, map[string]string{"X-AgentZ-Session-ID": "ses_other"})
	call("PATCH", node, `{"phase":"Running"}`, 204, map[string]string{"X-AgentZ-Session-ID": runSession})

	foreign := run.DeepCopy()
	foreign.ObjectMeta = metav1.ObjectMeta{
		Namespace: ns,
		Name:      "digest-foreign",
		UID:       "foreign",
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: api.SchemeGroupVersion.String(),
			Kind:       "Agent",
			Name:       "helper",
			UID:        "old-helper",
			Controller: new(true),
		}},
	}
	if err := g.k8s.Create(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	call("GET", runs+"/digest-foreign", "", 404, nil)
	call("POST", runs+"/digest-foreign/cancel", "", 404, nil)

	t.Run("run a schedule now", func(t *testing.T) {
		nightly := &api.WorkflowSchedule{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns,
				Name:      "nightly",
				UID:       "nightly-uid",
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(
					published, api.SchemeGroupVersion.WithKind("Workflow"),
				)},
			},
			Spec: api.WorkflowScheduleSpec{
				AgentName:      "helper",
				WorkflowName:   "digest",
				Schedule:       "0 9 * * *",
				Suspend:        true,
				Inputs:         apiextensionsv1.JSON{Raw: []byte(`{}`)},
				TimeoutSeconds: 60,
				Delivery:       &want,
			},
		}
		refused := map[string]func(*api.WorkflowSchedule){
			"staged":         func(o *api.WorkflowSchedule) { o.Annotations = staged.Annotations },
			"deleting":       func(o *api.WorkflowSchedule) { o.Finalizers = []string{"test/hold"} },
			"other-agent":    func(o *api.WorkflowSchedule) { o.Spec.AgentName = "other" },
			"other-workflow": func(o *api.WorkflowSchedule) { o.Spec.WorkflowName = "draft" },
			"replaced-owner": func(o *api.WorkflowSchedule) { o.OwnerReferences[0].UID = "old-definition" },
			"replaced-agent": func(o *api.WorkflowSchedule) { o.Spec.Delivery.AgentUID = "old-helper" },
			"older-chat":     func(o *api.WorkflowSchedule) { o.Spec.Delivery.Generation = 2 },
		}
		schedules := make([]*api.WorkflowSchedule, 1, 1+len(refused))
		schedules[0] = nightly
		for name, change := range refused {
			schedule := nightly.DeepCopy()
			schedule.Name, schedule.UID = name, types.UID(name+"-uid")
			change(schedule)
			schedules = append(schedules, schedule)
		}
		for _, schedule := range schedules {
			if err := g.k8s.Create(ctx, schedule); err != nil {
				t.Fatal(err)
			}
		}
		schedule := &api.WorkflowSchedule{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "deleting"},
		}
		if err := g.k8s.Delete(ctx, schedule); err != nil {
			t.Fatal(err)
		}

		const route = "/api/workflow/helper/digest/schedule/"
		scheduled := func() []gatewayapi.WorkflowRunSummary {
			t.Helper()
			body := call("GET", runs+"?trigger_type=Schedule", "", 200, nil)
			return decode[gatewayapi.ListWorkflowRunsResponse](t, []byte(body)).WorkflowRuns
		}
		for name := range refused {
			call("POST", route+name+"/run", "", 404, nil)
		}
		call("POST", route+"missing/run", "", 404, nil)
		call("POST", "/api/workflow/other/digest/schedule/nightly/run", "", 403, nil)
		if got := scheduled(); len(got) != 0 {
			t.Fatalf("refused requests started %+v", got)
		}

		started := decode[gatewayapi.WorkflowRunSummary](t, []byte(call("POST", route+"nightly/run", "", 202, nil)))
		got := scheduled()
		if len(got) != 1 || got[0].Name != started.Name || *got[0].ScheduleName != "nightly" {
			t.Fatalf("scheduled runs = %+v, want %s", got, started.Name)
		}
		run := &api.WorkflowRun{}
		key := client.ObjectKey{Namespace: ns, Name: started.Name}
		if err := g.k8s.Get(ctx, key, run); err != nil {
			t.Fatal(err)
		}
		configured := *run.Spec.Delivery == want && run.Spec.TimeoutSeconds == 60
		if !metav1.IsControlledBy(run, nightly) || !configured {
			t.Fatalf("run %+v owned by %+v, want the schedule's settings and ownership", run.Spec, run.OwnerReferences)
		}

		// A retry finds its run even after an edit. Any other request starts another.
		startedBy := func(headers map[string]string) string {
			t.Helper()
			return decode[gatewayapi.WorkflowRunSummary](t, []byte(call("POST", route+"nightly/run", "", 202, headers))).Name
		}
		retry := map[string]string{"Idempotency-Key": "first"}
		first := startedBy(retry)
		nightly.Spec.Schedule = "0 7 * * *"
		if err := g.k8s.Update(ctx, nightly); err != nil {
			t.Fatal(err)
		}
		if again := startedBy(retry); again != first {
			t.Fatalf("a retry started %s after %s", again, first)
		}
		names := map[string]bool{
			started.Name:   true,
			first:          true,
			startedBy(nil): true,
			startedBy(map[string]string{"Idempotency-Key": "second"}): true,
		}
		if err := g.k8s.Delete(ctx, nightly); err != nil {
			t.Fatal(err)
		}
		nightly.UID, nightly.ResourceVersion = "replacement-uid", ""
		if err := g.k8s.Create(ctx, nightly); err != nil {
			t.Fatal(err)
		}
		names[startedBy(retry)] = true
		if got := scheduled(); len(names) != 5 || len(got) != 5 {
			t.Fatalf("started %v and listed %d runs, want five separate runs", names, len(got))
		}

		if _, err := local.Close(ctx, turn.Target, math.MaxInt64); err != nil {
			t.Fatal(err)
		}
		call("POST", route+"nightly/run", "", 404, nil)
		if got := scheduled(); len(got) != 5 {
			t.Fatalf("a deleted chat's schedule started %+v", got)
		}
	})

	tenant := map[string]string{internalTenantNamespaceHeader: ns}
	call("GET", "/api/opencode/helper/api/session/active", "", 403, tenant)
	call("POST", "/api/agent/helper/fs/directory", `{"path":"runs"}`, 403, tenant)
}

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return value
}
