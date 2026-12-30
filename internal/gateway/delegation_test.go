package gateway

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumlabels "github.com/cilium/cilium/pkg/labels"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/semaphore"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/authorization"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type delegationQueries struct {
	sandboxQueries
	grant          gatewaydb.DelegationGrant
	revoked        bool
	err            error
	sessionErr     error
	mcpSession     string
	permissionsErr error
	externalAgent  *gatewaydb.ExternalAgent
	appPolicies    []agentzv1alpha1.ResourceReference
	apiKeys        map[string]gatewaydb.GatewayGetDelegationAPIKeyGrantRow
}

// GatewayGetDelegationAPIKeyGrant resolves unexpired fixture keys by their stored hash.
func (q *delegationQueries) GatewayGetDelegationAPIKeyGrant(_ context.Context, hash string) (gatewaydb.GatewayGetDelegationAPIKeyGrantRow, error) {
	if q.err != nil {
		return gatewaydb.GatewayGetDelegationAPIKeyGrantRow{}, q.err
	}
	grant, ok := q.apiKeys[hash]
	if !ok {
		return grant, pgx.ErrNoRows
	}
	return grant, nil
}

func delegationAPIKeyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// GatewayGetExternalAgent returns the configured external agent fixture.
func (q *delegationQueries) GatewayGetExternalAgent(context.Context, string) (gatewaydb.ExternalAgent, error) {
	if q.externalAgent == nil {
		return gatewaydb.ExternalAgent{}, pgx.ErrNoRows
	}
	return *q.externalAgent, nil
}

func (s *Service) resolveDelegation(ctx context.Context, grant gatewaydb.DelegationGrant, selection gatewayapi.DelegationCatalog) (*delegationResources, error) {
	row, err := s.db.queries.GatewayGetDelegationGrant(ctx, gatewaydb.GatewayGetDelegationGrantParams{
		ID:       grant.ID,
		ClientID: grant.ClientID,
		UserID:   grant.UserID,
	})
	if err != nil {
		return nil, err
	}
	a, err := delegationAccess(row, selection)
	if err != nil {
		return nil, err
	}
	return s.grantedResources(ctx, a, selection)
}

func TestExternalAgentRechecksOwnerWorkspaceAndPermission(t *testing.T) {
	queries := &delegationQueries{
		sandboxQueries: sandboxQueries{
			workspace: gatewaydb.Workspace{
				ID:             testWorkspaceID,
				OrganizationID: testOrganizationID,
				State:          gatewaydb.WorkspaceStateReady,
			},
			permissions: []gatewaydb.GatewayResolvePermissionsRow{{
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
			}},
		},
		externalAgent: &gatewaydb.ExternalAgent{
			ClientID:       "native-client",
			UserID:         testUserID,
			OrganizationID: testOrganizationID,
			WorkspaceID:    testWorkspaceID,
		},
	}
	service := sandboxTestService(t, queries)
	queries.grant = gatewaydb.DelegationGrant{ClientID: "native-client", UserID: testUserID}
	grant := queries.grant
	selection := gatewayapi.DelegationCatalog{}
	if _, err := service.resolveDelegation(t.Context(), grant, selection); err != nil {
		t.Fatalf("authorized empty grant: %v", err)
	}
	queries.permissions[0].Resource.PermissionResource = gatewaydb.PermissionResourceMcpConnection
	if _, err := service.resolveDelegation(t.Context(), grant, selection); err != nil {
		t.Fatalf("MCP-only delegation permission: %v", err)
	}
	grant.OrganizationID = pgtype.Text{String: testOrganizationID, Valid: true}
	queries.grant = grant
	foreign := gatewayapi.DelegationCatalog{
		Models: []gatewayapi.DelegationModel{{WorkspaceId: "another-workspace"}},
	}
	if _, err := service.resolveDelegation(t.Context(), grant, foreign); err == nil {
		t.Fatal("accepted a model from another workspace")
	}
	foreign = gatewayapi.DelegationCatalog{
		Mcp: []gatewayapi.DelegationMCP{{WorkspaceId: "another-workspace"}},
	}
	if _, err := service.resolveDelegation(t.Context(), grant, foreign); err == nil {
		t.Fatal("accepted an MCP connection from another workspace")
	}
	queries.externalAgent.UserID = "another-user"
	if _, err := service.resolveDelegation(t.Context(), grant, selection); err == nil {
		t.Fatal("accepted another user's registration")
	}
	queries.externalAgent.UserID = testUserID
	queries.permissions[0].WorkspaceID.String = "another-workspace"
	if _, err := service.resolveDelegation(t.Context(), grant, selection); err == nil {
		t.Fatal("accepted permission from another workspace")
	}
	queries.permissions[0].WorkspaceID.String = testWorkspaceID
	queries.workspace.State = gatewaydb.WorkspaceStateDeleting
	if _, err := service.resolveDelegation(t.Context(), grant, selection); err == nil {
		t.Fatal("accepted a deleting workspace")
	}
	queries.workspace.State = gatewaydb.WorkspaceStateReady
	queries.permissions = nil
	if _, err := service.resolveDelegation(t.Context(), grant, selection); err == nil {
		t.Fatal("accepted revoked Use externally permission")
	}
}

// GatewayGetDelegationGrant checks the fixture grant identity and registered origins.
func (q *delegationQueries) GatewayGetDelegationGrant(ctx context.Context, arg gatewaydb.GatewayGetDelegationGrantParams) (gatewaydb.GatewayGetDelegationGrantRow, error) {
	invalidGrant := q.revoked ||
		arg.ID != q.grant.ID ||
		arg.ClientID != q.grant.ClientID ||
		arg.UserID != q.grant.UserID
	if invalidGrant {
		return gatewaydb.GatewayGetDelegationGrantRow{}, pgx.ErrNoRows
	}
	if arg.Origin != "" && arg.Origin != "https://app.example" {
		return gatewaydb.GatewayGetDelegationGrantRow{}, pgx.ErrNoRows
	}
	row := gatewaydb.GatewayGetDelegationGrantRow{
		DelegationGrant: q.grant,
		AppPolicies:     q.appPolicies,
	}
	w := q.workspace
	ready := w.State == gatewaydb.WorkspaceStateReady && !w.DeletedAt.Valid
	if agent, err := q.GatewayGetExternalAgent(ctx, arg.ClientID); err == nil {
		row.AgentOrganizationID = pgtype.Text{String: agent.OrganizationID, Valid: true}
		row.AgentUserID = pgtype.Text{String: agent.UserID, Valid: true}
		row.WorkspaceID = pgtype.Text{String: agent.WorkspaceID, Valid: true}
		row.Kind = gatewaydb.NullExternalAgentKind{ExternalAgentKind: agent.Kind, Valid: true}
		row.WorkspaceReady = ready && w.ID == agent.WorkspaceID && w.OrganizationID == agent.OrganizationID
	}
	row.SessionActive = arg.SessionID == ""
	if !row.SessionActive && q.sessionErr != nil {
		return row, q.sessionErr
	}
	row.KeyActive = arg.KeyHash == "" || q.apiKeys[arg.KeyHash].ID == arg.ID
	row.Placements, _ = json.Marshal(map[string]delegationPlacement{
		w.ID: {Installation: w.InstallationID.String(), UID: w.WorkerUid.String},
	})
	if w.ID != "" && ready {
		effective, err := authorization.New(q).Resolve(ctx, authorization.Subject{
			UserID:         arg.UserID,
			OrganizationID: w.OrganizationID,
		})
		if err != nil {
			return row, err
		}
		scope := authorization.Scope{OrganizationID: w.OrganizationID, WorkspaceID: w.ID}
		if effective.CanDelegate(scope, gatewaydb.PermissionResourceInferenceProvider) {
			row.InferenceWorkspaces = []string{w.ID}
		}
		if effective.CanDelegate(scope, gatewaydb.PermissionResourceMcpConnection) {
			row.McpWorkspaces = []string{w.ID}
		}
	}
	return row, q.err
}

// GatewayCheckDelegationOrigin accepts the registered fixture origins.
func (q *delegationQueries) GatewayCheckDelegationOrigin(_ context.Context, origin string) (bool, error) {
	return origin == "https://app.example" || origin == "https://other.example", q.err
}

// GatewayCheckDelegationMCPSession checks the saved fixture session and grant.
func (q *delegationQueries) GatewayCheckDelegationMCPSession(_ context.Context, arg gatewaydb.GatewayCheckDelegationMCPSessionParams) (bool, error) {
	return q.mcpSession != "" && q.mcpSession == arg.ID && arg.GrantID == q.grant.ID, q.sessionErr
}

// GatewaySaveDelegationMCPSession records the fixture session.
func (q *delegationQueries) GatewaySaveDelegationMCPSession(_ context.Context, arg gatewaydb.GatewaySaveDelegationMCPSessionParams) (int64, error) {
	q.mcpSession = arg.ID
	return 1, nil
}

// GatewayDeleteDelegationMCPSession removes a session belonging to the fixture grant.
func (q *delegationQueries) GatewayDeleteDelegationMCPSession(_ context.Context, arg gatewaydb.GatewayDeleteDelegationMCPSessionParams) error {
	if q.mcpSession == arg.ID && arg.GrantID == q.grant.ID {
		q.mcpSession = ""
	}
	return nil
}

// GatewayResolvePermissions returns the configured permissions and lookup error.
func (q *delegationQueries) GatewayResolvePermissions(context.Context, gatewaydb.GatewayResolvePermissionsParams) ([]gatewaydb.GatewayResolvePermissionsRow, error) {
	return q.permissions, q.permissionsErr
}

type delegationUpstream struct {
	onBody   func(*http.Request)
	response *http.Response
	request  *http.Request
}

// RoundTrip records the delegated upstream request.
func (u *delegationUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	if u.onBody != nil {
		u.onBody(r)
	}
	u.request = r.Clone(r.Context())
	if r.Body != nil {
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
		u.request.Body = io.NopCloser(bytes.NewReader(data))
	}
	return u.response, nil
}

type delegationEnvelopeCase struct {
	name        string
	operation   string
	body        string
	contentType string
	upstream    string
	private     bool
}

type delegationTokenCase struct {
	name   string
	origin string
	mutate func(*authorization.DelegationClaims)
	typ    string
	want   int
}

type delegationCORSCase struct {
	name    string
	path    string
	origins []string
	method  string
	headers string
	want    int
}

type delegationRealtimeCase struct {
	name    string
	query   string
	upgrade bool
	want    int
}

type delegationMCPSessionStep struct {
	method, body, session string
	upstreamStatus, want  int
}

func TestDelegatedAccessRequiresLiveGrantAndAccessToken(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://agentz.example"
	queries := &delegationQueries{
		grant: gatewaydb.DelegationGrant{
			ID:        "grant-1",
			ClientID:  "client-1",
			UserID:    testUserID,
			Scopes:    []string{"inference:use", "mcp:use", "offline_access"},
			Resources: []string{issuer + "/api/inference/v1", issuer + "/api/mcp"},
			Selection: []byte(`{"models":[],"mcp":[]}`),
		},
	}
	service := sandboxTestService(t, queries)
	service.cfg.ExternalJWTIssuer = issuer
	service.delegation.bodies = semaphore.NewWeighted(128 << 20)
	service.delegation.requests = make(chan struct{}, 64)
	service.externalJWTKeyfunc = func(context.Context) jwt.Keyfunc {
		return func(*jwt.Token) (any, error) { return &key.PublicKey, nil }
	}
	cases := []delegationTokenCase{
		{name: "access token", typ: "at+jwt", want: http.StatusOK},
		{
			name:   "client origin",
			origin: "https://app.example",
			typ:    "at+jwt",
			want:   http.StatusOK,
		},
		{
			name:   "another registered client's origin",
			origin: "https://other.example",
			typ:    "at+jwt",
			want:   http.StatusForbidden,
		},
		{
			name: "expired online session",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.SessionID = "expired"
			},
			want: http.StatusForbidden,
		},
		{
			name: "offline access survives browser expiry",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.SessionID = "expired"
				c.Scope += " offline_access"
			},
			want: http.StatusOK,
		},
		{name: "ID token", typ: "JWT", want: http.StatusUnauthorized},
		{
			name: "wrong issuer",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.Issuer = "https://other.example"
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "MCP audience",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.Audience = jwt.ClaimStrings{issuer + "/api/mcp"}
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "expired",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Minute))
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "no expiry",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.ExpiresAt = nil
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "future issued",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.IssuedAt = jwt.NewNumericDate(time.Now().Add(time.Hour))
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "no grant",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.GrantID = ""
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "other client",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.ClientID = "client-2"
			},
			want: http.StatusForbidden,
		},
		{
			name: "other user",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.Subject = "user-2"
			},
			want: http.StatusForbidden,
		},
		{
			name: "scope widening",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.Scope += " admin"
			},
			want: http.StatusForbidden,
		},
		{
			name: "missing scope",
			typ:  "at+jwt",
			mutate: func(c *authorization.DelegationClaims) {
				c.Scope = "openid"
			},
			want: http.StatusForbidden,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			claims := authorization.DelegationClaims{
				RegisteredClaims: jwt.RegisteredClaims{
					Issuer:    issuer,
					Subject:   testUserID,
					Audience:  jwt.ClaimStrings{issuer + "/api/inference/v1"},
					ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
					IssuedAt:  jwt.NewNumericDate(time.Now()),
				},
				ClientID: "client-1",
				GrantID:  "grant-1",
				Scope:    "inference:use",
			}
			if test.mutate != nil {
				test.mutate(&claims)
			}
			token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
			token.Header["typ"] = test.typ
			signed, err := token.SignedString(key)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodGet, "/api/inference/v1/models", nil)
			request.Header.Set("Authorization", "Bearer "+signed)
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			if response.Code != test.want {
				t.Fatalf("status %d, want %d: %s", response.Code, test.want, response.Body.String())
			}
			if test.want == http.StatusOK {
				// ES256's final Base64 digit has four unused bits. Changing
				// those bits must not create a second accepted token string.
				alphabet := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
				last := strings.IndexByte(alphabet, signed[len(signed)-1])
				request.Header.Set("Authorization", "Bearer "+signed[:len(signed)-1]+string(alphabet[last+1]))
				response = httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				if response.Code != http.StatusUnauthorized {
					t.Fatalf("noncanonical token admitted: %d", response.Code)
				}
				request.Header.Set("Authorization", "bearer "+signed)
				response = httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				if response.Code != http.StatusOK {
					t.Fatalf("case-insensitive bearer scheme rejected: %d", response.Code)
				}
				request.Header.Add("Authorization", "Bearer "+signed)
				response = httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				if response.Code != http.StatusUnauthorized {
					t.Fatalf("duplicate primary credentials admitted: %d", response.Code)
				}
				// Native agents can reserve Authorization for their own identity.
				request.Header.Set("Authorization", "Bearer unrelated-agent-identity")
				request.Header.Set("X-AgentZ-Authorization", "bearer "+signed)
				response = httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				if response.Code != http.StatusOK {
					t.Fatalf("secondary bearer rejected: %d", response.Code)
				}
				request.Header.Set("Authorization", "Bearer "+signed)
				request.Header.Add("X-AgentZ-Authorization", "Bearer "+signed)
				response = httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				if response.Code != http.StatusUnauthorized {
					t.Fatalf("duplicate secondary credentials admitted: %d", response.Code)
				}
				request.Header.Set("X-AgentZ-Authorization", "Basic "+signed)
				response = httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				if response.Code != http.StatusUnauthorized {
					t.Fatalf("malformed secondary credential fell back to primary: %d", response.Code)
				}
				request.Header.Del("X-AgentZ-Authorization")
				request.Header.Set("Authorization", "Bearer "+signed)
				queries.revoked = true
				response = httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				queries.revoked = false
				if response.Code != http.StatusForbidden {
					t.Fatalf("revoked JWT admitted: %d", response.Code)
				}
				// A dropped database connection is retryable, not revoked consent.
				queries.err = io.ErrUnexpectedEOF
				response = httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				queries.err = nil
				if response.Code != http.StatusServiceUnavailable {
					t.Fatalf("database outage reported as %d", response.Code)
				}
				queries.permissionsErr = io.ErrUnexpectedEOF
				response = httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				queries.permissionsErr = nil
				if response.Code != http.StatusOK {
					t.Fatalf("empty grant depended on resource permissions: %d", response.Code)
				}
			}
			if test.want != http.StatusOK {
				var body inferenceError
				err := json.Unmarshal(response.Body.Bytes(), &body)
				if err != nil || body.Error.Message == "" {
					t.Fatalf("missing OpenAI error: %s", response.Body.String())
				}
			}
		})
	}
}

type delegatedAPIKeyCase struct {
	name    string
	path    string
	headers http.Header
	mutate  func()
	want    int
}

func TestDelegatedAccessAcceptsAPIKeysOnlyFromHeaders(t *testing.T) {
	signingKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://agentz.example"
	const key = "azk_live-key"
	queries := &delegationQueries{
		grant: gatewaydb.DelegationGrant{
			ID:        "grant-1",
			ClientID:  "api-key-client",
			UserID:    testUserID,
			Scopes:    []string{"inference:use"},
			Resources: []string{issuer + "/api/inference/v1"},
			Selection: []byte(`{"models":[],"mcp":[]}`),
		},
	}
	keyGrant := gatewaydb.GatewayGetDelegationAPIKeyGrantRow{
		ID:       "grant-1",
		ClientID: "api-key-client",
		UserID:   testUserID,
		Scopes:   []string{"inference:use"},
	}
	service := sandboxTestService(t, queries)
	service.cfg.ExternalJWTIssuer = issuer
	service.delegation.requests = make(chan struct{}, 64)
	service.externalJWTKeyfunc = func(context.Context) jwt.Keyfunc {
		return func(*jwt.Token) (any, error) { return &signingKey.PublicKey, nil }
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, authorization.DelegationClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   testUserID,
			Audience:  jwt.ClaimStrings{issuer + "/api/inference/v1"},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
		ClientID: "api-key-client",
		GrantID:  "grant-1",
		Scope:    "inference:use",
	})
	token.Header["typ"] = "at+jwt"
	signed, err := token.SignedString(signingKey)
	if err != nil {
		t.Fatal(err)
	}
	cases := []delegatedAPIKeyCase{
		{
			name:    "OpenAI bearer",
			headers: http.Header{"Authorization": {"Bearer " + key}},
			want:    http.StatusOK,
		},
		{
			name:    "Anthropic header",
			headers: http.Header{"X-Api-Key": {key}},
			want:    http.StatusOK,
		},
		{
			name:    "Gemini header",
			headers: http.Header{"X-Goog-Api-Key": {key}},
			want:    http.StatusOK,
		},
		{
			name: "OAuth ignores unrelated provider headers",
			headers: http.Header{
				"Authorization": {"Bearer " + signed},
				"X-Api-Key":     {"provider-placeholder"},
			},
			want: http.StatusOK,
		},
		{name: "query parameter", path: "?key=" + key, want: http.StatusUnauthorized},
		{
			name:    "query parameter beside an access token",
			path:    "?key=" + key,
			headers: http.Header{"Authorization": {"Bearer " + signed}},
			want:    http.StatusUnauthorized,
		},
		{
			name:    "browser origin",
			headers: http.Header{"X-Api-Key": {key}, "Origin": {"https://app.example"}},
			want:    http.StatusForbidden,
		},
		{
			name:    "empty browser origin",
			headers: http.Header{"Authorization": {"Bearer " + key}, "Origin": {""}},
			want:    http.StatusForbidden,
		},
		{
			name:    "key beside an access token",
			headers: http.Header{"Authorization": {"Bearer " + signed}, "X-Api-Key": {key}},
			want:    http.StatusUnauthorized,
		},
		{
			name: "one key in every carrier",
			headers: http.Header{
				"Authorization":  {"Bearer " + key},
				"X-Api-Key":      {key},
				"X-Goog-Api-Key": {key},
			},
			want: http.StatusOK,
		},
		{
			name:    "key headers disagree",
			headers: http.Header{"X-Api-Key": {key}, "X-Goog-Api-Key": {"azk_other"}},
			want:    http.StatusUnauthorized,
		},
		{
			name:    "repeated key header disagrees",
			headers: http.Header{"X-Api-Key": {key, "azk_other"}},
			want:    http.StatusUnauthorized,
		},
		{
			name:    "malformed authorization beside a key header",
			headers: http.Header{"Authorization": {"Basic " + key}, "X-Api-Key": {key}},
			want:    http.StatusUnauthorized,
		},
		{
			name:    "unknown or expired key",
			headers: http.Header{"X-Api-Key": {"azk_other"}},
			want:    http.StatusUnauthorized,
		},
		{
			name:    "lookup outage",
			headers: http.Header{"X-Api-Key": {key}},
			mutate:  func() { queries.err = io.ErrUnexpectedEOF },
			want:    http.StatusServiceUnavailable,
		},
		{
			name:    "live grant check",
			headers: http.Header{"X-Api-Key": {key}},
			mutate:  func() { queries.revoked = true },
			want:    http.StatusForbidden,
		},
		{
			name:    "MCP is outside the key's scope",
			path:    "/api/mcp",
			headers: http.Header{"X-Api-Key": {key}},
			want:    http.StatusForbidden,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			queries.err, queries.revoked = nil, false
			queries.apiKeys = map[string]gatewaydb.GatewayGetDelegationAPIKeyGrantRow{
				delegationAPIKeyHash(key): keyGrant,
			}
			if test.mutate != nil {
				test.mutate()
			}
			path := "/api/inference/v1/models" + test.path
			if strings.HasPrefix(test.path, "/") {
				path = test.path
			}
			request := httptest.NewRequest(http.MethodGet, path, nil)
			maps.Copy(request.Header, test.headers)
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			if response.Code != test.want {
				t.Fatalf("status %d, want %d: %s", response.Code, test.want, response.Body.String())
			}
		})
	}
}

// TestInferenceDelegationCatalog checks that transport settings never hide
// public providers and that hosted workspaces exclude private destinations.
func TestInferenceDelegationCatalog(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service := sandboxTestService(t, &delegationQueries{})
	namespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, testWorkspaceID)
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   namespace,
			Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: namespace},
		},
	}
	if err := service.kube.client.Create(ctx, ns); err != nil {
		t.Fatal(err)
	}
	endpoints := map[string]agentzv1alpha1.CompatibleProviderConfig{
		"ollama":       {BaseURL: "http://100.64.0.1:11434/v1", AllowPrivateEndpoint: true},
		"public-http":  {BaseURL: "http://203.0.113.8/v1"},
		"public-https": {BaseURL: "https://llm.example.com/v1", SkipTLSVerify: true},
	}
	for name, cfg := range endpoints {
		cfg.AuthMode = agentzv1alpha1.CompatibleProviderAuthModeNone
		provider := &agentzv1alpha1.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: types.UID(name)},
			Spec: agentzv1alpha1.InferenceProviderSpec{
				Kind:             agentzv1alpha1.InferenceProviderKindOpenAICompatible,
				OpenAICompatible: &cfg,
				Models:           []agentzv1alpha1.InferenceModel{{ID: "model"}},
			},
			Status: agentzv1alpha1.InferenceProviderStatus{
				State: agentzv1alpha1.InferenceProviderStateReady,
			},
		}
		if err := service.kube.client.Create(ctx, provider); err != nil {
			t.Fatal(err)
		}
	}

	query := &pb.DelegationQuery{
		Inference: true,
		Workspace: &pb.WorkspaceRef{
			WorkspaceId:    testWorkspaceID,
			OrganizationId: testOrganizationID,
		},
	}
	catalog, err := service.localCatalog(ctx, query)
	if err != nil || len(catalog.Models) != 2 {
		t.Fatalf("hosted catalog: %v, %v", catalog.Models, err)
	}
	for _, model := range catalog.Models {
		if model.Provider == "ollama" {
			t.Fatal("hosted catalog included a private endpoint")
		}
	}
	service.delegation.destinations.Private = true
	query.Workspace.InstallationId = "worker"
	catalog, err = service.localCatalog(ctx, query)
	if err != nil || len(catalog.Models) != 3 {
		t.Fatalf("worker catalog: %v, %v", catalog.Models, err)
	}
}

func TestDelegationRechecksResourceIdentityAndPermissions(t *testing.T) {
	ctx := t.Context()
	namespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, testWorkspaceID)
	queries := &delegationQueries{
		sandboxQueries: sandboxQueries{
			workspace: gatewaydb.Workspace{
				ID:             testWorkspaceID,
				OrganizationID: testOrganizationID,
				State:          gatewaydb.WorkspaceStateReady,
			},
			permissions: []gatewaydb.GatewayResolvePermissionsRow{{Active: true, Superadmin: true}},
		},
	}
	service := sandboxTestService(t, queries)
	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "selected",
			Namespace: namespace,
			UID:       types.UID("provider-original"),
		},
		Spec: agentzv1alpha1.InferenceProviderSpec{
			Kind:   agentzv1alpha1.InferenceProviderKindOpenAI,
			OpenAI: &agentzv1alpha1.OpenAIProviderConfig{},
			Models: []agentzv1alpha1.InferenceModel{{ID: "model"}},
		},
		Status: agentzv1alpha1.InferenceProviderStatus{
			State: agentzv1alpha1.InferenceProviderStateReady,
		},
	}
	objects := []ctrlclient.Object{
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   namespace,
				Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: namespace},
			},
		},
		provider,
	}
	for _, object := range objects {
		if err := service.kube.client.Create(ctx, object); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := service.delegationCatalog(ctx, testUserID, testOrganizationID, testWorkspaceID, false)
	if err != nil || len(catalog.Models) != 1 {
		t.Fatalf("catalog: %#v, %v", catalog, err)
	}
	connection := &agentzv1alpha1.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "selected",
			Namespace:  namespace,
			UID:        "mcp-original",
			Generation: 2,
		},
		Spec: agentzv1alpha1.MCPConnectionSpec{
			Endpoint: agentzv1alpha1.MCPConnectionEndpoint{URL: "https://mcp.example/mcp"},
		},
		Status: agentzv1alpha1.MCPConnectionStatus{
			ToolCatalogReady: true,
			Tools:            []agentzv1alpha1.MCPConnectionTool{{Name: "echo"}},
			Conditions: []metav1.Condition{{
				Type:               mcp.ConditionProbeHealthy,
				Status:             metav1.ConditionTrue,
				ObservedGeneration: 1,
			}},
		},
	}
	if err := service.kube.client.Create(ctx, connection); err != nil {
		t.Fatal(err)
	}
	readinessChecks := []bool{false, true}
	for _, includeUnavailable := range readinessChecks {
		stale, err := service.delegationCatalog(ctx, testUserID, testOrganizationID, testWorkspaceID, includeUnavailable)
		if err != nil {
			t.Fatal(err)
		}
		if (len(stale.Mcp) == 1) != includeUnavailable {
			t.Fatalf("stale catalog included for new consent: includeUnavailable=%v, targets=%d", includeUnavailable, len(stale.Mcp))
		}
	}
	connection.Status.Conditions[0].ObservedGeneration = connection.Generation
	if err := service.kube.client.Update(ctx, connection); err != nil {
		t.Fatal(err)
	}
	current, err := service.delegationCatalog(ctx, testUserID, testOrganizationID, testWorkspaceID, false)
	if err != nil || len(current.Mcp) != 1 {
		t.Fatalf("current MCP catalog: %v, %v", current.Mcp, err)
	}
	selection, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	queries.grant = gatewaydb.DelegationGrant{
		ID:             "grant-1",
		ClientID:       "client-1",
		UserID:         testUserID,
		OrganizationID: pgtype.Text{String: testOrganizationID, Valid: true},
		Selection:      selection,
	}
	if _, err := service.resolveDelegation(ctx, queries.grant, catalog); err != nil {
		t.Fatal(err)
	}
	queries.permissions[0].Superadmin = false
	if _, err := service.resolveDelegation(ctx, queries.grant, catalog); err == nil {
		t.Fatal("permission removal did not invalidate the grant")
	}
	queries.permissions[0].Superadmin = true
	if err := service.kube.client.Delete(ctx, provider); err != nil {
		t.Fatal(err)
	}
	provider.ResourceVersion = ""
	provider.UID = "provider-replacement"
	if err := service.kube.client.Create(ctx, provider); err != nil {
		t.Fatal(err)
	}
	if _, err := service.resolveDelegation(ctx, queries.grant, catalog); err == nil {
		t.Fatal("replacement provider inherited old consent")
	}
}

func TestDelegationReadinessRequiresCurrentAcceptedProjection(t *testing.T) {
	ctx := t.Context()
	service := sandboxTestService(t, &delegationQueries{})
	registrations := []func(*runtime.Scheme) error{gwv1.Install, agw.Install}
	for _, add := range registrations {
		if err := add(service.kube.client.Scheme()); err != nil {
			t.Fatal(err)
		}
	}
	service.cfg.DelegationNamespace = "private"
	grant := gatewaydb.DelegationGrant{
		ID:        "grant-1",
		Selection: []byte(`{"models":[],"mcp":[]}`),
	}
	hash := sha256.Sum256(grant.Selection)
	metadata := metav1.ObjectMeta{
		Name:        "d-grant-1-model-0",
		Namespace:   "private",
		Generation:  2,
		Annotations: map[string]string{"agentz.accuknox.com/selection": fmt.Sprintf("%x", hash)},
	}
	route := &gwv1.HTTPRoute{
		ObjectMeta: metadata,
		Status: gwv1.HTTPRouteStatus{
			RouteStatus: gwv1.RouteStatus{
				Parents: []gwv1.RouteParentStatus{{
					ParentRef:      gwv1.ParentReference{Name: "proxy"},
					ControllerName: "agentgateway.dev/agentgateway",
					Conditions: []metav1.Condition{
						{
							Type:               "Accepted",
							Status:             metav1.ConditionTrue,
							ObservedGeneration: 2,
						},
						{
							Type:               "ResolvedRefs",
							Status:             metav1.ConditionTrue,
							ObservedGeneration: 2,
						},
					},
				}},
			},
		},
	}
	backend := &agw.AgentgatewayBackend{
		ObjectMeta: metadata,
		Status: agw.AgentgatewayBackendStatus{
			Conditions: []metav1.Condition{{
				Type:               "Accepted",
				Status:             metav1.ConditionTrue,
				ObservedGeneration: 1,
			}},
		},
	}
	objects := []ctrlclient.Object{route, backend}
	for _, object := range objects {
		if err := service.kube.client.Create(ctx, object); err != nil {
			t.Fatal(err)
		}
	}
	err := service.delegationReady(ctx, fmt.Sprintf("%x", sha256.Sum256(grant.Selection)), "private", "proxy", route.Name, "")
	if err == nil {
		t.Fatal("stale backend status was accepted")
	}
	backend.Status.Conditions[0].ObservedGeneration = 2
	if err := service.kube.client.Update(ctx, backend); err != nil {
		t.Fatal(err)
	}
	err = service.delegationReady(ctx, fmt.Sprintf("%x", sha256.Sum256(grant.Selection)), "private", "proxy", route.Name, "")
	if err != nil {
		t.Fatal(err)
	}
	grant.Selection = []byte(`{"models":[{}],"mcp":[]}`)
	err = service.delegationReady(ctx, fmt.Sprintf("%x", sha256.Sum256(grant.Selection)), "private", "proxy", route.Name, "")
	if err == nil {
		t.Fatal("different selection was accepted")
	}
}

type delegatedModelPathCase struct {
	name      string
	kind      agentzv1alpha1.InferenceProviderKind
	target    string
	body      string
	status    int
	forwarded string
}

func TestDelegatedInferenceUsesPrivateGateway(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://agentz.example"
	queries := &delegationQueries{
		sandboxQueries: sandboxQueries{
			workspace: gatewaydb.Workspace{
				ID:             testWorkspaceID,
				OrganizationID: testOrganizationID,
				State:          gatewaydb.WorkspaceStateReady,
			},
			permissions: []gatewaydb.GatewayResolvePermissionsRow{{Active: true, Superadmin: true}},
		},
	}
	service := sandboxTestService(t, queries)
	registrations := []func(*runtime.Scheme) error{gwv1.Install, agw.Install}
	for _, add := range registrations {
		if err := add(service.kube.client.Scheme()); err != nil {
			t.Fatal(err)
		}
	}
	namespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, testWorkspaceID)
	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "selected", Namespace: namespace, UID: "original"},
		Spec: agentzv1alpha1.InferenceProviderSpec{
			Kind:   agentzv1alpha1.InferenceProviderKindOpenAI,
			OpenAI: &agentzv1alpha1.OpenAIProviderConfig{},
			Models: []agentzv1alpha1.InferenceModel{{ID: "model"}},
		},
		Status: agentzv1alpha1.InferenceProviderStatus{
			State: agentzv1alpha1.InferenceProviderStateReady,
		},
	}
	objects := []ctrlclient.Object{
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: namespace,
				Labels: map[string]string{
					agentzv1alpha1.WorkspaceNameLabel: namespace,
					agentzv1alpha1.TenantOrganizationIDLabel: agentzv1alpha1.ScopeNamespace(
						agentzv1alpha1.ResourceScopeOrganisation, testOrganizationID,
					),
				},
			},
		},
		provider,
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: namespace},
			Spec: agentzv1alpha1.WorkspaceSpec{
				WorkspaceID:    testWorkspaceID,
				OrganizationID: testOrganizationID,
			},
		},
	}
	for _, object := range objects {
		if err := service.kube.client.Create(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}
	selection, err := service.delegationCatalog(t.Context(), testUserID, testOrganizationID, testWorkspaceID, false)
	if err != nil || len(selection.Models) != 1 {
		t.Fatalf("catalog: %v, %v", selection, err)
	}
	encoded, err := json.Marshal(selection)
	if err != nil {
		t.Fatal(err)
	}
	queries.grant = gatewaydb.DelegationGrant{
		ID:             "grant-1",
		ClientID:       "client-1",
		UserID:         testUserID,
		OrganizationID: pgtype.Text{String: testOrganizationID, Valid: true},
		Scopes:         []string{"inference:use"},
		Resources:      []string{issuer + "/api/inference/v1"},
		Selection:      encoded,
	}
	service.cfg.ExternalJWTIssuer = issuer
	service.cfg.DelegationNamespace = "private"
	service.delegation.bodies = semaphore.NewWeighted(128 << 20)
	service.externalJWTKeyfunc = func(context.Context) jwt.Keyfunc {
		return func(*jwt.Token) (any, error) { return &key.PublicKey, nil }
	}
	claims := authorization.DelegationClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   testUserID,
			Audience:  jwt.ClaimStrings{issuer + "/api/inference/v1"},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
		ClientID: "client-1",
		GrantID:  "grant-1",
		Scope:    "inference:use",
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	token.Header["typ"] = "at+jwt"
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	metadata := metav1.ObjectMeta{
		Name:       "d-grant-1-model-0",
		Namespace:  namespace,
		Generation: 1,
		Annotations: map[string]string{
			"agentz.accuknox.com/guardrail-workspace-id": testWorkspaceID,
			"agentz.accuknox.com/selection":              fmt.Sprintf("%x", sha256.Sum256(encoded)),
		},
	}
	conditions := []metav1.Condition{
		{Type: "Accepted", Status: metav1.ConditionTrue, ObservedGeneration: 1},
		{Type: "ResolvedRefs", Status: metav1.ConditionTrue, ObservedGeneration: 1},
		{Type: "Attached", Status: metav1.ConditionTrue, ObservedGeneration: 1},
	}
	objects = []ctrlclient.Object{
		&gwv1.HTTPRoute{
			ObjectMeta: metadata,
			Status: gwv1.HTTPRouteStatus{
				RouteStatus: gwv1.RouteStatus{
					Parents: []gwv1.RouteParentStatus{{
						ParentRef:      gwv1.ParentReference{Name: inference.GatewayName},
						ControllerName: "agentgateway.dev/agentgateway",
						Conditions:     conditions,
					}},
				},
			},
		},
		&agw.AgentgatewayBackend{
			ObjectMeta: metadata,
			Status:     agw.AgentgatewayBackendStatus{Conditions: conditions},
		},
		&agw.AgentgatewayPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:       inference.GatewayName + "-delegation-tracing",
				Namespace:  namespace,
				Generation: 1,
			},
			Status: gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{{
					AncestorRef:    gwv1.ParentReference{Name: inference.GatewayName},
					ControllerName: "agentgateway.dev/agentgateway",
					Conditions:     conditions,
				}},
			},
		},
		&agw.AgentgatewayPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:        metadata.Name + "-telemetry",
				Namespace:   namespace,
				Generation:  1,
				Annotations: metadata.Annotations,
			},
			Status: gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{{
					AncestorRef:    gwv1.ParentReference{Name: inference.GatewayName},
					ControllerName: "agentgateway.dev/agentgateway",
					Conditions:     conditions,
				}},
			},
		},
	}
	for _, object := range objects {
		if err := service.kube.client.Create(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}
	upstream := &delegationUpstream{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Access-Control-Allow-Origin":      {"*"},
				"Access-Control-Allow-Credentials": {"true"},
				"Access-Control-Expose-Headers":    {"X-Private-Header"},
			},
			Body: io.NopCloser(strings.NewReader(`{"choices":[]}`)),
		},
	}
	service.delegation.transport = upstream
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"Hello!"}]}`, selection.Models[0].Id)
	request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/chat/completions", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+signed)
	t.Run("a new application policy blocks the stale route", func(t *testing.T) {
		queries.appPolicies = []agentzv1alpha1.ResourceReference{{
			Scope: agentzv1alpha1.ResourceScopeOrganisation,
			Name:  "pending",
		}}
		defer func() { queries.appPolicies = nil }()
		probe := request.Clone(t.Context())
		probe.Body = io.NopCloser(strings.NewReader(body))
		rec := httptest.NewRecorder()
		service.handleDelegatedRequest(rec, probe)
		if rec.Code != http.StatusServiceUnavailable || upstream.request != nil {
			t.Fatalf("admitted a stale guardrail projection: %d", rec.Code)
		}
	})
	response := httptest.NewRecorder()
	response.Header().Set("Access-Control-Allow-Origin", "https://app.example")
	service.handleDelegatedRequest(response, request)
	if response.Code != http.StatusOK || upstream.request == nil {
		t.Fatalf("inference returned %d: %s", response.Code, response.Body.String())
	}
	t.Run("chunked body releases its budget before the response", func(t *testing.T) {
		const budget = 128 << 20
		probe := request.Clone(t.Context())
		probe.Body = io.NopCloser(strings.NewReader(body))
		probe.ContentLength = -1
		probe.TransferEncoding = []string{"chunked"}
		called := false
		upstream.onBody = func(req *http.Request) {
			called = true
			remaining := int64(budget - len(body))
			if !service.delegation.bodies.TryAcquire(remaining) {
				t.Fatal("unused reservation retained after reading")
			}
			defer service.delegation.bodies.Release(remaining)
			if service.delegation.bodies.TryAcquire(1) {
				t.Fatal("body was not reserved")
			}
			if err := req.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if !service.delegation.bodies.TryAcquire(int64(len(body))) {
				t.Fatal("transmitted body still reserved")
			}
			service.delegation.bodies.Release(int64(len(body)))
		}
		defer func() { upstream.onBody = nil }()
		service.handleDelegatedRequest(httptest.NewRecorder(), probe)
		if !called {
			t.Fatal("body was not forwarded")
		}
	})
	expectedHeaders := map[string]string{
		"Access-Control-Allow-Origin":      "https://app.example",
		"Access-Control-Allow-Credentials": "",
		"Access-Control-Expose-Headers":    "",
	}
	for header, want := range expectedHeaders {
		if got := response.Header().Get(header); got != want {
			t.Errorf("upstream CORS header %s: got %q, want %q", header, got, want)
		}
	}
	unexpectedTarget := upstream.request.URL.Host != "inference."+namespace+".svc.cluster.local:8080" ||
		upstream.request.URL.Path != "/delegations/grant-1/models/0/chat/completions"
	if unexpectedTarget {
		t.Fatalf("inference bypassed the owner's private gateway: %s", upstream.request.URL)
	}
	upstream.response = &http.Response{
		StatusCode: http.StatusUnprocessableEntity,
		Header:     http.Header{"X-Agentz-Guardrail-Outcome": {"1"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"guardrail":{"explanation":"private-credential"}}}`)),
	}
	request = httptest.NewRequest(http.MethodPost, "/api/inference/v1/chat/completions", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+signed)
	response = httptest.NewRecorder()
	service.handleDelegatedRequest(response, request)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("request rejection changed status: %d", response.Code)
	}
	var failure inferenceError
	if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if failure.Error.Code != "request_rejected" {
		t.Fatalf("missing actionable rejection feedback: %+v", failure.Error)
	}
	leaked := strings.Contains(response.Body.String(), "private-credential") ||
		response.Header().Get("X-Agentz-Guardrail-Outcome") != ""
	if leaked {
		t.Fatal("provider metadata became trusted rejection feedback")
	}

	rejection := gatewayapi.GuardrailRejection{
		Error: gatewayapi.GuardrailError{
			Type:    gatewayapi.GuardrailErrorTypeInvalidRequestError,
			Code:    gatewayapi.ContentPolicyViolation,
			Message: "Tool arguments blocked by Sensitive identifiers",
			Guardrail: gatewayapi.GuardrailContext{
				Phase:        gatewayapi.GuardrailContextPhaseRequest,
				Guard:        "regex",
				PolicyId:     "policy",
				PolicyName:   "Sensitive data",
				CheckId:      "check",
				CheckName:    "Sensitive identifiers",
				Message:      "Remove identifiers",
				Scopes:       []gatewayapi.GuardrailContextScopes{gatewayapi.GuardrailContextScopesToolArguments},
				MatchedScope: new(gatewayapi.GuardrailContextMatchedScopeToolArguments),
			},
		},
	}
	encodedRejection, err := json.Marshal(rejection)
	if err != nil {
		t.Fatal(err)
	}
	upstream.response = &http.Response{
		StatusCode: http.StatusUnprocessableEntity,
		Header:     http.Header{"X-Agentgateway-Guardrail-Error": {"true"}},
		Body:       io.NopCloser(bytes.NewReader(encodedRejection)),
	}
	request = httptest.NewRequest(http.MethodPost, "/api/inference/v1/chat/completions", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+signed)
	response = httptest.NewRecorder()
	service.handleDelegatedRequest(response, request)
	var preserved gatewayapi.GuardrailRejection
	if err := json.Unmarshal(response.Body.Bytes(), &preserved); err != nil {
		t.Fatal(err)
	}
	kept := response.Code == http.StatusUnprocessableEntity &&
		preserved.Error.Code == gatewayapi.ContentPolicyViolation &&
		preserved.Error.Guardrail.CheckId == "check"
	if !kept {
		t.Fatalf("gateway-owned policy context was lost: HTTP %d: %s", response.Code, response.Body.String())
	}
	if response.Header().Get("X-Agentgateway-Guardrail-Error") != "" {
		t.Fatal("private runtime marker leaked")
	}

	const apiKey = "azk_private-route"
	queries.apiKeys = map[string]gatewaydb.GatewayGetDelegationAPIKeyGrantRow{
		delegationAPIKeyHash(apiKey): {
			ID:       "grant-1",
			ClientID: "client-1",
			UserID:   testUserID,
			Scopes:   []string{"inference:use"},
		},
	}
	t.Run("API key reuses the delegated route", func(t *testing.T) {
		upstream.request = nil
		upstream.response = &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"choices":[]}`)),
		}
		// Continue's OpenAI adapter sends its key as both a bearer and x-api-key.
		request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/chat/completions", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+apiKey)
		request.Header.Set("X-Api-Key", apiKey)
		request.Header.Set("X-Goog-Api-Key", apiKey)
		request.Header.Set(inference.DelegatedTargetHeader, "forged")
		response := httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if response.Code != http.StatusOK || upstream.request == nil {
			t.Fatalf("key inference returned %d: %s", response.Code, response.Body.String())
		}
		if upstream.request.URL.Path != "/delegations/grant-1/models/0/chat/completions" {
			t.Fatalf("key inference used another route: %s", upstream.request.URL.Path)
		}
		got := upstream.request.Header.Values(inference.DelegatedTargetHeader)
		if !slices.Equal(got, []string{url.QueryEscape(selection.Models[0].Id)}) {
			t.Fatalf("untrusted delegation target: %q", got)
		}
		for _, header := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
			if upstream.request.Header.Get(header) != "" {
				t.Fatalf("%s reached the delegated gateway", header)
			}
		}
	})

	t.Run("success-status provider errors stay private", func(t *testing.T) {
		chat := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"Hi"}]}`, selection.Models[0].Id)
		messages := fmt.Sprintf(`{"model":%q,"max_tokens":16,"messages":[{"role":"user","content":"Hi"}]}`, selection.Models[0].Id)
		responses := fmt.Sprintf(`{"model":%q,"store":false,"input":"Hi"}`, selection.Models[0].Id)
		embeddings := fmt.Sprintf(`{"model":%q,"input":"Hi"}`, selection.Models[0].Id)
		openAIError := `{"error":{"message":"Incorrect API key sk-private","type":"invalid_request_error"}}`
		cases := []delegationEnvelopeCase{
			{
				name:      "chat error",
				operation: "/chat/completions",
				body:      chat,
				upstream:  openAIError,
				private:   true,
			},
			{
				name:      "chat plain message",
				operation: "/chat/completions",
				body:      chat,
				upstream:  `{"message":"sk-private"}`,
				private:   true,
			},
			{
				name:      "Messages error",
				operation: "/messages",
				body:      messages,
				upstream:  `{"type":"error","error":{"type":"authentication_error","message":"sk-private"}}`,
				private:   true,
			},
			{
				name:      "Responses error",
				operation: "/responses",
				body:      responses,
				upstream:  openAIError,
				private:   true,
			},
			{
				name:      "chat completion",
				operation: "/chat/completions",
				body:      chat,
				upstream:  `{"choices":[{"index":0}]}`,
			},
			{
				name:      "long chat completion",
				operation: "/chat/completions",
				body:      chat,
				upstream:  `{"choices":[{"index":0,"message":{"content":"` + strings.Repeat("a", 70<<10) + `"}}]}`,
			},
			{
				name:      "failed Responses object",
				operation: "/responses",
				body:      responses,
				upstream:  `{"object":"response","status":"failed","error":{"code":"server_error","message":"failed"}}`,
			},
			{
				name:      "embeddings",
				operation: "/embeddings",
				body:      embeddings,
				upstream:  openAIError,
			},
			{
				name:        "event stream",
				operation:   "/chat/completions",
				body:        chat,
				upstream:    openAIError,
				contentType: "text/event-stream",
			},
		}
		for _, test := range cases {
			t.Run(test.name, func(t *testing.T) {
				upstream.response = &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {cmp.Or(test.contentType, "application/json")}},
					Body:       io.NopCloser(strings.NewReader(test.upstream)),
				}
				request := httptest.NewRequest(http.MethodPost, "/api/inference/v1"+test.operation, strings.NewReader(test.body))
				request.Header.Set("Authorization", "Bearer "+signed)
				response := httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				if response.Code != http.StatusOK {
					t.Fatalf("status %d: %s", response.Code, response.Body)
				}
				if !test.private {
					if response.Body.String() != test.upstream {
						t.Fatalf("body changed: %s", response.Body)
					}
					return
				}
				var failure inferenceError
				if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
					t.Fatal(err)
				}
				if failure.Error.Code != "upstream_error" || strings.Contains(response.Body.String(), "sk-private") {
					t.Fatalf("provider error reached the caller: %s", response.Body)
				}
				if test.operation == "/messages" && (failure.Type != "error" || failure.Error.Type != "api_error") {
					t.Fatalf("Messages error lost its envelope: %s", response.Body)
				}
			})
		}
	})

	t.Run("Cohere v2 rerank is v1 rerank", func(t *testing.T) {
		spec, err := gatewayapi.GetSwagger()
		if err != nil {
			t.Fatal(err)
		}
		service.openAPI = spec
		service.delegation.requests = make(chan struct{}, 1)
		router := service.routes()
		body := fmt.Sprintf(`{"model":%q,"query":"q","documents":["a"]}`, selection.Models[0].Id)
		upstream.request = nil
		upstream.response = &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"results":[]}`)),
		}
		request := httptest.NewRequest(http.MethodPost, "/api/inference/v2/rerank", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+signed)
		request.Header.Set("Origin", "https://app.example")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Header().Get("Access-Control-Allow-Origin") != "https://app.example" {
			t.Fatalf("v2 rerank returned %d: %s", response.Code, response.Body)
		}
		if upstream.request.URL.Path != "/delegations/grant-1/models/0/rerank" {
			t.Fatalf("v2 rerank forwarded to %s", upstream.request.URL.Path)
		}
		forwarded, err := io.ReadAll(upstream.request.Body)
		if err != nil || string(forwarded) != body {
			t.Fatalf("v2 rerank body changed: %s, %v", forwarded, err)
		}

		request = httptest.NewRequest(http.MethodOptions, "/api/inference/v2/rerank", nil)
		request.Header.Set("Origin", "https://app.example")
		request.Header.Set("Access-Control-Request-Method", http.MethodPost)
		response = httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent || response.Header().Get("Access-Control-Allow-Methods") != "POST, OPTIONS" {
			t.Fatalf("v2 rerank preflight returned %d: %v", response.Code, response.Header())
		}
	})

	t.Run("multipart uploads reach the owner byte for byte", func(t *testing.T) {
		upload := func(model string, extra ...string) (string, []byte) {
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			file, err := form.CreateFormFile("file", "speech.wav")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.Write([]byte("RIFF\x00\xff\xfe\r\n--x\r\n")); err != nil {
				t.Fatal(err)
			}
			for _, model := range append([]string{model}, extra...) {
				if err := form.WriteField("model", model); err != nil {
					t.Fatal(err)
				}
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			return form.FormDataContentType(), body.Bytes()
		}
		send := func(operation, contentType string, body []byte) *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodPost, "/api/inference/v1"+operation, bytes.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+signed)
			request.Header.Set("Content-Type", contentType)
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			return response
		}
		contentType, body := upload(selection.Models[0].Id)
		contentType = strings.Replace(contentType, "multipart/form-data", "Multipart/Form-Data", 1)
		upstream.request = nil
		upstream.response = &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"text":"hello"}`)),
		}
		response := send("/audio/translations", contentType, body)
		if response.Code != http.StatusOK || response.Body.String() != `{"text":"hello"}` {
			t.Fatalf("upload returned %d: %s", response.Code, response.Body)
		}
		routed := upstream.request.URL.Path == "/delegations/grant-1/models/0/audio/translations"
		if !routed || upstream.request.Header.Get("Content-Type") != contentType {
			t.Fatalf("upload forwarded to %s as %s", upstream.request.URL.Path, upstream.request.Header.Get("Content-Type"))
		}
		forwarded, err := io.ReadAll(upstream.request.Body)
		if err != nil || !bytes.Equal(forwarded, body) {
			t.Fatalf("upload changed: %q, %v", forwarded, err)
		}

		refusals := map[int][]string{
			http.StatusNotFound:   {"other"},
			http.StatusBadRequest: {selection.Models[0].Id, "other"},
		}
		for status, models := range refusals {
			contentType, body := upload(models[0], models[1:]...)
			upstream.request = nil
			response := send("/audio/transcriptions", contentType, body)
			if response.Code != status || upstream.request != nil {
				t.Fatalf("multipart models %q were not refused before routing: HTTP %d: %s", models, response.Code, response.Body)
			}
		}
	})

	t.Run("Realtime upgrades through the private gateway", func(t *testing.T) {
		forwarded := make(chan *http.Request, 1)
		private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			forwarded <- r
			conn, buffer, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_, _ = buffer.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = buffer.Flush()
			_, _ = io.Copy(conn, buffer)
		}))
		defer private.Close()
		service.cfg.InferenceTargetOverride = private.Listener.Addr().String()
		defer func() { service.cfg.InferenceTargetOverride = "" }()
		service.delegation.upgrades = private.Client().Transport
		gateway := httptest.NewServer(http.HandlerFunc(service.handleDelegatedRequest))
		defer gateway.Close()

		model := url.Values{"model": {selection.Models[0].Id}}.Encode()
		conn, err := net.Dial("tcp", gateway.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		handshake := "GET /api/inference/v1/realtime?" + model + " HTTP/1.1\r\nHost: agentz.example\r\n" +
			"Authorization: Bearer " + apiKey + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" +
			"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
			"Sec-WebSocket-Protocol: realtime, openai-insecure-api-key." + apiKey + ", openai-beta.realtime-v1\r\n" +
			"OpenAI-Beta: realtime=v1\r\n\r\n"
		if _, err := io.WriteString(conn, handshake); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(conn)
		switched, err := http.ReadResponse(reader, nil)
		if err != nil || switched.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("realtime upgrade: %v, %v", switched, err)
		}
		upgrade := <-forwarded
		if upgrade.URL.Path != "/delegations/grant-1/models/0/realtime" || upgrade.URL.RawQuery != model {
			t.Fatalf("realtime used another route: %s", upgrade.URL)
		}
		if upgrade.Header.Get("Upgrade") != "websocket" || upgrade.Header.Get("OpenAI-Beta") != "realtime=v1" {
			t.Fatalf("realtime protocol headers were lost: %v", upgrade.Header)
		}
		protocol := upgrade.Header.Get("Sec-WebSocket-Protocol")
		if protocol != "realtime, openai-beta.realtime-v1" {
			t.Fatalf("realtime subprotocols = %q", protocol)
		}
		if strings.Contains(fmt.Sprint(upgrade.Header), apiKey) {
			t.Fatal("the API key reached the delegated gateway")
		}
		if _, err := io.WriteString(conn, "frame"); err != nil {
			t.Fatal(err)
		}
		echo := make([]byte, len("frame"))
		if _, err := io.ReadFull(reader, echo); err != nil || string(echo) != "frame" {
			t.Fatalf("realtime frames did not round trip: %q, %v", echo, err)
		}

		refusals := []delegationRealtimeCase{
			{name: "plain GET", query: model, want: http.StatusBadRequest},
			{
				name:    "unknown model",
				query:   "model=other",
				upgrade: true,
				want:    http.StatusNotFound,
			},
		}
		for _, refusal := range refusals {
			t.Run(refusal.name, func(t *testing.T) {
				request := httptest.NewRequest(http.MethodGet, "/api/inference/v1/realtime?"+refusal.query, nil)
				request.Header.Set("Authorization", "Bearer "+apiKey)
				if refusal.upgrade {
					request.Header.Set("Connection", "Upgrade")
					request.Header.Set("Upgrade", "websocket")
				}
				response := httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				if response.Code != refusal.want || len(forwarded) != 0 {
					t.Fatalf("HTTP %d, want %d: %s", response.Code, refusal.want, response.Body)
				}
			})
		}
	})

	t.Run("models addressed in the path", func(t *testing.T) {
		configure := func(kind agentzv1alpha1.InferenceProviderKind) {
			provider.Spec = agentzv1alpha1.InferenceProviderSpec{Kind: kind, Models: provider.Spec.Models}
			switch kind {
			case agentzv1alpha1.InferenceProviderKindGemini:
				provider.Spec.Gemini = &agentzv1alpha1.GeminiProviderConfig{}
			case agentzv1alpha1.InferenceProviderKindVertexAI:
				provider.Spec.VertexAI = &agentzv1alpha1.VertexAIProviderConfig{
					Project: "owner-project",
					Region:  "us-east5",
				}
			case agentzv1alpha1.InferenceProviderKindBedrock:
				provider.Spec.Bedrock = &agentzv1alpha1.BedrockProviderConfig{Region: "us-east-1"}
			default:
				provider.Spec.OpenAI = &agentzv1alpha1.OpenAIProviderConfig{}
			}
			if err := service.kube.client.Update(t.Context(), provider); err != nil {
				t.Fatal(err)
			}
		}
		defer configure(agentzv1alpha1.InferenceProviderKindOpenAI)
		id := selection.Models[0].Id
		gemini := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
		bedrock := `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`
		cases := []delegatedModelPathCase{
			{
				name:      "Gemini SDK stream",
				kind:      agentzv1alpha1.InferenceProviderKindGemini,
				target:    "/v1beta/models/" + id + ":streamGenerateContent?alt=sse&key=placeholder",
				body:      gemini,
				status:    http.StatusOK,
				forwarded: "/models/" + id + ":streamGenerateContent?alt=sse",
			},
			{
				name:      "encoded Gemini model",
				kind:      agentzv1alpha1.InferenceProviderKindGemini,
				target:    "/models/" + url.PathEscape(id) + ":countTokens",
				body:      gemini,
				status:    http.StatusOK,
				forwarded: "/models/" + id + ":countTokens",
			},
			{
				name:      "Gemini on Vertex",
				kind:      agentzv1alpha1.InferenceProviderKindVertexAI,
				target:    "/v1beta1/projects/caller/locations/global/publishers/google/models/" + id + ":generateContent",
				body:      gemini,
				status:    http.StatusOK,
				forwarded: "/projects/owner-project/locations/us-east5/publishers/google/models/" + id + ":generateContent",
			},
			{
				name:      "Vertex prediction in the owner's project",
				kind:      agentzv1alpha1.InferenceProviderKindVertexAI,
				target:    "/projects/caller-project/locations/europe-west1/publishers/anthropic/models/" + id + ":streamRawPredict",
				body:      `{"anthropic_version":"vertex-2023-10-16","max_tokens":8,"stream":true,"messages":[]}`,
				status:    http.StatusOK,
				forwarded: "/projects/owner-project/locations/us-east5/publishers/anthropic/models/" + id + ":streamRawPredict",
			},
			{
				name:      "boto3 encoded model",
				kind:      agentzv1alpha1.InferenceProviderKindBedrock,
				target:    "/model/" + url.PathEscape(id) + "/converse",
				body:      bedrock,
				status:    http.StatusOK,
				forwarded: "/model/" + id + "/converse",
			},
			{
				name:   "unselected path model",
				kind:   agentzv1alpha1.InferenceProviderKindGemini,
				target: "/v1beta/models/" + testWorkspaceID + "/original/other:generateContent",
				body:   gemini,
				status: http.StatusNotFound,
			},
			{
				name:   "owner's stored file",
				kind:   agentzv1alpha1.InferenceProviderKindGemini,
				target: "/v1beta/models/" + id + ":generateContent",
				body:   `{"contents":[{"parts":[{"fileData":{"fileUri":"gs://owner/private"}}]}]}`,
				status: http.StatusBadRequest,
			},
			{
				name:   "Gemini route on OpenAI",
				kind:   agentzv1alpha1.InferenceProviderKindOpenAI,
				target: "/v1beta/models/" + id + ":generateContent",
				body:   gemini,
				status: http.StatusBadRequest,
			},
		}
		for _, test := range cases {
			t.Run(test.name, func(t *testing.T) {
				configure(test.kind)
				upstream.request = nil
				upstream.response = &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"candidates":[]}`)),
				}
				request := httptest.NewRequest(http.MethodPost, "/api/inference/v1"+test.target, strings.NewReader(test.body))
				request.Header.Set("X-Goog-Api-Key", apiKey)
				response := httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				if response.Code != test.status {
					t.Fatalf("HTTP %d, want %d: %s", response.Code, test.status, response.Body)
				}
				if test.forwarded == "" {
					if upstream.request != nil {
						t.Fatalf("forwarded a refused request to %s", upstream.request.URL)
					}
					return
				}
				got := upstream.request.URL.RequestURI()
				if got != "/delegations/grant-1/models/0"+test.forwarded {
					t.Fatalf("forwarded to %s, want %s", got, test.forwarded)
				}
				if upstream.request.Header.Get("X-Goog-Api-Key") != "" {
					t.Fatal("the API key reached the delegated gateway")
				}
				forwarded, err := io.ReadAll(upstream.request.Body)
				if err != nil || string(forwarded) != test.body {
					t.Fatalf("body changed: %s, %v", forwarded, err)
				}
			})
		}

		t.Run("router admits only model paths", func(t *testing.T) {
			configure(agentzv1alpha1.InferenceProviderKindBedrock)
			spec, err := gatewayapi.GetSwagger()
			if err != nil {
				t.Fatal(err)
			}
			service.openAPI = spec
			service.delegation.requests = make(chan struct{}, 1)
			router := service.routes()
			upstream.request = nil
			upstream.response = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("{}")),
			}
			target := "/api/inference/v1/model/" + url.PathEscape(id) + "/invoke"
			request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(bedrock))
			request.Header.Set("Authorization", "Bearer "+apiKey)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("routed model path returned %d: %s", response.Code, response.Body)
			}
			if upstream.request.URL.Path != "/delegations/grant-1/models/0/model/"+id+"/invoke" {
				t.Fatalf("routed model path forwarded to %s", upstream.request.URL.Path)
			}
			unrouted := []string{"/api/inference/v1/unknown/thing", "/api/inference/v1/models/:generateContent"}
			for _, path := range unrouted {
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(bedrock))
				response := httptest.NewRecorder()
				router.ServeHTTP(response, request)
				if response.Code != http.StatusNotFound {
					t.Fatalf("%s returned %d before authentication, want 404", path, response.Code)
				}
			}
		})

		t.Run("Bedrock event streams arrive incrementally", func(t *testing.T) {
			configure(agentzv1alpha1.InferenceProviderKindBedrock)
			events, writer := io.Pipe()
			upstream.response = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/vnd.amazon.eventstream"}},
				Body:       events,
			}
			server := httptest.NewServer(http.HandlerFunc(service.handleDelegatedRequest))
			defer server.Close()
			defer writer.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			target := server.URL + "/api/inference/v1/model/" + url.PathEscape(id) + "/converse-stream"
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(bedrock))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+apiKey)
			frame := []byte{0, 0, 0, 16, 0, 0, 0, 0, 0xde, 0xad, 0xbe, 0xef, 0, 0, 0, 0}
			go func() { _, _ = writer.Write(frame) }()
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.Header.Get("Content-Type") != "application/vnd.amazon.eventstream" {
				t.Fatalf("event stream type lost: %q", response.Header.Get("Content-Type"))
			}
			first := make([]byte, len(frame))
			_, err = io.ReadFull(response.Body, first)
			if err != nil || !bytes.Equal(first, frame) {
				t.Fatalf("first frame was not delivered before the stream ended: %x, %v", first, err)
			}
			go func() {
				_, _ = writer.Write(frame)
				_ = writer.Close()
			}()
			if rest, err := io.ReadAll(response.Body); err != nil || !bytes.Equal(rest, frame) {
				t.Fatalf("stream did not complete byte for byte: %x, %v", rest, err)
			}
		})
	})

	t.Run("Claude subscription identities and tenant revocation", func(t *testing.T) {
		provider.Spec.Kind = agentzv1alpha1.InferenceProviderKindClaudeSubscription
		provider.Spec.OpenAI = nil
		if err := service.kube.client.Update(t.Context(), provider); err != nil {
			t.Fatal(err)
		}
		tenant := &agentzv1alpha1.Tenant{}
		tenantName := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, testOrganizationID)
		err := service.kube.client.Get(t.Context(), ctrlclient.ObjectKey{Name: tenantName}, tenant)
		if err != nil {
			t.Fatal(err)
		}
		tenant.Spec.AllowClaudeSubscription = true
		if err := service.kube.client.Update(t.Context(), tenant); err != nil {
			t.Fatal(err)
		}
		catalog, err := service.delegationCatalog(t.Context(), testUserID, testOrganizationID, testWorkspaceID, false)
		if err != nil || len(catalog.Models) != 1 {
			t.Fatalf("enabled Claude subscription missing from catalog: %v, %v", catalog, err)
		}
		body := fmt.Sprintf(
			`{"model":%q,"stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hello"}],"thinking":{"type":"adaptive"},"metadata":{"user_id":"native-device"}}`,
			selection.Models[0].Id,
		)
		queries.externalAgent = &gatewaydb.ExternalAgent{
			ClientID:       "client-1",
			UserID:         testUserID,
			OrganizationID: testOrganizationID,
			WorkspaceID:    testWorkspaceID,
		}
		queries.externalAgent.Kind = gatewaydb.ExternalAgentKindCodex
		if _, err := service.resolveDelegation(t.Context(), queries.grant, selection); err == nil {
			t.Fatal("a Codex agent used a Claude subscription")
		}
		kinds := []gatewaydb.ExternalAgentKind{
			gatewaydb.ExternalAgentKindClaude,
			gatewaydb.ExternalAgentKindClaudeDesktop,
		}
		for _, kind := range kinds {
			queries.externalAgent.Kind = kind
			upstream.request = nil
			upstream.response = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"type":"message"}`)),
			}
			request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/messages", strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+signed)
			request.Header.Set("Anthropic-Beta", "claude-code-20250219,thinking-display-updates-2026-08-18")
			request.Header.Set("X-Claude-Code-Agent-Id", "native-agent")
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)

			if response.Code != http.StatusOK || upstream.request == nil {
				t.Fatalf("%s could not use a Claude subscription: HTTP %d: %s", kind, response.Code, response.Body.String())
			}
			oauth := upstream.request.URL.RawQuery == "beta=true" &&
				strings.Contains(upstream.request.Header.Get("Anthropic-Beta"), "oauth-2025-04-20")
			if !oauth {
				t.Fatal("Claude subscription request omitted its OAuth beta or query")
			}
			if upstream.request.Header.Get("X-Claude-Code-Agent-Id") != "native-agent" {
				t.Fatal("native Claude headers were lost")
			}
			forwarded, err := io.ReadAll(upstream.request.Body)
			if err != nil || string(forwarded) != body {
				t.Fatalf("native Claude parameters changed: %s, %v", forwarded, err)
			}
		}
		upstream.request = nil
		fim := fmt.Sprintf(`{"model":%q,"prompt":"a"}`, selection.Models[0].Id)
		request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/fim/completions", strings.NewReader(fim))
		request.Header.Set("Authorization", "Bearer "+signed)
		response := httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if response.Code != http.StatusBadRequest || upstream.request != nil {
			t.Fatalf("a Claude subscription accepted a forwarded operation: HTTP %d: %s", response.Code, response.Body)
		}
		t.Run("compressed token count with deferred tools", func(t *testing.T) {
			body := fmt.Sprintf(
				`{"model":%q,"messages":[{"role":"user","content":"hello"}],"metadata":{"user_id":"native-device"},"context_management":{},"diagnostics":{},"prompt_cache_options":{},"tools":[{"type":"tool_search_tool_regex_20251119"},{"name":"Read","defer_loading":true,"input_schema":{"type":"object"}}]}`,
				selection.Models[0].Id,
			)
			var compressed bytes.Buffer
			writer := gzip.NewWriter(&compressed)
			if _, err := io.WriteString(writer, body); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			upstream.response = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"input_tokens":12}`)),
			}
			request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/messages/count_tokens", &compressed)
			request.Header.Set("Authorization", "Bearer "+signed)
			request.Header.Set("Content-Encoding", "gzip")
			request.Header.Set("Anthropic-Beta", "claude-code-20250219")
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			if response.Code != http.StatusOK || response.Body.String() != `{"input_tokens":12}` {
				t.Fatalf("native token count did not reach the private gateway: HTTP %d: %s", response.Code, response.Body)
			}
			forwarded, err := io.ReadAll(upstream.request.Body)
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(forwarded, &payload); err != nil {
				t.Fatal(err)
			}
			if len(payload) != 3 || !bytes.Contains(payload["tools"], []byte(`"defer_loading":true`)) {
				t.Fatalf("token count lost inline tools or kept unsupported fields: %s", forwarded)
			}
			decoded := upstream.request.ContentLength == int64(len(forwarded)) &&
				upstream.request.Header.Get("Content-Encoding") == ""
			if !decoded {
				t.Fatal("the decoded body did not match the forwarded encoding and length")
			}
			const betas = "claude-code-20250219,oauth-2025-04-20,token-counting-2024-11-01"
			if got := upstream.request.Header.Get("Anthropic-Beta"); got != betas {
				t.Fatalf("token-count betas = %q, want %q", got, betas)
			}
		})
		t.Run("compressed message exceeds decoded limit", func(t *testing.T) {
			var compressed bytes.Buffer
			writer := gzip.NewWriter(&compressed)
			chunk := bytes.Repeat([]byte(" "), 1<<20)
			for range 33 {
				if _, err := writer.Write(chunk); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			upstream.request = nil
			request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/messages", &compressed)
			request.Header.Set("Authorization", "Bearer "+signed)
			request.Header.Set("Content-Encoding", "gzip")
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			if response.Code != http.StatusRequestEntityTooLarge || upstream.request != nil {
				t.Fatalf("oversized compressed message was not rejected before routing: HTTP %d", response.Code)
			}
		})
		t.Run("rate limit keeps safe retry metadata", func(t *testing.T) {
			upstream.response = &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": {"8"}, "X-Diagnostic": {"private-credential"}},
				Body:       io.NopCloser(strings.NewReader("private-credential")),
			}
			request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/messages", strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+signed)
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			var failure inferenceError
			if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
				t.Fatal(err)
			}
			rateLimited := response.Code == http.StatusTooManyRequests && failure.Type == "error" &&
				failure.Error.Type == "rate_limit_error"
			if !rateLimited {
				t.Fatalf("unexpected Claude rate limit response: HTTP %d: %s", response.Code, response.Body)
			}
			leakedDiagnostics := response.Header().Get("X-Diagnostic") != "" ||
				strings.Contains(response.Body.String(), "private-credential")
			if response.Header().Get("Retry-After") != "8" || leakedDiagnostics {
				t.Fatal("rate limit response lost its retry delay or exposed provider diagnostics")
			}
		})
		tenant.Spec.AllowClaudeSubscription = false
		if err := service.kube.client.Update(t.Context(), tenant); err != nil {
			t.Fatal(err)
		}
		if _, err := service.resolveDelegation(t.Context(), queries.grant, selection); err == nil {
			t.Fatal("disabling tenant subscriptions did not revoke an existing Claude grant")
		}
		catalog, err = service.delegationCatalog(t.Context(), testUserID, testOrganizationID, testWorkspaceID, false)
		if err != nil || len(catalog.Models) != 0 {
			t.Fatalf("disabled Claude subscription remained in catalog: %v, %v", catalog, err)
		}
		queries.externalAgent = nil
		tenant.Spec.AllowClaudeSubscription = true
		if err := service.kube.client.Update(t.Context(), tenant); err != nil {
			t.Fatal(err)
		}
		if _, err := service.resolveDelegation(t.Context(), queries.grant, selection); err == nil {
			t.Fatal("an unregistered OAuth client used a Claude subscription")
		}
		provider.Spec.Kind = agentzv1alpha1.InferenceProviderKindOpenAI
		provider.Spec.OpenAI = &agentzv1alpha1.OpenAIProviderConfig{}
		if err := service.kube.client.Update(t.Context(), provider); err != nil {
			t.Fatal(err)
		}
	})

	route := &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Name: "d-grant-1-model-0", Namespace: namespace},
	}
	if err := service.kube.client.Delete(t.Context(), route); err != nil {
		t.Fatal(err)
	}
	upstream.request = nil
	request.Body = io.NopCloser(strings.NewReader(body))
	response = httptest.NewRecorder()
	service.handleDelegatedRequest(response, request)
	if response.Code != http.StatusServiceUnavailable || upstream.request != nil {
		t.Fatal("inference was forwarded before the private route was ready")
	}

	t.Run("Bedrock owner route drops the API version", func(t *testing.T) {
		provider.Spec.Kind = agentzv1alpha1.InferenceProviderKindBedrock
		provider.Spec.OpenAI = nil
		provider.Spec.Bedrock = &agentzv1alpha1.BedrockProviderConfig{Region: "us-east-1"}
		if err := service.kube.client.Update(t.Context(), provider); err != nil {
			t.Fatal(err)
		}
		if err := ciliumv2.AddToScheme(service.kube.client.Scheme()); err != nil {
			t.Fatal(err)
		}
		resources, err := service.resolveDelegation(t.Context(), queries.grant, selection)
		if err != nil {
			t.Fatal(err)
		}
		row := gatewaydb.GatewayListDelegationGrantsRow{
			DelegationGrant: queries.grant,
			AppName:         "app",
		}
		err = service.projectDelegation(t.Context(), row, selection, resources, map[projectedKey]ctrlclient.Object{})
		if err != nil {
			t.Fatal(err)
		}
		route := &gwv1.HTTPRoute{}
		key := ctrlclient.ObjectKey{Namespace: namespace, Name: "d-grant-1-model-0"}
		if err := service.kube.client.Get(t.Context(), key, route); err != nil {
			t.Fatal(err)
		}
		rewrites := map[string]string{}
		for _, rule := range route.Spec.Rules {
			rewrites[*rule.Matches[0].Path.Value] = *rule.Filters[0].URLRewrite.Path.ReplacePrefixMatch
		}
		want := map[string]string{
			"/delegations/grant-1/models/0":       "/v1",
			"/delegations/grant-1/models/0/model": "/model",
		}
		if !maps.Equal(rewrites, want) {
			t.Fatalf("owner rewrites = %v, want %v", rewrites, want)
		}
	})

	t.Run("unchanged projections skip writes and stale objects are deleted", func(t *testing.T) {
		service.cfg.GatewayServiceAccountName, service.cfg.GatewayServiceAccountNamespace = "gateway", "agentz"
		resources, err := service.resolveDelegation(t.Context(), queries.grant, selection)
		if err != nil {
			t.Fatal(err)
		}
		row := gatewaydb.GatewayListDelegationGrantsRow{
			DelegationGrant: queries.grant,
			AppName:         "app",
		}
		stale := &agw.AgentgatewayBackend{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "private",
				Name:      "d-grant-1-model-0",
				Labels:    map[string]string{authorization.DelegationLabel: queries.grant.ID},
			},
		}
		if err := service.kube.client.Create(t.Context(), stale); err != nil {
			t.Fatal(err)
		}
		live := service.kube.client
		defer func() { service.kube.client = live }()
		writes := 0
		service.kube.client = interceptor.NewClient(live.(ctrlclient.WithWatch), interceptor.Funcs{
			Patch: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, patch ctrlclient.Patch, opts ...ctrlclient.PatchOption) error {
				writes++
				return c.Patch(ctx, obj, patch, opts...)
			},
		})
		project := func() {
			projected, err := service.listProjected(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = service.projectDelegation(t.Context(), row, selection, resources, projected[row.DelegationGrant.ID])
			if err != nil {
				t.Fatal(err)
			}
		}
		project()
		err = service.kube.client.Get(t.Context(), ctrlclient.ObjectKeyFromObject(stale), stale)
		if !apierrors.IsNotFound(err) {
			t.Fatalf("stale delegation object survived: %v", err)
		}
		writes = 0
		project()
		if writes != 0 {
			t.Fatalf("unchanged projection wrote %d objects", writes)
		}
		ingress := &ciliumv2.CiliumNetworkPolicy{}
		key := ctrlclient.ObjectKey{Namespace: namespace, Name: "d-grant-1"}
		if err := service.kube.client.Get(t.Context(), key, ingress); err != nil {
			t.Fatal(err)
		}
		peers, err := json.Marshal(ingress.Spec.Ingress[0].FromEndpoints)
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal([]ciliumapi.EndpointSelector{ciliumapi.NewESFromLabels(
			ciliumlabels.NewLabel("io.cilium.k8s.policy.serviceaccount", "gateway", ciliumlabels.LabelSourceK8s),
			ciliumlabels.NewLabel("io.kubernetes.pod.namespace", "agentz", ciliumlabels.LabelSourceK8s),
		)})
		if err != nil {
			t.Fatal(err)
		}
		if string(peers) != string(want) {
			t.Fatalf("owner inference admits %s, want only the gateway %s", peers, want)
		}
		key = ctrlclient.ObjectKey{Namespace: namespace, Name: "d-grant-1-mcp"}
		err = service.kube.client.Get(t.Context(), key, &ciliumv2.CiliumNetworkPolicy{})
		if !apierrors.IsNotFound(err) {
			t.Fatalf("model-only grant installed an MCP policy: %v", err)
		}
		ingress.Generation += 2
		ingress.Spec.Ingress = nil
		if err := service.kube.client.Update(t.Context(), ingress); err != nil {
			t.Fatal(err)
		}
		project()
		err = service.kube.client.Get(t.Context(), ctrlclient.ObjectKeyFromObject(ingress), ingress)
		if err != nil || len(ingress.Spec.Ingress) != 1 {
			t.Fatalf("did not repair policy drift: %v", err)
		}
		if err := service.kube.client.Delete(t.Context(), provider); err != nil {
			t.Fatal(err)
		}

		projected, err := service.listProjected(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		err = service.reconcileGrant(t.Context(), projectedGrant{row: row, access: resources.access}, projected[row.DelegationGrant.ID])
		if err != nil {
			t.Fatal(err)
		}
		projected, err = service.listProjected(t.Context())
		if err != nil || len(projected[row.DelegationGrant.ID]) != 0 {
			t.Fatalf("deleted provider left projected objects: %v, %v", projected, err)
		}
	})
}

func TestDelegationCORSMethodsHeadersAndMissingOrigins(t *testing.T) {
	queries := &delegationQueries{}
	service := sandboxTestService(t, queries)
	service.delegation.requests = make(chan struct{}, 64)
	called := false
	handler := service.delegationCORS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusUnauthorized)
	}))
	cases := []delegationCORSCase{
		{name: "native request", path: "/api/mcp", want: http.StatusUnauthorized},
		{
			name:    "empty origin",
			path:    "/api/mcp",
			origins: []string{""},
			want:    http.StatusForbidden,
		},
		{
			name:    "prefix spoof",
			path:    "/api/inference/v1/models",
			origins: []string{"https://app.example.evil"},
			method:  "GET",
			want:    http.StatusForbidden,
		},
		{
			name:    "multiple origins",
			path:    "/api/mcp",
			origins: []string{"https://app.example", "https://other.example"},
			want:    http.StatusForbidden,
		},
		{
			name:    "readable auth error",
			path:    "/api/mcp",
			origins: []string{"https://app.example"},
			want:    http.StatusUnauthorized,
		},
		{
			name:    "MCP GET",
			path:    "/api/mcp",
			origins: []string{"https://app.example"},
			method:  "GET",
			want:    http.StatusNoContent,
		},
		{
			name:    "MCP headers",
			path:    "/api/mcp",
			origins: []string{"https://app.example"},
			method:  "POST",
			headers: "mcp-session-id,mcp-protocol-version,last-event-id",
			want:    http.StatusNoContent,
		},
		{
			name:    "SDK headers",
			path:    "/api/inference/v1/responses",
			origins: []string{"https://app.example"},
			method:  "POST",
			headers: "authorization,content-type,x-stainless-lang",
			want:    http.StatusNoContent,
		},
		{
			name:    "models POST",
			path:    "/api/inference/v1/models",
			origins: []string{"https://app.example"},
			method:  "POST",
			want:    http.StatusForbidden,
		},
		{
			name:    "Gemini SDK model path",
			path:    "/api/inference/v1/v1beta/models/workspace/provider/model:streamGenerateContent",
			origins: []string{"https://app.example"},
			method:  "POST",
			headers: "x-goog-api-key",
			want:    http.StatusNoContent,
		},
		{
			name:    "unknown route",
			path:    "/api/inference/v1/unknown",
			origins: []string{"https://app.example"},
			method:  "POST",
			want:    http.StatusForbidden,
		},
		{
			name:    "invalid header",
			path:    "/api/mcp",
			origins: []string{"https://app.example"},
			method:  "POST",
			headers: "x bad",
			want:    http.StatusForbidden,
		},
		{
			name:    "empty header entry",
			path:    "/api/mcp",
			origins: []string{"https://app.example"},
			method:  "POST",
			headers: "authorization,",
			want:    http.StatusForbidden,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			called = false
			method := http.MethodGet
			if test.method != "" {
				method = http.MethodOptions
			}
			request := httptest.NewRequest(method, test.path, nil)
			if test.origins != nil {
				request.Header["Origin"] = test.origins
			}
			request.Header.Set("Access-Control-Request-Method", test.method)
			request.Header.Set("Access-Control-Request-Headers", test.headers)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.want {
				t.Fatalf("status %d, want %d", response.Code, test.want)
			}
			if called != (test.want == http.StatusUnauthorized) {
				t.Fatalf("resource handler called = %v", called)
			}
			if response.Header().Get("Access-Control-Allow-Credentials") != "" {
				t.Fatal("delegated access admitted browser credentials")
			}
			origin := ""
			if len(test.origins) == 1 && test.origins[0] == "https://app.example" {
				origin = test.origins[0]
			}
			if got := response.Header().Get("Access-Control-Allow-Origin"); got != origin {
				t.Fatalf("allowed origin = %q, want %q", got, origin)
			}
			if !strings.Contains(response.Header().Get("Vary"), "Origin") {
				t.Fatal("dynamic response did not vary on Origin")
			}
			if response.Code == http.StatusNoContent {
				allowed := response.Header().Get("Access-Control-Allow-Headers")
				if !strings.Contains(allowed, "Authorization") || strings.Contains(allowed, "*") {
					t.Fatalf("authorization must be explicitly allowed: %s", allowed)
				}
			}
		})
	}
	queries.err = pgx.ErrTxClosed
	request := httptest.NewRequest(http.MethodGet, "/api/mcp", nil)
	request.Header.Set("Origin", "https://app.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	unexpectedResponse := response.Code != http.StatusServiceUnavailable ||
		response.Header().Get("Access-Control-Allow-Origin") != ""
	if unexpectedResponse {
		t.Fatal("unavailable origin registry did not fail closed")
	}
}

func TestDelegationMCPExpressionsFitNativeLimits(t *testing.T) {
	selected := gatewayapi.DelegationMCP{
		Id:        "mcp-selected",
		Prompts:   []string{"explain"},
		Resources: []string{"test://resource"},
	}
	for index := range 2000 {
		selected.Tools = append(selected.Tools, fmt.Sprintf("tool-%04d-%s", index, strings.Repeat("x", 40)))
	}
	expressions, err := delegationMCPExpressions(selected)
	if err != nil {
		t.Fatal(err)
	}
	if len(expressions) < 3 || len(expressions) > 256 {
		t.Fatalf("native expression count: %d", len(expressions))
	}
	var tools []string
	for _, expression := range expressions {
		if len(expression) > 16384 {
			t.Fatalf("native expression length: %d", len(expression))
		}
		if !strings.HasPrefix(string(expression), "has(mcp.tool)") {
			continue
		}
		_, list, ok := strings.Cut(string(expression), " in ")
		if !ok {
			t.Fatalf("missing allowlist: %s", expression)
		}
		var values []string
		if err := json.Unmarshal([]byte(list), &values); err != nil {
			t.Fatal(err)
		}
		tools = append(tools, values...)
	}
	if !slices.Equal(tools, selected.Tools) {
		t.Fatal("splitting lost, widened, or reordered capabilities")
	}
	selected.Resources = []string{strings.Repeat("x", 2501)}
	if _, err := delegationMCPExpressions(selected); err == nil {
		t.Fatal("unprojectable capability admitted")
	}
}

func TestDelegatedMCPTransportBoundary(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://agentz.example"
	queries := &delegationQueries{
		grant: gatewaydb.DelegationGrant{
			ID:        "grant-1",
			ClientID:  "client-1",
			UserID:    testUserID,
			Scopes:    []string{"mcp:use"},
			Resources: []string{issuer + "/api/mcp"},
			Selection: []byte(`{"models":[],"mcp":[]}`),
		},
	}
	queries.workspace = gatewaydb.Workspace{
		ID:             testWorkspaceID,
		OrganizationID: testOrganizationID,
		State:          gatewaydb.WorkspaceStateReady,
	}
	queries.permissions = []gatewaydb.GatewayResolvePermissionsRow{{Active: true, Superadmin: true}}
	queries.grant.OrganizationID = pgtype.Text{String: testOrganizationID, Valid: true}
	service := sandboxTestService(t, queries)
	namespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, testWorkspaceID)
	connection := &agentzv1alpha1.MCPConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "selected", Namespace: namespace, UID: "mcp-original"},
		Spec: agentzv1alpha1.MCPConnectionSpec{
			Endpoint: agentzv1alpha1.MCPConnectionEndpoint{URL: "https://mcp.example/mcp"},
		},
	}
	objects := []ctrlclient.Object{
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name:   namespace,
				Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: namespace},
			},
		},
		connection,
	}
	for _, object := range objects {
		if err := service.kube.client.Create(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}
	queries.grant.Selection, err = json.Marshal(gatewayapi.DelegationCatalog{
		Models: []gatewayapi.DelegationModel{},
		Mcp: []gatewayapi.DelegationMCP{{
			Id:          delegationMCPID(testWorkspaceID, connection.UID),
			WorkspaceId: testWorkspaceID,
			Scope:       gatewayapi.ResourceScopeWorkspace,
			Connection:  connection.Name,
			Tools:       []string{"echo"},
			Prompts:     []string{},
			Resources:   []string{},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	service.cfg.ExternalJWTIssuer = issuer
	service.delegation.bodies = semaphore.NewWeighted(128 << 20)
	service.externalJWTKeyfunc = func(context.Context) jwt.Keyfunc {
		return func(*jwt.Token) (any, error) { return &key.PublicKey, nil }
	}
	claims := authorization.DelegationClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   testUserID,
			Audience:  jwt.ClaimStrings{issuer + "/api/mcp"},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
		ClientID: "client-1",
		GrantID:  "grant-1",
		Scope:    "mcp:use",
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	token.Header["typ"] = "at+jwt"
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(strings.Repeat("x", (4<<20)+1)))
	request.ContentLength = -1
	request.Header.Set("Authorization", "Bearer "+signed)
	response := httptest.NewRecorder()
	service.handleDelegatedRequest(response, request)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized chunked body status %d", response.Code)
	}
	bodies := []string{
		`{"jsonrpc":"2.0","id":1,"method":"resources/subscribe","METHOD":"ping"}`,
		`{"jsonrpc":"2.0","id":1,"method":"resources/subscribe","method":"ping"}`,
		`{"jsonrpc":"2.0","id":1,"method":"resources/subscribe","\u006dethod":"ping"}`,
	}
	for _, body := range bodies {
		request := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+signed)
		response := httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if strings.Contains(body, `"METHOD"`) {
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"code":-32601`) {
				t.Fatalf("restricted method passed: %d %s", response.Code, response.Body.String())
			}
			continue
		}
		if response.Code != http.StatusBadRequest {
			t.Fatalf("duplicate method passed: %d %s", response.Code, response.Body.String())
		}
	}
	t.Run("session lookup failure is retryable", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		request.Header.Set("Authorization", "Bearer "+signed)
		request.Header.Set("Mcp-Session-Id", "session")
		response := httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if response.Code != http.StatusNotFound {
			t.Fatalf("unknown session returned %d", response.Code)
		}
		queries.sessionErr = io.ErrUnexpectedEOF
		defer func() { queries.sessionErr = nil }()
		request.Body = io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		response = httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("session database outage returned %d", response.Code)
		}
	})
	registrations := []func(*runtime.Scheme) error{gwv1.Install, agw.Install}
	for _, add := range registrations {
		if err := add(service.kube.client.Scheme()); err != nil {
			t.Fatal(err)
		}
	}
	service.cfg.DelegationNamespace = "private"
	service.delegation.target = &url.URL{Scheme: "http", Host: "private.example"}
	hash := sha256.Sum256(queries.grant.Selection)
	metadata := metav1.ObjectMeta{
		Name:        "d-grant-1-mcp",
		Namespace:   "private",
		Generation:  1,
		Annotations: map[string]string{"agentz.accuknox.com/selection": fmt.Sprintf("%x", hash)},
	}
	conditions := []metav1.Condition{
		{Type: "Accepted", Status: metav1.ConditionTrue, ObservedGeneration: 1},
		{Type: "ResolvedRefs", Status: metav1.ConditionTrue, ObservedGeneration: 1},
		{Type: "Attached", Status: metav1.ConditionTrue, ObservedGeneration: 1},
	}
	projections := []ctrlclient.Object{
		&agw.AgentgatewayPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:       mcp.GatewayName + "-delegation-tracing",
				Namespace:  namespace,
				Generation: 1,
			},
			Status: gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{{
					AncestorRef:    gwv1.ParentReference{Name: gwv1.ObjectName(mcp.GatewayName)},
					ControllerName: "agentgateway.dev/agentgateway",
					Conditions:     conditions,
				}},
			},
		},
		&gwv1.HTTPRoute{
			ObjectMeta: metadata,
			Status: gwv1.HTTPRouteStatus{
				RouteStatus: gwv1.RouteStatus{
					Parents: []gwv1.RouteParentStatus{{
						ParentRef:      gwv1.ParentReference{Name: "proxy"},
						ControllerName: "agentgateway.dev/agentgateway",
						Conditions:     conditions,
					}},
				},
			},
		},
		&agw.AgentgatewayBackend{
			ObjectMeta: metadata,
			Status:     agw.AgentgatewayBackendStatus{Conditions: conditions},
		},
		&gwv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "d-grant-1-mcp-0",
				Namespace:   namespace,
				Generation:  1,
				Annotations: metadata.Annotations,
			},
			Status: gwv1.HTTPRouteStatus{
				RouteStatus: gwv1.RouteStatus{
					Parents: []gwv1.RouteParentStatus{{
						ParentRef:      gwv1.ParentReference{Name: gwv1.ObjectName(mcp.GatewayName)},
						ControllerName: "agentgateway.dev/agentgateway",
						Conditions:     conditions,
					}},
				},
			},
		},
		&agw.AgentgatewayBackend{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "d-grant-1-mcp-0",
				Namespace:   namespace,
				Generation:  1,
				Annotations: metadata.Annotations,
			},
			Status: agw.AgentgatewayBackendStatus{Conditions: conditions},
		},
		&agw.AgentgatewayPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "d-grant-1-mcp-0-auth",
				Namespace:   namespace,
				Generation:  1,
				Annotations: metadata.Annotations,
			},
			Status: gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{{
					AncestorRef:    gwv1.ParentReference{Name: gwv1.ObjectName(mcp.GatewayName)},
					ControllerName: "agentgateway.dev/agentgateway",
					Conditions:     conditions,
				}},
			},
		},
		&agw.AgentgatewayPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "d-grant-1-mcp-0-telemetry",
				Namespace:   namespace,
				Generation:  1,
				Annotations: metadata.Annotations,
			},
			Status: gwv1.PolicyStatus{
				Ancestors: []gwv1.PolicyAncestorStatus{{
					AncestorRef:    gwv1.ParentReference{Name: gwv1.ObjectName(mcp.GatewayName)},
					ControllerName: "agentgateway.dev/agentgateway",
					Conditions:     conditions,
				}},
			},
		},
	}
	for _, object := range projections {
		if err := service.kube.client.Create(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}
	statuses := []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusFound}
	for _, status := range statuses {
		t.Run(fmt.Sprintf("upstream status %d keeps credentials private", status), func(t *testing.T) {
			upstream := &delegationUpstream{
				response: &http.Response{
					StatusCode: status,
					Body:       io.NopCloser(strings.NewReader("private-credential")),
					Header: http.Header{
						"X-Diagnostic": {"private-credential"},
						"Location":     {"https://other.example"},
					},
					Trailer: http.Header{"X-Diagnostic": {"private-credential"}},
				},
			}
			service.delegation.transport = upstream
			body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
			request := httptest.NewRequest(http.MethodPost, "/api/mcp?api_key=private-credential", body)
			request.Header.Set("Authorization", "Bearer "+signed)
			request.Header.Set("X-AgentZ-Authorization", "Bearer "+signed)
			request.Header.Set("Cookie", "private-credential")
			request.Header.Set("X-Api-Key", "private-credential")
			request.Header.Set("X-AgentZ-User-ID", "spoofed")
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			want := status
			if status == http.StatusFound {
				want = http.StatusBadGateway
			}
			if response.Code != want || upstream.request == nil {
				t.Fatalf("upstream status %d returned %d", status, response.Code)
			}
			result := response.Result()
			wire := fmt.Sprint(result.Header, result.Trailer, response.Body.String())
			if strings.Contains(wire, "private-credential") || result.Header.Get("Location") != "" {
				t.Fatal("upstream diagnostics or redirect escaped to the app")
			}
			if upstream.request.URL.RawQuery != "" {
				t.Fatal("app query parameters reached the native gateway")
			}
			headers := []string{
				"Authorization",
				"X-AgentZ-Authorization",
				"Cookie",
				"X-Api-Key",
				"X-AgentZ-User-ID",
			}
			for _, header := range headers {
				if upstream.request.Header.Get(header) != "" {
					t.Fatalf("app %s reached the native gateway", header)
				}
			}
		})
	}
	t.Run("deleted session cannot be revived by upstream headers", func(t *testing.T) {
		steps := []delegationMCPSessionStep{
			{
				http.MethodPost,
				`{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
				"",
				http.StatusOK,
				http.StatusOK,
			},
			{http.MethodDelete, "", "session", http.StatusAccepted, http.StatusAccepted},
			{
				http.MethodPost,
				`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
				"",
				http.StatusOK,
				http.StatusOK,
			},
			{
				http.MethodPost,
				`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
				"session",
				http.StatusOK,
				http.StatusNotFound,
			},
		}
		for _, step := range steps {
			service.delegation.transport = &delegationUpstream{
				response: &http.Response{
					StatusCode: step.upstreamStatus,
					Body:       io.NopCloser(strings.NewReader(`{}`)),
					Header:     http.Header{"Mcp-Session-Id": {"session"}},
				},
			}
			request := httptest.NewRequest(step.method, "/api/mcp", strings.NewReader(step.body))
			request.Header.Set("Authorization", "Bearer "+signed)
			request.Header.Set("Mcp-Session-Id", step.session)
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			if response.Code != step.want {
				t.Fatalf("%s with session %q: status %d, want %d", step.method, step.session, response.Code, step.want)
			}
		}
	})
}

func TestDelegatedInferenceDoesNotForwardPrompt(t *testing.T) {
	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "provider",
			Namespace:  "owner",
			UID:        "provider-1",
			Generation: 3,
		},
	}
	auth := delegatedExtAuth("chosen", provider, "inference")
	if auth.ForwardBody != nil || auth.FailureMode != agw.FailClosed {
		t.Fatalf("unexpected delegation policy: %+v", auth)
	}
	want := map[string]string{
		"agentz.namespace":  "owner",
		"agentz.uid":        "provider-1",
		"agentz.generation": "3",
		"agentz.target":     "chosen",
	}
	meta := auth.GRPC.ContextExtensions
	for key, value := range want {
		if meta[key] != value {
			t.Fatalf("missing owner binding: %v", meta)
		}
	}
}

func TestDelegatedPromptLength(t *testing.T) {
	const size = 2 << 20
	for _, n := range []int{size - 1, size, size + 1} {
		body := http.MaxBytesReader(nil, io.NopCloser(strings.NewReader(strings.Repeat("x", n))), size)
		prompt, err := readDelegatedBody(body, size, size, false)
		switch {
		case n < size && !errors.Is(err, io.ErrUnexpectedEOF):
			t.Fatalf("short prompt: %v", err)
		case n == size && (err != nil || len(prompt) != n):
			t.Fatalf("complete prompt: %d bytes, %v", len(prompt), err)
		case n > size:
			if _, ok := errors.AsType[*http.MaxBytesError](err); !ok {
				t.Fatalf("oversized prompt: %v", err)
			}
		}
	}
}

func TestDelegationBodyContention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 32 << 20
		s := Service{delegation: delegationProxy{bodies: semaphore.NewWeighted(limit)}}
		if !s.delegation.reserveBody(t.Context(), limit) {
			t.Fatal("first read rejected")
		}
		acquired := make(chan bool, 1)
		go func() { acquired <- s.delegation.reserveBody(t.Context(), limit) }()
		synctest.Wait()
		if len(acquired) != 0 {
			t.Fatal("overlapping read did not wait for capacity")
		}
		s.delegation.bodies.Release(limit)
		if !<-acquired {
			t.Fatal("overlapping read rejected before capacity returned")
		}
		if s.delegation.reserveBody(t.Context(), 1) {
			t.Fatal("admitted a read above the memory limit")
		}
		s.delegation.bodies.Release(limit)
	})
}
