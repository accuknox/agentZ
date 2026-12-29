package gateway

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type rowWatchQueries struct{ sandboxQueries }

// GatewayAgentExists lets the secret watch resolve its test agent.
func (*rowWatchQueries) GatewayAgentExists(context.Context, gatewaydb.GatewayAgentExistsParams) (bool, error) {
	return true, nil
}

// TestSendChangesDetectsRemovalWithDuplicateKeys checks that repeated keys cannot mask a deletion.
func TestSendChangesDetectsRemovalWithDuplicateKeys(t *testing.T) {
	rec := httptest.NewRecorder()
	out := sseWriter{ctx: t.Context(), w: rec}
	key := func(item string) string { return item }
	event := func(rows []string) any { return rows }
	var sent sentItems[string]
	for _, items := range [][]string{{"A", "A", "B"}, {"A", "A"}} {
		rec.Body.Reset()
		if err := sent.sendChanges(out, items, key, event); err != nil {
			t.Fatal(err)
		}
	}
	if got := rec.Body.String(); got != "event: DELETE\ndata: [\"B\"]\n\n" {
		t.Fatalf("removing B sent %q", got)
	}
}

type rowWatchCase struct {
	path     string
	body     string
	empty    string
	identity string
	object   ctrlclient.Object
}

// TestWatchMCPConnectionsAndSecrets checks the initial snapshot and row changes,
// including a stale delete notification after a row has been recreated.
func TestWatchMCPConnectionsAndSecrets(t *testing.T) {
	tests := []rowWatchCase{
		{
			path:     "/api/mcp-connection/watch",
			body:     `{"connections":[{"scope":"Organisation","name":"tracker"}]}`,
			empty:    `{"mcp_connections":[]}`,
			identity: `"name":"tracker"`,
			object: &agentzv1alpha1.MCPConnection{
				ObjectMeta: metav1.ObjectMeta{Name: "tracker", Namespace: testOrgNamespace},
			},
		},
		{
			path:     "/api/secret/helper/watch",
			body:     `{"keys":["TOKEN"]}`,
			empty:    `{"items":[]}`,
			identity: `"key":"TOKEN"`,
			object: &agentzv1alpha1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "helper-token", Namespace: testOrgNamespace},
				Spec: agentzv1alpha1.SecretSpec{
					AgentRef: agentzv1alpha1.SecretAgentRef{Name: "helper"},
					Key:      "TOKEN",
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(strings.TrimPrefix(tt.path, "/api/"), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := &rowWatchQueries{}
				q.permissions = []gatewaydb.GatewayResolvePermissionsRow{{
					Active: true,
					Resource: gatewaydb.NullPermissionResource{
						PermissionResource: gatewaydb.PermissionResourceMcpConnection,
						Valid:              true,
					},
					Action: gatewaydb.NullPermissionAction{
						PermissionAction: gatewaydb.PermissionActionRead,
						Valid:            true,
					},
				}}
				s := sandboxTestService(t, q)
				s.ctx = t.Context()
				s.streams.resetAuthority(t.Context())
				s.kube.resolver = &resolver{cache: s.kube.client}
				router := gatewayapi.Handler(s)
				withAuthority := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					auth, _ := requestAuthState(r.Context())
					auth.authority = s.streams.authority.Load()
					ctx := context.WithValue(r.Context(), authContextKey{}, auth)
					router.ServeHTTP(w, r.WithContext(ctx))
				})
				handler := sandboxTestAuth(withAuthority)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, tt.path, strings.NewReader(tt.body))
				rec := httptest.NewRecorder()
				go handler.ServeHTTP(rec, req)
				read := func() string {
					synctest.Wait()
					defer rec.Body.Reset()
					return rec.Body.String()
				}
				publish := func(deleted bool) string {
					switch obj := tt.object.(type) {
					case *agentzv1alpha1.MCPConnection:
						s.kube.resolver.mcpConnections.publish(obj, deleted)
					case *agentzv1alpha1.Secret:
						s.kube.resolver.secrets.publish(obj, deleted)
					}
					return read()
				}
				if got := read(); got != "data: "+tt.empty+"\n\n" {
					t.Fatalf("initial snapshot = %d %q, want %s", rec.Code, got, tt.empty)
				}
				if got := publish(false); got != "" {
					t.Fatalf("unchanged empty list sent %q", got)
				}
				if err := s.kube.client.Create(ctx, tt.object); err != nil {
					t.Fatal(err)
				}
				row := publish(false)
				if !strings.HasPrefix(row, "data: ") || !strings.Contains(row, tt.identity) {
					t.Fatalf("created row = %q", row)
				}
				if err := s.kube.client.Delete(ctx, tt.object); err != nil {
					t.Fatal(err)
				}
				if got := publish(true); got != "event: DELETE\n"+row {
					t.Fatalf("delete = %q, want last sent row %q", got, row)
				}
				tt.object.SetResourceVersion("")
				if err := s.kube.client.Create(ctx, tt.object); err != nil {
					t.Fatal(err)
				}
				if got := publish(false); got != row {
					t.Fatalf("recreated row = %q, want %q", got, row)
				}
				if got := publish(true); got != "" {
					t.Fatalf("late delete for a row already recreated sent %q", got)
				}
			})
		})
	}
}

type streamQueries struct {
	gatewaydb.Querier
	expiry    time.Time
	loggedOut bool
}

func (q *streamQueries) GatewayGetBrowserSessionExpiry(context.Context, gatewaydb.GatewayGetBrowserSessionExpiryParams) (time.Time, error) {
	if q.loggedOut {
		return time.Time{}, pgx.ErrNoRows
	}
	return q.expiry, nil
}

// TestStreamRefusesEndedSession refuses a stream whose browser session has
// already logged out.
func TestStreamRefusesEndedSession(t *testing.T) {
	t.Parallel()
	s := &Service{db: database{queries: &streamQueries{loggedOut: true}}}
	s.streams.resetAuthority(t.Context())
	auth := requestAuth{
		authority: s.streams.authority.Load(),
		claims:    &gatewayClaims{BrowserSessionID: "session", UserID: "user"},
	}
	_, _, apiErr := s.authorizeStream(context.WithValue(t.Context(), authContextKey{}, auth))
	if apiErr == nil || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("authorizeStream() error = %v, want 401", apiErr)
	}
}

// TestStreamAuthorization ends a stream when its browser session logs out or
// expires, its authority changes, or its client leaves.
func TestStreamAuthorization(t *testing.T) {
	causes := []string{"session notification", "expiry", "permission change", "listener loss", "client disconnect"}
	for _, cause := range causes {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				q := &streamQueries{expiry: start.Add(time.Minute)}
				s := &Service{
					db:  database{queries: q},
					ctx: t.Context(),
				}
				s.streams.resetAuthority(t.Context())
				auth := requestAuth{
					authority: s.streams.authority.Load(),
					claims:    &gatewayClaims{BrowserSessionID: "session", UserID: "user"},
				}
				ctx, cancel := context.WithCancel(context.WithValue(t.Context(), authContextKey{}, auth))
				defer cancel()
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/watch", nil)
				rec := httptest.NewRecorder()
				done := make(chan struct{})
				go func() {
					defer close(done)
					s.serveStream(rec, req, func(*http.Request, chan<- struct{}) (*stream, *apiutil.APIError) {
						return &stream{update: invalidations(func(revision string) any { return revision })}, nil
					})
				}()
				synctest.Wait()
				var want time.Duration
				switch cause {
				case "session notification":
					s.streams.revocations.publish("unrelated")
					synctest.Wait()
					select {
					case <-done:
						t.Fatal("unrelated logout ended stream")
					default:
					}
					s.streams.revocations.publish(fmt.Sprintf("%x", sha256.Sum256([]byte("session"))))
				case "expiry":
					want = time.Minute
				case "permission change":
					s.streams.resetAuthority(t.Context())
				case "listener loss":
					s.streams.authority.Swap(nil).cancel()
				case "client disconnect":
					cancel()
				}
				select {
				case <-done:
					if elapsed := time.Since(start); elapsed != want {
						t.Fatalf("stream closed after %s, want %s", elapsed, want)
					}
				case <-time.After(want + time.Second):
					t.Fatal("stream still open")
				}
				snapshot := strings.HasPrefix(rec.Body.String(), "data: \"0\"\n\n")
				if !snapshot || rec.Code != http.StatusOK {
					t.Fatalf("initial snapshot: %d %q", rec.Code, rec.Body)
				}
				if cause == "permission change" || cause == "listener loss" {
					if _, stop, err := s.authorizeStream(ctx); err == nil {
						stop()
						t.Fatal("admitted a request authorized before revocation")
					}
				}
			})
		})
	}
}

// watchFixture is what a test and the stream it watches share. The fake clock
// orders their accesses but does not synchronize them.
type watchFixture struct {
	sandboxQueries
	*httptest.ResponseRecorder
	mu sync.Mutex
}

func (f *watchFixture) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *watchFixture) GatewayResolvePermissions(ctx context.Context, arg gatewaydb.GatewayResolvePermissionsParams) ([]gatewaydb.GatewayResolvePermissionsRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sandboxQueries.GatewayResolvePermissions(ctx, arg)
}

func (f *watchFixture) GatewayGetWorkspace(ctx context.Context, arg gatewaydb.GatewayGetWorkspaceParams) (gatewaydb.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sandboxQueries.GatewayGetWorkspace(ctx, arg)
}

func (f *watchFixture) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ResponseRecorder.Write(p)
}

type silentWatchCase struct {
	name, method, path string
	placed             bool
}

// TestWatchWithoutNotification loses notifications. A watch of a workspace on a
// customer cluster repeats itself once it has been idle for long enough, and
// closes without another event once access is withdrawn. Others stay quiet.
func TestWatchWithoutNotification(t *testing.T) {
	const chat, external, coding = "/api/chat-session/watch", "/api/external-agent/watch", "/api/coding/watch"
	tests := []silentWatchCase{
		{"placed chat", http.MethodGet, chat, true},
		{"placed external agents", http.MethodPost, external, true},
		{"hosted chat", http.MethodGet, chat, false},
		{"hosted external agents", http.MethodPost, external, false},
		{"coding", http.MethodGet, coding, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := &watchFixture{
					ResponseRecorder: httptest.NewRecorder(),
					sandboxQueries: sandboxQueries{
						workspace: gatewaydb.Workspace{
							ID:             testWorkspaceID,
							OrganizationID: testOrganizationID,
							Namespace:      testWorkspaceNS,
							State:          gatewaydb.WorkspaceStateReady,
							Type:           gatewaydb.WorkspaceTypeCoding,
						},
					},
				}
				if tt.placed {
					q.workspace.Type = gatewaydb.WorkspaceTypeGeneral
					q.workspace.InstallationID = pgtype.UUID{Bytes: [16]byte{1}, Valid: true}
					q.workspace.WorkerUid = pgtype.Text{String: "worker", Valid: true}
				}
				granted := []gatewaydb.GatewayResolvePermissionsRow{{
					Active:      true,
					WorkspaceID: pgtype.Text{String: testWorkspaceID, Valid: true},
					Resource: gatewaydb.NullPermissionResource{
						PermissionResource: gatewaydb.PermissionResourceInferenceProvider,
						Valid:              true,
					},
					Action: gatewaydb.NullPermissionAction{
						PermissionAction: gatewaydb.PermissionActionDelegate,
						Valid:            true,
					},
				}}
				s := sandboxTestService(t, q)
				s.ctx = t.Context()
				s.kube.resolver = &resolver{cache: s.kube.client}
				s.streams.resetAuthority(t.Context())
				router := gatewayapi.Handler(s)
				handler := sandboxTestAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					auth, _ := requestAuthState(r.Context())
					auth.authority = s.streams.authority.Load()
					router.ServeHTTP(w, r.WithContext(placedAgents(context.WithValue(r.Context(), authContextKey{}, auth))))
				}))
				events := func(wait time.Duration) (n int) {
					time.Sleep(wait)
					synctest.Wait()
					q.set(func() {
						n = strings.Count(q.Body.String(), "data: ")
						q.Body.Reset()
					})
					return n
				}
				open := func() (done chan struct{}, stop func()) {
					q.set(func() { q.permissions = granted })
					ctx, cancel := context.WithCancel(t.Context())
					req := httptest.NewRequestWithContext(ctx, tt.method, tt.path, nil)
					req.Header.Set("X-AgentZ-Workspace-ID", testWorkspaceID)
					done = make(chan struct{})
					go func() { defer close(done); handler.ServeHTTP(q, req) }()
					if n := events(0); q.Code != http.StatusOK || n != 1 {
						t.Fatalf("opened with %d and %d events", q.Code, n)
					}
					return done, cancel
				}
				closed := func(done chan struct{}) {
					t.Helper()
					select {
					case <-done:
					default:
						t.Fatal("the watch outlived its access")
					}
				}

				change := func() {
					s.streams.chat.publish(testWorkspaceID)
					s.streams.externalAgents.publish(testWorkspaceID)
					s.streams.coding.publish(testWorkspaceID)
				}
				quiet := func(wait time.Duration) {
					t.Helper()
					if n := events(wait); n != 0 {
						t.Fatalf("an idle watch sent %d events within %s", n, wait)
					}
				}

				done, stop := open()
				// A change postpones the repeat.
				quiet(idleRepair - time.Second)
				change()
				if n := events(0); n != 1 {
					t.Fatalf("a change sent %d events", n)
				}
				if !tt.placed {
					quiet(time.Hour)
					stop()
					<-done
					return
				}
				for range 2 {
					quiet(idleRepair - time.Minute)
					if n := events(2 * time.Minute); n != 1 {
						t.Fatalf("an idle watch repeated itself %d times", n)
					}
				}

				// Placement is read again on every check.
				placement := q.workspace.InstallationID
				q.set(func() { q.workspace.InstallationID = pgtype.UUID{} })
				change()
				if n := events(0); n != 1 {
					t.Fatalf("a change sent %d events", n)
				}
				quiet(time.Hour)
				q.set(func() { q.workspace.InstallationID = placement })

				q.set(func() { q.permissions = nil })
				if n := events(15 * time.Second); n != 0 {
					t.Fatalf("sent %d events after access was withdrawn", n)
				}
				closed(done)

				done, stop = open()
				defer stop()
				q.set(func() { q.permissions = nil })
				change()
				if n := events(0); n != 0 {
					t.Fatalf("a change after access was withdrawn sent %d events", n)
				}
				closed(done)
			})
		})
	}
}
