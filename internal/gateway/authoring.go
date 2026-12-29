package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	pb "github.com/accuknox/agentz/internal/link/linkpb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type authorRoute struct {
	method, pattern string
	handle          func(*gatewayapi.ServerInterfaceWrapper, http.ResponseWriter, *http.Request)
}

const (
	dashboardsPath = "/api/agent/{agentName}/dashboard"
	dashboardPath  = dashboardsPath + "/{dashboardName}"
	workflowsPath  = "/api/workflow/{agentName}"
	schedulesPath  = workflowsPath + "/{workflowName}/schedule"
)

// Both ends expose exactly these generated operations. Local workflow reads,
// execution and steps do not enter the connector.
var authorRoutes = map[pb.Operation]authorRoute{
	pb.Operation_LIST_DASHBOARDS:        {"GET", dashboardsPath, (*gatewayapi.ServerInterfaceWrapper).ListAgentDashboards},
	pb.Operation_CREATE_DASHBOARD:       {"POST", dashboardsPath, (*gatewayapi.ServerInterfaceWrapper).CreateDashboard},
	pb.Operation_GET_DASHBOARD:          {"GET", dashboardPath, (*gatewayapi.ServerInterfaceWrapper).GetDashboard},
	pb.Operation_UPDATE_DASHBOARD:       {"PUT", dashboardPath, (*gatewayapi.ServerInterfaceWrapper).UpdateDashboard},
	pb.Operation_DELETE_DASHBOARD:       {"DELETE", dashboardPath, (*gatewayapi.ServerInterfaceWrapper).DeleteDashboard},
	pb.Operation_PUBLISH_DASHBOARD_DATA: {"POST", dashboardPath + "/widget/{widgetName}/data", (*gatewayapi.ServerInterfaceWrapper).PublishDashboardData},
	pb.Operation_QUERY_DASHBOARD:        {"POST", dashboardPath + "/query", (*gatewayapi.ServerInterfaceWrapper).QueryDashboard},
	pb.Operation_LIST_DASHBOARD_ROWS:    {"GET", dashboardPath + "/widget/{widgetName}/rows", (*gatewayapi.ServerInterfaceWrapper).ListDashboardTableRows},
	pb.Operation_CREATE_WORKFLOW:        {"POST", workflowsPath, (*gatewayapi.ServerInterfaceWrapper).CreateWorkflow},
	pb.Operation_DELETE_WORKFLOWS:       {"DELETE", workflowsPath, (*gatewayapi.ServerInterfaceWrapper).DeleteWorkflows},
	pb.Operation_CREATE_SCHEDULE:        {"POST", schedulesPath, (*gatewayapi.ServerInterfaceWrapper).CreateWorkflowSchedule},
	pb.Operation_UPDATE_SCHEDULE:        {"PUT", schedulesPath + "/{scheduleName}", (*gatewayapi.ServerInterfaceWrapper).UpdateWorkflowSchedule},
	pb.Operation_DELETE_SCHEDULE:        {"DELETE", schedulesPath + "/{scheduleName}", (*gatewayapi.ServerInterfaceWrapper).DeleteWorkflowSchedule},
}

func (s *Service) authoringRoutes(router chi.Router, wrapper gatewayapi.ServerInterfaceWrapper) {
	for op, route := range authorRoutes {
		w := wrapper
		if s.worker != nil {
			w.HandlerMiddlewares = append(slices.Clone(w.HandlerMiddlewares), func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.callAuthor(w, r, op) })
			})
		}
		router.MethodFunc(route.method, route.pattern, func(out http.ResponseWriter, r *http.Request) {
			route.handle(&w, out, r)
		})
	}
}

func (s *Service) callAuthor(w http.ResponseWriter, r *http.Request, op pb.Operation) {
	auth, ok := requestAuthState(r.Context())
	workspace := r.Header.Get("X-AgentZ-Workspace-ID")
	own := ok && auth.workerAgent != nil && auth.workspaceType == api.WorkspaceTypeGeneral
	redirected := len(r.Header.Values(installationHeader)) != 0 || workspace != "" && workspace != auth.workspaceID
	if !own || redirected {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("authoring requires the agent's own workspace")))
		return
	}
	query := r.URL.Query()
	call := &pb.AuthorCall{
		Operation:       op,
		WorkspaceId:     auth.workspaceID,
		WorkspaceUid:    string(auth.workspaceUID),
		AgentName:       auth.actorName,
		AgentUid:        string(auth.workerAgent.UID),
		DashboardName:   chi.URLParam(r, "dashboardName"),
		WidgetName:      chi.URLParam(r, "widgetName"),
		WorkflowName:    chi.URLParam(r, "workflowName"),
		ScheduleName:    chi.URLParam(r, "scheduleName"),
		IdempotencyKey:  r.Header.Get("Idempotency-Key"),
		PageToken:       query.Get("page_token"),
		EventTimeAfter:  query.Get("event_time_after"),
		EventTimeBefore: query.Get("event_time_before"),
		Sort:            query["sort"],
	}
	switch op {
	case pb.Operation_UPDATE_SCHEDULE:
		call.Revision = r.Header.Get("If-Match")
	case pb.Operation_UPDATE_DASHBOARD, pb.Operation_DELETE_DASHBOARD, pb.Operation_QUERY_DASHBOARD, pb.Operation_LIST_DASHBOARD_ROWS:
		call.Revision = query.Get("revision")
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.BadRequest("Cannot read the tool request", err))
		return
	}
	response, err := s.worker.authoring.Call(r.Context(), call, body)
	if status.Code(err) == codes.InvalidArgument {
		apiutil.WriteError(w, r, apiutil.BadRequest("Reduce the tool input and try again", err))
		return
	}
	if err != nil {
		message := "The reply was lost. Keep your input and check what was saved before retrying when the worker reconnects."
		code := "authoring_unresolved"
		if link.Undelivered(err) {
			code = "authoring_unavailable"
			message = "This tool needs a connection to the control plane. Keep your input and retry when the worker reconnects. Local steps can still run."
		}
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusServiceUnavailable, code, message, err))
		return
	}
	if response.Status == 0 {
		apiutil.WriteError(w, r, apiutil.Conflict("Upgrade the control plane and worker to matching versions to use this tool", errBadRequest))
		return
	}
	// A pod or its permissions may have changed while the CP was saving.
	reply := func(w http.ResponseWriter, r *http.Request) {
		now, ok := requestAuthState(r.Context())
		sameAgent := ok && now.workerAgent != nil && now.workerAgent.UID == auth.workerAgent.UID
		sameWorkspace := now.workspaceUID == auth.workspaceUID && now.workspaceID == auth.workspaceID && now.organizationID == auth.organizationID
		if !sameAgent || !sameWorkspace {
			apiutil.WriteError(w, r, resourceForbidden(errors.New("agent identity changed")))
			return
		}
		if len(response.Body) > 0 {
			w.Header().Set("Content-Type", "application/json")
		}
		if response.RetryAfterSeconds != 0 {
			w.Header().Set("Retry-After", strconv.FormatUint(uint64(response.RetryAfterSeconds), 10))
		}
		w.WriteHeader(int(response.Status))
		if len(response.Body) > 0 {
			_, _ = w.Write(response.Body)
		}
	}
	s.workerAuth(http.HandlerFunc(reply)).ServeHTTP(w, r)
}

type authorKey struct{}

func checkAuthoringWrite(ctx context.Context, tx pgx.Tx) *apiutil.APIError {
	principal, ok := ctx.Value(authorKey{}).(gatewaydb.GatewayAuthorizeWorkerAgentParams)
	if !ok {
		return nil
	}
	_, err := gatewaydb.New(tx).GatewayAuthorizeWorkerAgent(ctx, principal)
	if err != nil {
		return authorError(err)
	}
	return nil
}

func authorError(err error) *apiutil.APIError {
	if errors.Is(err, pgx.ErrNoRows) {
		return resourceForbidden(errors.New("the installation, workspace or agent is no longer authorized"))
	}
	return apiutil.RequestFailed(err)
}

func (s *Service) authorizeAuthor(r *http.Request) (requestAuth, error) {
	principal, ok := r.Context().Value(authorKey{}).(gatewaydb.GatewayAuthorizeWorkerAgentParams)
	name, _, allowed := agentRequestAccess(r)
	bound := name == principal.AgentName && principal.WorkspaceUid != "" && principal.AgentUid != ""
	if !ok || !allowed || !bound {
		return requestAuth{}, resourceForbidden(errBadRequest)
	}
	row, err := s.db.queries.GatewayAuthorizeWorkerAgent(r.Context(), principal)
	if err != nil {
		return requestAuth{}, authorError(err)
	}
	return requestAuth{
		actorType:       requestActorSystem,
		actorName:       name,
		actorID:         row.Namespace + ":" + name,
		organizationID:  row.OrganizationID,
		workspaceID:     principal.WorkspaceID,
		installationID:  principal.InstallationID.String(),
		workspaceUID:    types.UID(principal.WorkspaceUid),
		tenantNamespace: row.Namespace,
	}, nil
}

type authorResponse struct {
	limit  int
	header http.Header
	reply  pb.AuthorReply
}

// Header returns the reply's headers.
func (out *authorResponse) Header() http.Header { return out.header }

// WriteHeader records the reply's status.
func (out *authorResponse) WriteHeader(code int) { out.reply.Status = int32(code) }

// Write appends to the reply until link.AuthorReplyLimit.
func (out *authorResponse) Write(data []byte) (int, error) {
	if len(out.reply.Body)+len(data) > out.limit {
		out.reply.Status = http.StatusRequestEntityTooLarge
		out.reply.Body = []byte(`{"code":"response_too_large","message":"Request less data at a time."}`)
		return 0, io.ErrShortWrite
	}
	out.reply.Body = append(out.reply.Body, data...)
	return len(data), nil
}

func (s *Service) authorHandler() link.AuthorHandler {
	router := chi.NewRouter()
	router.Use(s.validateAPI())
	s.authoringRoutes(router, gatewayapi.ServerInterfaceWrapper{
		Handler: s,
		HandlerMiddlewares: []gatewayapi.MiddlewareFunc{
			requireExplicitCapability,
			s.tenantRequestWithAuth(s.authorizeAuthor),
			requirePlacedRoute,
			requireAgentBoundAccess(s),
		},
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			apiutil.WriteError(w, r, apiutil.BadRequest("Invalid tool arguments", err))
		},
	})
	return func(ctx context.Context, installation, enrollment uuid.UUID, call *pb.AuthorCall, body []byte) (*pb.AuthorReply, error) {
		principal := gatewaydb.GatewayAuthorizeWorkerAgentParams{
			InstallationID: installation,
			EnrollmentID:   enrollment,
			Generation:     call.Generation,
			WorkspaceID:    call.WorkspaceId,
			WorkspaceUid:   call.WorkspaceUid,
			AgentName:      call.AgentName,
			AgentUid:       call.AgentUid,
		}
		ctx = context.WithValue(ctx, authorKey{}, principal)
		req, err := authorRequest(ctx, call, body)
		if err != nil {
			return nil, err
		}
		out := &authorResponse{
			header: make(http.Header),
			limit:  link.AuthorReplyLimit(call.Operation),
		}
		router.ServeHTTP(out, req)
		if _, err := s.db.queries.GatewayAuthorizeWorkerAgent(ctx, principal); err != nil {
			out.reply.Body = nil
			apiutil.WriteError(out, req, authorError(err))
		}
		if out.reply.Status == http.StatusTooManyRequests {
			retryAfter := out.header.Get("Retry-After")
			if seconds, err := strconv.ParseUint(retryAfter, 10, 32); err == nil {
				out.reply.RetryAfterSeconds = uint32(seconds)
			}
		}
		return &out.reply, nil
	}
}

func authorRequest(ctx context.Context, call *pb.AuthorCall, body []byte) (*http.Request, error) {
	route, ok := authorRoutes[call.Operation]
	if !ok {
		return nil, status.Error(codes.Unimplemented, "Unsupported tool")
	}
	path := route.pattern
	params := map[string]string{
		"agentName":     call.AgentName,
		"dashboardName": call.DashboardName,
		"widgetName":    call.WidgetName,
		"workflowName":  call.WorkflowName,
		"scheduleName":  call.ScheduleName,
	}
	for field, value := range params {
		key := "{" + field + "}"
		present := strings.Contains(path, key)
		if !present && value == "" {
			continue
		}
		if !present || len(validation.IsDNS1123Label(value)) != 0 {
			return nil, status.Error(codes.InvalidArgument, "Invalid tool target")
		}
		path = strings.Replace(path, key, value, 1)
	}
	req, err := http.NewRequestWithContext(ctx, route.method, path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	if call.Revision != "" {
		switch call.Operation {
		case pb.Operation_UPDATE_SCHEDULE:
			req.Header.Set("If-Match", call.Revision)
		case pb.Operation_UPDATE_DASHBOARD, pb.Operation_DELETE_DASHBOARD, pb.Operation_QUERY_DASHBOARD, pb.Operation_LIST_DASHBOARD_ROWS:
			query.Set("revision", call.Revision)
		default:
			return nil, status.Error(codes.InvalidArgument, "This tool does not take a revision")
		}
	}
	filters := map[string]string{
		"page_token":        call.PageToken,
		"event_time_after":  call.EventTimeAfter,
		"event_time_before": call.EventTimeBefore,
	}
	for key, value := range filters {
		if value != "" {
			query.Set(key, value)
		}
	}
	query["sort"] = call.Sort
	req.URL.RawQuery = query.Encode()
	if call.IdempotencyKey != "" {
		req.Header.Set("Idempotency-Key", call.IdempotencyKey)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}
