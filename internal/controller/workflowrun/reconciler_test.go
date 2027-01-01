package workflowrun

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const testNamespace = "ws-test"

// v2Agent fakes the OpenCode v2 routes the gateway proxies for workflow runs.
// Sessions never execute on their own. Tests set active and outcomes.
type v2Agent struct {
	gatewayapi.ClientWithResponsesInterface
	created      []gatewayapi.SessionCreateJSONRequestBody
	createStatus int
	admitted     map[string]string
	prompts      int
	loseNext     bool
	active       map[string]bool
	outcomes     map[string]gatewayapi.OpencodeSessionMessageIdle
	listStatus   int
	interrupted  []string
	removed      []string
	jobs         map[string]gatewayapi.OpencodeJobInfo
	// suspended holds executions a restart cut short. They are busy until
	// OpenCode resumes them, but not running.
	suspended map[string]bool
	cancelled []string

	synthetics    int
	notifications []notification
	loseSynthetic bool

	// files holds the directories under the agent home, relative to it.
	files map[string]bool

	transcripts map[string]string
	reads       int

	// asleep refuses every call the way the gateway refuses traffic to an
	// Agent that is not ready.
	asleep bool
	// deleted answers every session call the way OpenCode answers for a
	// session someone deleted.
	deleted bool
}

var notReadyBody, _ = json.Marshal(gatewayapi.Error{Code: apiutil.AgentNotReadyCode})

func (a *v2Agent) transcript(sessionID string) (*gatewayapi.SessionMessageListResp, error) {
	a.reads++
	transcript, ok := a.transcripts[sessionID]
	if !ok {
		return &gatewayapi.SessionMessageListResp{
			HTTPResponse: reply(http.StatusNotFound),
			JSON404:      &gatewayapi.OpencodeSessionNotFoundErrorEncoded{},
		}, nil
	}
	page := &gatewayapi.OpencodeSessionMessagesResponse{}
	if err := json.Unmarshal([]byte(transcript), &page.Data); err != nil {
		return nil, err
	}
	return &gatewayapi.SessionMessageListResp{
		HTTPResponse: reply(http.StatusOK),
		JSON200:      page,
	}, nil
}

// CreateAgentDirectoryWithResponse creates a directory whose parent exists and
// reports Conflict for one that already does.
func (a *v2Agent) CreateAgentDirectoryWithResponse(_ context.Context, _ gatewayapi.AgentNamePath, body gatewayapi.CreateAgentDirectoryJSONRequestBody, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.CreateAgentDirectoryResp, error) {
	if a.asleep {
		return &gatewayapi.CreateAgentDirectoryResp{
			HTTPResponse: reply(http.StatusConflict),
			Body:         notReadyBody,
		}, nil
	}
	switch parent := path.Dir(body.Path); {
	case a.files[body.Path]:
		return &gatewayapi.CreateAgentDirectoryResp{HTTPResponse: reply(http.StatusConflict)}, nil
	case parent != "." && !a.files[parent]:
		return &gatewayapi.CreateAgentDirectoryResp{HTTPResponse: reply(http.StatusNotFound)}, nil
	}
	a.files[body.Path] = true
	return &gatewayapi.CreateAgentDirectoryResp{HTTPResponse: reply(http.StatusCreated)}, nil
}

// DeleteAgentEntryWithResponse removes a directory and everything under it.
func (a *v2Agent) DeleteAgentEntryWithResponse(_ context.Context, _ gatewayapi.AgentNamePath, params *gatewayapi.DeleteAgentEntryParams, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.DeleteAgentEntryResp, error) {
	if !a.files[params.Path] {
		return &gatewayapi.DeleteAgentEntryResp{HTTPResponse: reply(http.StatusNotFound)}, nil
	}
	for name := range a.files {
		if name == params.Path || strings.HasPrefix(name, params.Path+"/") {
			delete(a.files, name)
		}
	}
	return &gatewayapi.DeleteAgentEntryResp{HTTPResponse: reply(http.StatusNoContent)}, nil
}

func reply(status int) *http.Response { return &http.Response{StatusCode: status} }

func initResponseBody[T any](body **T) {
	*body = new(T)
}

// SessionCreateWithResponse records the session under the requested id.
func (a *v2Agent) SessionCreateWithResponse(_ context.Context, _ string, body gatewayapi.SessionCreateJSONRequestBody, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionCreateResp, error) {
	if a.asleep {
		return &gatewayapi.SessionCreateResp{
			HTTPResponse: reply(http.StatusConflict),
			Body:         notReadyBody,
		}, nil
	}
	if a.createStatus != 0 {
		return &gatewayapi.SessionCreateResp{HTTPResponse: reply(a.createStatus)}, nil
	}
	a.created = append(a.created, body)
	response := &gatewayapi.SessionCreateResp{HTTPResponse: reply(http.StatusOK)}
	initResponseBody(&response.JSON200)
	response.JSON200.Data = gatewayapi.OpencodeSessionInfo{Id: *body.Id}
	return response, nil
}

// SessionPromptWithResponse keeps the first admission of each prompt id and can
// lose the response once.
func (a *v2Agent) SessionPromptWithResponse(_ context.Context, _ string, sessionID gatewayapi.OpencodeSessionID, body gatewayapi.SessionPromptJSONRequestBody, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionPromptResp, error) {
	a.prompts++
	if _, ok := a.admitted[*body.Id]; !ok {
		a.admitted[*body.Id] = sessionID
	}
	if a.loseNext {
		a.loseNext = false
		return nil, errors.New("connection reset")
	}
	response := &gatewayapi.SessionPromptResp{HTTPResponse: reply(http.StatusOK)}
	initResponseBody(&response.JSON200)
	return response, nil
}

// SessionActiveWithResponse lists the sessions the test marked active.
func (a *v2Agent) SessionActiveWithResponse(context.Context, string, ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionActiveResp, error) {
	response := &gatewayapi.SessionActiveResp{HTTPResponse: reply(http.StatusOK)}
	initResponseBody(&response.JSON200)
	response.JSON200.Data = map[string]gatewayapi.OpencodeSessionActive{}
	for id, running := range a.active {
		if running {
			response.JSON200.Data[id] = gatewayapi.OpencodeSessionActive{Type: "running"}
		}
	}
	return response, nil
}

// SessionMessageListWithResponse returns a session's latest idle outcome, or
// its transcript when no message type is requested.
func (a *v2Agent) SessionMessageListWithResponse(_ context.Context, _ string, sessionID gatewayapi.OpencodeSessionID, params *gatewayapi.SessionMessageListParams, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionMessageListResp, error) {
	if a.deleted {
		return &gatewayapi.SessionMessageListResp{
			HTTPResponse: reply(http.StatusNotFound),
			JSON404:      &gatewayapi.OpencodeSessionNotFoundErrorEncoded{},
		}, nil
	}
	if a.listStatus != 0 {
		return &gatewayapi.SessionMessageListResp{HTTPResponse: reply(a.listStatus)}, nil
	}
	if params.Type == nil {
		return a.transcript(sessionID)
	}
	if *params.Type != "idle" {
		return nil, errors.New("only idle messages and transcripts are faked")
	}
	page := &gatewayapi.OpencodeSessionMessagesResponse{
		Data: []gatewayapi.OpencodeSessionMessageInfo{},
	}
	if outcome, ok := a.outcomes[sessionID]; ok {
		var message gatewayapi.OpencodeSessionMessageInfo
		if err := message.FromOpencodeSessionMessageIdle(outcome); err != nil {
			return nil, err
		}
		page.Data = append(page.Data, message)
	}
	return &gatewayapi.SessionMessageListResp{
		HTTPResponse: reply(http.StatusOK),
		JSON200:      page,
	}, nil
}

// SessionMessageGetWithResponse finds admitted prompts and synthetic messages.
func (a *v2Agent) SessionMessageGetWithResponse(_ context.Context, _ string, _ gatewayapi.OpencodeSessionID, id gatewayapi.OpencodeSessionMessageID, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionMessageGetResp, error) {
	_, prompted := a.admitted[id]
	synthetic := slices.ContainsFunc(a.notifications, func(n notification) bool { return *n.body.Id == id })
	if !prompted && !synthetic {
		return &gatewayapi.SessionMessageGetResp{HTTPResponse: reply(http.StatusNotFound)}, nil
	}
	return &gatewayapi.SessionMessageGetResp{HTTPResponse: reply(http.StatusOK)}, nil
}

// SessionInterruptWithResponse records the interrupt and stops the session.
func (a *v2Agent) SessionInterruptWithResponse(_ context.Context, _ string, sessionID gatewayapi.OpencodeSessionID, _ *gatewayapi.SessionInterruptParams, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionInterruptResp, error) {
	if a.asleep {
		return &gatewayapi.SessionInterruptResp{
			HTTPResponse: reply(http.StatusConflict),
			JSON409:      &gatewayapi.Conflict{Code: apiutil.AgentNotReadyCode},
		}, nil
	}
	if a.deleted {
		return &gatewayapi.SessionInterruptResp{
			HTTPResponse: reply(http.StatusNotFound),
			JSON404:      &gatewayapi.OpencodeSessionNotFoundErrorEncoded{},
		}, nil
	}
	a.interrupted = append(a.interrupted, sessionID)
	a.active[sessionID] = false
	return &gatewayapi.SessionInterruptResp{
		HTTPResponse: reply(http.StatusOK),
		JSON200:      &gatewayapi.OpencodeSessionInterruptResponse{Interrupted: true},
	}, nil
}

// SessionRemoveWithResponse records the removed session.
func (a *v2Agent) SessionRemoveWithResponse(_ context.Context, _ string, sessionID gatewayapi.OpencodeSessionID, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionRemoveResp, error) {
	a.removed = append(a.removed, sessionID)
	return &gatewayapi.SessionRemoveResp{HTTPResponse: reply(http.StatusNoContent)}, nil
}

// ExperimentalJobListWithResponse lists the background jobs in a status.
func (a *v2Agent) ExperimentalJobListWithResponse(_ context.Context, _ string, params *gatewayapi.ExperimentalJobListParams, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.ExperimentalJobListResp, error) {
	if a.deleted {
		return &gatewayapi.ExperimentalJobListResp{
			HTTPResponse: reply(http.StatusNotFound),
			JSON404:      &gatewayapi.OpencodeSessionNotFoundErrorEncoded{},
		}, nil
	}
	response := &gatewayapi.ExperimentalJobListResp{HTTPResponse: reply(http.StatusOK)}
	initResponseBody(&response.JSON200)
	response.JSON200.Data = []gatewayapi.OpencodeJobInfo{}
	for _, job := range a.jobs {
		if params.Status != nil && job.Status != *params.Status {
			continue
		}
		response.JSON200.Data = append(response.JSON200.Data, job)
	}
	return response, nil
}

// ExperimentalJobCancelWithResponse leaves a cancelled job's notice unconsumed.
func (a *v2Agent) ExperimentalJobCancelWithResponse(_ context.Context, _ string, id string, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.ExperimentalJobCancelResp, error) {
	a.cancelled = append(a.cancelled, id)
	job := a.jobs[id]
	job.Status = gatewayapi.OpencodeJobStatusCancelled
	a.jobs[id] = job
	return &gatewayapi.ExperimentalJobCancelResp{HTTPResponse: reply(http.StatusOK)}, nil
}

// SessionGetWithResponse reports a session busy until a suspended execution
// resumes.
func (a *v2Agent) SessionGetWithResponse(_ context.Context, _ string, sessionID gatewayapi.OpencodeSessionID, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionGetResp, error) {
	if a.deleted {
		return &gatewayapi.SessionGetResp{
			HTTPResponse: reply(http.StatusNotFound),
			JSON404:      &gatewayapi.OpencodeSessionNotFoundErrorEncoded{},
		}, nil
	}
	response := &gatewayapi.SessionGetResp{HTTPResponse: reply(http.StatusOK)}
	initResponseBody(&response.JSON200)
	response.JSON200.Data = gatewayapi.OpencodeSessionInfo{Id: sessionID}
	response.JSON200.Data.Time.Busy = new(float64(1))
	if !a.suspended[sessionID] {
		response.JSON200.Data.Time.Idle = new(float64(2))
	}
	return response, nil
}

// DeliverWorkflowSessionWithResponse accepts every delivery.
func (a *v2Agent) DeliverWorkflowSessionWithResponse(context.Context, string, string, string, ...gatewayapi.RequestEditorFn) (*gatewayapi.DeliverWorkflowSessionResp, error) {
	return &gatewayapi.DeliverWorkflowSessionResp{HTTPResponse: reply(http.StatusNoContent)}, nil
}

type harness struct {
	t     *testing.T
	agent *v2Agent
	r     *Reconciler
	key   client.ObjectKey
	// cluster is the fake API server behind the reconciler's client.
	cluster client.WithWatch
}

func newHarness(t *testing.T, run *agentzv1alpha1.WorkflowRun) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(ciliumv2.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(wfv1.AddToScheme(scheme))
	utilruntime.Must(kueue.AddToScheme(scheme))
	run.Namespace, run.UID = testNamespace, "0f8e2a4c-5b6d-4e7f-8a9b-0c1d2e3f4a5b"
	if run.CreationTimestamp.IsZero() {
		run.CreationTimestamp = metav1.NewTime(time.Now().Truncate(time.Second))
	}
	run.Spec.AgentName, run.Spec.WorkflowName = "agent", "triage"
	objects := []client.Object{
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   testNamespace,
				Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: testNamespace},
			},
		},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: testNamespace},
			Spec:       agentzv1alpha1.WorkspaceSpec{Type: agentzv1alpha1.WorkspaceTypeGeneral},
		},
		&agentzv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: testNamespace},
			Spec: agentzv1alpha1.AgentSpec{
				SandboxRef: agentzv1alpha1.ResourceReference{
					Name:  "sandbox",
					Scope: agentzv1alpha1.ResourceScopeWorkspace,
				},
			},
		},
		&agentzv1alpha1.Sandbox{
			ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: testNamespace, Generation: 1},
			Status: agentzv1alpha1.SandboxStatus{
				Environment: agentzv1alpha1.SandboxEnvironment{
					Hash:  "built",
					Image: "registry.test/env-built",
				},
				Conditions: []metav1.Condition{{
					Type:               agentzv1alpha1.SandboxConditionEnvironmentReady,
					Status:             metav1.ConditionTrue,
					ObservedGeneration: 1,
					Reason:             agentzv1alpha1.SandboxReasonEnvironmentBuilt,
				}},
			},
		},
		run,
	}
	agent := &v2Agent{
		admitted:  map[string]string{},
		active:    map[string]bool{},
		outcomes:  map[string]gatewayapi.OpencodeSessionMessageIdle{},
		jobs:      map[string]gatewayapi.OpencodeJobInfo{},
		suspended: map[string]bool{},
		files:     map[string]bool{},

		transcripts: map[string]string{},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&agentzv1alpha1.WorkflowRun{}, &corev1.Pod{}).
		WithIndex(&kueue.Workload{}, WorkloadByBatchIndex, WorkloadBatch).Build()
	return &harness{
		t:     t,
		agent: agent,
		r: &Reconciler{
			ReadRevision: func(context.Context, workflow.Revision) (*gatewayapi.Workflow, error) {
				return &gatewayapi.Workflow{}, nil
			},
			Client:        c,
			APIReader:     c,
			GatewayClient: agent,
			TokenPath:     t.TempDir() + "/token",
		},
		key:     client.ObjectKeyFromObject(run),
		cluster: c,
	}
}

// patch changes the stored run's status as another writer would.
func (h *harness) patch(run *agentzv1alpha1.WorkflowRun, mutate func(*agentzv1alpha1.WorkflowRunStatus)) {
	h.t.Helper()
	if err := h.r.patchStatus(h.t.Context(), run, mutate); err != nil {
		h.t.Fatal(err)
	}
}

// reconcile runs one reconciliation and returns the stored run.
func (h *harness) reconcile() (*agentzv1alpha1.WorkflowRun, error) {
	h.t.Helper()
	_, err := h.r.Reconcile(h.t.Context(), ctrl.Request{NamespacedName: h.key})
	run := &agentzv1alpha1.WorkflowRun{}
	if getErr := h.r.Get(h.t.Context(), h.key, run); getErr != nil {
		return nil, getErr
	}
	return run, err
}

// start drives a new run until its session is admitted and prompted.
func (h *harness) start() *agentzv1alpha1.WorkflowRun {
	h.t.Helper()
	for range 2 {
		if _, err := h.reconcile(); err != nil {
			h.t.Fatal(err)
		}
	}
	run, err := h.reconcile()
	if err != nil {
		h.t.Fatal(err)
	}
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
		h.t.Fatalf("phase = %q, want Running: %s", run.Status.Phase, run.Status.Message)
	}
	return run
}

func (h *harness) subagent(status gatewayapi.OpencodeJobStatus) {
	h.agent.jobs["job_child"] = gatewayapi.OpencodeJobInfo{
		Id:             "job_child",
		Kind:           "subagent",
		Status:         status,
		SessionID:      *h.agent.created[0].Id,
		ChildSessionID: new("ses_child"),
	}
}

func (h *harness) idle(outcome gatewayapi.OpencodeSessionMessageIdleOutcome, failure *gatewayapi.OpencodeSessionStructuredError) {
	session := h.agent.created[0].Id
	h.agent.outcomes[*session] = gatewayapi.OpencodeSessionMessageIdle{
		Type:    "idle",
		Outcome: outcome,
		Error:   failure,
	}
}

type runOutcomeCase struct {
	name    string
	outcome gatewayapi.OpencodeSessionMessageIdleOutcome
	failure *gatewayapi.OpencodeSessionStructuredError
	phase   agentzv1alpha1.WorkflowRunPhase
	message string
}

// TestRunOutcome explains a failed session in words a person can act on.
func TestRunOutcome(t *testing.T) {
	t.Parallel()
	tests := []runOutcomeCase{
		{
			name:    "provider has no such endpoint",
			outcome: gatewayapi.OpencodeSessionMessageIdleOutcomeFailed,
			failure: &gatewayapi.OpencodeSessionStructuredError{
				Type:    "provider.invalid-request",
				Message: "request does not match the API contract. Correct the listed fields and retry",
				Status:  new(404),
			},
			phase:   agentzv1alpha1.WorkflowRunPhaseFailed,
			message: "The model provider has no endpoint or model at its configured address. Check the provider's base URL and model ID in Inference providers.",
		},
		{
			name:    "model unavailable",
			outcome: gatewayapi.OpencodeSessionMessageIdleOutcomeFailed,
			failure: &gatewayapi.OpencodeSessionStructuredError{
				Type:    "provider.no-route",
				Message: "Model unavailable: e2e/missing",
			},
			phase:   agentzv1alpha1.WorkflowRunPhaseFailed,
			message: "Model unavailable: e2e/missing",
		},
		{
			name:    "interrupted",
			outcome: gatewayapi.OpencodeSessionMessageIdleOutcomeInterrupted,
			phase:   agentzv1alpha1.WorkflowRunPhaseFailed,
			message: "workflow session was interrupted",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
			h.start()
			h.idle(tt.outcome, tt.failure)
			run, err := h.reconcile()
			if err != nil {
				t.Fatal(err)
			}
			if run.Status.Phase != tt.phase || run.Status.Message != tt.message {
				t.Fatalf("status = %q %q, want %q %q", run.Status.Phase, run.Status.Message, tt.phase, tt.message)
			}
			if h.agent.prompts != 1 {
				t.Fatalf("sent %d prompts, want 1", h.agent.prompts)
			}
		})
	}
}

// TestReportedRunIsLeftAlone keeps a status reported by the agent's tool.
func TestReportedRunIsLeftAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.agent.active[run.Status.SessionID] = true
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
		status.Message = "Ticket triaged."
	})
	run, err := h.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	if ready.Reason != agentzv1alpha1.WorkflowRunReasonSucceeded || run.Status.CompletedAt == nil {
		t.Fatalf("terminal status not synced: %+v", run.Status)
	}
	if len(h.agent.interrupted) != 0 {
		t.Fatal("a reported run interrupted its session")
	}
}

// TestFinishedRunRecordsOrchestratorTokens records the tokens of the run's
// session and its subagents once the final turn ends.
func TestFinishedRunRecordsOrchestratorTokens(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.agent.transcripts[run.Status.SessionID] = `[
{"type":"user","id":"msg_1","text":"go","time":{"created":1000}},
{"type":"assistant","id":"msg_2","agent":"build","model":{"id":"m","providerID":"p"},"time":{"created":1100,"completed":2000},
 "tokens":{"input":900,"output":100,"reasoning":0,"cache":{"read":200,"write":0}},
 "content":[{"type":"tool","id":"call","name":"subagent","state":{"status":"completed","input":{},"content":[],"metadata":{"sessionID":"ses_child"}}}]}]`
	h.agent.transcripts["ses_child"] = `[
{"type":"assistant","id":"msg_3","agent":"general","model":{"id":"m","providerID":"p"},"time":{"created":1200,"completed":1900},
 "tokens":{"input":40,"output":10,"reasoning":0,"cache":{"read":0,"write":0}},"content":[]}]`
	h.agent.active[run.Status.SessionID] = true
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
	})
	run, err := h.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	if run.Status.OrchestratorTokens != nil {
		t.Fatal("recorded tokens before the final turn ended")
	}
	h.agent.active[run.Status.SessionID] = false
	for range 2 {
		run, err = h.reconcile()
		if err != nil {
			t.Fatal(err)
		}
	}
	if run.Status.OrchestratorTokens == nil || *run.Status.OrchestratorTokens != 1250 {
		t.Fatalf("orchestrator tokens = %v, want 1250", run.Status.OrchestratorTokens)
	}
	if h.agent.reads != 2 {
		t.Fatalf("read %d transcripts, want 2", h.agent.reads)
	}
}

// TestFinishedRunWithoutSessionRecordsNoTokens stops looking for a session
// that is gone.
func TestFinishedRunWithoutSessionRecordsNoTokens(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
	})
	for range 2 {
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
	}
	run, err := h.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	if run.Status.OrchestratorTokens == nil || *run.Status.OrchestratorTokens != 0 || h.agent.reads != 1 {
		t.Fatalf("orchestrator tokens = %v after %d reads, want 0 after 1", run.Status.OrchestratorTokens, h.agent.reads)
	}
}

// TestTokensAreRecordedOnlyWithinTheWindow waits for a settling session only
// within the token window after the run ends.
func TestTokensAreRecordedOnlyWithinTheWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.agent.transcripts[run.Status.SessionID] = `[]`
	h.agent.active[run.Status.SessionID] = true
	ended := metav1.NewTime(time.Now().Add(-agentzv1alpha1.WorkflowRunTokenWindow + time.Minute))
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
		status.CompletedAt = &ended
	})
	result, err := h.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: h.key})
	if err != nil || result.RequeueAfter == 0 {
		t.Fatalf("result = %+v, %v, want a requeue while the session settles", result, err)
	}

	ended = metav1.NewTime(time.Now().Add(-agentzv1alpha1.WorkflowRunTokenWindow - time.Second))
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.CompletedAt = &ended
	})
	h.agent.active[run.Status.SessionID] = false
	result, err = h.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: h.key})
	if err != nil || result != (ctrl.Result{}) {
		t.Fatalf("result = %+v, %v, want done after the window", result, err)
	}
	run, err = h.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	if run.Status.OrchestratorTokens != nil || h.agent.reads != 0 {
		t.Fatalf("orchestrator tokens = %v after %d reads, want unset after none", run.Status.OrchestratorTokens, h.agent.reads)
	}
}

// TestRecordedTokensAreKept never overwrites tokens a stale reconcile finds
// already recorded.
func TestRecordedTokensAreKept(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.agent.transcripts[run.Status.SessionID] = `[]`
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
		status.CompletedAt = new(metav1.Now())
	})
	stale := run.DeepCopy()
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.OrchestratorTokens = new(int64(1200))
	})
	if _, err := h.r.recordTokens(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	run, err := h.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	if got := run.Status.OrchestratorTokens; got == nil || *got != 1200 {
		t.Fatalf("orchestrator tokens = %v, want the recorded 1200", got)
	}
}

// TestSessionIsAdmittedOnce checks the identities that make start-up retry safe.
func TestSessionIsAdmittedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "run",
			CreationTimestamp: metav1.NewTime(time.Unix(1796061077, 0)),
		},
	})
	h.agent.loseNext = true
	run := h.start()
	created := h.agent.created[0]
	const sessionID = "ses_aut_0f8e2a4c5b6d4e7f8a9b0c1d2e3f4a5b"
	if run.Status.SessionID != sessionID || *created.Id != sessionID {
		t.Fatalf("session id = %q", run.Status.SessionID)
	}
	for id := range h.agent.admitted {
		// OpenCode orders messages by id. The id starts with the run's creation time.
		if !strings.HasPrefix(id, "msg_22d951e08000") {
			t.Fatalf("prompt id = %q", id)
		}
	}
	h.agent.active[run.Status.SessionID] = true
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	if h.agent.prompts != 1 {
		t.Fatal("an admitted prompt was sent again")
	}
}

type startFailureCase struct {
	status int
	failed bool
}

// TestSessionStartRetriesTransientFailures keeps a run pending while its agent
// is unreachable, and fails it once the agent rejects the session.
func TestSessionStartRetriesTransientFailures(t *testing.T) {
	t.Parallel()
	tests := []startFailureCase{
		{status: http.StatusBadGateway},
		{status: http.StatusTooManyRequests},
		{status: http.StatusNotFound, failed: true},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{
				ObjectMeta: metav1.ObjectMeta{Name: "run"},
				Spec:       agentzv1alpha1.WorkflowRunSpec{TimeoutSeconds: 60},
			})
			h.agent.createStatus = tt.status
			for range 2 {
				if _, err := h.reconcile(); err != nil {
					t.Fatal(err)
				}
			}
			run, err := h.reconcile()
			if tt.failed {
				ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
				rejected := ready.Reason == agentzv1alpha1.WorkflowRunReasonGatewayError
				if err != nil || run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || !rejected {
					t.Fatalf("status = %+v, err = %v", run.Status, err)
				}
				return
			}
			if err == nil || run.Status.Phase != agentzv1alpha1.WorkflowRunPhasePending {
				t.Fatalf("phase = %q, err = %v", run.Status.Phase, err)
			}
			h.agent.createStatus = 0
			run, err = h.reconcile()
			if err != nil || run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || h.agent.prompts != 1 {
				t.Fatalf("phase = %q after %d prompts, err = %v", run.Status.Phase, h.agent.prompts, err)
			}
		})
	}
}

// TestPendingRunWaitsForItsAgentToWake keeps asking a sleeping Agent for a
// session, which wakes it, and starts once it is ready.
func TestPendingRunWaitsForItsAgentToWake(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run"},
		Spec:       agentzv1alpha1.WorkflowRunSpec{TimeoutSeconds: 60},
	})
	h.agent.asleep = true
	for range 3 {
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
	}
	run, err := h.reconcile()
	if err != nil || run.Status.Phase != agentzv1alpha1.WorkflowRunPhasePending {
		t.Fatalf("phase = %q, err = %v, want Pending while the Agent wakes", run.Status.Phase, err)
	}
	run.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	if err := h.r.Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	run, err = h.reconcile()
	failed := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseFailed
	timedOut := failed && strings.HasPrefix(run.Status.Message, "The run did not start within its")
	if err != nil || !timedOut {
		t.Fatalf("status = %+v, err = %v, want a timeout before the start", run.Status, err)
	}

	h = newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.agent.asleep = true
	for range 3 {
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
	}
	h.agent.asleep = false
	run, err = h.reconcile()
	if err != nil || run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
		t.Fatalf("phase = %q, err = %v, want Running once the Agent is ready", run.Status.Phase, err)
	}
}

// TestTerminatingAgentDoesNotBlockRunFinalization allows a run to finish while its agent is being deleted.
func TestTerminatingAgentDoesNotBlockRunFinalization(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	ctx := t.Context()
	var agent agentzv1alpha1.Agent
	key := client.ObjectKey{Namespace: run.Namespace, Name: run.Spec.AgentName}
	if err := h.r.Get(ctx, key, &agent); err != nil {
		t.Fatal(err)
	}
	agent.Finalizers = []string{metav1.FinalizerDeleteDependents}
	if err := h.r.Update(ctx, &agent); err != nil {
		t.Fatal(err)
	}
	if err := h.r.Delete(ctx, &agent); err != nil {
		t.Fatal(err)
	}
	h.agent.asleep = true
	if err := h.r.Delete(ctx, run); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reconcile(); !apierrors.IsNotFound(err) {
		t.Fatalf("run still blocks foreground deletion: %v", err)
	}
}

// TestDeletingARunOfASleepingAgentAbortsOnceReady keeps the finalizer until
// the woken Agent's session is interrupted and removed.
func TestDeletingARunOfASleepingAgentAbortsOnceReady(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.agent.asleep = true
	if err := h.r.Delete(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reconcile(); err != nil {
		t.Fatalf("finalizer released the run or failed: %v", err)
	}
	h.agent.asleep = false
	if _, err := h.reconcile(); err == nil {
		t.Fatal("finalizer still holds the run")
	}
	if len(h.agent.interrupted) != 1 || len(h.agent.removed) != 1 {
		t.Fatalf("interrupted %v, removed %v", h.agent.interrupted, h.agent.removed)
	}
}

// TestUnreadableOutcomeIsRetried never guesses an outcome it could not read.
func TestUnreadableOutcomeIsRetried(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()
	h.agent.listStatus = http.StatusBadGateway
	run, err := h.reconcile()
	if err == nil || run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
		t.Fatalf("phase = %q, err = %v", run.Status.Phase, err)
	}
}

// TestLateReconcileKeepsSessionFailure reports why the session failed even
// when the controller first sees it after the deadline.
func TestLateReconcileKeepsSessionFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run"},
		Spec:       agentzv1alpha1.WorkflowRunSpec{TimeoutSeconds: 60},
	})
	run := h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeFailed, &gatewayapi.OpencodeSessionStructuredError{
		Type:    "provider.auth",
		Message: "Provider request failed with HTTP 403: external authorization failed",
		Status:  new(403),
	})
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.StartedAt = &metav1.Time{Time: time.Now().Add(-time.Hour)}
	})
	run, err := h.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	want := "The model provider refused access. Check the provider's credentials in Inference providers and that the Agent's sandbox allows this model."
	failed := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseFailed &&
		ready.Reason == agentzv1alpha1.WorkflowRunReasonFailed
	if !failed || run.Status.Message != want {
		t.Fatalf("status = %q %q %q, want Failed %q", run.Status.Phase, ready.Reason, run.Status.Message, want)
	}
}

// TestTimeoutInterruptsSession cancels the session's background work and
// confirms the cancellation only once the session settles.
func TestTimeoutInterruptsSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run"},
		Spec:       agentzv1alpha1.WorkflowRunSpec{TimeoutSeconds: 60},
	})
	run := h.start()
	// The session waits for a background subagent. Interrupting it alone
	// would leave the child running.
	h.subagent(gatewayapi.OpencodeJobStatusRunning)
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.StartedAt = &metav1.Time{Time: time.Now().Add(-time.Hour)}
		status.Nodes = []agentzv1alpha1.WorkflowRunNodeStatus{{
			Name:  "collect",
			Phase: agentzv1alpha1.WorkflowRunNodePhaseRunning,
		}}
	})
	run, err := h.reconcile()
	confirmed := apimeta.IsStatusConditionTrue(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionSessionAborted)
	if err == nil || confirmed {
		t.Fatal("cancellation confirmed while the cancelled job's notice is pending")
	}
	if len(h.agent.cancelled) != 1 {
		t.Fatalf("cancelled jobs %v", h.agent.cancelled)
	}
	delete(h.agent.jobs, "job_child")
	run, err = h.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	aborted := apimeta.IsStatusConditionTrue(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionSessionAborted)
	failed := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseFailed
	timedOut := failed && ready.Reason == agentzv1alpha1.WorkflowRunReasonTimedOut
	if !timedOut || !aborted || run.Status.Nodes[0].Phase != agentzv1alpha1.WorkflowRunNodePhaseFailed {
		t.Fatalf("status = %+v", run.Status)
	}
	if len(h.agent.interrupted) != 2 || len(h.agent.cancelled) != 1 {
		t.Fatalf("interrupted %v, cancelled %v", h.agent.interrupted, h.agent.cancelled)
	}
}

// TestBackgroundWorkKeepsRunOpen waits for subagents and their reports, because
// a v2 session goes idle while its background subagents still run. A turn an
// agent restart cut short is left to OpenCode, which resumes it on start.
func TestBackgroundWorkKeepsRunOpen(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	stages := []func(){
		func() { h.subagent(gatewayapi.OpencodeJobStatusRunning) },
		func() { h.subagent(gatewayapi.OpencodeJobStatusCompleted) },
		func() {
			delete(h.agent.jobs, "job_child")
			h.agent.suspended[run.Status.SessionID] = true
		},
	}
	for _, stage := range stages {
		stage()
		run, err := h.reconcile()
		if err != nil {
			t.Fatal(err)
		}
		if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || len(h.resumes()) != 0 {
			t.Fatalf("phase = %q after %d resumes while background work is pending", run.Status.Phase, len(h.resumes()))
		}
	}
	h.agent.suspended[run.Status.SessionID] = false
	run, err := h.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || len(h.resumes()) != 1 {
		t.Fatalf("phase = %q after %d resumes, want one", run.Status.Phase, len(h.resumes()))
	}
}

type deleteSessionCase struct {
	name     string
	delivery *agentzv1alpha1.WorkflowDelivery
	removed  int
}

// TestDeleteCleansSession removes owned sessions. A conversation keeps bound ones.
func TestDeleteCleansSession(t *testing.T) {
	t.Parallel()
	tests := []deleteSessionCase{
		{name: "owned", removed: 1},
		{
			name:     "bound to a conversation",
			delivery: &agentzv1alpha1.WorkflowDelivery{SessionID: "ses_conversation"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{
				ObjectMeta: metav1.ObjectMeta{Name: "run"},
				Spec:       agentzv1alpha1.WorkflowRunSpec{Delivery: tt.delivery},
			})
			run := h.start()
			h.agent.active[run.Status.SessionID] = true
			if err := h.r.Delete(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			if _, err := h.reconcile(); err == nil {
				t.Fatal("deleted run still exists")
			}
			if len(h.agent.interrupted) != 1 || len(h.agent.removed) != tt.removed {
				t.Fatalf("interrupted %v, removed %v", h.agent.interrupted, h.agent.removed)
			}
			// The conversation may still point at a bound run's files.
			if h.agent.files["runs/run"] != (tt.removed == 0) {
				t.Fatalf("run directory kept = %v, want %v", h.agent.files["runs/run"], tt.removed == 0)
			}
		})
	}
}

type runDirectoryCase struct {
	name     string
	delivery *agentzv1alpha1.WorkflowDelivery
	existing []string
	location string
}

// TestRunSessionWorksInItsDirectory keeps concurrent runs of one Agent from
// sharing a working directory.
func TestRunSessionWorksInItsDirectory(t *testing.T) {
	t.Parallel()
	tests := []runDirectoryCase{
		{name: "first run", location: "/home/agentz/runs/run"},
		{
			name:     "restarted start",
			existing: []string{"runs", "runs/run"},
			location: "/home/agentz/runs/run",
		},
		// OpenCode places a child session at its parent's location.
		{
			name:     "bound to a conversation",
			delivery: &agentzv1alpha1.WorkflowDelivery{SessionID: "ses_conversation"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{
				ObjectMeta: metav1.ObjectMeta{Name: "run"},
				Spec:       agentzv1alpha1.WorkflowRunSpec{Delivery: tt.delivery},
			})
			for _, name := range tt.existing {
				h.agent.files[name] = true
			}
			h.start()
			if !h.agent.files["runs/run"] {
				t.Fatalf("run directory missing: %v", h.agent.files)
			}
			var location string
			if created := h.agent.created[0]; created.Location != nil {
				location = created.Location.Directory
			}
			if location != tt.location {
				t.Fatalf("session location = %q, want %q", location, tt.location)
			}
		})
	}
}

// resumes returns the continuations OpenCode admitted, oldest first.
func (h *harness) resumes() []gatewayapi.SessionSyntheticJSONRequestBody {
	var bodies []gatewayapi.SessionSyntheticJSONRequestBody
	for _, n := range h.agent.notifications {
		if n.body.Metadata == nil {
			bodies = append(bodies, n.body)
		}
	}
	return bodies
}

// TestStoppedRunIsResumed asks an agent that ended its turn without reporting
// the run's outcome to continue, a few times, then ends the run Unacked.
func TestStoppedRunIsResumed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	for i := 1; i <= 3; i++ {
		run := h.mustReconcile()
		resumes := h.resumes()
		running := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning
		if !running || len(resumes) != i || len(run.Status.Resumes) != i {
			t.Fatalf("resume %d: phase %q, sent %d, recorded %v", i, run.Status.Phase, len(resumes), run.Status.Resumes)
		}
		last := resumes[i-1]
		queued := *last.Id == run.Status.Resumes[i-1] && *last.Delivery == gatewayapi.OpencodeSessionInboxDeliveryQueue
		if !queued {
			t.Fatalf("resume %d = %+v %q", i, last, last.Text)
		}
	}
	run := h.mustReconcile()
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	unacked := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseUnacked &&
		ready.Reason == agentzv1alpha1.WorkflowRunReasonUnacked
	reported := run.Status.Message == "The agent stopped without reporting a result."
	if !unacked || !reported || len(h.resumes()) != 3 {
		t.Fatalf("status = %q %q %q after %d resumes", run.Status.Phase, ready.Reason, run.Status.Message, len(h.resumes()))
	}
	if h.agent.prompts != 1 {
		t.Fatalf("sent %d prompts, want 1", h.agent.prompts)
	}
}

// TestRestartedSessionIsResumed continues a run whose first turn the agent's
// restart cut short. OpenCode records no outcome for that turn.
func TestRestartedSessionIsResumed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()
	run := h.mustReconcile()
	running := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning
	if !running || h.agent.prompts != 1 || len(h.resumes()) != 1 {
		t.Fatalf("phase %q after %d prompts and %d resumes", run.Status.Phase, h.agent.prompts, len(h.resumes()))
	}
}

// TestUnadmittedMessagesAreResent resends a prompt or continuation that never
// reached OpenCode under its own id. That happens after a lost request, or after
// a manager restart between claiming and sending the message.
func TestUnadmittedMessagesAreResent(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()
	clear(h.agent.admitted)
	run := h.mustReconcile()
	if h.agent.prompts != 2 || len(h.agent.admitted) != 1 || len(h.resumes()) != 0 {
		t.Fatalf("sent %d prompts, %d resumes", h.agent.prompts, len(h.resumes()))
	}
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Resumes = []string{"msg_claimed"}
	})
	run = h.mustReconcile()
	resumes := h.resumes()
	if len(resumes) != 1 || *resumes[0].Id != "msg_claimed" || len(run.Status.Resumes) != 1 {
		t.Fatalf("resumes %+v, recorded %v", resumes, run.Status.Resumes)
	}
	run = h.mustReconcile()
	if len(h.resumes()) != 2 || len(run.Status.Resumes) != 2 || h.agent.prompts != 2 {
		t.Fatalf("sent %d resumes and %d prompts, recorded %v", len(h.resumes()), h.agent.prompts, run.Status.Resumes)
	}
}

// TestExpiredRunIsNotResumed ends a run past its deadline instead of asking
// its agent to continue.
func TestExpiredRunIsNotResumed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run"},
		Spec:       agentzv1alpha1.WorkflowRunSpec{TimeoutSeconds: 60},
	})
	run := h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.StartedAt = &metav1.Time{Time: time.Now().Add(-time.Hour)}
	})
	run = h.mustReconcile()
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	failed := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseFailed
	timedOut := failed && ready.Reason == agentzv1alpha1.WorkflowRunReasonTimedOut
	if !timedOut || len(h.resumes()) != 0 {
		t.Fatalf("status %q %q after %d resumes", run.Status.Phase, ready.Reason, len(h.resumes()))
	}
}

// TestTerminalDeliveryWakesSleepingAgent wakes the Agent whose conversation
// awaits a finished run's result instead of waiting for it to wake.
func TestTerminalDeliveryWakesSleepingAgent(t *testing.T) {
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run"},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			Delivery: &agentzv1alpha1.WorkflowDelivery{SessionID: "target"},
		},
		Status: agentzv1alpha1.WorkflowRunStatus{
			Phase:     agentzv1alpha1.WorkflowRunPhaseSucceeded,
			SessionID: "source",
		},
	})
	agent := &agentzv1alpha1.Agent{}
	key := client.ObjectKey{Namespace: testNamespace, Name: "agent"}
	if err := h.r.Get(t.Context(), key, agent); err != nil {
		t.Fatal(err)
	}
	agent.Status.Conditions = []metav1.Condition{{
		Type:   agentzv1alpha1.ConditionTypeReady.String(),
		Status: metav1.ConditionFalse,
		Reason: agentzv1alpha1.ReasonAsleep,
	}}
	if err := h.r.Update(t.Context(), agent); err != nil {
		t.Fatal(err)
	}
	kube := kubefake.NewClientset(&coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: testNamespace,
			Name:      "agent" + agentzv1alpha1.AgentActivityLeaseSuffix,
		},
	})
	h.r.Agents = agentexec.Local{
		Leases:    kube.CoordinationV1(),
		Resources: h.cluster,
		Activity:  &agentexec.Activity{},
	}
	result, err := h.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: h.key})
	if err != nil || result.RequeueAfter != runRequeueInterval {
		t.Fatalf("sleeping agent: result %v, error %v", result, err)
	}
	lease, err := kube.CoordinationV1().Leases(testNamespace).Get(
		t.Context(), "agent"+agentzv1alpha1.AgentActivityLeaseSuffix, metav1.GetOptions{},
	)
	if err != nil || lease.Spec.RenewTime == nil {
		t.Fatalf("agent was not woken: lease %v, error %v", lease, err)
	}
}

// TestDeletedSessionFailsRun ends a run whose session was deleted, whether it
// has steps outstanding or not, without waiting for a timeout it may not have.
func TestDeletedSessionFailsRun(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{"no steps": false, "steps": true}
	for name, withSteps := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
			run := h.start()
			if withSteps {
				wf := h.batch(run, "a", "b")
				h.step(wf, "a", wfv1.NodeSucceeded)
			}
			h.agent.deleted = true
			run = h.mustReconcile()
			ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
			failed := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseFailed
			if !failed || ready.Reason != agentzv1alpha1.WorkflowRunReasonFailed {
				t.Fatalf("phase %q, reason %q: %s", run.Status.Phase, ready.Reason, run.Status.Message)
			}
			if run.Status.Message != sessionDeleted || h.agent.synthetics != 0 {
				t.Fatalf("message %q after %d notifications", run.Status.Message, h.agent.synthetics)
			}
			aborted := apimeta.IsStatusConditionTrue(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionSessionAborted)
			if !aborted {
				t.Fatalf("session abort pending: %v", run.Status.Conditions)
			}
		})
	}
}

// TestSkippedRunEndsWithItsReason ends a run recorded for a skipped tick as
// Failed with reason Skipped, without starting a session, and keeps its
// message current as its streak grows.
func TestSkippedRunEndsWithItsReason(t *testing.T) {
	t.Parallel()
	reason := "Skipped this run because the previous run, digest-1, was still going when it was due."
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "run",
			Annotations: map[string]string{agentzv1alpha1.WorkflowRunAnnotationSkipped: reason},
		},
	})
	run := h.mustReconcile()
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || ready.Reason != agentzv1alpha1.WorkflowRunReasonSkipped {
		t.Fatalf("phase %q, conditions %v", run.Status.Phase, run.Status.Conditions)
	}
	if run.Status.Message != reason || run.Status.SessionID != "" || len(h.agent.created) != 0 {
		t.Fatalf("message %q, session %q", run.Status.Message, run.Status.SessionID)
	}

	// Later ticks of the streak extend the ended run's message.
	later := "Later runs due up to Mon 21 Dec 11:00 UTC were skipped too."
	run.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkippedLater] = later
	if err := h.cluster.Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	if run = h.mustReconcile(); run.Status.Message != reason+" "+later {
		t.Fatalf("message %q", run.Status.Message)
	}
}

// TestScheduledRunPromptCarriesBaseline shows a scheduled run what the
// previous run observed, so the run itself decides whether anything changed.
func TestScheduledRunPromptCarriesBaseline(t *testing.T) {
	t.Parallel()
	prompt := func(run *agentzv1alpha1.WorkflowRun) string {
		t.Helper()
		request, err := buildPromptRequest(run, &gatewayapi.Workflow{})
		if err != nil {
			t.Fatal(err)
		}
		return request.Text
	}
	run := &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "digest-1"}}
	if manual := prompt(run); strings.Contains(manual, "observation") {
		t.Fatalf("manual run prompt mentions observations:\n%s", manual)
	}
	run.Spec.ScheduleRef = &corev1.LocalObjectReference{Name: "digest"}
	first := prompt(run)
	if !strings.Contains(first, "this run sets the baseline") || strings.Contains(first, "quiet true") {
		t.Fatalf("first scheduled run prompt:\n%s", first)
	}
	run.Spec.Baseline = "newest issue #77012"
	later := prompt(run)
	if !strings.Contains(later, "\n\nnewest issue #77012\n\n") || !strings.Contains(later, "quiet true") {
		t.Fatalf("later scheduled run prompt:\n%s", later)
	}
}

// TestOnlyContinuedRunNamesAnotherRun points a run at the one it continues and
// tells every other run nothing about earlier work.
func TestOnlyContinuedRunNamesAnotherRun(t *testing.T) {
	t.Parallel()
	run := &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "report-2"}}
	for _, continues := range []string{"", "report-1"} {
		run.Annotations = map[string]string{agentzv1alpha1.WorkflowRunAnnotationContinues: continues}
		request, err := buildPromptRequest(run, &gatewayapi.Workflow{})
		if err != nil {
			t.Fatal(err)
		}
		named := strings.Contains(request.Text, "This run continues run")
		if named != (continues != "") {
			t.Errorf("continuing %q, prompt:\n%s", continues, request.Text)
		}
	}
}
