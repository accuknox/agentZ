package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/google/uuid"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/steps"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func localStepsGateway(t *testing.T) stepsGateway {
	t.Helper()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, testWorkspaceID)
	tenant := &api.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Name: api.ScopeNamespace(api.ResourceScopeOrganisation, testOrganizationID),
			UID:  "tenant",
		},
	}
	tenant.Spec.OrganizationID = testOrganizationID
	ws := &api.Workspace{ObjectMeta: metav1.ObjectMeta{Name: ns, UID: "ws"}}
	ws.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(tenant, api.SchemeGroupVersion.WithKind("Tenant"))}
	ws.Spec = api.WorkspaceSpec{
		WorkspaceID:    testWorkspaceID,
		OrganizationID: testOrganizationID,
		Type:           api.WorkspaceTypeGeneral,
	}
	ws.Status.Namespace, ws.Status.State = ns, api.WorkspaceStateReady
	installation := &api.Installation{ObjectMeta: metav1.ObjectMeta{Name: api.InstallationName}}
	installation.Spec.Identity = &api.InstallationIdentity{
		OrganizationID: testOrganizationID,
		InstallationID: uuid.NewString(),
	}
	agent := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "helper", UID: "helper-uid"},
	}
	agent.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(ws, api.SchemeGroupVersion.WithKind("Workspace"))}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   ns,
			Name:        "helper-0",
			UID:         "pod-uid",
			Labels:      map[string]string{api.AgentLabel: agent.Name},
			Annotations: map[string]string{api.AgentUIDAnnotation: string(agent.UID)},
		},
	}
	pod.Spec.ServiceAccountName = agent.Name
	queue := helperQueue()
	queue.Namespace = ns
	g := stepsGatewayIn(t, ns, helperAgent, queue, tenantQueue("4"), ws, tenant, installation, agent, pod)
	run := &api.WorkflowRun{}
	err := g.k8s.Get(t.Context(), client.ObjectKey{Name: "triage-1", Namespace: ns}, run)
	if err != nil {
		t.Fatal(err)
	}
	run.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))}
	if err := g.k8s.Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	tmpl := &wfv1.WorkflowTemplate{}
	err = g.k8s.Get(t.Context(), client.ObjectKey{Name: "helper-steps", Namespace: ns}, tmpl)
	if err != nil {
		t.Fatal(err)
	}
	tmpl.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))}
	if err := g.k8s.Update(t.Context(), tmpl); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientset()
	kube.PrependReactor("create", "tokenreviews", func(a ktesting.Action) (bool, runtime.Object, error) {
		review := a.(ktesting.CreateAction).GetObject().(*authenticationv1.TokenReview)
		review.Status = authenticationv1.TokenReviewStatus{
			Authenticated: true,
			Audiences:     []string{"gateway-aud"},
			User: authenticationv1.UserInfo{
				Username: "system:serviceaccount:" + ns + ":helper",
				Extra: map[string]authenticationv1.ExtraValue{
					"authentication.kubernetes.io/pod-name": {pod.Name},
					"authentication.kubernetes.io/pod-uid":  {review.Spec.Token},
				},
			},
		}
		return true, review, nil
	})
	kube.PrependReactor("create", "subjectaccessreviews", func(a ktesting.Action) (bool, runtime.Object, error) {
		review := a.(ktesting.CreateAction).GetObject().(*authorizationv1.SubjectAccessReview)
		res := review.Spec.ResourceAttributes
		review.Status.Allowed = res.Namespace == ns && res.Resource == "agents" && res.Name == "helper"
		return true, review, nil
	})
	g.svc.kube.clientset = kube
	g.svc.worker = &workerTools{runs: g.k8s}
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	g.svc.openAPI = spec
	g.router = g.svc.workerRoutes()
	return g
}

func TestWorkerStepsOffline(t *testing.T) {
	g := localStepsGateway(t)
	request := func(method, path, token, session, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-AgentZ-Session-ID", session)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body, want)
		}
		return w.Body.String()
	}
	request(http.MethodGet, "/api/agent", "pod-uid", runSession, "", 404)
	request(http.MethodGet, stepsURL, "replaced-pod", runSession, "", 403)
	request(http.MethodGet, stepsURL, "pod-uid", "ses_other", "", 403)
	submit := func() string {
		return request(http.MethodPost, stepsURL+"/batches", "pod-uid", runSession, threeSteps, 200)
	}
	first := submit()
	if submit() != first {
		t.Fatal("lost response produced a second batch")
	}
	var result gatewayapi.SubmitStepsResponse
	if err := json.Unmarshal([]byte(first), &result); err != nil || len(result.Steps) != 3 {
		t.Fatalf("submit: %s, %v", first, err)
	}
	status := request(http.MethodGet, stepsURL, "pod-uid", runSession, "", 200)
	if !strings.Contains(status, result.Steps[2].Id) {
		t.Fatalf("missing dependent step: %s", status)
	}
}

func TestWorkerChatStepHandoff(t *testing.T) {
	g := localStepsGateway(t)
	ctx := t.Context()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, testWorkspaceID)
	agent := &api.Agent{}
	if err := g.k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: "helper"}, agent); err != nil {
		t.Fatal(err)
	}
	run := &api.StepRun{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            steps.ChatRunName(agent.UID, "ses_root", 3),
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))},
		},
		Spec: api.StepRunSpec{
			AgentName:   agent.Name,
			SessionID:   "ses_root",
			Generation:  3,
			Environment: api.SandboxEnvironment{Image: "example.invalid/local:v2"},
		},
	}
	if err := g.k8s.Create(ctx, run); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/opencode/helper/api/session/ses_root/model", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /api/opencode/helper/api/session/ses_root/prompt", func(w http.ResponseWriter, r *http.Request) {
		var body gatewayapi.SessionPromptJSONRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"id": body.Id, "sessionID": "ses_root", "payload": body},
		})
	})
	native := httptest.NewServer(mux)
	defer native.Close()
	local := g.svc.execution()
	local.Open = func(context.Context, agentexec.Target) (gatewayapi.ClientWithResponsesInterface, error) {
		return gatewayapi.NewClientWithResponses(native.URL)
	}
	in := agentexec.Input{
		Target: agentexec.Target{
			WorkspaceID: testWorkspaceID,
			Namespace:   ns,
			Agent:       agent.Name,
			AgentUID:    string(agent.UID),
			Session:     run.Spec.SessionID,
			Generation:  run.Spec.Generation,
		},
		ID:         uuid.New(),
		DispatchID: 1,
		MessageID:  "msg_first",
		Actor:      gatewayapi.MessageActor{Id: "alice", Type: gatewayapi.EventTrailActorTypeUser},
	}
	in.Content.Text = "collect"
	admit := func() {
		t.Helper()
		if code, err := local.Admit(ctx, in); err != nil || code != 200 {
			t.Fatalf("admit: %d %v", code, err)
		}
	}
	admit()
	post := func(operation, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/agent/helper/steps/chat/ses_root/"+operation, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer pod-uid")
		r.Header.Set("X-AgentZ-Session-ID", "ses_root")
		r.Header.Set("X-AgentZ-Input-ID", in.ID.String())
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d %s, want %d", operation, w.Code, w.Body, want)
		}
		return w.Body.String()
	}
	body := strings.NewReplacer(`"node_name":"collect",`, "", `"node_name":"report",`, "").Replace(threeSteps)
	submission := post("batches", body, 200)
	if submission != post("batches", body, 200) {
		t.Fatal("batch replay changed attempts")
	}
	batches, err := steps.Batches(ctx, g.k8s, run)
	if err != nil || len(batches) != 1 {
		t.Fatalf("batches = %d, %v", len(batches), err)
	}
	wf := &batches[0]
	attributed := wf.Annotations[steps.AuthorAnnotation] == "alice" && wf.Annotations[steps.InputAnnotation] == in.ID.String()
	if steps.Held(wf) || !attributed {
		t.Fatal("missing authority on released batch")
	}
	wf.Status.Phase = wfv1.WorkflowSucceeded
	wf.Status.Nodes = wfv1.Nodes{}
	for _, name := range []string{"a", "b", "c"} {
		wf.Status.Nodes[name] = wfv1.NodeStatus{ID: name, Name: wf.Name + "." + name, Phase: wfv1.NodeSucceeded}
	}
	if err := g.k8s.Update(ctx, wf); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.deliverLocalSteps(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := g.k8s.Get(ctx, client.ObjectKeyFromObject(run), run); err != nil {
		t.Fatal(err)
	}
	pending := len(run.Status.Receipts) == 3 && run.Status.Receipts[wf.Name+".a"].State == "Pending"
	if run.Status.Active || !pending {
		t.Fatalf("handoff = %+v", run.Status)
	}
	claim := `{"step_ids":["` + wf.Name + `.a"],"message_id":"msg_result","call_id":"call_wait"}`
	post("receive", claim, 200)
	post("receive", claim, 200)
	in.ID, in.DispatchID, in.Actor.Id, in.MessageID = uuid.New(), 2, "bob", "msg_second"
	admit()
	post("receive", strings.Replace(claim, ".a", ".b", 1), 403)
	post("batches/"+wf.Name+"/cancel", `{}`, 404)
}
