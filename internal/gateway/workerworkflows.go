package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	jwtrequest "github.com/golang-jwt/jwt/v5/request"
	"github.com/google/uuid"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/native"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// workerWorkflows serves an agent's workflows from its own cluster, so an agent
// keeps running them while the control plane is away.
type workerWorkflows struct{ *Service }

// runControllerCalls are the native operations the WorkflowRun controller uses.
var runControllerCalls = []string{
	"session.create", "session.get", "session.remove", "session.prompt", "session.synthetic", "session.interrupt",
	"session.active", "session.message.list", "session.message.get", "experimental.job.list", "experimental.job.cancel",
}

func (s *Service) workflowRoutes(r, tools chi.Router, wrapper gatewayapi.ServerInterfaceWrapper) {
	wrapper.Handler = workerWorkflows{s}
	const base = "/api/workflow/{agentName}"
	tools.Get(base, wrapper.ListWorkflowSummaries)
	tools.Get(base+"/{workflowName}", wrapper.GetWorkflow)
	tools.Get(base+"/{workflowName}/run", wrapper.ListWorkflowRuns)
	tools.Post(base+"/{workflowName}/run", wrapper.StartWorkflowRun)
	tools.Post(base+"/{workflowName}/schedule/{scheduleName}/run", wrapper.CreateWorkflowRun)
	tools.Get(base+"/{workflowName}/run/{runName}", wrapper.GetWorkflowRun)
	tools.Get(base+"/{workflowName}/run/{runName}/definition", wrapper.GetWorkflowRunDefinition)
	tools.Post(base+"/{workflowName}/run/{runName}/cancel", wrapper.CancelWorkflowRun)
	tools.Patch(base+"/{workflowName}/run/{runName}/status", wrapper.PatchWorkflowRunStatus)
	tools.Patch(base+"/{workflowName}/run/{runName}/nodes/{nodeName}/status", wrapper.PatchWorkflowRunNodeStatus)

	files := runtime.LocalFiles{
		Execution: s.execution(),
		Transport: runtime.NewAgentTransport(),
	}
	r.Handle(opencodePrefix+"/{agentName}/*", s.managerOnly(s.runSession))
	r.Post("/api/agent/{agentName}/fs/directory", s.managerOnly(func(w http.ResponseWriter, r *http.Request, agt *api.Agent) {
		s.runFiles(w, r, files, agt, pb.AgentFileOperation_AGENT_FILE_OPERATION_CREATE_DIRECTORY)
	}))
	r.Delete("/api/agent/{agentName}/fs/entry", s.managerOnly(func(w http.ResponseWriter, r *http.Request, agt *api.Agent) {
		s.runFiles(w, r, files, agt, pb.AgentFileOperation_AGENT_FILE_OPERATION_DELETE)
	}))
}

// managerOnly admits this release's manager and resolves the live agent it
// names.
func (s *Service) managerOnly(next func(http.ResponseWriter, *http.Request, *api.Agent)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		denied := resourceForbidden(errors.New("only the local manager may run agent sessions"))
		token, err := (jwtrequest.BearerExtractor{}).ExtractToken(r)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.Unauthorized("missing bearer token", err))
			return
		}
		reviewed, err := s.reviewServiceAccountToken(r.Context(), token)
		ns := r.Header.Get(internalTenantNamespaceHeader)
		if err != nil || reviewed.Status.User.Username != s.worker.manager || ns == "" {
			apiutil.WriteError(w, r, denied)
			return
		}
		agt := &api.Agent{}
		err = s.kube.live.Get(r.Context(), client.ObjectKey{Namespace: ns, Name: chi.URLParam(r, "agentName")}, agt)
		if err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("get agent", err))
			return
		}
		if configuration.Staged(agt) {
			apiutil.WriteError(w, r, denied)
			return
		}
		next(w, r, agt)
	}
}

// runSession forwards the controller's calls to the agent, which it wakes for
// anything but a read, as the gateway does on Hosted.
func (s *Service) runSession(w http.ResponseWriter, r *http.Request, agt *api.Agent) {
	path := strings.TrimPrefix(r.URL.Path, opencodePrefix+"/"+agt.Name)
	match, _ := native.Resolve(r.Method, path)
	if match == nil || !slices.Contains(runControllerCalls, match.ID) {
		apiutil.WriteError(w, r, apiutil.NotFound("route not found", native.ErrArgument))
		return
	}
	if r.Method != http.MethodGet {
		err := s.execution().Wake(r.Context(), agt.Namespace, agt.Name, false)
		if err != nil && !errors.Is(err, agentexec.ErrAsleep) {
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("wake agent: %w", err)))
			return
		}
	}
	target := agentexec.Target{
		Namespace: agt.Namespace,
		Agent:     agt.Name,
		AgentUID:  string(agt.UID),
	}
	transport, err := runtime.AgentTransport(r.Context(), s.kube.live, target)
	if errors.Is(err, agentexec.ErrAsleep) {
		apiutil.WriteError(w, r, agentNotReadyError())
		return
	}
	if err != nil {
		apiutil.WriteError(
			w, r,
			apiutil.NewError(http.StatusServiceUnavailable, "agent_unavailable", "The agent is starting. Retry shortly", err),
		)
		return
	}
	proxy := &httputil.ReverseProxy{
		BufferPool: &proxyBuffers,
		Transport:  transport,
		Rewrite: func(out *httputil.ProxyRequest) {
			query := out.In.URL.Query()
			query.Set(opencodeLocationQuery, "/home/agentz")
			out.Out.URL = &url.URL{Scheme: "http", Host: "opencode", Path: path, RawQuery: query.Encode()}
			out.Out.Header.Del("Authorization")
			out.Out.Header.Del(internalTenantNamespaceHeader)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadGateway, apiutil.AgentUnreachableCode, "The agent did not answer", err))
		},
	}
	proxy.ServeHTTP(w, r)
}

func (s *Service) runFiles(w http.ResponseWriter, r *http.Request, files runtime.LocalFiles, agt *api.Agent, operation pb.AgentFileOperation) {
	req := &pb.AgentFileRequest{
		Operation:     operation,
		Path:          r.URL.Query().Get("path"),
		ContentLength: &r.ContentLength,
	}
	resp, err := files.Do(r.Context(), agt, req, r.Body)
	if err != nil {
		apiutil.WriteError(w, r, agentFileError(err))
		return
	}
	writeContent(r.Context(), w, resp)
}

func decodePublished(definition *api.WorkflowDefinition) (gatewayapi.Workflow, error) {
	published, err := inputworkflow.DecodeDefinition(definition)
	if err != nil {
		return gatewayapi.Workflow{}, err
	}
	view := *published.Workflow
	view.CreatedAt = definition.CreationTimestamp.Time
	view.UpdatedAt = definition.CreationTimestamp.Time
	revision, err := uuid.Parse(published.Revision)
	if err != nil {
		return view, fmt.Errorf("parse revision of workflow %s: %w", definition.Name, err)
	}
	view.Publication = &gatewayapi.WorkflowPublication{ActiveRevision: &revision}
	return view, nil
}

// GetWorkflow returns the revision new runs on this cluster use.
func (s workerWorkflows) GetWorkflow(w http.ResponseWriter, r *http.Request, agent, name string) {
	auth, _ := requestAuthState(r.Context())
	definition, err := inputworkflow.ActiveDefinition(r.Context(), s.kube.live, auth.tenantNamespace, agent, name)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("workflow", err))
		return
	}
	view, err := decodePublished(definition)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

// ListWorkflowSummaries lists the workflows published to this cluster.
func (s workerWorkflows) ListWorkflowSummaries(w http.ResponseWriter, r *http.Request, agent string) {
	auth, _ := requestAuthState(r.Context())
	var list api.WorkflowDefinitionList
	if err := s.kube.live.List(r.Context(), &list, client.InNamespace(auth.tenantNamespace)); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	summaries := []gatewayapi.WorkflowSummary{}
	for i := range list.Items {
		item := &list.Items[i]
		if item.Spec.AgentName != agent || !configuration.Live(item) {
			continue
		}
		view, err := decodePublished(item)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		summaries = append(summaries, gatewayapi.WorkflowSummary{
			WorkflowName: view.WorkflowName,
			Title:        view.Title,
			Summary:      view.Summary,
			UpdatedAt:    view.UpdatedAt,
			Publication:  view.Publication,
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
			apiutil.WriteError(
				w, r,
				apiutil.NewError(http.StatusConflict, "turn_stopped", "This turn was stopped, so it cannot start a run", err),
			)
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
	local := runtime.LocalWorkflows{
		Target: configuration.Target{Reader: s.kube.live, Writer: s.kube.client},
	}
	run, err := local.Start(r.Context(), auth.workerAgent, start)
	if err != nil {
		apiutil.WriteError(w, r, workflowError(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusAccepted, workflowstore.RunSummary(run))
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
	local := runtime.LocalWorkflows{
		Target: configuration.Target{Reader: s.kube.live, Writer: s.kube.client},
	}
	run, err := local.Start(r.Context(), auth.workerAgent, &pb.StartRunRequest{
		WorkflowName: name,
		RequestKey:   cmp.Or(scheduledRunKey(r.Context(), params), uuid.NewString()),
		ScheduleName: scheduleName,
		ScheduleUid:  string(schedule.UID),
	})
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
	if d.ActorID == "" || d.WorkspaceUID != string(auth.workspaceUID) || d.AgentUID != string(auth.workerAgent.UID) {
		return false, nil
	}
	closed, _, _, err := s.execution().Disposition(ctx, agentexec.Target{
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
	runs, next, err := workflowstore.ListRuns(r.Context(), s.kube.client, auth.tenantNamespace, agent, name, params, pageLimit(params.Limit), offset, func(*api.WorkflowDelivery) bool { return true })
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
	definition, err := workflowstore.RunDefinition(run)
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
