package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/accuknox/agentz/internal/authorization"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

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
			routed := apiErr == nil && access.installationID != "" && access.owner.UID == "worker"
			if allowed && !routed {
				t.Errorf("listed route = %+v, %v", access, apiErr)
			}
			refused := apiErr != nil && apiErr.Code == "feature_unavailable" && !access.authorized
			if !allowed && !refused {
				t.Errorf("unlisted route = %+v, %v", access, apiErr)
			}
		}
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-AgentZ-Workspace-ID", testWorkspaceID)
	handler.ServeHTTP(httptest.NewRecorder(), req)
}
