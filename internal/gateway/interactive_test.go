package gateway

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type nativeReadHeaderCase struct {
	path              string
	request, response http.Header
	status            int
}

func TestNativeReadHeaders(t *testing.T) {
	_, s := openCodeServiceFixture(t)
	handler := s.openCodeRoutes()
	const modified = "Wed, 23 Dec 2026 11:00:00 GMT"
	tests := []nativeReadHeaderCase{
		{
			path: "/api/fs/read/report.txt",
			request: http.Header{
				"Range":             {"bytes=3-5"},
				"If-Range":          {modified},
				"If-Modified-Since": {"Wed, 23 Dec 2026 10:00:00 GMT"},
			},
			response: http.Header{
				"Last-Modified": {modified},
				"Accept-Ranges": {"bytes"},
				"Content-Range": {"bytes 3-5/8"},
			},
			status: http.StatusPartialContent,
		},
		{
			path:    "/api/experimental/blob/blob_1",
			request: http.Header{"Range": {"bytes=3-5"}, "If-Range": {`"blob_1"`}},
			response: http.Header{
				"Etag":          {`"blob_1"`},
				"Accept-Ranges": {"bytes"},
				"Content-Range": {"bytes 3-5/8"},
			},
			status: http.StatusPartialContent,
		},
		{
			path:     "/api/experimental/media/abc",
			request:  http.Header{"If-None-Match": {`"abc"`}},
			response: http.Header{"Etag": {`"abc"`}},
			status:   http.StatusNotModified,
		},
		{
			path: "/api/experimental/artifacts/art_1/view/index.html",
			response: http.Header{
				"Content-Security-Policy": {"sandbox allow-scripts"},
				"X-Content-Type-Options":  {"nosniff"},
			},
			status: http.StatusOK,
		},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.SetBasicAuth("coder", "client-key")
			req.Header.Set("Cookie", "private")
			for name, values := range tc.request {
				req.Header.Set(name, values[0])
			}
			headers := tc.response.Clone()
			headers.Set("Set-Cookie", "private")
			upstream := &delegationUpstream{
				response: &http.Response{StatusCode: tc.status, Header: headers, Body: http.NoBody},
			}
			s.agents.http.Transport = upstream
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.status || upstream.request == nil {
				t.Fatalf("unexpected status %d", w.Code)
			}
			if upstream.request.Header.Get("Cookie") != "" || w.Header().Get("Set-Cookie") != "" {
				t.Fatal("unexpected cookie forwarding")
			}
			for name, values := range tc.request {
				if got := upstream.request.Header.Get(name); got != values[0] {
					t.Errorf("upstream %s = %q, want %q", name, got, values[0])
				}
			}
			for name, values := range tc.response {
				if got := w.Header().Get(name); got != values[0] {
					t.Errorf("response %s = %q, want %q", name, got, values[0])
				}
			}
		})
	}
}

type bodyLimitCase struct {
	handler                   http.Handler
	method, path, contentType string
	body                      string
}

func TestInteractiveRequestBodyLimits(t *testing.T) {
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	handler := (&Service{openAPI: spec}).routes()
	// Exercise the same read failure without buffering 90 MiB per request.
	limited := http.MaxBytesHandler(handler, 1)
	const browser = "/api/agent/researcher/browser/ses_live"
	tests := []bodyLimitCase{
		{limited, "PUT", browser, "application/octet-stream", "xx"},
		{limited, "PUT", browser, "multipart/form-data; boundary=files", "--files"},
		{handler, "POST", browser, "application/json", strings.Repeat("x", 1<<20+1)},
		{limited, "POST", "/api/coding/project", "application/json", "{}"},
	}
	for _, tc := range tests {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.contentType)
		w := httptest.NewRecorder()
		tc.handler.ServeHTTP(w, req)
		tooLarge := strings.Contains(w.Body.String(), `"code":"request_too_large"`)
		if w.Code != http.StatusRequestEntityTooLarge || !tooLarge {
			t.Errorf("%s %s %s: %d %s", tc.method, tc.path, tc.contentType, w.Code, w.Body)
		}
	}
}

func (q *openCodeKeyQueries) GatewayGetAgentForDeletion(_ context.Context, arg gatewaydb.GatewayGetAgentForDeletionParams) (gatewaydb.Agent, error) {
	if arg.TenantNamespace != q.workspace.Namespace || arg.AgentName != "researcher" {
		return gatewaydb.Agent{}, pgx.ErrNoRows
	}
	return gatewaydb.Agent{
		TenantNamespace: arg.TenantNamespace,
		AgentName:       arg.AgentName,
		KubernetesUid:   "agent-uid",
	}, nil
}

func (q *openCodeKeyQueries) GatewayGetBrowserSessionExpiry(context.Context, gatewaydb.GatewayGetBrowserSessionExpiryParams) (time.Time, error) {
	return q.expires, nil
}

func interactiveFixture(t *testing.T) (*openCodeKeyQueries, *Service, *testCluster) {
	t.Helper()
	q, s := openCodeServiceFixture(t)
	id := uuid.New()
	ns := api.ScopeNamespace(api.ResourceScopeWorkspace, "ws-1")
	q.workspace.ID, q.scope.WorkspaceID = "ws-1", "ws-1"
	q.workspace.Namespace = ns
	q.workspace.InstallationID = pgtype.UUID{Bytes: id, Valid: true}
	q.workspace.WorkerUid = pgtype.Text{String: "ws-uid", Valid: true}
	q.workspace.State = gatewaydb.WorkspaceStateReady
	q.targets[1].AgentName = "researcher"
	ws := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: ns, UID: "ws-uid"},
		Spec: api.WorkspaceSpec{
			WorkspaceID:    "ws-1",
			OrganizationID: testOrganizationID,
			Type:           api.WorkspaceTypeGeneral,
		},
		Status: api.WorkspaceStatus{State: api.WorkspaceStateReady, Namespace: ns},
	}
	agent := &api.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "researcher", Namespace: ns, UID: "agent-uid"},
	}
	agent.Spec.Browser.Enabled = true
	agent.Status.Conditions = []metav1.Condition{{Type: api.ConditionTypeReady.String(), Status: metav1.ConditionTrue}}
	secret := func(suffix, key, value string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:            agent.Name + suffix,
				Namespace:       ns,
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(agent, api.SchemeGroupVersion.WithKind("Agent"))},
			},
			Data: map[string][]byte{key: []byte(value)},
		}
	}
	cluster := newTestCluster(
		t, testOrganizationID, id, interceptor.Funcs{}, ws, agent,
		secret(api.OpenCodeSecretSuffix, api.OpenCodePasswordKey, "synthetic-opencode-24"),
		secret(api.BrowserSecretSuffix, api.BrowserGatewayTokenKey, "synthetic-gateway-24"),
	)
	s.clusters = testClusters{id: cluster}
	return q, s, cluster
}

func TestInteractivePlacement(t *testing.T) {
	q, s, cluster := interactiveFixture(t)
	mobile := s.openCodeRoutes()
	request := func(method, path, agent string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader("{}"))
		req.SetBasicAuth(agent, "client-key")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mobile.ServeHTTP(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), "synthetic-") {
			t.Errorf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
	}
	request("POST", "/api/debug/heap-dump", "researcher", 403)
	request("GET", "/api/experimental/machine/link", "researcher", 403)
	request("POST", "/api/experimental/machine", "researcher", 403)
	request("POST", "/api/rpc/experimental.browser/unregistered", "researcher", 400)
	request("POST", "/api/rpc/opencode.goal/get", "researcher", 400)
	request("GET", "/api/agent", "coder", 401)
	request("GET", "/api/agent", "other", 404)
	cluster.offline = true
	request("GET", "/api/agent", "researcher", 503)
	cluster.offline = false
	q.workspace.WorkerUid.String = "replaced"
	request("GET", "/api/agent", "researcher", 503)
}

func TestInteractiveSlowClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, slow := net.Pipe()
		defer conn.Close()
		defer slow.Close()
		started := time.Now()
		_, err := (interactiveConn{conn}).Write([]byte("frame"))
		if !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(started) != 30*time.Second {
			t.Fatalf("stalled viewer retained the stream for %s: %v", time.Since(started), err)
		}
	})
}

// The requests share one connection. Plain responses set no deadline of their
// own, so one left behind by an interactive response breaks them.
func TestInteractiveRevokedSlowClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const size = 1 << 20
		authority, revoke := context.WithCancel(t.Context())
		defer revoke()
		stalled := make(chan error, 1)
		handler := func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/plain" {
				_, _ = io.WriteString(w, "plain")
				return
			}
			ctx, cancel := context.WithCancel(authority)
			defer cancel()
			out, release := newInteractiveWriter(ctx, w)
			defer release()
			switch r.URL.Path {
			case "/finished":
				_, _ = io.WriteString(out, "finished")
				_ = out.FlushError()
			case "/refused":
				cancel()
				synctest.Wait()
				http.Error(w, "refused", http.StatusServiceUnavailable)
			case "/stalled":
				_, err := out.Write(make([]byte, size))
				stalled <- err
			}
		}
		// A one-byte buffer makes every response wait for the reader and meet any deadline.
		listener := bufconn.Listen(1)
		server := &http.Server{Handler: http.HandlerFunc(handler)}
		go func() { _ = server.Serve(listener) }()
		defer server.Close()
		conn, err := listener.DialContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		in := bufio.NewReader(conn)
		request := func(path string) *http.Response {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if err := req.Write(conn); err != nil {
				t.Fatal(err)
			}
			resp, err := http.ReadResponse(in, req)
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			return resp
		}
		for _, want := range []string{"finished", "plain", "refused", "plain"} {
			resp := request("/" + want)
			body, err := io.ReadAll(resp.Body)
			if err != nil || strings.TrimSpace(string(body)) != want {
				t.Fatalf("%s: %q %v", want, body, err)
			}
			time.Sleep(time.Minute)
		}
		resp := request("/stalled")
		synctest.Wait()
		revoke()
		synctest.Wait()
		select {
		case err := <-stalled:
			if err == nil {
				t.Fatal("the blocked write succeeded")
			}
		default:
			t.Fatal("revocation left the write blocked")
		}
		if n, err := io.Copy(io.Discard, resp.Body); err == nil || n > size/10 {
			t.Fatalf("revoked reader got %d bytes: %v", n, err)
		}
	})
}

// stalledCluster holds each call until its caller gives up.
type stalledCluster struct {
	grpc.ClientConnInterface
	called chan struct{}
}

func (c stalledCluster) NewStream(ctx context.Context, _ *grpc.StreamDesc, _ string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
	close(c.called)
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

func TestInteractivePermissionChangeWhileConnecting(t *testing.T) {
	for _, target := range []string{"terminal", "browser"} {
		t.Run(target, func(t *testing.T) {
			q, s, cluster := interactiveFixture(t)
			stalled := stalledCluster{called: make(chan struct{})}
			cluster.ClientConnInterface = stalled
			handler, path := s.openCodeRoutes(), "/api/pty/pty_1/connect"
			if target == "browser" {
				path = "/browser"
				handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					auth := requestAuth{
						claims: &gatewayClaims{
							BrowserSessionID: "synthetic-session",
							OrganizationID:   testOrganizationID,
							WorkspaceID:      q.workspace.ID,
							UserID:           testUserID,
						},
						actorType: requestActorUser,
						authority: s.streams.authority.Load(),
					}
					s.proxyBrowser(
						w, r.WithContext(context.WithValue(placedAgents(r.Context()), authContextKey{}, auth)),
						"researcher", "ses_live", false,
					)
				})
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			req.SetBasicAuth("researcher", "client-key")
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
			go func() {
				<-stalled.called
				s.streams.resetAuthority(t.Context())
			}()
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			interrupted := strings.Contains(w.Body.String(), `"code":"authorization_unavailable"`)
			if w.Code != http.StatusServiceUnavailable || !interrupted {
				t.Fatalf("interrupted connection: %d %q", w.Code, w.Body)
			}
		})
	}
}

type workerScopeCase struct {
	resource string
	change   func(*pb.AgentRef)
	code     codes.Code
}

func TestInteractiveWorkerScope(t *testing.T) {
	q, _, cluster := interactiveFixture(t)
	installed := uuid.UUID(q.workspace.InstallationID.Bytes).String()
	tests := []workerScopeCase{
		{"installation", func(ref *pb.AgentRef) { ref.Scope.InstallationId = uuid.NewString() }, codes.PermissionDenied},
		{"organization", func(ref *pb.AgentRef) { ref.Scope.Workspace.OrganizationId = "foreign" }, codes.PermissionDenied},
		{"workspace", func(ref *pb.AgentRef) { ref.Scope.Workspace.WorkspaceId = "other" }, codes.Unavailable},
		{"agent", func(ref *pb.AgentRef) { ref.Uid = "replaced" }, codes.NotFound},
	}
	for _, test := range tests {
		t.Run(test.resource, func(t *testing.T) {
			ref := &pb.AgentRef{
				Name: "researcher",
				Uid:  "agent-uid",
				Scope: &pb.ConfigurationScope{
					InstallationId: installed,
					ActorId:        testUserID,
					Workspace: &pb.WorkspaceRef{
						InstallationId: installed,
						OrganizationId: testOrganizationID,
						WorkspaceId:    "ws-1",
						Uid:            "ws-uid",
					},
				},
			}
			test.change(ref)
			opens := []*pb.InteractiveOpen{
				{
					Agent:   ref,
					Service: &pb.InteractiveOpen_Native{Native: &pb.NativeCall{Operation: "agent.list"}},
				},
				{
					Agent: ref,
					Service: &pb.InteractiveOpen_Browser{
						Browser: &pb.BrowserCall{
							Action:     pb.BrowserCall_VIEW,
							ViewerHash: make([]byte, 32),
							Session:    "ses_live",
						},
					},
				},
			}
			for _, open := range opens {
				stream, err := pb.NewInteractiveClient(cluster).Connect(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if err := stream.Send(&pb.InteractiveInput{Open: open}); err != nil {
					t.Fatal(err)
				}
				if err := stream.CloseSend(); err != nil {
					t.Fatal(err)
				}
				if _, err := stream.Recv(); status.Code(err) != test.code {
					t.Errorf("expected %v, got %v", test.code, err)
				}
			}
		})
	}
}

type sharedBrowserQueries struct {
	*openCodeKeyQueries
}

// GatewayListAgentRelationships grants use of the browser without access to agent settings.
func (sharedBrowserQueries) GatewayListAgentRelationships(context.Context, gatewaydb.GatewayListAgentRelationshipsParams) ([]gatewaydb.GatewayListAgentRelationshipsRow, error) {
	return []gatewaydb.GatewayListAgentRelationshipsRow{{
		AgentName:   "researcher",
		OwnerUserID: "owner",
		Capability: gatewaydb.NullAgentShareCapability{
			AgentShareCapability: gatewaydb.AgentShareCapabilityUseShared,
			Valid:                true,
		},
	}}, nil
}

// TestSharedBrowserCannotManageProfile separates use of a shared agent from managing its site data.
func TestSharedBrowserCannotManageProfile(t *testing.T) {
	q, s, _ := interactiveFixture(t)
	q.permissions = []gatewaydb.GatewayResolvePermissionsRow{{
		Active:      true,
		WorkspaceID: pgtype.Text{String: q.workspace.ID, Valid: true},
		Resource: gatewaydb.NullPermissionResource{
			PermissionResource: gatewaydb.PermissionResourceAgent,
			Valid:              true,
		},
		Action: gatewaydb.NullPermissionAction{
			PermissionAction: gatewaydb.PermissionActionUseShared,
			Valid:            true,
		},
	}}
	s.db.queries = sharedBrowserQueries{q}
	auth := requestAuth{
		claims: &gatewayClaims{
			BrowserSessionID: "synthetic-session",
			OrganizationID:   testOrganizationID,
			WorkspaceID:      q.workspace.ID,
			UserID:           testUserID,
		},
		actorType: requestActorUser,
		authority: s.streams.authority.Load(),
	}
	ctx := context.WithValue(placedAgents(t.Context()), authContextKey{}, auth)
	operations := []string{"sites", "clearSite", "clearData", "resetProfile"}
	for _, operation := range operations {
		body := strings.NewReader(`{"operation":"` + operation + `"}`)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/browser", body)
		w := httptest.NewRecorder()
		s.RunBrowser(w, req, "researcher", "ses_live", gatewayapi.RunBrowserParams{})
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d %s, want forbidden", operation, w.Code, w.Body)
		}
	}
}
