package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type openCodeKeyQueries struct {
	apiKeyQueries
	scope   gatewaydb.GatewayGetAPIKeyScopeByKeyRow
	targets []gatewaydb.GatewayListAPIKeyTargetsRow
	expires time.Time
}

func (q *openCodeKeyQueries) GatewayGetAPIKeyByHash(_ context.Context, arg gatewaydb.GatewayGetAPIKeyByHashParams) (gatewaydb.GatewayGetAPIKeyByHashRow, error) {
	hash := sha256.Sum256([]byte("client-key"))
	known := arg.ConfigID == "opencode" && arg.Key == base64.RawURLEncoding.EncodeToString(hash[:])
	if !known || !q.expires.After(arg.NowAt.Time) {
		return gatewaydb.GatewayGetAPIKeyByHashRow{}, pgx.ErrNoRows
	}
	return gatewaydb.GatewayGetAPIKeyByHashRow{
		ID:          q.scope.ApiKeyID,
		ReferenceID: q.scope.OrganizationID,
		ExpiresAt:   pgtype.Timestamp{Time: q.expires, Valid: true},
	}, nil
}

func (q *openCodeKeyQueries) GatewayGetAPIKeyScopeByKey(context.Context, gatewaydb.GatewayGetAPIKeyScopeByKeyParams) (gatewaydb.GatewayGetAPIKeyScopeByKeyRow, error) {
	return q.scope, nil
}

func (q *openCodeKeyQueries) GatewayListAPIKeyTargets(context.Context, string) ([]gatewaydb.GatewayListAPIKeyTargetsRow, error) {
	return q.targets, nil
}

func (q *openCodeKeyQueries) GatewayListAgentRelationships(_ context.Context, arg gatewaydb.GatewayListAgentRelationshipsParams) ([]gatewaydb.GatewayListAgentRelationshipsRow, error) {
	return []gatewaydb.GatewayListAgentRelationshipsRow{{AgentName: arg.AgentName.String, OwnerUserID: testUserID}}, nil
}

func TestOpenCodeRoutes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "opencode" || password != "agent-password" {
			t.Error("expected the coder Agent's own credential")
		}
		if strings.HasPrefix(r.URL.Path, "/api/pty/") {
			if r.URL.Query().Get("ticket") != "single-use" || r.Header.Get("Upgrade") != "websocket" {
				t.Error("missing OpenCode ticket or WebSocket upgrade")
			}
		}
		w.Write([]byte(r.URL.Path))
	}))
	defer upstream.Close()
	s := proxyTestService(t, upstream.Listener.Addr().String(), "agent-uid")
	s.kube.clientset = fake.NewClientset()
	s.cfg.AllowedWebOrigins = []string{"https://app.example.com"}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, testOrganizationID)
	ready := metav1.Condition{Type: api.TenantConditionReady, Status: metav1.ConditionTrue}
	tenant := &api.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Name:   org,
			Labels: map[string]string{api.TenantOrganizationIDLabel: org},
		},
		Spec: api.TenantSpec{OrganizationID: testOrganizationID},
		Status: api.TenantStatus{
			Namespace:  org,
			Conditions: []metav1.Condition{ready},
		},
	}
	if err := s.kube.client.Create(t.Context(), tenant); err != nil {
		t.Fatal(err)
	}
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	s.openAPI = spec
	q := &openCodeKeyQueries{
		scope: gatewaydb.GatewayGetAPIKeyScopeByKeyRow{
			ApiKeyID:       "key-1",
			OrganizationID: testOrganizationID,
			WorkspaceID:    testWorkspaceID,
			CreatorUserID:  testUserID,
		},
		expires: time.Now().Add(time.Hour),
		targets: []gatewaydb.GatewayListAPIKeyTargetsRow{
			{TargetType: gatewaydb.ApiKeyTargetTypeAgent, AgentName: "other"},
			{TargetType: gatewaydb.ApiKeyTargetTypeAgent, AgentName: "coder"},
		},
	}
	q.workspace = gatewaydb.Workspace{
		ID:             testWorkspaceID,
		OrganizationID: testOrganizationID,
		Namespace:      testWorkspaceNS,
	}
	q.permissions = []gatewaydb.GatewayResolvePermissionsRow{{Active: true, Superadmin: true}}
	s.db.queries = q
	main, mobile := s.routes(), s.openCodeRoutes()
	check := func(router http.Handler, path, username string, status int, body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if req.URL.Query().Has("ticket") {
			req.Header.Set("Origin", "https://app.example.com")
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
		}
		switch username {
		case "NoAuth":
		case "Bearer":
			req.Header.Set("Authorization", "Bearer client-key")
		default:
			req.SetBasicAuth(username, "client-key")
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		got := res.Body.String()
		if res.Code != status || !strings.Contains(got, body) {
			t.Errorf("%s GET %s = %d %s, want %d containing %q", username, path, res.Code, got, status, body)
		} else if status == http.StatusOK && got != body {
			t.Errorf("upstream path = %q, want %q", got, body)
		}
	}
	for _, path := range []string{"/api/agent", "/api/mcp", "/api/skill"} {
		check(mobile, path, "coder", http.StatusOK, path)
	}
	check(mobile, "/api/pty/pty_test/connect?ticket=single-use", "coder", http.StatusOK, "/api/pty/pty_test/connect")
	check(mobile, "/api/agent", "opencode", http.StatusBadRequest, "set the username to the Agent's name")
	check(mobile, "/api/agent", "", http.StatusBadRequest, "set the username to the Agent's name")
	check(mobile, "/api/agent", "unknown", http.StatusUnauthorized, "missing or invalid credentials")
	check(mobile, "/api/agent", "Bearer", http.StatusUnauthorized, "missing or invalid credentials")
	check(mobile, "/api/pty/pty_test/connect?ticket=single-use", "NoAuth", http.StatusUnauthorized, "missing or invalid credentials")
	check(mobile, "/api/opencode/coder/api/agent", "coder", http.StatusNotFound, "route not found")
	check(main, "/api/opencode/coder/api/agent", "opencode", http.StatusOK, "/api/agent")
	check(main, "/api/opencode/coder/api/pty/pty_test/connect?ticket=single-use", "opencode", http.StatusOK, "/api/pty/pty_test/connect")
	check(main, "/api/opencode/coder/api/agent", "coder", http.StatusUnauthorized, "missing or invalid credentials")
	check(main, "/api/opencode/unknown/api/agent", "opencode", http.StatusUnauthorized, "missing or invalid credentials")
	check(mobile, "/api/pair", "coder", http.StatusBadRequest, "API keys tab")
	check(main, "/api/opencode/coder/api/pair", "opencode", http.StatusBadRequest, "API keys tab")

	preflight := func(router http.Handler, path, origin string, allowed bool) {
		t.Helper()
		req := httptest.NewRequest(http.MethodOptions, path, nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", http.MethodDelete)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		got := res.Code == http.StatusOK && res.Header().Get("Access-Control-Allow-Origin") == origin &&
			res.Header().Get("Access-Control-Allow-Methods") == http.MethodDelete
		if got != allowed {
			t.Errorf("%s preflight from %s = %d %v, want allowed %v", path, origin, res.Code, res.Header(), allowed)
		}
	}
	for _, origin := range []string{"https://app.example.com", "oc://renderer", "http://localhost:4096", "https://app.opencode.ai"} {
		preflight(main, "/api/opencode/coder/api/session/ses_test", origin, true)
		preflight(mobile, "/api/session/ses_test", origin, true)
	}
	for _, origin := range []string{"https://attacker.example", "https://opencode.ai.attacker.example", "http://localhost.attacker.example:80"} {
		preflight(main, "/api/opencode/coder/api/session/ses_test", origin, false)
		preflight(mobile, "/api/session/ses_test", origin, false)
	}
	preflight(main, "/api/workspaces", "https://app.example.com", true)
	preflight(main, "/api/workspaces", "oc://renderer", false)

	other, coder := q.targets[0], q.targets[1]
	q.targets = []gatewaydb.GatewayListAPIKeyTargetsRow{other}
	check(main, "/api/opencode/coder/api/agent", "opencode", http.StatusUnauthorized, "missing or invalid credentials")
	check(mobile, "/api/agent", "coder", http.StatusUnauthorized, "missing or invalid credentials")
	q.targets = []gatewaydb.GatewayListAPIKeyTargetsRow{other, coder}
	check(main, "/api/opencode/coder/api/agent", "opencode", http.StatusOK, "/api/agent")
	check(mobile, "/api/agent", "coder", http.StatusOK, "/api/agent")

	q.targets = q.targets[1:]
	check(mobile, "/api/agent", "opencode", http.StatusOK, "/api/agent")
	check(mobile, "/api/agent", "", http.StatusOK, "/api/agent")
	check(main, "/api/opencode/coder/api/agent", "", http.StatusUnauthorized, "missing or invalid credentials")
	check(mobile, "/api/agent", "other", http.StatusUnauthorized, "missing or invalid credentials")
	q.scope.RevokedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	check(mobile, "/api/agent", "coder", http.StatusUnauthorized, "missing or invalid credentials")
	q.scope.RevokedAt = pgtype.Timestamptz{}
	q.expires = time.Now().Add(-time.Hour)
	check(mobile, "/api/agent", "coder", http.StatusUnauthorized, "missing or invalid credentials")
	q.expires = time.Now().Add(time.Hour)
	q.targets = nil
	check(mobile, "/api/agent", "opencode", http.StatusUnauthorized, "missing or invalid credentials")
}

// On the OpenCode host, the ingress sends /auth/connect to web for pairing.
func TestOpenCodeRoutesAvoidWebIngress(t *testing.T) {
	for _, route := range opencodeRoutes {
		path, ok := strings.CutPrefix(route.Path, opencodeAgentPath)
		if !ok {
			t.Fatalf("unexpected OpenCode route prefix in %s", route.Path)
		}
		if path == "/auth" || strings.HasPrefix(path, "/auth/") {
			t.Errorf("ingress routes OpenCode path %s to web", path)
		}
	}
}
