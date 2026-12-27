package gateway

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

const installationHeader = "X-AgentZ-Installation-ID"

// targetRoutes manage Organisation resources on the cluster a request selects.
// Every other route refuses the header, so none can act on Hosted instead. Add a
// prefix once all of its operations run on a customer cluster.
var targetRoutes = []string{"/api/authorization", "/api/inference/provider", "/api/sandbox", "/api/skill", "/api/guardrails/connections", "/api/guardrails/effective", "/api/guardrails/policies", "/api/mcp-connection"}

func targetRoute(pattern string) bool {
	return slices.ContainsFunc(targetRoutes, func(prefix string) bool {
		return pattern == prefix || strings.HasPrefix(pattern, prefix+"/")
	})
}

// selectTarget binds an Organisation request to one of its organization's clusters.
func (s *Service) selectTarget(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values(installationHeader)
		if len(values) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		auth, ok := requestAuthState(r.Context())
		if !ok || auth.claims == nil {
			apiutil.WriteError(w, r, resourceForbidden(errors.New("only a signed-in user can select a cluster")))
			return
		}
		id, err := uuid.Parse(values[0])
		if err != nil || len(values) > 1 {
			field := gatewayapi.FieldError{
				Field:   installationHeader,
				Message: "must be one cluster ID",
			}
			apiutil.WriteError(w, r, apiutil.BadRequest("invalid cluster", errBadRequest, field))
			return
		}
		if auth.claims.WorkspaceID != "" || r.Header.Get("X-AgentZ-Workspace-ID") != "" {
			field := gatewayapi.FieldError{
				Field:   installationHeader,
				Message: "a workspace always uses its own cluster",
			}
			apiutil.WriteError(w, r, apiutil.BadRequest("cannot select a cluster for a workspace", errBadRequest, field))
			return
		}
		if !targetRoute(chi.RouteContext(r.Context()).RoutePattern()) {
			apiutil.WriteError(w, r, targetUnsupported(errors.New("route has no runtime on customer clusters")))
			return
		}
		_, err = s.db.queries.GatewayFindInstallation(r.Context(), gatewaydb.GatewayFindInstallationParams{
			ID:             id,
			OrganizationID: auth.claims.OrganizationID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			apiutil.WriteError(w, r, clusterNotFound(id))
			return
		}
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		auth.targetID = id.String()
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authContextKey{}, auth)))
	})
}

func targetUnsupported(cause error) *apiutil.APIError {
	return apiutil.NewError(http.StatusConflict, "feature_unavailable", "This is not available on customer clusters", cause)
}
