package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/go-chi/chi/v5"
	jwtrequest "github.com/golang-jwt/jwt/v5/request"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	visibility "sigs.k8s.io/kueue/client-go/clientset/versioned/typed/visibility/v1beta2"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/native"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/steps"
	"github.com/accuknox/agentz/internal/workflow"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// WorkerConfig supplies the local services available to native tools.
type WorkerConfig struct {
	Authoring                    *link.Authoring
	StepRuns                     client.Reader
	Client                       client.Client
	Kube                         kubernetes.Interface
	Queues                       visibility.VisibilityV1beta2Interface
	Namespace, Manager, Audience string
	SkillStore                   skill.Config
	Files                        *s3.Client
}

type workerTools struct {
	readRevision workflow.ReadRevision
	authoring    *link.Authoring
	runs         client.Reader
	manager      string
	submissions  sync.Map
}

// NewWorkerHandler serves the in-cluster API without control-plane credentials.
func NewWorkerHandler(ctx context.Context, cfg WorkerConfig) (http.Handler, error) {
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		return nil, err
	}
	s := &Service{
		ctx:     ctx,
		openAPI: spec,
		worker: &workerTools{
			authoring:    cfg.Authoring,
			readRevision: workflow.Objects{Files: cfg.Files, Bucket: cfg.SkillStore.Bucket}.Get,
			runs:         cfg.StepRuns,
			manager:      "system:serviceaccount:" + cfg.Namespace + ":" + cfg.Manager,
		},
		cfg: Config{InternalK8sTokenAudience: cfg.Audience, SkillStore: cfg.SkillStore},
		kube: kubeClients{
			client:    cfg.Client,
			live:      cfg.Client,
			cache:     cfg.Client,
			clientset: cfg.Kube,
			queues:    cfg.Queues,
		},
		storage: objectStorage{files: cfg.Files, fileSigner: s3.NewPresignClient(cfg.Files)},
	}
	go s.runStepFileSweep(ctx)
	go s.runStepDelivery(ctx)
	return s.workerRoutes(), nil
}

func (s *Service) workerRoutes() http.Handler {
	r := chi.NewRouter()
	r.Use(requestLog)
	r.Post(steps.ArtifactRoute, s.stepArtifact)
	wrapper := gatewayapi.ServerInterfaceWrapper{
		Handler:            s,
		HandlerMiddlewares: []gatewayapi.MiddlewareFunc{requireExplicitCapability, s.workerAuth},
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			apiutil.WriteError(w, r, apiutil.BadRequest("request is invalid", err))
		},
	}
	tools := r.With(s.validateAPI())
	s.authoringRoutes(tools, wrapper)
	tools.Get("/api/agent/{agentName}/activity", s.managerOnly(s.workerActivity))
	const stepsPath = "/api/agent/{agentName}/steps/{scope}/{scopeId}"
	tools.Get(stepsPath, wrapper.GetSteps)
	tools.Post(stepsPath+"/batches", wrapper.SubmitSteps)
	tools.Post(stepsPath+"/batches/{batchId}/cancel", wrapper.CancelStepBatch)
	tools.Post(stepsPath+"/receive", wrapper.ReceiveSteps)
	tools.Post(stepsPath+"/artifacts/download", wrapper.CreateArtifactDownload)
	tools.Post(stepsPath+"/artifacts/upload", wrapper.CreateArtifactUpload)
	tools.Get(workflowsPath+"/schedule", wrapper.ListAgentWorkflowSchedules)
	tools.Get(workflowsPath+"/{workflowName}/schedule", wrapper.ListWorkflowSchedules)

	workflows := wrapper
	workflows.Handler = workerWorkflows{s}
	const runPath = workflowsPath + "/{workflowName}/run/{runName}"
	tools.Get(workflowsPath, workflows.ListWorkflowSummaries)
	tools.Get(workflowsPath+"/{workflowName}", workflows.GetWorkflow)
	tools.Get(workflowsPath+"/{workflowName}/run", workflows.ListWorkflowRuns)
	tools.Post(workflowsPath+"/{workflowName}/run", workflows.StartWorkflowRun)
	tools.Post(schedulesPath+"/{scheduleName}/run", workflows.CreateWorkflowRun)
	tools.Get(runPath, workflows.GetWorkflowRun)
	tools.Get(runPath+"/definition", workflows.GetWorkflowRunDefinition)
	tools.Post(runPath+"/cancel", workflows.CancelWorkflowRun)
	tools.Patch(runPath+"/status", workflows.PatchWorkflowRunStatus)
	tools.Patch(runPath+"/nodes/{nodeName}/status", workflows.PatchWorkflowRunNodeStatus)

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
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		limit := int64(2 << 20)
		agent, workflowPath := strings.CutPrefix(req.URL.Path, "/api/workflow/")
		switch {
		case req.Method == http.MethodPost && workflowPath && !strings.Contains(agent, "/"):
			limit = link.WorkflowBodyLimit
		case strings.HasPrefix(req.URL.Path, opencodePrefix+"/"):
			limit = opencodeProxyBodyLimitBytes
		}
		req.Body = http.MaxBytesReader(w, req.Body, limit)
		r.ServeHTTP(w, req)
	})
}

func (s *Service) workerAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, err := (jwtrequest.BearerExtractor{}).ExtractToken(r)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.Unauthorized("missing bearer token", err))
			return
		}
		auth, err := s.resolveAgentRequestAuth(r, token)
		if err != nil {
			apiErr, ok := errors.AsType[*apiutil.APIError](err)
			if !ok {
				apiErr = apiutil.RequestFailed(err)
			}
			apiutil.WriteError(w, r, apiErr)
			return
		}
		ctx := context.WithValue(r.Context(), authContextKey{}, auth)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Service) workerActivity(w http.ResponseWriter, r *http.Request, agent *api.Agent) {
	busy, err := runtime.ActiveSessions(r.Context(), s.kube.live, agent)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.AgentActivity{InFlight: busy})
}

func (s *Service) workerIdentity(ctx context.Context, user authenticationv1.UserInfo, agent *api.Agent) (requestAuth, error) {
	deny := resourceForbidden(errors.New("the token is not bound to this live agent"))
	names, uids := user.Extra["authentication.kubernetes.io/pod-name"], user.Extra["authentication.kubernetes.io/pod-uid"]
	bound := len(names) == 1 && len(uids) == 1 && uids[0] != ""
	if !bound || agent.UID == "" || !configuration.Live(agent) {
		return requestAuth{}, deny
	}
	var pod corev1.Pod
	err := s.kube.live.Get(ctx, client.ObjectKey{Namespace: agent.Namespace, Name: names[0]}, &pod)
	if err != nil {
		return requestAuth{}, deny
	}
	current := string(pod.UID) == uids[0] && pod.DeletionTimestamp.IsZero()
	runsAgent := pod.Spec.ServiceAccountName == agent.Name && pod.Labels[api.AgentLabel] == agent.Name
	if !current || !runsAgent || pod.Annotations[api.AgentUIDAnnotation] != string(agent.UID) {
		return requestAuth{}, deny
	}
	var ws api.Workspace
	if err := s.kube.live.Get(ctx, client.ObjectKey{Name: agent.Namespace}, &ws); err != nil {
		return requestAuth{}, deny
	}
	if !metav1.IsControlledBy(agent, &ws) {
		return requestAuth{}, deny
	}
	ref := &pb.WorkspaceRef{
		WorkspaceId:    ws.Spec.WorkspaceID,
		OrganizationId: ws.Spec.OrganizationID,
		Uid:            string(ws.UID),
	}
	live, err := runtime.ReadyWorkspace(ctx, s.kube.live, ref)
	if err != nil || live.Name != agent.Namespace {
		return requestAuth{}, deny
	}
	return requestAuth{
		actorType:       requestActorSystem,
		actorName:       agent.Name,
		actorID:         agent.Namespace + ":" + agent.Name,
		workspaceID:     ws.Spec.WorkspaceID,
		workspaceUID:    ws.UID,
		workspaceType:   ws.Spec.Type,
		tenantNamespace: agent.Namespace,
		organizationID:  ws.Spec.OrganizationID,
		tenantName:      api.ScopeNamespace(api.ResourceScopeOrganisation, ws.Spec.OrganizationID),
		workerAgent:     agent,
	}, nil
}

// runControllerCalls are the native operations the WorkflowRun controller uses.
var runControllerCalls = []string{
	"session.create", "session.get", "session.remove", "session.prompt", "session.synthetic", "session.interrupt",
	"session.active", "session.message.list", "session.message.get", "experimental.job.list", "experimental.job.cancel",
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
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusServiceUnavailable,
			"agent_unavailable",
			"The agent is starting. Retry shortly",
			err,
		))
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
