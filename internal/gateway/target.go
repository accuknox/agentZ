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
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime/configuration"
)

const installationHeader = "X-AgentZ-Installation-ID"

// targetRoutes manage Organisation resources on the cluster a request selects.
// Every other route refuses the header, so none can act on Hosted instead. Add a
// prefix once all of its operations run on a customer cluster.
var targetRoutes = []string{
	"/api/authorization",
	"/api/inference/provider",
	"/api/sandbox",
	"/api/skill",
	"/api/guardrails/connections",
	"/api/guardrails/effective",
	"/api/guardrails/policies",
	"/api/mcp-connection",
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
			field := gatewayapi.FieldError{Field: installationHeader, Message: "must be one cluster ID"}
			apiutil.WriteError(w, r, apiutil.BadRequest("invalid cluster", errBadRequest, field))
			return
		}
		if auth.claims.WorkspaceID != "" || r.Header.Get("X-AgentZ-Workspace-ID") != "" {
			field := gatewayapi.FieldError{Field: installationHeader, Message: "a workspace always uses its own cluster"}
			apiutil.WriteError(w, r, apiutil.BadRequest("cannot select a cluster for a workspace", errBadRequest, field))
			return
		}
		pattern := chi.RouteContext(r.Context()).RoutePattern()
		supported := slices.ContainsFunc(targetRoutes, func(prefix string) bool {
			return pattern == prefix || strings.HasPrefix(pattern, prefix+"/")
		})
		if !supported {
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

// runtimeClient reaches the runtime that holds a's resources. A customer cluster
// serves it over its link, and Hosted serves the same service in process.
func runtimeClient[C any](s *Service, a resourceAccess, desc *grpc.ServiceDesc, connect func(grpc.ClientConnInterface) C, hosted func(configuration.Target) any) (C, error) {
	if a.installationID == "" {
		target := configuration.Target{Reader: s.kube.authorityReader(), Writer: s.kube.client}
		return connect(hostedConn{desc: desc, server: hosted(target)}), nil
	}
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		var zero C
		return zero, err
	}
	return connect(conn), nil
}

// hostedConn calls a Hosted runtime's unary methods directly. Each call works on
// copies of its messages, as it would over a link.
type hostedConn struct {
	desc   *grpc.ServiceDesc
	server any
}

// Invoke runs method on the Hosted runtime.
func (c hostedConn) Invoke(ctx context.Context, method string, args, reply any, _ ...grpc.CallOption) error {
	name := method[strings.LastIndexByte(method, '/')+1:]
	i := slices.IndexFunc(c.desc.Methods, func(m grpc.MethodDesc) bool { return m.MethodName == name })
	if i < 0 {
		return status.Errorf(codes.Unimplemented, "Hosted does not serve %s", method)
	}
	decode := func(in any) error {
		proto.Merge(in.(proto.Message), args.(proto.Message))
		return nil
	}
	out, err := c.desc.Methods[i].Handler(c.server, ctx, decode, nil)
	if err != nil {
		return err
	}
	proto.Merge(reply.(proto.Message), out.(proto.Message))
	return nil
}

// NewStream refuses streams, which no Hosted runtime served this way has.
func (hostedConn) NewStream(_ context.Context, _ *grpc.StreamDesc, method string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
	return nil, status.Errorf(codes.Unimplemented, "Hosted does not stream %s", method)
}

type listPage[T any] interface {
	GetItems() []T
	GetNextPageToken() string
}

// listAll reads every page of a runtime's list. A cluster whose token does not
// advance would otherwise keep the caller reading forever.
func listAll[T any, P listPage[T]](list func(token string) (P, error)) ([]T, error) {
	var items []T
	var token string
	for {
		page, err := list(token)
		if err != nil {
			return nil, err
		}
		items = append(items, page.GetItems()...)
		next := page.GetNextPageToken()
		if next == "" {
			return items, nil
		}
		if next == token {
			return nil, status.Error(codes.Unavailable, "The list did not advance")
		}
		token = next
	}
}
