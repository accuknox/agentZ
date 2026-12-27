package gateway

import (
	"context"
	"errors"
	"net/http"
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

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/steps"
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
	authoring   *link.Authoring
	runs        client.Reader
	manager     string
	submissions sync.Map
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
			authoring: cfg.Authoring,
			runs:      cfg.StepRuns,
			manager:   "system:serviceaccount:" + cfg.Namespace + ":" + cfg.Manager,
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
	s.workflowRoutes(r, tools, wrapper)
	tools.Get("/api/agent/{agentName}/activity", s.managerOnly(s.workerActivity))
	const base = "/api/agent/{agentName}/steps/{scope}/{scopeId}"
	tools.Get(base, wrapper.GetSteps)
	tools.Post(base+"/batches", wrapper.SubmitSteps)
	tools.Post(base+"/batches/{batchId}/cancel", wrapper.CancelStepBatch)
	tools.Post(base+"/receive", wrapper.ReceiveSteps)
	tools.Post(base+"/artifacts/download", wrapper.CreateArtifactDownload)
	tools.Post(base+"/artifacts/upload", wrapper.CreateArtifactUpload)
	tools.Get("/api/workflow/{agentName}/schedule", wrapper.ListAgentWorkflowSchedules)
	tools.Get("/api/workflow/{agentName}/{workflowName}/schedule", wrapper.ListWorkflowSchedules)
	return http.MaxBytesHandler(r, 2<<20)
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
			if apiErr, ok := errors.AsType[*apiutil.APIError](err); ok {
				apiutil.WriteError(w, r, apiErr)
			} else {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			}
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
	if len(names) != 1 || len(uids) != 1 || uids[0] == "" || agent.UID == "" || !configuration.Live(agent) {
		return requestAuth{}, deny
	}
	var pod corev1.Pod
	if err := s.kube.live.Get(ctx, client.ObjectKey{Namespace: agent.Namespace, Name: names[0]}, &pod); err != nil {
		return requestAuth{}, deny
	}
	if string(pod.UID) != uids[0] || !pod.DeletionTimestamp.IsZero() || pod.Spec.ServiceAccountName != agent.Name || pod.Labels[api.AgentLabel] != agent.Name || pod.Annotations[api.AgentUIDAnnotation] != string(agent.UID) {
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
