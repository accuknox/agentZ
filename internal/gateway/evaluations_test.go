package gateway

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/steps"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type evaluationScoreCase struct {
	name        string
	correctness int
	efficiency  int
	status      gatewayapi.WorkflowRunStatus
	missing     bool
	want        float64
}

// TestCopilotStudioWithoutOptionalPolicies preserves mandatory baseline checks.
func TestCopilotStudioWithoutOptionalPolicies(t *testing.T) {
	service := sandboxTestService(t, nil)
	assignment := agentzv1alpha1.GuardrailAssignment{}
	result, err := service.evaluateCopilotStudio(t.Context(), testWorkspaceNS, assignment, gatewayapi.CopilotStudioEvaluationRequest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Blocked || len(result.Evaluations) != 0 || result.Revision == "" {
		t.Fatalf("empty effective policy must allow without calling the runtime: %+v", result)
	}

	tenant := &agentzv1alpha1.Tenant{}
	key := client.ObjectKey{
		Name: agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, testOrganizationID),
	}
	if err := service.kube.client.Get(t.Context(), key, tenant); err != nil {
		t.Fatal(err)
	}
	tenant.Spec.Guardrails.MandatoryPolicies = []string{"missing-baseline"}
	if err := service.kube.client.Update(t.Context(), tenant); err != nil {
		t.Fatal(err)
	}
	_, err = service.evaluateCopilotStudio(t.Context(), testWorkspaceNS, assignment, gatewayapi.CopilotStudioEvaluationRequest{}, nil)
	if err == nil {
		t.Fatal("empty optional policies must not bypass a missing organization baseline")
	}
}

// TestCopilotStudioConcurrentChecks evaluates detectors concurrently and keeps
// sequential precedence: results merge in order up to the first block.
func TestCopilotStudioConcurrentChecks(t *testing.T) {
	service := sandboxTestService(t, nil)
	moderation := &agentzv1alpha1.GuardrailConnection{
		ObjectMeta: metav1.ObjectMeta{Namespace: testWorkspaceNS, Name: "moderation"},
		Spec:       agentzv1alpha1.GuardrailConnectionSpec{DisplayName: "Moderation", Provider: "OpenAI"},
	}
	check := func(id, mode string) agentzv1alpha1.GuardrailCheck {
		return agentzv1alpha1.GuardrailCheck{
			ID: id, Name: id, Phase: "input", Scopes: []string{"instructions", "conversation"},
			Mode: mode, FailureMode: "closed", Action: "deny",
			Connection: &agentzv1alpha1.ResourceReference{Scope: agentzv1alpha1.ResourceScopeWorkspace, Name: moderation.Name},
		}
	}
	audit := check("audit", "audit")
	audit.Connection = nil
	audit.Regex = &agentzv1alpha1.GuardrailRegex{Patterns: []string{"audit"}}
	policy := &agentzv1alpha1.GuardrailPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: testWorkspaceNS, Name: "checks"},
		Spec: agentzv1alpha1.GuardrailPolicySpec{
			DisplayName: "Checks",
			Checks:      []agentzv1alpha1.GuardrailCheck{audit, check("block", "enforce"), check("slow", "enforce")},
		},
	}
	for _, object := range []client.Object{moderation, policy} {
		if err := service.kube.client.Create(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}
	assignment := agentzv1alpha1.GuardrailAssignment{Policies: []agentzv1alpha1.ResourceReference{{
		Scope: agentzv1alpha1.ResourceScopeWorkspace, Name: "checks",
	}}}

	bundle, err := guardrails.Resolve(t.Context(), service.kube.client, testWorkspaceNS, assignment)
	if err != nil {
		t.Fatal(err)
	}
	respond := func(w http.ResponseWriter, status int, action gatewayapi.GuardrailRuntimeEvaluationAction) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(gatewayapi.GuardrailEvaluationResult{
			Revision:    bundle.Revision,
			Evaluations: []gatewayapi.GuardrailRuntimeEvaluation{{Action: action}},
		})
	}
	// The first part answers only once the last has started, so a sequential
	// evaluation never finishes. The last never answers, so the result cannot
	// wait for parts after a block.
	slowStarted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server notices a canceled request only after reading its body.
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/" + guardrailEvaluationRoute(bundle.Revision, 0) + "/v1/chat/completions":
			<-slowStarted
			respond(w, http.StatusOK, gatewayapi.GuardrailRuntimeEvaluationActionAudit)
		case "/" + guardrailEvaluationRoute(bundle.Revision, 1) + "/v1/chat/completions":
			respond(w, http.StatusUnprocessableEntity, gatewayapi.GuardrailRuntimeEvaluationActionReject)
		case "/" + guardrailEvaluationRoute(bundle.Revision, 2) + "/v1/chat/completions":
			close(slowStarted)
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	service.cfg.DelegationGatewayURL = server.URL

	result, err := service.evaluateCopilotStudio(t.Context(), testWorkspaceNS, assignment, gatewayapi.CopilotStudioEvaluationRequest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	actions := make([]gatewayapi.GuardrailRuntimeEvaluationAction, 0, len(result.Evaluations))
	for _, evaluation := range result.Evaluations {
		actions = append(actions, evaluation.Action)
	}
	want := []gatewayapi.GuardrailRuntimeEvaluationAction{
		gatewayapi.GuardrailRuntimeEvaluationActionAudit,
		gatewayapi.GuardrailRuntimeEvaluationActionReject,
	}
	if !result.Blocked || !slices.Equal(actions, want) {
		t.Fatalf("checks must merge in order up to the first block: blocked=%t actions=%v", result.Blocked, actions)
	}
}

// TestGuardrailEvaluationParts gives each detector its own route and lets
// consecutive regex checks share one.
func TestGuardrailEvaluationParts(t *testing.T) {
	regex := agw.PromptguardRequest{Regex: &agw.Regex{}}
	detector := agw.PromptguardRequest{Webhook: &agw.Webhook{}}
	guard := &agw.AIPromptGuard{Request: []agw.PromptguardRequest{regex, regex, detector, regex, detector, detector, regex, regex}}
	parts := guardrailEvaluationParts(guard)
	sizes := make([]int, 0, len(parts))
	for _, part := range parts {
		sizes = append(sizes, len(part))
	}
	if want := []int{2, 1, 1, 1, 1, 2}; !slices.Equal(sizes, want) {
		t.Fatalf("parts = %v, want %v", sizes, want)
	}
}

// TestEvaluationScore checks quality gates and missing measurements.
func TestEvaluationScore(t *testing.T) {
	tests := []evaluationScoreCase{
		{
			name:        "minor issues",
			correctness: 3,
			efficiency:  4,
			status:      gatewayapi.WorkflowRunStatusSucceeded,
			want:        71.25,
		},
		{
			name:        "partial work fails quality gate",
			correctness: 2,
			efficiency:  4,
			status:      gatewayapi.WorkflowRunStatusSucceeded,
			want:        0,
		},
		{
			name:        "failed execution cannot pass",
			correctness: 4,
			efficiency:  4,
			status:      gatewayapi.WorkflowRunStatusFailed,
			want:        0,
		},
		{
			name:        "unavailable usage is unscored",
			correctness: 4,
			efficiency:  4,
			status:      gatewayapi.WorkflowRunStatusSucceeded,
			missing:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			execution := gatewayapi.EvaluationExecution{
				State:     gatewayapi.EvaluationExecutionStateCompleted,
				RunStatus: &tt.status,
				Tokens:    new(100.0),
				ToolCalls: new(0),
				Judgment: &gatewayapi.EvaluationJudgment{
					Correctness: tt.correctness,
					Efficiency:  tt.efficiency,
				},
			}
			if tt.missing {
				execution.Tokens = nil
			}
			evaluation := gatewayapi.WorkflowEvaluation{
				Executions: []gatewayapi.EvaluationExecution{execution},
			}
			scoreEvaluation(&evaluation)
			result := evaluation.Executions[0]
			if tt.missing {
				if result.Score != nil {
					t.Fatal("missing usage received a score")
				}
				return
			}
			if result.Score == nil || math.Abs(*result.Score-tt.want) > 1e-8 {
				t.Fatalf("score = %v, want %v", result.Score, tt.want)
			}
		})
	}
}

// TestEvaluationReferencesFreezeBeforeJudgment keeps judge retries comparable.
func TestEvaluationReferencesFreezeBeforeJudgment(t *testing.T) {
	evaluation := gatewayapi.WorkflowEvaluation{}
	tokenCounts := []float64{100, 200, 300, 10000}
	for _, tokens := range tokenCounts {
		evaluation.Executions = append(evaluation.Executions, gatewayapi.EvaluationExecution{
			State:     gatewayapi.EvaluationExecutionStateJudging,
			RunStatus: new(gatewayapi.WorkflowRunStatusSucceeded),
			Tokens:    &tokens,
			ToolCalls: new(4),
		})
	}
	scoreEvaluation(&evaluation)
	if evaluation.References == nil || evaluation.References.Tokens != 250 {
		t.Fatalf("references = %+v", evaluation.References)
	}
	for i := range evaluation.Executions {
		if evaluation.Executions[i].Score != nil {
			t.Fatal("execution received score without judgment")
		}
		evaluation.Executions[i].Judgment = &gatewayapi.EvaluationJudgment{Correctness: 4, Efficiency: 4}
	}
	scoreEvaluation(&evaluation)
	if *evaluation.Executions[0].Score <= *evaluation.Executions[3].Score {
		t.Fatal("lower resource use should win at equal quality")
	}
	evaluation.Executions[0].Judgment.Correctness = 0
	scoreEvaluation(&evaluation)
	if evaluation.References.Tokens != 250 {
		t.Fatal("judge retry changed reference cohort")
	}
	if *evaluation.Executions[0].Score != 0 {
		t.Fatal("correctness gate not applied on retry")
	}
}

// TestEvaluationReferencesWaitForExecution prevents partial cohort scoring.
func TestEvaluationReferencesWaitForExecution(t *testing.T) {
	evaluation := gatewayapi.WorkflowEvaluation{
		Executions: []gatewayapi.EvaluationExecution{
			{
				State:     gatewayapi.EvaluationExecutionStateJudging,
				RunStatus: new(gatewayapi.WorkflowRunStatusSucceeded),
				Tokens:    new(100.0),
				ToolCalls: new(2),
			},
			{State: gatewayapi.EvaluationExecutionStateRunning},
		},
	}
	scoreEvaluation(&evaluation)
	if evaluation.References != nil {
		t.Fatal("references froze while cohort was running")
	}
}

// TestEvaluationParallelRuns checks admission, recovery, slot refill and cancellation.
func TestEvaluationParallelRuns(t *testing.T) {
	concurrencyLevels := []int{1, 3}
	for _, concurrency := range concurrencyLevels {
		t.Run(fmt.Sprint(concurrency), func(t *testing.T) {
			scheme := runtime.NewScheme()
			if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			agent := &agentzv1alpha1.Agent{
				ObjectMeta: metav1.ObjectMeta{Namespace: "test", Name: "agent", UID: "agent-uid"},
			}
			k8s := fake.NewClientBuilder().WithScheme(scheme).WithObjects(agent).Build()
			service := &Service{kube: kubeClients{client: k8s}}
			job := workflowdb.WorkflowRunEvaluation{
				TenantNamespace: "test",
				AgentName:       "agent",
				WorkflowName:    "workflow",
			}
			evaluation := gatewayapi.WorkflowEvaluation{
				Id: uuid.New(),
				Request: gatewayapi.WorkflowEvaluationRequest{
					Concurrency: concurrency,
				},
			}
			for i := range 8 {
				evaluation.Executions = append(evaluation.Executions, gatewayapi.EvaluationExecution{
					RunName: fmt.Sprintf("eval-%s-%d", evaluation.Id, i),
					State:   gatewayapi.EvaluationExecutionStateQueued,
					Model:   gatewayapi.EvaluationModel{ProviderId: "provider", ModelId: fmt.Sprint(i)},
				})
			}
			ctx := t.Context()
			for attempt := range 3 {
				if err := service.advanceEvaluationRuns(ctx, job, &evaluation); err != nil {
					t.Fatal(err)
				}
				var runs agentzv1alpha1.WorkflowRunList
				if err := k8s.List(ctx, &runs); err != nil {
					t.Fatal(err)
				}
				if len(runs.Items) != concurrency {
					t.Fatalf("attempt %d: created %d runs, limit %d", attempt, len(runs.Items), concurrency)
				}
				for _, run := range runs.Items {
					// Deleting the Agent by any route must collect its evaluation runs.
					if !metav1.IsControlledBy(&run, agent) {
						t.Fatalf("run %s is not controlled by its Agent: %+v", run.Name, run.OwnerReferences)
					}
				}
				// Recover a claim whose Kubernetes writes succeeded before its database save.
				if attempt == 0 {
					for i := range evaluation.Executions {
						evaluation.Executions[i].State = gatewayapi.EvaluationExecutionStateQueued
					}
				}
			}
			// Judging keeps the slot across worker steps, including recovery.
			for i := range concurrency {
				evaluation.Executions[i].State = gatewayapi.EvaluationExecutionStateJudging
			}
			for range 2 {
				if err := service.advanceEvaluationRuns(ctx, job, &evaluation); err != nil {
					t.Fatal(err)
				}
				var runs agentzv1alpha1.WorkflowRunList
				if err := k8s.List(ctx, &runs); err != nil {
					t.Fatal(err)
				}
				if len(runs.Items) != concurrency {
					t.Fatal("a run started before judging released its slot")
				}
			}
			for i := range concurrency {
				evaluation.Executions[i].State = gatewayapi.EvaluationExecutionStateRunning
			}
			// Losing a later run must release its slot even while the first run is active.
			var finished agentzv1alpha1.WorkflowRun
			key := client.ObjectKey{
				Namespace: "test",
				Name:      evaluation.Executions[concurrency-1].RunName,
			}
			if err := k8s.Get(ctx, key, &finished); err != nil {
				t.Fatal(err)
			}
			if err := k8s.Delete(ctx, &finished); err != nil {
				t.Fatal(err)
			}
			if err := service.advanceEvaluationRuns(ctx, job, &evaluation); err != nil {
				t.Fatal(err)
			}
			if evaluation.Executions[concurrency-1].State != gatewayapi.EvaluationExecutionStateError {
				t.Fatal("missing run did not finish")
			}
			if evaluation.Executions[concurrency].State != gatewayapi.EvaluationExecutionStateRunning {
				t.Fatal("available slot was not filled")
			}
			// Cancellation must also discover runs whose admission was not saved.
			evaluation.Executions[concurrency].State = gatewayapi.EvaluationExecutionStateQueued
			for range 2 {
				if err := service.cancelEvaluation(ctx, job, &evaluation); err != nil {
					t.Fatal(err)
				}
			}
			var remaining agentzv1alpha1.WorkflowRunList
			if err := k8s.List(ctx, &remaining); err != nil {
				t.Fatal(err)
			}
			if len(remaining.Items) != 0 || evaluation.State != gatewayapi.WorkflowEvaluationStateCancelled {
				t.Fatal("cancellation left admitted runs behind")
			}
		})
	}
}

// TestEvaluationDeletion waits for finalizers on all owned runs, including runs
// whose completion or creation was never saved by the evaluation worker.
func TestEvaluationDeletion(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	k8s := fake.NewClientBuilder().WithScheme(scheme).Build()
	service := &Service{kube: kubeClients{client: k8s}}
	job := workflowdb.WorkflowRunEvaluation{
		ID:              uuid.New(),
		TenantNamespace: "test",
		AgentName:       "agent",
		WorkflowName:    "workflow",
	}
	names := []string{"running", "completed", "unrelated"}
	for _, name := range names {
		id := job.ID.String()
		if name == "unrelated" {
			id = uuid.NewString()
		}
		run := &agentzv1alpha1.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:  "test",
				Name:       name,
				Labels:     map[string]string{agentzv1alpha1.WorkflowRunLabelEvaluation: id},
				Finalizers: []string{"test/session-cleanup"},
			},
			Spec: agentzv1alpha1.WorkflowRunSpec{AgentName: "agent", WorkflowName: "workflow"},
		}
		if name == "completed" {
			run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
		}
		if err := k8s.Create(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := service.deleteEvaluation(t.Context(), job); err != nil {
			t.Fatal(err)
		}
		var runs agentzv1alpha1.WorkflowRunList
		if err := k8s.List(t.Context(), &runs); err != nil {
			t.Fatal(err)
		}
		for _, run := range runs.Items {
			deleting := !run.DeletionTimestamp.IsZero()
			if deleting != (run.Name != "unrelated") {
				t.Fatalf("run %s: deleting = %v", run.Name, deleting)
			}
		}
	}
	job.WorkflowName = "other-workflow"
	if err := service.deleteEvaluation(t.Context(), job); err == nil {
		t.Fatal("cleanup accepted runs belonging to another workflow")
	}
}

// v2 transcript fixtures: a run session that delegates to a subagent child.
const (
	evaluationRun = `[
{"type":"user","id":"msg_1","text":"Execute the workflow","time":{"created":1000}},
{"type":"assistant","id":"msg_2","agent":"build","model":{"id":"fake","providerID":"p"},
 "time":{"created":1100,"completed":2000},"finish":"tool-calls",
 "tokens":{"input":10,"output":5,"reasoning":0,"cache":{"read":0,"write":0}},
 "content":[
  {"type":"tool","id":"call_1","name":"set_workflowrun_status","state":{"status":"completed","input":{},"content":[],"metadata":{}}},
  {"type":"tool","id":"call_2","name":"report_progress","state":{"status":"completed","input":{},"content":[],"metadata":{}}},
  {"type":"tool","id":"call_3","name":"subagent","state":{"status":"completed","input":{},"content":[],"metadata":{"sessionID":"ses_child","status":"running"}}}]},
{"type":"synthetic","id":"msg_3","text":"<background-result kind=\"subagent\">done</background-result>","time":{"created":4500}},
{"type":"assistant","id":"msg_4","agent":"build","model":{"id":"fake","providerID":"p"},
 "time":{"created":4600,"completed":5000},"finish":"stop",
 "content":[{"type":"tool","id":"call_4","name":"shell","state":{"status":"%s","input":{},"content":[],"metadata":{}}}]},
{"type":"idle","id":"msg_5","outcome":"succeeded","time":{"created":5000}}]`
	evaluationChild = `[
{"type":"user","id":"msg_6","text":"You are a subagent","time":{"created":2100}},
{"type":"assistant","id":"msg_7","agent":"general","model":{"id":"fake","providerID":"p"},
 "time":{"created":2200,"completed":4000},"finish":"stop",
 "tokens":{"input":7,"output":3,"reasoning":0,"cache":{"read":0,"write":0}},
 "content":[{"type":"tool","id":"call_5","name":"read","state":{"status":"error","input":{},"error":{"type":"unknown","message":"missing"},"metadata":{}}},
  {"type":"text","text":"billing"}]},
{"type":"idle","id":"msg_8","outcome":"succeeded","time":{"created":4000}}]`
)

// evaluationAgent serves the transcript fixtures and counts reads of them.
type evaluationAgent struct {
	lastTool string
	// active keeps the run's session running; deleted removes the child's.
	active  bool
	deleted bool
	reads   atomic.Int32
}

// ServeHTTP answers the native session routes the transcript collector reads.
func (a *evaluationAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api/session/active":
		if a.active {
			fmt.Fprint(w, `{"data":{"ses_run":{"type":"running"}}}`)
			return
		}
		fmt.Fprint(w, `{"data":{}}`)
	case "/api/session/ses_run", "/api/session/ses_child":
		id := strings.TrimPrefix(r.URL.Path, "/api/session/")
		fmt.Fprintf(w, `{"data":{"id":%q,"projectID":"p","cost":0,"time":{"created":1,"updated":1},"location":{"directory":"/home/agentz"}}}`, id)
	case "/api/session/ses_run/message":
		a.reads.Add(1)
		fmt.Fprintf(w, `{"data":`+evaluationRun+`,"cursor":{"next":null,"previous":null}}`, cmp.Or(a.lastTool, "completed"))
	case "/api/session/ses_child/message":
		a.reads.Add(1)
		if a.deleted {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"_tag":"SessionNotFoundError","message":"gone","sessionID":"ses_child"}`)
			return
		}
		fmt.Fprint(w, `{"data":`+evaluationChild+`,"cursor":{"next":null,"previous":null}}`)
	default:
		http.NotFound(w, r)
	}
}

type transcriptCase struct {
	name     string
	lastTool string
	active   bool
	deleted  bool
	ok       bool
}

// TestEvaluationTranscriptFollowsSubagents reads the run's v2 transcript and
// the child sessions its subagent calls started, counting only chosen work.
func TestEvaluationTranscriptFollowsSubagents(t *testing.T) {
	tests := []transcriptCase{
		{name: "settled", lastTool: "completed", ok: true},
		{name: "tool still running", lastTool: "running"},
		{name: "session still active", lastTool: "completed", active: true},
		{name: "subagent session deleted", lastTool: "completed", deleted: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := &evaluationAgent{
				lastTool: tt.lastTool,
				active:   tt.active,
				deleted:  tt.deleted,
			}
			agent := httptest.NewServer(handler)
			defer agent.Close()
			target, err := url.Parse(agent.URL)
			if err != nil {
				t.Fatal(err)
			}
			service := proxyTestService(t, target.Host, "agent-uid")
			service.agents.http = agent.Client()
			execution := gatewayapi.EvaluationExecution{SessionId: new("ses_run")}

			err = service.collectEvaluationTranscript(t.Context(), testWorkspaceNS, "coder", &execution)
			if tt.active && handler.reads.Load() != 0 {
				t.Fatal("read the transcript of an active session")
			}
			if !tt.ok {
				if err == nil {
					t.Fatal("collected an incomplete transcript")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var sessions []string
			for _, session := range *execution.Transcript {
				sessions = append(sessions, session.SessionId)
			}
			if !slices.Equal(sessions, []string{"ses_run", "ses_child"}) {
				t.Fatalf("transcript sessions = %v", sessions)
			}
			if *execution.ToolCalls != 3 || *execution.DurationSeconds != 4 || *execution.Tokens != 25 {
				t.Fatalf("metrics = %d calls, %vs, %v tokens", *execution.ToolCalls, *execution.DurationSeconds, *execution.Tokens)
			}
		})
	}
}

type stepReadinessCase struct {
	name   string
	phases map[string]wfv1.NodePhase
	ended  time.Duration
	state  gatewayapi.EvaluationExecutionState
	reads  bool
}

// TestEvaluationWaitsForSteps reads a finished run's transcript only once
// every step has finished: a canceled step reports its tokens late.
func TestEvaluationWaitsForSteps(t *testing.T) {
	unfinished := map[string]wfv1.NodePhase{"a": wfv1.NodeSucceeded, "b": wfv1.NodeRunning}
	finished := map[string]wfv1.NodePhase{
		"a": wfv1.NodeSucceeded,
		"b": wfv1.NodeSucceeded,
		"c": wfv1.NodeFailed,
	}
	tests := []stepReadinessCase{
		{
			name:   "unfinished steps wait",
			phases: unfinished,
			state:  gatewayapi.EvaluationExecutionStateRunning,
		},
		{
			name:   "steps that never finish give up",
			phases: unfinished,
			ended:  3 * time.Minute,
			state:  gatewayapi.EvaluationExecutionStateError,
		},
		{
			name:   "finished steps",
			phases: finished,
			state:  gatewayapi.EvaluationExecutionStateJudging,
			reads:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := &evaluationAgent{}
			g := evaluationGateway(t, handler)
			g.submit(t, tt.phases)
			id := uuid.New()
			run := &agentzv1alpha1.WorkflowRun{}
			key := client.ObjectKey{Namespace: testWorkspaceNS, Name: "triage-1"}
			if err := g.k8s.Get(t.Context(), key, run); err != nil {
				t.Fatal(err)
			}
			run.Labels = map[string]string{agentzv1alpha1.WorkflowRunLabelEvaluation: id.String()}
			scope, err := steps.ForWorkflow(t.Context(), g.k8s, run)
			if err != nil {
				t.Fatal(err)
			}
			scope.Spec.AgentName = "coder"
			if err := g.k8s.Update(t.Context(), scope); err != nil {
				t.Fatal(err)
			}
			run.Spec.AgentName = "coder"
			if err := g.k8s.Update(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
			run.Status.CompletedAt = new(metav1.NewTime(time.Now().Add(-tt.ended)))
			if err := g.k8s.Status().Update(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			job := workflowdb.WorkflowRunEvaluation{
				TenantNamespace: testWorkspaceNS,
				AgentName:       "coder",
				WorkflowName:    "triage",
			}
			evaluation := gatewayapi.WorkflowEvaluation{
				Id:      id,
				Request: gatewayapi.WorkflowEvaluationRequest{Concurrency: 1},
				Executions: []gatewayapi.EvaluationExecution{{
					RunName: "triage-1",
					State:   gatewayapi.EvaluationExecutionStateRunning,
				}},
			}

			if err := g.svc.advanceEvaluationRuns(t.Context(), job, &evaluation); err != nil {
				t.Fatal(err)
			}
			execution := evaluation.Executions[0]
			if execution.State != tt.state || (handler.reads.Load() > 0) != tt.reads {
				t.Fatalf("state = %s after %d transcript reads", execution.State, handler.reads.Load())
			}
		})
	}
}

// evaluationGateway serves agent "coder" from handler to a steps gateway.
func evaluationGateway(t *testing.T, handler http.Handler) stepsGateway {
	t.Helper()
	g := newStepsGateway(t, helperAgent, helperQueue(), tenantQueue("4"))
	agent := httptest.NewServer(handler)
	t.Cleanup(agent.Close)
	target, err := url.Parse(agent.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := proxyTestService(t, target.Host, "agent-uid")
	secret := &corev1.Secret{}
	key := client.ObjectKey{
		Namespace: testWorkspaceNS,
		Name:      "coder" + agentzv1alpha1.OpenCodeSecretSuffix,
	}
	if err := proxy.kube.client.Get(t.Context(), key, secret); err != nil {
		t.Fatal(err)
	}
	secret.ResourceVersion = ""
	if err := g.k8s.Create(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
	g.svc.kube.resolver = proxy.kube.resolver
	g.svc.agents.http = agent.Client()
	return g
}

type stepTokensCase struct {
	name         string
	orchestrator *float64
	steps        []gatewayapi.RunStep
	tokens       *float64
	stepTokens   *float64
}

// TestEvaluationCountsStepTokens charges every step attempt without inventing
// session usage the runtime did not report.
func TestEvaluationCountsStepTokens(t *testing.T) {
	tokens := func(n int64) gatewayapi.RunStep { return gatewayapi.RunStep{Tokens: &n} }
	tests := []stepTokensCase{
		{
			name:         "every attempt counts",
			orchestrator: new(1000.0),
			steps:        []gatewayapi.RunStep{tokens(300), tokens(200), {}},
			tokens:       new(1500.0),
			stepTokens:   new(500.0),
		},
		{
			name:         "no steps",
			orchestrator: new(1000.0),
			tokens:       new(1000.0),
		},
		{
			name:       "unreported session usage stays unavailable",
			steps:      []gatewayapi.RunStep{tokens(300)},
			stepTokens: new(300.0),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			execution := gatewayapi.EvaluationExecution{Tokens: tt.orchestrator}
			countStepTokens(&execution, tt.steps)
			if !equalTokens(execution.Tokens, tt.tokens) || !equalTokens(execution.StepTokens, tt.stepTokens) {
				t.Fatalf("tokens = %v, step tokens = %v", execution.Tokens, execution.StepTokens)
			}
		})
	}
}

func equalTokens(got, want *float64) bool {
	return (got == nil) == (want == nil) && (got == nil || *got == *want)
}

const validJudgment = `{"correctness":4,"efficiency":3,"evidence":["done"],"limitations":[],"summary":"Finished the workflow."}`

type judgeMessage struct {
	id, kind, text string
	created        int64
}

// judgeAgent is an OpenCode server whose judge answers every new prompt at
// once with its next scripted reply. Like OpenCode, it lists messages in the
// order they arrived and returns the original item for a session or message id
// it already has.
type judgeAgent struct {
	mu       sync.Mutex
	replies  []string
	sessions map[string][]judgeMessage
	prompts  int
}

// ServeHTTP answers the session routes a judge uses.
func (a *judgeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/session"), "/")
	switch {
	case r.URL.Path == "/api/session/active":
		fmt.Fprint(w, `{"data":{}}`)
	case r.Method == http.MethodPost && len(parts) == 1:
		var body gatewayapi.SessionCreateJSONRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if _, ok := a.sessions[*body.Id]; !ok {
			a.sessions[*body.Id] = []judgeMessage{}
		}
		a.writeSession(w, *body.Id)
	case a.sessions[parts[1]] == nil:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"_tag":"SessionNotFoundError","message":"gone","sessionID":%q}`, parts[1])
	case len(parts) == 2 && r.Method == http.MethodGet:
		a.writeSession(w, parts[1])
	case len(parts) == 2 && r.Method == http.MethodDelete:
		delete(a.sessions, parts[1])
		w.WriteHeader(http.StatusNoContent)
	case parts[2] == "interrupt":
		fmt.Fprint(w, `{"data":true}`)
	case parts[2] == "prompt":
		a.prompt(w, r, parts[1])
	case parts[2] == "message":
		a.writeLast(w, parts[1], r.URL.Query().Get("type"))
	default:
		http.NotFound(w, r)
	}
}

func (a *judgeAgent) writeSession(w http.ResponseWriter, id string) {
	fmt.Fprintf(w, `{"data":{"id":%q,"projectID":"p","cost":0,"time":{"created":%d,"updated":0},"location":{"directory":"/"}}}`, id, time.Now().UnixMilli())
}

func (a *judgeAgent) prompt(w http.ResponseWriter, r *http.Request, session string) {
	var body gatewayapi.SessionPromptJSONRequestBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	id := *body.Id
	prefix, err := strconv.ParseInt(id[4:16], 16, 64)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	fmt.Fprintf(w, `{"data":{"id":%q,"sessionID":%q,"type":"user","time":{"created":0},"payload":{"text":""},"delivery":"queue"}}`, id, session)
	messages := a.sessions[session]
	if slices.ContainsFunc(messages, func(m judgeMessage) bool { return m.id == id }) {
		return
	}
	a.prompts++
	reply := a.replies[0]
	a.replies = a.replies[1:]
	asked := prefix >> 12
	answered := max(time.Now().UnixMilli(), asked+1)
	question := judgeMessage{id: id, kind: "user", text: body.Text, created: asked}
	answer := judgeMessage{
		id:      inputworkflow.MessageID(time.UnixMilli(answered), fmt.Sprint("reply", len(messages))),
		kind:    "assistant",
		text:    reply,
		created: answered,
	}
	a.sessions[session] = append(messages, question, answer)
}

func (a *judgeAgent) writeLast(w http.ResponseWriter, session, kind string) {
	data := []map[string]any{}
	for _, m := range slices.Backward(a.sessions[session]) {
		if m.kind != kind {
			continue
		}
		message := map[string]any{
			"type": m.kind,
			"id":   m.id,
			"text": m.text,
			"time": map[string]any{"created": m.created, "completed": m.created},
		}
		if kind == "assistant" {
			message["agent"] = "judge"
			message["model"] = map[string]any{"id": "m", "providerID": "p"}
			message["content"] = []map[string]any{{"type": "text", "text": m.text}}
		}
		data = append(data, message)
		break
	}
	json.NewEncoder(w).Encode(map[string]any{"data": data, "cursor": map[string]any{}})
}

// judgeTestService serves a judge agent that answers with replies to a service.
func judgeTestService(t *testing.T, replies []string) (*judgeAgent, *Service) {
	t.Helper()
	agent := &judgeAgent{replies: replies, sessions: map[string][]judgeMessage{}}
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	service := proxyTestService(t, target.Host, "agent-uid")
	service.agents.http = server.Client()
	if service.openAPI, err = gatewayapi.GetSwagger(); err != nil {
		t.Fatal(err)
	}
	return agent, service
}

// judgeJob is an evaluation created before its judges, as in production.
func judgeJob() workflowdb.WorkflowRunEvaluation {
	return workflowdb.WorkflowRunEvaluation{
		ID:              uuid.New(),
		JudgeKey:        uuid.New(),
		TenantNamespace: testWorkspaceNS,
		AgentName:       "coder",
		CreatedAt:       time.Now().Add(-time.Hour),
	}
}

func judgingEvaluation(job workflowdb.WorkflowRunEvaluation, executions int) gatewayapi.WorkflowEvaluation {
	evaluation := gatewayapi.WorkflowEvaluation{
		Id:      job.ID,
		Request: gatewayapi.WorkflowEvaluationRequest{Concurrency: executions},
	}
	for range executions {
		evaluation.Executions = append(evaluation.Executions, gatewayapi.EvaluationExecution{
			State:      gatewayapi.EvaluationExecutionStateJudging,
			Transcript: &[]gatewayapi.EvaluationTranscriptSession{},
		})
	}
	return evaluation
}

type judgeReplyCase struct {
	name    string
	replies []string
	prompts int
	state   gatewayapi.EvaluationExecutionState
}

// TestEvaluationJudgeResumesOnce asks a judge that answered in prose once more,
// across advancements, and gives up when the resume does not help either.
func TestEvaluationJudgeResumesOnce(t *testing.T) {
	tests := []judgeReplyCase{
		{
			name:    "resumed",
			replies: []string{"prose", validJudgment},
			prompts: 2,
			state:   gatewayapi.EvaluationExecutionStateCompleted,
		},
		{
			name:    "malformed twice",
			replies: []string{"prose", "prose"},
			prompts: 2,
			state:   gatewayapi.EvaluationExecutionStateError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent, service := judgeTestService(t, tt.replies)
			job := judgeJob()
			evaluation := judgingEvaluation(job, 1)
			for range 4 {
				if err := service.judgeEvaluation(t.Context(), job, &evaluation); err != nil {
					t.Fatal(err)
				}
			}
			execution := evaluation.Executions[0]
			if execution.State != tt.state || agent.prompts != tt.prompts {
				t.Fatalf("state = %s after %d prompts", execution.State, agent.prompts)
			}
			if (execution.Judgment != nil) != (tt.state == gatewayapi.EvaluationExecutionStateCompleted) {
				t.Fatalf("judgment = %+v", execution.Judgment)
			}
		})
	}
}

// TestEvaluationJudgeRetryDoesNotBill repeats advancements whose results were
// never saved, as after a crash, and judges again in new sessions.
func TestEvaluationJudgeRetryDoesNotBill(t *testing.T) {
	agent, service := judgeTestService(t, slices.Repeat([]string{validJudgment}, 4))
	job := judgeJob()
	saved := judgingEvaluation(job, 2)
	for range 3 {
		lost := judgingEvaluation(job, 2)
		if err := service.judgeEvaluation(t.Context(), job, &lost); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := service.judgeEvaluation(t.Context(), job, &saved); err != nil {
			t.Fatal(err)
		}
	}
	if agent.prompts != 2 || len(agent.sessions) != 2 || saved.Executions[1].Judgment == nil {
		t.Fatalf("%d prompts in %d sessions", agent.prompts, len(agent.sessions))
	}
	if err := service.removeJudges(t.Context(), job, []int{0, 1}); err != nil {
		t.Fatal(err)
	}
	if len(agent.sessions) != 0 {
		t.Fatal("judge sessions remain after the evaluation finished")
	}
	job.JudgeKey = uuid.New()
	again := judgingEvaluation(job, 2)
	if err := service.judgeEvaluation(t.Context(), job, &again); err != nil {
		t.Fatal(err)
	}
	if agent.prompts != 4 {
		t.Fatalf("judging again sent %d prompts", agent.prompts-2)
	}
}
