package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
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
	tickets map[string]openCodeTicketRow
}

// GatewayRetiredScope reports a live organization and cluster.
func (*openCodeKeyQueries) GatewayRetiredScope(context.Context, gatewaydb.GatewayRetiredScopeParams) (gatewaydb.GatewayRetiredScopeRow, error) {
	return gatewaydb.GatewayRetiredScopeRow{}, nil
}

type openCodeTicketRow struct {
	gatewaydb.GatewayCreateOpenCodeTicketParams
	expires time.Time
}

func (q *openCodeKeyQueries) GatewayGetChatSession(context.Context, gatewaydb.GatewayGetChatSessionParams) (gatewaydb.ChatSession, error) {
	return gatewaydb.ChatSession{}, pgx.ErrNoRows
}

func (q *openCodeKeyQueries) GatewayCreateOpenCodeTicket(_ context.Context, arg gatewaydb.GatewayCreateOpenCodeTicketParams) error {
	q.tickets[string(arg.TicketHash)] = openCodeTicketRow{arg, time.Now().Add(time.Duration(arg.LifetimeSeconds) * time.Second)}
	return nil
}

// GatewayConsumeOpenCodeTicket spends the ticket before checking it, like the query.
func (q *openCodeKeyQueries) GatewayConsumeOpenCodeTicket(_ context.Context, arg gatewaydb.GatewayConsumeOpenCodeTicketParams) (gatewaydb.GatewayConsumeOpenCodeTicketRow, error) {
	ticket, ok := q.tickets[string(arg.TicketHash)]
	delete(q.tickets, string(arg.TicketHash))
	valid := ok && ticket.expires.After(time.Now()) && ticket.ConnectRoute == arg.ConnectRoute &&
		ticket.PtyID == arg.PtyID && ticket.ApiKeyID == q.scope.ApiKeyID && arg.ConfigID == "opencode" &&
		q.expires.After(arg.NowAt.Time)
	if !valid {
		return gatewaydb.GatewayConsumeOpenCodeTicketRow{}, pgx.ErrNoRows
	}
	return gatewaydb.GatewayConsumeOpenCodeTicketRow{
		ID:          q.scope.ApiKeyID,
		ReferenceID: q.scope.OrganizationID,
		ExpiresAt:   pgtype.Timestamp{Time: q.expires, Valid: true},
		AgentName:   ticket.AgentName,
	}, nil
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

// openCodeRoutesFixture serves the coder Agent, whose OpenCode issues numbered terminal tickets,
// to a key that reaches it and the other Agent.
func openCodeRoutesFixture(t *testing.T) (*openCodeKeyQueries, http.Handler, http.Handler) {
	t.Helper()
	q, s := openCodeServiceFixture(t)
	return q, s.routes(), s.openCodeRoutes()
}

func openCodeServiceFixture(t *testing.T) (*openCodeKeyQueries, *Service) {
	t.Helper()
	var issued atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "opencode" || password != "agent-password" {
			t.Error("expected the coder Agent's own credential")
		}
		if strings.HasSuffix(r.URL.Path, "/connect-token") {
			fmt.Fprintf(w, `{"data":{"ticket":"ticket-%d","expires_in":60}}`, issued.Add(1))
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/connect") && (r.URL.Query().Get("ticket") == "" || r.Header.Get("Upgrade") != "websocket") {
			t.Error("missing OpenCode ticket or WebSocket upgrade")
		}
		w.Write([]byte(r.URL.Path))
	}))
	t.Cleanup(upstream.Close)
	s := proxyTestService(t, upstream.Listener.Addr().String(), "agent-uid")
	s.kube.clientset = fake.NewClientset()
	s.streams.resetAuthority(t.Context())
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
		tickets: map[string]openCodeTicketRow{},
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
	return q, s
}

func TestOpenCodeRoutes(t *testing.T) {
	q, main, mobile := openCodeRoutesFixture(t)
	check := func(router http.Handler, path, username string, status int, body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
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
		matches := strings.Contains(got, body)
		if status == http.StatusOK {
			matches = got == body
		}
		if res.Code != status || !matches {
			t.Errorf("%s GET %s = %d %s, want %d with %q", username, path, res.Code, got, status, body)
		}
	}
	check(mobile, "/api/agent", "coder", http.StatusOK, "/api/agent")
	check(mobile, "/api/agent", "opencode", http.StatusBadRequest, "set the username to the Agent's name")
	check(mobile, "/api/agent", "", http.StatusBadRequest, "set the username to the Agent's name")
	check(mobile, "/api/agent", "unknown", http.StatusUnauthorized, "missing or invalid credentials")
	check(mobile, "/api/agent", "Bearer", http.StatusUnauthorized, "missing or invalid credentials")
	check(mobile, "/api/opencode/coder/api/agent", "coder", http.StatusNotFound, "route not found")
	check(main, "/api/opencode/coder/api/agent", "opencode", http.StatusOK, "/api/agent")
	check(main, "/api/opencode/coder/api/agent", "coder", http.StatusUnauthorized, "missing or invalid credentials")
	check(main, "/api/opencode/unknown/api/agent", "opencode", http.StatusUnauthorized, "missing or invalid credentials")
	check(mobile, "/api/pair", "coder", http.StatusBadRequest, "Connect tab")
	check(main, "/api/opencode/coder/api/pair", "opencode", http.StatusBadRequest, "Connect tab")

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

// TestOpenCodeTerminalTickets authenticates a terminal upgrade by its ticket alone, once, and
// only as the key, Agent and terminal the ticket was issued for.
func TestOpenCodeTerminalTickets(t *testing.T) {
	q, main, mobile := openCodeRoutesFixture(t)
	mint := func(router http.Handler, path, username string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path+"/connect-token", nil)
		req.SetBasicAuth(username, "client-key")
		req.Header.Set("Origin", "oc://renderer")
		req.Header.Set("X-Opencode-Ticket", "1")
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		var token openCodeTicketResponse
		err := json.Unmarshal(res.Body.Bytes(), &token)
		if err != nil || res.Code != http.StatusOK || token.Data.Ticket == "" {
			t.Fatalf("POST %s/connect-token = %d %s", path, res.Code, res.Body)
		}
		return token.Data.Ticket
	}
	connect := func(router http.Handler, path, ticket, username string, status int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path+"/connect?ticket="+url.QueryEscape(ticket), nil)
		req.Header.Set("Origin", "oc://renderer")
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		if username != "" {
			req.SetBasicAuth(username, "client-key")
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != status {
			t.Errorf("GET %s/connect = %d %s, want %d", path, res.Code, res.Body, status)
		}
	}
	const pty = "/api/opencode/coder/api/pty/pty_1"
	const persistent = "/api/opencode/coder/api/experimental/persistent-pty/pty_1"

	ticket := mint(main, pty, "opencode")
	connect(main, pty, ticket, "", http.StatusOK)
	connect(main, pty, ticket, "", http.StatusUnauthorized)

	ticket = mint(mobile, "/api/pty/pty_1", "coder")
	connect(mobile, "/api/pty/pty_1", ticket, "", http.StatusOK)

	ticket = mint(main, persistent, "opencode")
	connect(main, persistent, ticket, "", http.StatusOK)

	ticket = mint(main, pty, "opencode")
	connect(main, "/api/opencode/coder/api/pty/pty_2", ticket, "", http.StatusUnauthorized)
	connect(main, pty, ticket, "", http.StatusUnauthorized)

	ticket = mint(main, pty, "opencode")
	connect(main, persistent, ticket, "", http.StatusUnauthorized)

	ticket = mint(main, pty, "opencode")
	connect(main, "/api/opencode/other/api/pty/pty_1", ticket, "", http.StatusUnauthorized)

	ticket = mint(main, pty, "opencode")
	for hash, row := range q.tickets {
		row.expires = time.Now().Add(-time.Second)
		q.tickets[hash] = row
	}
	connect(main, pty, ticket, "", http.StatusUnauthorized)

	ticket = mint(main, pty, "opencode")
	q.scope.RevokedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	connect(main, pty, ticket, "", http.StatusUnauthorized)
	q.scope.RevokedAt = pgtype.Timestamptz{}

	ticket = mint(main, pty, "opencode")
	targets := q.targets
	q.targets = q.targets[:1]
	connect(main, pty, ticket, "", http.StatusUnauthorized)
	q.targets = targets

	// Credentials take precedence, so the web app's bearer upgrades keep its origin rule and
	// leave the ticket for the Agent to check.
	ticket = mint(main, pty, "opencode")
	for _, origin := range []string{"oc://renderer", "https://app.example.com"} {
		req := httptest.NewRequest(http.MethodGet, pty+"/connect?ticket="+ticket, nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Protocol", "agentz.pty, agentz.bearer.not-a-jwt")
		res := httptest.NewRecorder()
		main.ServeHTTP(res, req)
		if res.Code == http.StatusOK {
			t.Errorf("bearer upgrade from %s authenticated by its ticket", origin)
		}
	}
	connect(main, pty, ticket, "", http.StatusOK)

	req := httptest.NewRequest(http.MethodGet, pty+"/connect", nil)
	req.SetBasicAuth("opencode", "client-key")
	req.Header.Set("Origin", "oc://renderer")
	req.Header.Set("Upgrade", "websocket")
	res := httptest.NewRecorder()
	main.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Errorf("unticketed desktop upgrade = %d, want the web-only origin rule", res.Code)
	}
}

type reviewedClient struct {
	handler      http.Handler
	prefix, user string
}

func TestOpenCodeReviewedOperations(t *testing.T) {
	_, main, mobile := openCodeRoutesFixture(t)
	clients := []reviewedClient{
		{main, "/api/opencode/coder", "opencode"},
		{mobile, "", "coder"},
	}
	for _, client := range clients {
		call := func(method, path string, status int, kind string) {
			t.Helper()
			body := "{}"
			if strings.HasPrefix(path, "rpc/") {
				body = `{"input":{"sessionID":"ses_1","connectionID":"connection","version":4,"state":{"tabs":[],"focusedTabID":null},"requestID":"request","outcome":{"type":"failure","code":"closed","message":"closed"},"target":{"host":"example.test","port":443},"tunnelID":"tunnel","protocol":1,"data":"YQ=="}}`
			}
			req := httptest.NewRequest(method, client.prefix+"/api/"+path, strings.NewReader(body))
			req.SetBasicAuth(client.user, "client-key")
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			client.handler.ServeHTTP(res, req)
			switch {
			case res.Code != status:
				t.Errorf("%s %s = %d, want %d", method, req.URL.Path, res.Code, status)
			case status == http.StatusOK && res.Body.String() != "/api/"+path:
				t.Errorf("%s reached %q", req.URL.Path, res.Body)
			case kind != "":
				var failure gatewayapi.OpencodeRpcErrorEncoded
				err := json.Unmarshal(res.Body.Bytes(), &failure)
				if err != nil || failure.Type != kind || failure.UnderscoreTag != "RpcError" {
					t.Errorf("%s: expected native %s, got %s", req.URL.Path, kind, res.Body)
				}
			}
		}
		allowed := []string{
			"GET credential", "POST debug/heap-dump", "DELETE debug/location", "GET debug/location",
			"GET experimental/automation", "POST experimental/automation", "DELETE experimental/automation/a",
			"GET experimental/automation/a", "POST experimental/automation/a/pause", "POST experimental/automation/a/resume",
			"GET experimental/browser/tunnel", "GET experimental/client-mcp", "POST experimental/client-mcp/token",
			"PATCH experimental/config", "GET experimental/machine", "POST experimental/machine",
			"GET experimental/machine/link", "DELETE experimental/machine/a",
			"POST experimental/mcp/server/connect", "POST experimental/mcp/server/disconnect",
			"POST experimental/space/reset", "POST experimental/space/subscribe", "POST experimental/space/sync",
			"POST experimental/space/unsubscribe", "POST experimental/space/write",
			"POST rpc/opencode.goal/get", "POST rpc/experimental.browser/attach", "POST rpc/experimental.browser/state",
			"POST rpc/experimental.browser/command", "POST rpc/experimental.browser/result",
			"POST rpc/experimental.browser/tunnel.ticket", "POST rpc/experimental.browser/tunnel.grant",
			"POST rpc/experimental.browser/tunnel.open", "POST rpc/experimental.browser/tunnel.read",
			"POST rpc/experimental.browser/tunnel.write", "POST rpc/experimental.browser/tunnel.close",
		}
		for _, path := range allowed {
			method, route, _ := strings.Cut(path, " ")
			call(method, route, http.StatusOK, "")
		}
		refused := []string{
			"POST credential", "DELETE credential/a", "PATCH credential/a", "POST credential/a/activate",
			"POST experimental/integration/wellknown", "DELETE experimental/mcp/server", "PUT experimental/mcp/server",
			"POST integration/a/connect/command", "DELETE integration/a/connect/command/b", "GET integration/a/connect/command/b",
			"POST integration/a/connect/external", "POST integration/a/connect/key", "POST integration/a/connect/oauth",
			"DELETE integration/a/connect/oauth/b", "GET integration/a/connect/oauth/b", "POST integration/a/connect/oauth/b/complete",
		}
		for _, path := range refused {
			method, route, _ := strings.Cut(path, " ")
			call(method, route, http.StatusForbidden, "")
		}
		call("POST", "rpc/unreviewed/get", http.StatusBadRequest, "rpc.unavailable")
		call("POST", "rpc/opencode.goal/attach", http.StatusBadRequest, "rpc.method_not_found")
		call("POST", "rpc/experimental.browser/get", http.StatusBadRequest, "rpc.method_not_found")
	}
}
