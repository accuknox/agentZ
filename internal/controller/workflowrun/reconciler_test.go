package workflowrun

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const testNamespace = "ws-test"

// agentStarted is when the agent's OpenCode last started.
var agentStarted = time.Now().Add(-time.Minute).Truncate(time.Second)

// v2Agent fakes the OpenCode v2 routes the gateway proxies for workflow runs.
// Sessions never execute on their own: tests set active and outcomes.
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
	inbox        []time.Time
	cancelled    []string

	synthetics    int
	notifications []notification
	loseSynthetic bool

	// files holds the directories under the agent home, relative to it.
	files map[string]bool
}

func (a *v2Agent) CreateAgentDirectoryWithResponse(_ context.Context, _ gatewayapi.AgentNamePath, body gatewayapi.CreateAgentDirectoryJSONRequestBody, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.CreateAgentDirectoryResp, error) {
	switch parent := path.Dir(body.Path); {
	case a.files[body.Path]:
		return &gatewayapi.CreateAgentDirectoryResp{HTTPResponse: reply(http.StatusConflict)}, nil
	case parent != "." && !a.files[parent]:
		return &gatewayapi.CreateAgentDirectoryResp{HTTPResponse: reply(http.StatusNotFound)}, nil
	}
	a.files[body.Path] = true
	return &gatewayapi.CreateAgentDirectoryResp{HTTPResponse: reply(http.StatusCreated)}, nil
}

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

func (a *v2Agent) SessionCreateWithResponse(_ context.Context, _ string, body gatewayapi.SessionCreateJSONRequestBody, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionCreateResp, error) {
	if a.createStatus != 0 {
		return &gatewayapi.SessionCreateResp{HTTPResponse: reply(a.createStatus)}, nil
	}
	a.created = append(a.created, body)
	response := &gatewayapi.SessionCreateResp{HTTPResponse: reply(http.StatusOK)}
	response.JSON200 = &struct {
		Data gatewayapi.OpencodeSessionInfo `json:"data"`
	}{Data: gatewayapi.OpencodeSessionInfo{Id: *body.Id}}
	return response, nil
}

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
	response.JSON200 = &struct {
		Data gatewayapi.OpencodeSessionInboxUser `json:"data"`
	}{}
	return response, nil
}

func (a *v2Agent) SessionActiveWithResponse(context.Context, string, ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionActiveResp, error) {
	response := &gatewayapi.SessionActiveResp{HTTPResponse: reply(http.StatusOK)}
	response.JSON200 = &struct {
		Data map[string]gatewayapi.OpencodeSessionActive `json:"data"`
	}{Data: map[string]gatewayapi.OpencodeSessionActive{}}
	for id, running := range a.active {
		if running {
			response.JSON200.Data[id] = gatewayapi.OpencodeSessionActive{Type: "running"}
		}
	}
	return response, nil
}

func (a *v2Agent) SessionMessageListWithResponse(_ context.Context, _ string, sessionID gatewayapi.OpencodeSessionID, params *gatewayapi.SessionMessageListParams, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionMessageListResp, error) {
	if a.listStatus != 0 {
		return &gatewayapi.SessionMessageListResp{HTTPResponse: reply(a.listStatus)}, nil
	}
	if params.Type == nil || *params.Type != "idle" {
		return nil, errors.New("only idle messages are faked")
	}
	page := &gatewayapi.OpencodeSessionMessagesResponse{Data: []gatewayapi.OpencodeSessionMessageInfo{}}
	if outcome, ok := a.outcomes[sessionID]; ok {
		var message gatewayapi.OpencodeSessionMessageInfo
		if err := message.FromOpencodeSessionMessageIdle(outcome); err != nil {
			return nil, err
		}
		page.Data = append(page.Data, message)
	}
	return &gatewayapi.SessionMessageListResp{HTTPResponse: reply(http.StatusOK), JSON200: page}, nil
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

func (a *v2Agent) SessionInterruptWithResponse(_ context.Context, _ string, sessionID gatewayapi.OpencodeSessionID, _ *gatewayapi.SessionInterruptParams, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionInterruptResp, error) {
	a.interrupted = append(a.interrupted, sessionID)
	a.active[sessionID] = false
	return &gatewayapi.SessionInterruptResp{
		HTTPResponse: reply(http.StatusOK),
		JSON200:      &gatewayapi.OpencodeSessionInterruptResponse{Interrupted: true},
	}, nil
}

func (a *v2Agent) SessionRemoveWithResponse(_ context.Context, _ string, sessionID gatewayapi.OpencodeSessionID, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionRemoveResp, error) {
	a.removed = append(a.removed, sessionID)
	return &gatewayapi.SessionRemoveResp{HTTPResponse: reply(http.StatusNoContent)}, nil
}

func (a *v2Agent) ExperimentalJobListWithResponse(_ context.Context, _ string, params *gatewayapi.ExperimentalJobListParams, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.ExperimentalJobListResp, error) {
	response := &gatewayapi.ExperimentalJobListResp{HTTPResponse: reply(http.StatusOK)}
	response.JSON200 = &struct {
		Data []gatewayapi.OpencodeJobInfo `json:"data"`
	}{Data: []gatewayapi.OpencodeJobInfo{}}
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

func (a *v2Agent) SessionInboxListWithResponse(context.Context, string, gatewayapi.OpencodeSessionID, ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionInboxListResp, error) {
	response := &gatewayapi.SessionInboxListResp{HTTPResponse: reply(http.StatusOK)}
	response.JSON200 = &struct {
		Data []gatewayapi.OpencodeSessionInboxInfo `json:"data"`
	}{Data: make([]gatewayapi.OpencodeSessionInboxInfo, len(a.inbox))}
	for i, created := range a.inbox {
		item := gatewayapi.OpencodeSessionInboxSynthetic{Delivery: gatewayapi.OpencodeSessionInboxDeliveryQueue}
		item.Time.Created = float64(created.UnixMilli())
		if err := response.JSON200.Data[i].FromOpencodeSessionInboxSynthetic(item); err != nil {
			return nil, err
		}
	}
	return response, nil
}

func (a *v2Agent) DeliverWorkflowSessionWithResponse(context.Context, string, string, string, ...gatewayapi.RequestEditorFn) (*gatewayapi.DeliverWorkflowSessionResp, error) {
	return &gatewayapi.DeliverWorkflowSessionResp{HTTPResponse: reply(http.StatusNoContent)}, nil
}

type harness struct {
	t     *testing.T
	agent *v2Agent
	r     *Reconciler
	key   client.ObjectKey
}

func newHarness(t *testing.T, run *agentzv1alpha1.WorkflowRun) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(wfv1.AddToScheme(scheme))
	utilruntime.Must(kueue.AddToScheme(scheme))
	run.Namespace, run.UID = testNamespace, "0f8e2a4c-5b6d-4e7f-8a9b-0c1d2e3f4a5b"
	if run.CreationTimestamp.IsZero() {
		run.CreationTimestamp = metav1.NewTime(time.Now().Truncate(time.Second))
	}
	run.Spec.AgentName, run.Spec.WorkflowName = "agent", "triage"
	objects := []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   testNamespace,
			Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: testNamespace},
		}},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: testNamespace},
			Spec:       agentzv1alpha1.WorkspaceSpec{Type: agentzv1alpha1.WorkspaceTypeGeneral},
		},
		&agentzv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: testNamespace},
			Spec: agentzv1alpha1.AgentSpec{SandboxRef: agentzv1alpha1.ResourceReference{
				Name: "sandbox", Scope: agentzv1alpha1.ResourceScopeWorkspace,
			}},
		},
		&agentzv1alpha1.Sandbox{ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: testNamespace}},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "agent-0", Namespace: testNamespace, Labels: map[string]string{
				"app.kubernetes.io/name": "agentz-agent", agentzv1alpha1.AgentLabel: "agent",
			}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "agent",
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(agentStarted)}},
			}}},
		},
		run,
	}
	agent := &v2Agent{
		admitted: map[string]string{},
		active:   map[string]bool{},
		outcomes: map[string]gatewayapi.OpencodeSessionMessageIdle{},
		jobs:     map[string]gatewayapi.OpencodeJobInfo{},
		files:    map[string]bool{},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&agentzv1alpha1.WorkflowRun{}, &corev1.Pod{}).Build()
	return &harness{
		t:     t,
		agent: agent,
		r:     &Reconciler{Client: c, APIReader: c, GatewayClient: agent, TokenPath: t.TempDir() + "/token"},
		key:   client.ObjectKeyFromObject(run),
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
		Id: "job_child", Kind: "subagent", Status: status, SessionID: *h.agent.created[0].Id, ChildSessionID: new("ses_child"),
		Time: gatewayapi.OpencodeJobTime{Started: float64(time.Now().UnixMilli())},
	}
}

// shell adds a background shell job started at started.
func (h *harness) shell(started time.Time) {
	h.agent.jobs["job_shell"] = gatewayapi.OpencodeJobInfo{
		Id: "job_shell", Kind: "shell", Status: gatewayapi.OpencodeJobStatusRunning, SessionID: *h.agent.created[0].Id,
		Time: gatewayapi.OpencodeJobTime{Started: float64(started.UnixMilli())},
	}
}

func (h *harness) idle(outcome gatewayapi.OpencodeSessionMessageIdleOutcome, failure *gatewayapi.OpencodeSessionStructuredError) {
	session := h.agent.created[0].Id
	h.agent.outcomes[*session] = gatewayapi.OpencodeSessionMessageIdle{Type: "idle", Outcome: outcome, Error: failure}
}

func TestRunOutcome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		outcome gatewayapi.OpencodeSessionMessageIdleOutcome
		failure *gatewayapi.OpencodeSessionStructuredError
		phase   agentzv1alpha1.WorkflowRunPhase
		message string
	}{
		{
			name:    "provider has no such endpoint",
			outcome: gatewayapi.OpencodeSessionMessageIdleOutcomeFailed,
			failure: &gatewayapi.OpencodeSessionStructuredError{
				Type:    "provider.invalid-request",
				Message: "request does not match the API contract; correct the listed fields and retry",
				Status:  new(404),
			},
			phase:   agentzv1alpha1.WorkflowRunPhaseFailed,
			message: "The model provider has no endpoint or model at its configured address. Check the provider's base URL and model ID in Inference providers.",
		},
		{
			name:    "provider rate limit",
			outcome: gatewayapi.OpencodeSessionMessageIdleOutcomeFailed,
			failure: &gatewayapi.OpencodeSessionStructuredError{Type: "provider.rate-limit", Message: "Rate limit reached for gpt-x", Status: new(429)},
			phase:   agentzv1alpha1.WorkflowRunPhaseFailed,
			message: "The model provider is limiting requests. Wait a moment, then try again.",
		},
		{
			name:    "model unavailable",
			outcome: gatewayapi.OpencodeSessionMessageIdleOutcomeFailed,
			failure: &gatewayapi.OpencodeSessionStructuredError{Type: "provider.no-route", Message: "Model unavailable: e2e/missing"},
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
	if err := h.r.patchStatus(t.Context(), run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
		status.Message = "Ticket triaged."
	}); err != nil {
		t.Fatal(err)
	}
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

// TestSessionIsAdmittedOnce checks the identities that make start-up retry safe.
func TestSessionIsAdmittedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run", CreationTimestamp: metav1.NewTime(time.Unix(1796061077, 0))},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			Model: &agentzv1alpha1.WorkflowRunModel{ProviderID: "provider", ModelID: "model", Variant: "high"},
		},
	})
	h.agent.loseNext = true
	run := h.start()
	created := h.agent.created[0]
	if run.Status.SessionID != "ses_aut_0f8e2a4c5b6d4e7f8a9b0c1d2e3f4a5b" || *created.Id != run.Status.SessionID {
		t.Fatalf("session id = %q", run.Status.SessionID)
	}
	if created.Model.Id != "model" || *created.Model.Variant != "high" || created.Permissions == nil {
		t.Fatalf("session settings not applied: %+v", created)
	}
	// The session links back to its run.
	if tags := *created.Metadata; tags["agentz.dev/workflow"] != "triage" || tags["agentz.dev/workflow-run"] != "run" {
		t.Fatalf("session metadata = %v", tags)
	}
	for id := range h.agent.admitted {
		// OpenCode orders messages by id; the run's creation time leads it.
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

// TestSessionStartRetriesTransientFailures keeps a run pending while its agent
// is unreachable, and fails it once the agent rejects the session.
func TestSessionStartRetriesTransientFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status int
		failed bool
	}{
		{status: http.StatusBadGateway},
		{status: http.StatusServiceUnavailable},
		{status: http.StatusTooManyRequests},
		{status: http.StatusNotFound, failed: true},
		{status: http.StatusBadRequest, failed: true},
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
				if err != nil || run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || ready.Reason != agentzv1alpha1.WorkflowRunReasonGatewayError {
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

// TestUnreachableAgentTimesOutPendingRun bounds start retries by the run timeout.
func TestUnreachableAgentTimesOutPendingRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run"},
		Spec:       agentzv1alpha1.WorkflowRunSpec{TimeoutSeconds: 60},
	})
	h.agent.createStatus = http.StatusBadGateway
	for range 2 {
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
	}
	run, err := h.reconcile()
	if err == nil || run.Status.Phase != agentzv1alpha1.WorkflowRunPhasePending {
		t.Fatalf("phase = %q, err = %v", run.Status.Phase, err)
	}
	run.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	if err := h.r.Update(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	run, err = h.reconcile()
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	if err != nil || run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || ready.Reason != agentzv1alpha1.WorkflowRunReasonTimedOut {
		t.Fatalf("status = %+v, err = %v", run.Status, err)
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
	if err := h.r.patchStatus(t.Context(), run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.StartedAt = &metav1.Time{Time: time.Now().Add(-time.Hour)}
	}); err != nil {
		t.Fatal(err)
	}
	run, err := h.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	want := "The model provider refused access. Check the provider's credentials in Inference providers and that the Agent's sandbox allows this model."
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || ready.Reason != agentzv1alpha1.WorkflowRunReasonFailed || run.Status.Message != want {
		t.Fatalf("status = %q %q %q, want Failed %q", run.Status.Phase, ready.Reason, run.Status.Message, want)
	}
}

func TestTimeoutInterruptsSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run"},
		Spec:       agentzv1alpha1.WorkflowRunSpec{TimeoutSeconds: 60},
	})
	run := h.start()
	// The session waits for a background subagent; interrupting it alone
	// would leave the child running.
	h.subagent(gatewayapi.OpencodeJobStatusRunning)
	if err := h.r.patchStatus(t.Context(), run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.StartedAt = &metav1.Time{Time: time.Now().Add(-time.Hour)}
		status.Nodes = []agentzv1alpha1.WorkflowRunNodeStatus{{Name: "collect", Phase: agentzv1alpha1.WorkflowRunNodePhaseRunning}}
	}); err != nil {
		t.Fatal(err)
	}
	run, err := h.reconcile()
	if err == nil || apimeta.IsStatusConditionTrue(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionSessionAborted) {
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
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || ready.Reason != agentzv1alpha1.WorkflowRunReasonTimedOut || !aborted ||
		run.Status.Nodes[0].Phase != agentzv1alpha1.WorkflowRunNodePhaseFailed {
		t.Fatalf("status = %+v", run.Status)
	}
	if len(h.agent.interrupted) != 2 || len(h.agent.cancelled) != 1 {
		t.Fatalf("interrupted %v, cancelled %v", h.agent.interrupted, h.agent.cancelled)
	}
}

// TestBackgroundWorkKeepsRunOpen waits for subagents and their reports: a v2
// session goes idle while its background subagents still run.
func TestBackgroundWorkKeepsRunOpen(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	stages := []func(){
		func() { h.subagent(gatewayapi.OpencodeJobStatusRunning) },
		func() { h.subagent(gatewayapi.OpencodeJobStatusCompleted) },
		func() { delete(h.agent.jobs, "job_child"); h.agent.inbox = []time.Time{time.Now()} },
	}
	for _, stage := range stages {
		stage()
		run, err := h.reconcile()
		if err != nil {
			t.Fatal(err)
		}
		if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
			t.Fatalf("phase = %q while background work is pending", run.Status.Phase)
		}
	}
	h.agent.inbox = nil
	run, err := h.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || len(h.resumes()) != 1 {
		t.Fatalf("phase = %q after %d resumes, want one", run.Status.Phase, len(h.resumes()))
	}
}

// TestDeleteCleansSession removes owned sessions; a conversation keeps bound ones.
func TestDeleteCleansSession(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		delivery *agentzv1alpha1.WorkflowDelivery
		removed  int
	}{
		{name: "owned", removed: 1},
		{name: "bound to a conversation", delivery: &agentzv1alpha1.WorkflowDelivery{SessionID: "ses_conversation"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{
				ObjectMeta: metav1.ObjectMeta{Name: "run"},
				Spec:       agentzv1alpha1.WorkflowRunSpec{Delivery: tt.delivery},
			})
			run := h.start()
			if tt.delivery != nil && *h.agent.created[0].ParentID != tt.delivery.SessionID {
				t.Fatal("bound session is not a child of its conversation")
			}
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

// TestRunSessionWorksInItsDirectory keeps concurrent runs of one Agent from
// sharing a working directory.
func TestRunSessionWorksInItsDirectory(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		delivery *agentzv1alpha1.WorkflowDelivery
		existing []string
		location string
	}{
		{name: "first run", location: "/home/agentz/runs/run"},
		{name: "after other runs", existing: []string{"runs", "runs/other"}, location: "/home/agentz/runs/run"},
		{name: "restarted start", existing: []string{"runs", "runs/run"}, location: "/home/agentz/runs/run"},
		// OpenCode places a child session at its parent's location.
		{name: "bound to a conversation", delivery: &agentzv1alpha1.WorkflowDelivery{SessionID: "ses_conversation"}},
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
		if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || len(resumes) != i || len(run.Status.Resumes) != i {
			t.Fatalf("resume %d: phase %q, sent %d, recorded %v", i, run.Status.Phase, len(resumes), run.Status.Resumes)
		}
		last := resumes[i-1]
		if *last.Id != run.Status.Resumes[i-1] || *last.Delivery != gatewayapi.OpencodeSessionInboxDeliveryQueue ||
			!strings.Contains(last.Text, "set_workflowrun_status") {
			t.Fatalf("resume %d = %+v %q", i, last, last.Text)
		}
	}
	run := h.mustReconcile()
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseUnacked || ready.Reason != agentzv1alpha1.WorkflowRunReasonUnacked ||
		run.Status.Message != "The agent stopped without reporting a result." || len(h.resumes()) != 3 {
		t.Fatalf("status = %q %q %q after %d resumes", run.Status.Phase, ready.Reason, run.Status.Message, len(h.resumes()))
	}
	if h.agent.prompts != 1 {
		t.Fatalf("sent %d prompts, want 1", h.agent.prompts)
	}
}

// TestRestartedSessionIsResumed continues a run whose first turn the agent's
// restart cut short: OpenCode records no outcome for it.
func TestRestartedSessionIsResumed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()
	run := h.mustReconcile()
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || h.agent.prompts != 1 || len(h.resumes()) != 1 {
		t.Fatalf("phase %q after %d prompts and %d resumes", run.Status.Phase, h.agent.prompts, len(h.resumes()))
	}
}

// TestUnadmittedMessagesAreResent resends, under its id, a prompt or
// continuation that never reached OpenCode, as after a lost request or a
// manager restart between claiming and sending it.
func TestUnadmittedMessagesAreResent(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	clear(h.agent.admitted)
	run = h.mustReconcile()
	if h.agent.prompts != 2 || len(h.agent.admitted) != 1 || len(h.resumes()) != 0 {
		t.Fatalf("sent %d prompts, %d resumes", h.agent.prompts, len(h.resumes()))
	}
	if err := h.r.patchStatus(t.Context(), run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Resumes = []string{"msg_claimed"}
	}); err != nil {
		t.Fatal(err)
	}
	run = h.mustReconcile()
	if resumes := h.resumes(); len(resumes) != 1 || *resumes[0].Id != "msg_claimed" || len(run.Status.Resumes) != 1 {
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
	if err := h.r.patchStatus(t.Context(), run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.StartedAt = &metav1.Time{Time: time.Now().Add(-time.Hour)}
	}); err != nil {
		t.Fatal(err)
	}
	run = h.mustReconcile()
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || ready.Reason != agentzv1alpha1.WorkflowRunReasonTimedOut || len(h.resumes()) != 0 {
		t.Fatalf("status %q %q after %d resumes", run.Status.Phase, ready.Reason, len(h.resumes()))
	}
}

// TestStrandedWorkIsResumed continues a run whose agent restarted while the
// session had background work or a queued message: the stopped OpenCode
// process never finishes its jobs, and nothing wakes the session for its
// inbox.
func TestStrandedWorkIsResumed(t *testing.T) {
	t.Parallel()
	before := agentStarted.Add(-time.Second)
	tests := []struct {
		name    string
		strand  func(h *harness)
		resumes int
	}{
		{name: "background job of the stopped agent", strand: func(h *harness) { h.shell(before) }, resumes: 1},
		{name: "queued message of the stopped agent", strand: func(h *harness) { h.agent.inbox = []time.Time{before} }, resumes: 1},
		{name: "background job of the running agent", strand: func(h *harness) { h.shell(agentStarted) }},
		{name: "queued message of the running agent", strand: func(h *harness) { h.agent.inbox = []time.Time{agentStarted} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
			h.start()
			h.agent.notifications = nil
			tt.strand(h)
			run := h.mustReconcile()
			if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || len(h.resumes()) != tt.resumes {
				t.Fatalf("phase %q after %d resumes, want %d", run.Status.Phase, len(h.resumes()), tt.resumes)
			}
		})
	}
}

// TestTimeoutAbortsSessionWithStrandedJob confirms cancellation of a run
// whose only background job died with the agent's previous OpenCode process:
// OpenCode can no longer cancel or finish it.
func TestTimeoutAbortsSessionWithStrandedJob(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "run"},
		Spec:       agentzv1alpha1.WorkflowRunSpec{TimeoutSeconds: 60},
	})
	run := h.start()
	h.shell(agentStarted.Add(-time.Second))
	if err := h.r.patchStatus(t.Context(), run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.StartedAt = &metav1.Time{Time: time.Now().Add(-time.Hour)}
	}); err != nil {
		t.Fatal(err)
	}
	run = h.mustReconcile()
	ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || ready.Reason != agentzv1alpha1.WorkflowRunReasonTimedOut ||
		!apimeta.IsStatusConditionTrue(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionSessionAborted) {
		t.Fatalf("status = %+v", run.Status)
	}
}
