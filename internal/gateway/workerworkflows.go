package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"

	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// workerWorkflows serves an agent's workflows from its own cluster, so an agent
// keeps running them while the control plane is away.
type workerWorkflows struct{ *Service }

// GetWorkflow returns the revision new runs on this cluster use.
func (s workerWorkflows) GetWorkflow(w http.ResponseWriter, r *http.Request, agent, name string) {
	auth, _ := requestAuthState(r.Context())
	definition, err := inputworkflow.ActiveDefinition(r.Context(), s.kube.live, auth.tenantNamespace, agent, name)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("workflow", err))
		return
	}
	if !metav1.IsControlledBy(definition, auth.workerAgent) {
		apiutil.WriteError(w, r, apiutil.NotFound("workflow not found", nil))
		return
	}
	view, err := s.worker.readRevision(r.Context(), inputworkflow.CurrentRevision(definition))
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	revision, err := uuid.Parse(definition.Spec.Revision)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	view.CreatedAt = definition.CreationTimestamp.Time
	view.UpdatedAt = view.CreatedAt
	view.Publication = &gatewayapi.WorkflowPublication{ActiveRevision: &revision}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

// ListWorkflowSummaries lists the workflows published to this cluster.
func (s workerWorkflows) ListWorkflowSummaries(w http.ResponseWriter, r *http.Request, agent string) {
	auth, _ := requestAuthState(r.Context())
	var list api.WorkflowList
	err := s.kube.live.List(r.Context(), &list, client.InNamespace(auth.tenantNamespace))
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	summaries := []gatewayapi.WorkflowSummary{}
	for i := range list.Items {
		item := &list.Items[i]
		if item.Spec.AgentName != agent || !configuration.Live(item) || !metav1.IsControlledBy(item, auth.workerAgent) {
			continue
		}
		revision, err := uuid.Parse(item.Spec.Revision)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		summaries = append(summaries, gatewayapi.WorkflowSummary{
			WorkflowName: item.Spec.WorkflowName,
			Title:        item.Spec.Title,
			Summary:      item.Spec.Summary,
			UpdatedAt:    item.CreationTimestamp.Time,
			Publication:  &gatewayapi.WorkflowPublication{ActiveRevision: &revision},
		})
	}
	apiutil.WriteJSON(w, http.StatusOK, summaries)
}

// StartWorkflowRun starts a run on this cluster. One started from a chat turn
// delivers to that chat, whose identity comes from the turn's own record.
func (s workerWorkflows) StartWorkflowRun(w http.ResponseWriter, r *http.Request, agent, name string, params gatewayapi.StartWorkflowRunParams) {
	var req gatewayapi.StartWorkflowRunRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	auth, _ := requestAuthState(r.Context())
	inputs, err := json.Marshal(req.Inputs)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	start := &pb.StartRunRequest{
		WorkflowName:   name,
		RequestKey:     auth.actorID + "\n" + params.IdempotencyKey,
		InputsJson:     inputs,
		TimeoutSeconds: ptr.Deref(req.TimeoutSeconds, defaultRunTimeoutSeconds),
		ContinueRun:    ptr.Deref(req.ContinueRun, ""),
	}
	if req.Delivery != nil {
		if params.XAgentZInputID == nil {
			apiutil.WriteError(w, r, resourceForbidden(errors.New("a chat's run needs the input that asked for it")))
			return
		}
		scope := agentexec.Target{
			Namespace:   auth.tenantNamespace,
			WorkspaceID: auth.workspaceID,
			Agent:       agent,
			AgentUID:    string(auth.workerAgent.UID),
			Session:     req.Delivery.SessionId,
		}
		turn, err := s.execution().StepInput(r.Context(), scope, *params.XAgentZInputID, true)
		if errors.Is(err, agentexec.ErrClosed) {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusConflict,
				"turn_stopped",
				"This turn was stopped, so it cannot start a run",
				err,
			))
			return
		}
		if errors.Is(err, agentexec.ErrConflict) {
			apiutil.WriteError(w, r, resourceForbidden(err))
			return
		}
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		start.DeliveryJson, err = json.Marshal(api.WorkflowDelivery{
			ActorID:          turn.Actor.Id,
			AgentUID:         string(auth.workerAgent.UID),
			WorkspaceUID:     string(auth.workspaceUID),
			SessionID:        turn.Session,
			Generation:       turn.Generation,
			SessionCreatedAt: turn.SessionCreatedAt,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	s.startRun(w, r, auth.workerAgent, start)
}

// CreateWorkflowRun starts a run of a schedule on this cluster, delivering
// wherever the schedule does.
func (s workerWorkflows) CreateWorkflowRun(w http.ResponseWriter, r *http.Request, _, name, scheduleName string, params gatewayapi.CreateWorkflowRunParams) {
	auth, _ := requestAuthState(r.Context())
	schedule := &api.WorkflowSchedule{}
	err := s.kube.live.Get(r.Context(), client.ObjectKey{Namespace: auth.tenantNamespace, Name: scheduleName}, schedule)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow schedule", err))
		return
	}
	own, err := inputworkflow.BelongsTo(r.Context(), s.kube.live, inputworkflow.ScheduledRun(schedule, ""), auth.workerAgent)
	if err == nil && own {
		own, err = s.delivers(r.Context(), auth, schedule.Spec.Delivery)
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if !own {
		apiutil.WriteError(w, r, scheduleNotFound(scheduleName))
		return
	}
	s.startRun(w, r, auth.workerAgent, &pb.StartRunRequest{
		WorkflowName: name,
		RequestKey:   cmp.Or(scheduledRunKey(r.Context(), params), uuid.NewString()),
		ScheduleName: scheduleName,
		ScheduleUid:  string(schedule.UID),
	})
}

func (s workerWorkflows) startRun(w http.ResponseWriter, r *http.Request, agent *api.Agent, req *pb.StartRunRequest) {
	local := runtime.LocalWorkflows{
		Target: configuration.Target{Reader: s.kube.live, Writer: s.kube.client},
	}
	run, err := local.Start(r.Context(), agent, req)
	if err != nil {
		apiutil.WriteError(w, r, workflowError(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusAccepted, workflowstore.RunSummary(run))
}

// delivers reports whether the calling agent still has the chat d names, as
// far as this cluster knows. A nil d delivers nowhere.
func (s workerWorkflows) delivers(ctx context.Context, auth requestAuth, d *api.WorkflowDelivery) (bool, error) {
	if d == nil {
		return true, nil
	}
	sameAgent := d.WorkspaceUID == string(auth.workspaceUID) && d.AgentUID == string(auth.workerAgent.UID)
	if d.ActorID == "" || !sameAgent {
		return false, nil
	}
	closed, _, err := s.execution().Disposition(ctx, agentexec.Target{
		Namespace:   auth.tenantNamespace,
		WorkspaceID: auth.workspaceID,
		Agent:       auth.actorName,
		AgentUID:    d.AgentUID,
		Session:     d.SessionID,
		Generation:  d.Generation,
	})
	if errors.Is(err, agentexec.ErrConflict) {
		return false, nil
	}
	return closed != math.MaxInt64, err
}

// ListWorkflowRuns lists the runs this cluster holds.
func (s workerWorkflows) ListWorkflowRuns(w http.ResponseWriter, r *http.Request, agent, name string, params gatewayapi.ListWorkflowRunsParams) {
	if fields := workflowstore.ValidateRunListFilters(params); len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}
	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	auth, _ := requestAuthState(r.Context())
	visible := func(*api.WorkflowDelivery) bool { return true }
	limit := pageLimit(params.Limit)
	runs, next, err := workflowstore.ListRuns(r.Context(), s.kube.client, auth.tenantNamespace, agent, name, params, limit, offset, visible)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("list workflow runs", err))
		return
	}
	resp := gatewayapi.ListWorkflowRunsResponse{
		WorkflowRuns: make([]gatewayapi.WorkflowRunSummary, len(runs)),
	}
	for i, run := range runs {
		resp.WorkflowRuns[i] = workflowstore.RunSummary(run)
	}
	if next > 0 {
		resp.NextPageToken = encodeOffsetToken(next)
	}
	apiutil.WriteJSON(w, http.StatusOK, resp)
}

func (s workerWorkflows) run(w http.ResponseWriter, r *http.Request, name, runName string) (*api.WorkflowRun, bool) {
	auth, _ := requestAuthState(r.Context())
	run := &api.WorkflowRun{}
	err := s.kube.live.Get(r.Context(), client.ObjectKey{Namespace: auth.tenantNamespace, Name: runName}, run)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", err))
		return nil, false
	}
	own, err := inputworkflow.BelongsTo(r.Context(), s.kube.live, run, auth.workerAgent)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return nil, false
	}
	if !own || run.Spec.WorkflowName != name {
		apiutil.WriteError(w, r, runNotFound(runName))
		return nil, false
	}
	return run, true
}

// GetWorkflowRun reads one run of the calling agent.
func (s workerWorkflows) GetWorkflowRun(w http.ResponseWriter, r *http.Request, _, name, runName string) {
	if run, ok := s.run(w, r, name, runName); ok {
		apiutil.WriteJSON(w, http.StatusOK, workflowstore.RunDetail(run))
	}
}

// GetWorkflowRunDefinition reads the revision a run froze.
func (s workerWorkflows) GetWorkflowRunDefinition(w http.ResponseWriter, r *http.Request, _, name, runName string) {
	run, ok := s.run(w, r, name, runName)
	if !ok {
		return
	}
	definition, err := s.worker.readRevision(r.Context(), inputworkflow.RunRevision(run))
	if err != nil {
		apiutil.WriteError(w, r, workflowstore.MapGetError(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, definition)
}

// CancelWorkflowRun ends a run of the calling agent.
func (s workerWorkflows) CancelWorkflowRun(w http.ResponseWriter, r *http.Request, agent, name, runName string) {
	run, ok := s.run(w, r, name, runName)
	if !ok {
		return
	}
	err := workflowstore.CancelRun(r.Context(), s.kube.client, run, "", "Canceled by "+agent)
	if errors.Is(err, workflowstore.ErrWorkflowRunTerminal) {
		apiutil.WriteError(w, r, apiutil.Conflict("workflow run already finished", err))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("cancel workflow run", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
