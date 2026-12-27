package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type targetQueries struct {
	sandboxQueries
	installation uuid.UUID
}

func (q *targetQueries) GatewayFindInstallation(_ context.Context, arg gatewaydb.GatewayFindInstallationParams) (uuid.UUID, error) {
	if arg.ID == q.installation && arg.OrganizationID == testOrganizationID {
		return arg.ID, nil
	}
	return uuid.Nil, pgx.ErrNoRows
}

type targetRequest struct {
	name, path, workspace string
	targets               []string
	want                  int
}

// TestOrganizationTargetNeverFallsBackToHosted refuses every request whose
// cluster cannot be honored, before a handler could act on Hosted.
func TestOrganizationTargetNeverFallsBackToHosted(t *testing.T) {
	t.Parallel()
	own := uuid.New()
	svc := &Service{}
	svc.db.queries = &targetQueries{installation: own}
	requests := []targetRequest{
		{"unregistered or foreign cluster", "/api/sandbox", "", []string{uuid.NewString()}, http.StatusNotFound},
		{"malformed cluster", "/api/sandbox", "", []string{"hosted"}, http.StatusBadRequest},
		{"two clusters", "/api/sandbox", "", []string{own.String(), own.String()}, http.StatusBadRequest},
		{"workspace override", "/api/sandbox", testWorkspaceID, []string{own.String()}, http.StatusBadRequest},
		{"unsupported route", "/api/workspace", "", []string{own.String()}, http.StatusConflict},
	}
	for _, tt := range requests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			router := gatewayapi.HandlerWithOptions(svc, gatewayapi.ChiServerOptions{
				Middlewares: []gatewayapi.MiddlewareFunc{sandboxTestAuth, svc.selectTarget, func(http.Handler) http.Handler {
					return http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the request reached a handler") })
				}},
			})
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req.Header.Set("X-AgentZ-Workspace-ID", tt.workspace)
			for _, target := range tt.targets {
				req.Header.Add(installationHeader, target)
			}
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", res.Code, tt.want, res.Body)
			}
		})
	}
}
