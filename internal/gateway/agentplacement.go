package gateway

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

// placedAgentRoutes lists the management routes that serve agents on customer
// clusters. Add a route once everything its handler reaches can call the
// cluster. Every other route refuses those agents.
var placedAgentRoutes = map[string]bool{
	"GET /api/agent/{agentName}/steps/{scope}/{scopeId}": true,
	"GET /api/dashboard":                                                             true,
	"GET /api/agent/{agentName}/dashboard":                                           true,
	"POST /api/agent/{agentName}/dashboard":                                          true,
	"GET /api/agent/{agentName}/dashboard/{dashboardName}":                           true,
	"PUT /api/agent/{agentName}/dashboard/{dashboardName}":                           true,
	"DELETE /api/agent/{agentName}/dashboard/{dashboardName}":                        true,
	"POST /api/agent/{agentName}/dashboard/{dashboardName}/query":                    true,
	"POST /api/agent/{agentName}/dashboard/{dashboardName}/widget/{widgetName}/data": true,
	"GET /api/agent/{agentName}/dashboard/{dashboardName}/widget/{widgetName}/rows":  true,

	"GET /api/chat-session":                                           true,
	"GET /api/chat-session-preference":                                true,
	"PUT /api/chat-session-preference":                                true,
	"GET /api/chat-session/watch":                                     true,
	"GET /api/chat-session/{agentName}/{sessionId}":                   true,
	"PATCH /api/chat-session/{agentName}/{sessionId}":                 true,
	"GET /api/chat-session/{agentName}/{sessionId}/background":        true,
	"GET /api/chat-session/{agentName}/{sessionId}/input":             true,
	"POST /api/chat-session/{agentName}/{sessionId}/input":            true,
	"PATCH /api/chat-session/{agentName}/{sessionId}/input/{inputId}": true,

	"GET /api/agent/{agentName}/browser/{sessionId}":  true,
	"POST /api/agent/{agentName}/browser/{sessionId}": true,
	"PUT /api/agent/{agentName}/browser/{sessionId}":  true,
	"GET /api/agent":                                 true,
	"POST /api/agent":                                true,
	"POST /api/agent/watch":                          true,
	"PUT /api/agent/{agentName}":                     true,
	"DELETE /api/agent/{agentName}":                  true,
	"GET /api/agent/{agentName}/tools":               true,
	"POST /api/agent/{agentName}/tools":              true,
	"GET /api/agent/{agentName}/tools/{toolName}":    true,
	"PUT /api/agent/{agentName}/tools/{toolName}":    true,
	"DELETE /api/agent/{agentName}/tools/{toolName}": true,
	"POST /api/agent/{agentName}/wake":               true,
	"GET /api/agent/{agentName}/model-catalog":       true,
	"GET /api/agent/{agentName}/compute":             true,
	"GET /api/agent/{agentName}/owner":               true,
	"PUT /api/agent/{agentName}/owner":               true,
	"GET /api/agent/{agentName}/access-targets":      true,
	"GET /api/agent/{agentName}/share":               true,
	"POST /api/agent/{agentName}/share":              true,
	"DELETE /api/agent/{agentName}/share/{shareId}":  true,

	"POST /api/agent/{agentName}/fs/directory":                           true,
	"DELETE /api/agent/{agentName}/fs/entry":                             true,
	"GET /api/agent/{agentName}/fs/file":                                 true,
	"POST /api/agent/{agentName}/fs/file":                                true,
	"PUT /api/agent/{agentName}/fs/file":                                 true,
	"GET /api/agent/{agentName}/fs/raw":                                  true,
	"PUT /api/agent/{agentName}/fs/raw":                                  true,
	"POST /api/agent/{agentName}/fs/rename":                              true,
	"GET /api/agent/{agentName}/fs/stat":                                 true,
	"GET /api/agent/{agentName}/skill":                                   true,
	"DELETE /api/agent/{agentName}/skill":                                true,
	"POST /api/agent/{agentName}/skill/export":                           true,
	"POST /api/agent/skill/import":                                       true,
	"POST /api/agent/skill/import/preview":                               true,
	"POST /api/skill/import":                                             true,
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/files/download": true,

	"GET /api/lens/{agentName}/{sessionID}/trace":                         true,
	"GET /api/lens/{agentName}/{sessionID}/trace/{traceID}/span":          true,
	"GET /api/lens/{agentName}/{sessionID}/trace/{traceID}/span/{spanID}": true,
	"GET /api/lens/{agentName}/mcp/graph":                                 true,
	"GET /api/lens/{agentName}/observability/file":                        true,
	"GET /api/lens/{agentName}/observability/file/summary":                true,
	"GET /api/lens/{agentName}/observability/network":                     true,
	"GET /api/lens/{agentName}/observability/network/summary":             true,
	"GET /api/lens/{agentName}/observability/process":                     true,
	"GET /api/lens/{agentName}/observability/process/summary":             true,

	"GET /api/workflow/{agentName}/{workflowName}/evaluation":                   true,
	"POST /api/workflow/{agentName}/{workflowName}/evaluation":                  true,
	"GET /api/workflow/{agentName}/{workflowName}/evaluation/{evaluationId}":    true,
	"PATCH /api/workflow/{agentName}/{workflowName}/evaluation/{evaluationId}":  true,
	"DELETE /api/workflow/{agentName}/{workflowName}/evaluation/{evaluationId}": true,

	"GET /api/workflow/{agentName}/schedule":                                    true,
	"GET /api/workflow/{agentName}/{workflowName}/schedule":                     true,
	"POST /api/workflow/{agentName}/{workflowName}/schedule":                    true,
	"PUT /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}":      true,
	"DELETE /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}":   true,
	"POST /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}/run": true,

	"GET /api/workflow":                                                     true,
	"GET /api/workflow/{agentName}":                                         true,
	"POST /api/workflow/{agentName}":                                        true,
	"DELETE /api/workflow/{agentName}":                                      true,
	"GET /api/workflow/{agentName}/{workflowName}":                          true,
	"PUT /api/workflow/{agentName}/{workflowName}/lock":                     true,
	"GET /api/workflow/{agentName}/webhook":                                 true,
	"POST /api/workflow/{agentName}/{workflowName}/webhook":                 true,
	"GET /api/workflow/{agentName}/{workflowName}/run":                      true,
	"POST /api/workflow/{agentName}/{workflowName}/run":                     true,
	"POST /api/workflow/{agentName}/{workflowName}/run/watch":               true,
	"GET /api/workflow/{agentName}/{workflowName}/run/{runName}":            true,
	"DELETE /api/workflow/{agentName}/{workflowName}/run/{runName}":         true,
	"GET /api/workflow/{agentName}/{workflowName}/run/{runName}/definition": true,
	"POST /api/workflow/{agentName}/{workflowName}/run/{runName}/cancel":    true,
	"GET /api/workflow/{agentName}/{workflowName}/run/{runName}/watch":      true,

	"GET /api/secret/{agentName}":                                   true,
	"POST /api/secret/{agentName}":                                  true,
	"POST /api/secret/{agentName}/watch":                            true,
	"POST /api/secret/{agentName}/delete":                           true,
	"POST /api/secret/{agentName}/credential":                       true,
	"POST /api/secret/{agentName}/authorization":                    true,
	"POST /api/secret/{agentName}/authorization/discovery":          true,
	"GET /api/secret/{agentName}/credential/{credentialId}":         true,
	"PUT /api/secret/{agentName}/credential/{credentialId}":         true,
	"POST /api/secret/{agentName}/credential/{credentialId}/cancel": true,
}

type placedAgentsKey struct{}

// placedAgents lets resolveAgentAccess return agents on customer clusters for
// work done under ctx. Management routes use placedAgentRoutes instead.
func placedAgents(ctx context.Context) context.Context {
	return context.WithValue(ctx, placedAgentsKey{}, true)
}

func allowsPlacedAgents(ctx context.Context) bool {
	allowed, _ := ctx.Value(placedAgentsKey{}).(bool)
	return allowed
}

// requirePlacedRoute must be mounted before requireAgentBoundAccess.
func requirePlacedRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if placedAgentRoutes[r.Method+" "+chi.RouteContext(r.Context()).RoutePattern()] {
			r = r.WithContext(placedAgents(r.Context()))
		}
		next.ServeHTTP(w, r)
	})
}

var errPlacedAgentUnsupported = apiutil.NewError(
	http.StatusConflict,
	"feature_unavailable",
	"This is not available for agents on your own cluster",
	errors.New("route does not serve agents on customer clusters"),
)

func (s *Service) activeAgent(ctx context.Context, access resourceAccess, name string, requireUID bool) (gatewaydb.Agent, *apiutil.APIError) {
	row, err := s.db.queries.GatewayGetAgentForDeletion(ctx, gatewaydb.GatewayGetAgentForDeletionParams{
		TenantNamespace: access.namespace,
		AgentName:       name,
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && row.DeletingAt.Valid {
		return gatewaydb.Agent{}, agentNotFound(name)
	}
	if err != nil {
		return gatewaydb.Agent{}, apiutil.RequestFailed(err)
	}
	if requireUID && row.KubernetesUid == "" {
		return gatewaydb.Agent{}, apiutil.Conflict("This agent is still being created. Try again shortly", errors.New("agent has no UID"))
	}
	return row, nil
}

// agentRef names the current incarnation of an agent, which must have finished
// being created.
func (s *Service) agentRef(ctx context.Context, access resourceAccess, name string) (*pb.AgentRef, *apiutil.APIError) {
	row, apiErr := s.activeAgent(ctx, access, name, true)
	if apiErr != nil {
		return nil, apiErr
	}
	return &pb.AgentRef{
		Scope:      access.configurationScope(),
		Name:       name,
		Uid:        row.KubernetesUid,
		ResourceId: row.ResourceID,
	}, nil
}
