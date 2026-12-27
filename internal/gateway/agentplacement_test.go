package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/accuknox/agentz/internal/authorization"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// TestPlacedAgentRoutesArePublished keeps a misspelled route from silently
// refusing agents on customer clusters.
func TestPlacedAgentRoutesArePublished(t *testing.T) {
	t.Parallel()
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	for route := range placedAgentRoutes {
		method, path, _ := strings.Cut(route, " ")
		item := spec.Paths.Value(path)
		if item == nil || item.GetOperation(method) == nil {
			t.Errorf("%s is not a published route", route)
		}
	}
}

// agentsOwnRoutes are called by an agent, a step or the manager. On a customer
// cluster its own gateway serves them, so the control plane refuses them.
var agentsOwnRoutes = map[string]bool{
	"GET /api/agent/{agentName}/activity":                                                  true,
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/artifacts/download":               true,
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/artifacts/upload":                 true,
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/batches":                          true,
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/batches/{batchId}/cancel":         true,
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/receive":                          true,
	"PATCH /api/workflow/{agentName}/{workflowName}/run/{runName}/nodes/{nodeName}/status": true,
	"POST /api/workflow/{agentName}/{workflowName}/run/{runName}/session/deliver":          true,
	"PATCH /api/workflow/{agentName}/{workflowName}/run/{runName}/status":                  true,
}

// TestEveryAgentRouteIsClassified fails for a new route until someone decides
// whether it serves agents on customer clusters.
func TestEveryAgentRouteIsClassified(t *testing.T) {
	t.Parallel()
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	for path, item := range spec.Paths.Map() {
		// Native routes have their own policy, and Coding stays hosted.
		native := strings.HasPrefix(path, "/api/opencode/") || strings.HasPrefix(path, "/api/coding/")
		if native || !strings.Contains(path, "{agentName}") {
			continue
		}
		for method := range item.Operations() {
			if route := method + " " + path; placedAgentRoutes[route] == agentsOwnRoutes[route] {
				t.Errorf("classify %s for agents on customer clusters", route)
			}
		}
	}
}

// TestUnlistedRoutesRefusePlacedAgents fails closed for a route that nobody
// has moved to customer clusters, before its handler runs.
func TestUnlistedRoutesRefusePlacedAgents(t *testing.T) {
	t.Parallel()
	queries := &sandboxQueries{
		permissions: []gatewaydb.GatewayResolvePermissionsRow{{Active: true, Superadmin: true}},
		workspace: gatewaydb.Workspace{
			ID:             testWorkspaceID,
			OrganizationID: testOrganizationID,
			Namespace:      testWorkspaceNS,
			State:          gatewaydb.WorkspaceStateReady,
			InstallationID: pgtype.UUID{Bytes: uuid.New(), Valid: true},
			WorkerUid:      pgtype.Text{String: "worker", Valid: true},
		},
	}
	svc := sandboxTestService(t, queries)
	handler := sandboxTestAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, allowed := range []bool{false, true} {
			ctx := r.Context()
			if allowed {
				ctx = placedAgents(ctx)
			}
			access, apiErr := svc.resolveAgentAccess(ctx, "", authorization.OperationListAgents)
			if allowed && (apiErr != nil || access.installationID == "" || access.owner.UID != "worker") {
				t.Errorf("listed route = %+v, %v", access, apiErr)
			}
			if !allowed && (apiErr == nil || apiErr.Code != "feature_unavailable" || access.authorized) {
				t.Errorf("unlisted route = %+v, %v", access, apiErr)
			}
		}
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-AgentZ-Workspace-ID", testWorkspaceID)
	handler.ServeHTTP(httptest.NewRecorder(), req)
}
