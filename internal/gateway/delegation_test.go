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
	"time"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/semaphore"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/authorization"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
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

// GatewayGetExternalAgentGuardrails reports no optional agent policies for delegation fixtures.
func (q *delegationQueries) GatewayGetExternalAgentGuardrails(context.Context, gatewaydb.GatewayGetExternalAgentGuardrailsParams) ([]agentzv1alpha1.ResourceReference, error) {
	return nil, pgx.ErrNoRows
}

// GatewayGetExternalAgent returns the configured external agent fixture.
func (q *delegationQueries) GatewayGetExternalAgent(context.Context, string) (gatewaydb.ExternalAgent, error) {
	if q.externalAgent == nil {
		return gatewaydb.ExternalAgent{}, pgx.ErrNoRows
	}
	return *q.externalAgent, nil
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
	grant := gatewaydb.DelegationGrant{ClientID: "native-client", UserID: testUserID}
	selection := gatewayapi.DelegationCatalog{}
	if _, err := service.resolveDelegation(t.Context(), grant, selection); err != nil {
		t.Fatalf("authorized empty grant: %v", err)
	}
	queries.permissions[0].Resource.PermissionResource = gatewaydb.PermissionResourceMcpConnection
	if _, err := service.resolveDelegation(t.Context(), grant, selection); err != nil {
		t.Fatalf("MCP-only delegation permission: %v", err)
	}
	grant.OrganizationID = pgtype.Text{String: testOrganizationID, Valid: true}
	foreign := gatewayapi.DelegationCatalog{
		Models: []gatewayapi.DelegationModel{{WorkspaceId: "another-workspace"}},
	}
	_, err := service.resolveDelegation(t.Context(), grant, foreign)
	if err == nil || !strings.Contains(err.Error(), "model belongs to another workspace") {
		t.Fatalf("cross-workspace model: %v", err)
	}
	foreign = gatewayapi.DelegationCatalog{
		Mcp: []gatewayapi.DelegationMCP{{WorkspaceId: "another-workspace"}},
	}
	_, err = service.resolveDelegation(t.Context(), grant, foreign)
	if err == nil || !strings.Contains(err.Error(), "MCP connection belongs to another workspace") {
		t.Fatalf("cross-workspace MCP: %v", err)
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
func (q *delegationQueries) GatewayGetDelegationGrant(_ context.Context, arg gatewaydb.GatewayGetDelegationGrantParams) (gatewaydb.DelegationGrant, error) {
	invalidGrant := q.revoked ||
		arg.ID != q.grant.ID ||
		arg.ClientID != q.grant.ClientID ||
		arg.UserID != q.grant.UserID
	if invalidGrant {
		return gatewaydb.DelegationGrant{}, pgx.ErrNoRows
	}
	if arg.Origin != "" && arg.Origin != "https://app.example" {
		return gatewaydb.DelegationGrant{}, pgx.ErrNoRows
	}
	return q.grant, q.err
}

// GatewayCheckDelegationOrigin accepts the registered fixture origins.
func (q *delegationQueries) GatewayCheckDelegationOrigin(_ context.Context, origin string) (bool, error) {
	return origin == "https://app.example" || origin == "https://other.example", q.err
}

// GatewayCheckDelegationSession returns the configured session lookup error.
func (q *delegationQueries) GatewayCheckDelegationSession(context.Context, gatewaydb.GatewayCheckDelegationSessionParams) (bool, error) {
	return false, q.sessionErr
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
	response *http.Response
	request  *http.Request
}

// RoundTrip records the delegated upstream request.
func (u *delegationUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	u.request = r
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
	name, query      string
	upgrade, revoked bool
	want             int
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
	service.delegationBodies = semaphore.NewWeighted(128 << 20)
	service.delegationRequests = make(chan struct{}, 64)
	service.externalJWTKeyfunc = func(*jwt.Token) (any, error) { return &key.PublicKey, nil }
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
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Error.Message == "" {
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
	service.delegationRequests = make(chan struct{}, 64)
	service.externalJWTKeyfunc = func(*jwt.Token) (any, error) { return &signingKey.PublicKey, nil }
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
			name:    "OAuth ignores unrelated provider headers",
			headers: http.Header{"Authorization": {"Bearer " + signed}, "X-Api-Key": {"provider-placeholder"}},
			want:    http.StatusOK,
		},
		{name: "query parameter", path: "?key=" + key, want: http.StatusUnauthorized},
		{
			name:    "query parameter beside a header",
			path:    "?api_key=" + key,
			headers: http.Header{"X-Api-Key": {key}},
			want:    http.StatusUnauthorized,
		},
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
			name:    "one key in every carrier",
			headers: http.Header{"Authorization": {"Bearer " + key}, "X-Api-Key": {key}, "X-Goog-Api-Key": {key}},
			want:    http.StatusOK,
		},
		{
			name:    "key headers disagree",
			headers: http.Header{"X-Api-Key": {key}, "X-Goog-Api-Key": {"azk_other"}},
			want:    http.StatusUnauthorized,
		},
		{
			name:    "bearer disagrees with a key header",
			headers: http.Header{"Authorization": {"Bearer azk_other"}, "X-Api-Key": {key}},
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
			name:    "revoked key on the next request",
			headers: http.Header{"X-Api-Key": {key}},
			mutate:  func() { clear(queries.apiKeys) },
			want:    http.StatusUnauthorized,
		},
		{
			name:    "rotated key on the next request",
			headers: http.Header{"X-Api-Key": {key}},
			mutate: func() {
				queries.apiKeys = map[string]gatewaydb.GatewayGetDelegationAPIKeyGrantRow{delegationAPIKeyHash("azk_rotated"): keyGrant}
			},
			want: http.StatusUnauthorized,
		},
		{
			name:    "rotated key keeps its grant",
			headers: http.Header{"Authorization": {"Bearer azk_rotated"}},
			mutate: func() {
				queries.apiKeys = map[string]gatewaydb.GatewayGetDelegationAPIKeyGrantRow{delegationAPIKeyHash("azk_rotated"): keyGrant}
			},
			want: http.StatusOK,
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
			queries.apiKeys = map[string]gatewaydb.GatewayGetDelegationAPIKeyGrantRow{delegationAPIKeyHash(key): keyGrant}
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

func TestDelegationRechecksResourceIdentityAndPermissions(t *testing.T) {
	ctx := context.Background()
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
		if err := service.k8sClient.Create(ctx, object); err != nil {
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
	if err := service.k8sClient.Create(ctx, connection); err != nil {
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
	if err := service.k8sClient.Update(ctx, connection); err != nil {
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
	if err := service.k8sClient.Delete(ctx, provider); err != nil {
		t.Fatal(err)
	}
	provider.ResourceVersion = ""
	provider.UID = "provider-replacement"
	if err := service.k8sClient.Create(ctx, provider); err != nil {
		t.Fatal(err)
	}
	if _, err := service.resolveDelegation(ctx, queries.grant, catalog); err == nil {
		t.Fatal("replacement provider inherited old consent")
	}
}

func TestDelegationReadinessRequiresCurrentAcceptedProjection(t *testing.T) {
	ctx := context.Background()
	service := sandboxTestService(t, &delegationQueries{})
	registrations := []func(*runtime.Scheme) error{gwv1.Install, agw.Install}
	for _, add := range registrations {
		if err := add(service.k8sClient.Scheme()); err != nil {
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
					ParentRef:      gwv1.ParentReference{Name: "delegations"},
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
		if err := service.k8sClient.Create(ctx, object); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.delegationReady(ctx, grant, "private", "delegations", route.Name); err == nil {
		t.Fatal("stale backend status was accepted")
	}
	backend.Status.Conditions[0].ObservedGeneration = 2
	if err := service.k8sClient.Update(ctx, backend); err != nil {
		t.Fatal(err)
	}
	if err := service.delegationReady(ctx, grant, "private", "delegations", route.Name); err != nil {
		t.Fatal(err)
	}
	grant.Selection = []byte(`{"models":[{}],"mcp":[]}`)
	if err := service.delegationReady(ctx, grant, "private", "delegations", route.Name); err == nil {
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
		if err := add(service.k8sClient.Scheme()); err != nil {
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
		if err := service.k8sClient.Create(t.Context(), object); err != nil {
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
	service.delegationTarget = &url.URL{Scheme: "http", Host: "private.example:8080"}
	service.delegationBodies = semaphore.NewWeighted(128 << 20)
	service.externalJWTKeyfunc = func(*jwt.Token) (any, error) { return &key.PublicKey, nil }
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
	namespaces := []string{namespace, "private"}
	for _, ns := range namespaces {
		gateway := inference.GatewayName
		if ns == "private" {
			gateway = "delegations"
		}
		metadata := metav1.ObjectMeta{
			Name:       "d-grant-1-model-0",
			Namespace:  ns,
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
		objects := []ctrlclient.Object{
			&gwv1.HTTPRoute{
				ObjectMeta: metadata,
				Status: gwv1.HTTPRouteStatus{
					RouteStatus: gwv1.RouteStatus{
						Parents: []gwv1.RouteParentStatus{{
							ParentRef:      gwv1.ParentReference{Name: gwv1.ObjectName(gateway)},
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
		}
		if ns != "private" {
			objects = append(objects, &agw.AgentgatewayPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Name:       gateway + "-delegation-tracing",
					Namespace:  ns,
					Generation: 1,
				},
				Status: gwv1.PolicyStatus{
					Ancestors: []gwv1.PolicyAncestorStatus{{
						AncestorRef:    gwv1.ParentReference{Name: gwv1.ObjectName(gateway)},
						ControllerName: "agentgateway.dev/agentgateway",
						Conditions:     conditions,
					}},
				},
			})
			objects = append(objects, &agw.AgentgatewayPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Name:        metadata.Name + "-telemetry",
					Namespace:   ns,
					Generation:  1,
					Annotations: metadata.Annotations,
				},
				Status: gwv1.PolicyStatus{
					Ancestors: []gwv1.PolicyAncestorStatus{{
						AncestorRef:    gwv1.ParentReference{Name: gwv1.ObjectName(gateway)},
						ControllerName: "agentgateway.dev/agentgateway",
						Conditions:     conditions,
					}},
				},
			})
		}
		for _, object := range objects {
			if err := service.k8sClient.Create(t.Context(), object); err != nil {
				t.Fatal(err)
			}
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
	service.delegationTransport = upstream
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"Hello!"}]}`, selection.Models[0].Id)
	request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/chat/completions", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+signed)
	response := httptest.NewRecorder()
	response.Header().Set("Access-Control-Allow-Origin", "https://app.example")
	service.handleDelegatedRequest(response, request)
	if response.Code != http.StatusOK || upstream.request == nil {
		t.Fatalf("inference returned %d: %s", response.Code, response.Body.String())
	}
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
	unexpectedTarget := upstream.request.URL.Host != "private.example:8080" ||
		upstream.request.URL.Path != "/delegations/grant-1/models/0/chat/completions"
	if unexpectedTarget {
		t.Fatalf("inference bypassed the configured private gateway: %s", upstream.request.URL)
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
	if failure.Error.Code != "request_rejected" || !strings.Contains(failure.Error.Message, "Review your input") {
		t.Fatalf("missing actionable rejection feedback: %+v", failure.Error)
	}
	if strings.Contains(response.Body.String(), "private-credential") || response.Header().Get("X-Agentz-Guardrail-Outcome") != "" {
		t.Fatal("provider metadata became trusted rejection feedback")
	}

	rejection := gatewayapi.GuardrailRejection{Error: gatewayapi.GuardrailError{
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
	}}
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
	if response.Code != http.StatusUnprocessableEntity || preserved.Error.Code != gatewayapi.ContentPolicyViolation || preserved.Error.Guardrail.CheckId != "check" {
		t.Fatalf("gateway-owned policy context was lost: HTTP %d: %s", response.Code, response.Body.String())
	}
	if response.Header().Get("X-Agentgateway-Guardrail-Error") != "" {
		t.Fatal("private runtime marker leaked")
	}

	t.Run("API key reuses the delegated route", func(t *testing.T) {
		const key = "azk_private-route"
		queries.apiKeys = map[string]gatewaydb.GatewayGetDelegationAPIKeyGrantRow{
			delegationAPIKeyHash(key): {
				ID:       "grant-1",
				ClientID: "client-1",
				UserID:   testUserID,
				Scopes:   []string{"inference:use"},
			},
		}
		upstream.request = nil
		upstream.response = &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"choices":[]}`)),
		}
		request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/chat/completions", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+key)
		request.Header.Set("X-Goog-Api-Key", "provider-placeholder")
		response := httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if response.Code != http.StatusOK || upstream.request == nil {
			t.Fatalf("key inference returned %d: %s", response.Code, response.Body.String())
		}
		if upstream.request.URL.Path != "/delegations/grant-1/models/0/chat/completions" {
			t.Fatalf("key inference used another route: %s", upstream.request.URL.Path)
		}
		for _, header := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
			if upstream.request.Header.Get(header) != "" {
				t.Fatalf("%s reached the delegated gateway", header)
			}
		}
		// Continue's OpenAI adapter sends its key as both a bearer and x-api-key.
		upstream.request = nil
		upstream.response.Body = io.NopCloser(strings.NewReader(`{"choices":[]}`))
		request = httptest.NewRequest(http.MethodPost, "/api/inference/v1/chat/completions", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+key)
		request.Header.Set("X-Api-Key", key)
		request.Header.Set("X-Goog-Api-Key", key)
		response = httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if response.Code != http.StatusOK || upstream.request == nil {
			t.Fatalf("key in every carrier returned %d: %s", response.Code, response.Body.String())
		}
		for _, header := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
			if upstream.request.Header.Get(header) != "" {
				t.Fatalf("%s reached the delegated gateway", header)
			}
		}
		request = httptest.NewRequest(http.MethodGet, "/api/inference/v1/models", nil)
		request.Header.Set("X-Api-Key", key)
		response = httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		var models openAIModels
		err := json.Unmarshal(response.Body.Bytes(), &models)
		if err != nil || len(models.Data) != 1 || models.Data[0].ID != selection.Models[0].Id {
			t.Fatalf("key models listed %d: %s", response.Code, response.Body.String())
		}
	})

	t.Run("models and catalog advertise provider operations", func(t *testing.T) {
		want := map[string]string{
			"/api/inference/v1/models":  `{"object":"list","data":[{"id":"` + selection.Models[0].Id + `","object":"model","created":-62135596800,"owned_by":"selected","supported_endpoints":["/chat/completions","/responses","/messages","/messages/count_tokens","/embeddings","/rerank","/decisions","/systemone","/realtime","/fim/completions","/completions","/responses/compact","/images/generations","/images/edits","/images/variations","/ocr","/audio/transcriptions","/audio/translations","/audio/speech"],"streaming_only":false,"preferred_endpoints":["/chat/completions","/responses","/messages"]}]}`,
			"/api/inference/v1/catalog": `"api_compatibility":[{"api":"ChatCompletions","support":"native","warning":""},{"api":"Responses","support":"native","warning":""},{"api":"Messages","support":"translated","warning":"Conversion may omit provider-specific reasoning, media or tool fields. Use the native API for full fidelity."}]`,
		}
		for path, body := range want {
			request := httptest.NewRequest(http.MethodGet, path, nil)
			request.Header.Set("Authorization", "Bearer "+signed)
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			if !strings.Contains(response.Body.String(), body) {
				t.Fatalf("%s returned %d: %s", path, response.Code, response.Body.String())
			}
		}
	})

	t.Run("models prefer the model endpoints its provider allows", func(t *testing.T) {
		defer func() {
			provider.Spec.Models[0].Endpoints = nil
			if err := service.k8sClient.Update(t.Context(), provider); err != nil {
				t.Fatal(err)
			}
		}()
		preferred := map[string]string{
			"/images/generations /responses": `,"streaming_only":false,"preferred_endpoints":["/responses","/images/generations"]}`,
			"/audio/speech":                  `,"streaming_only":false,"preferred_endpoints":["/audio/speech"]}`,
			"/rerank":                        `,"streaming_only":false,"preferred_endpoints":["/rerank"]}`,
			"/images/edits /audio/transcriptions /embeddings": `,"streaming_only":false,"preferred_endpoints":["/embeddings","/images/edits","/audio/transcriptions"]}`,
		}
		for endpoints, want := range preferred {
			provider.Spec.Models[0].Endpoints = nil
			for endpoint := range strings.FieldsSeq(endpoints) {
				provider.Spec.Models[0].Endpoints = append(provider.Spec.Models[0].Endpoints, agentzv1alpha1.InferenceModelEndpoint(endpoint))
			}
			if err := service.k8sClient.Update(t.Context(), provider); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodGet, "/api/inference/v1/models", nil)
			request.Header.Set("Authorization", "Bearer "+signed)
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), want) {
				t.Fatalf("models for %q returned %d: %s", endpoints, response.Code, response.Body.String())
			}
		}
	})

	t.Run("typed and forwarded operations reach the owner unchanged", func(t *testing.T) {
		operations := map[string]string{
			"/embeddings":         `"input":["a","b"],"encoding_format":"float"`,
			"/rerank":             `"query":"q","documents":["a",{"text":"b"}],"top_n":1`,
			"/decisions":          `"input":"evidence","questions":[{"type":"predicate","instructions":"true?"}]`,
			"/systemone":          `"state":"evidence","questions":{"q":{"type":"noul","instructions":"true?"}}`,
			"/fim/completions":    `"prompt":"def f(","suffix":"return 1"`,
			"/completions":        `"prompt":"a","suffix":"b"`,
			"/responses/compact":  `"input":"hello"`,
			"/images/generations": `"prompt":"a cat"`,
			"/images/variations":  `"image":"data:image/png;base64,AA=="`,
			"/ocr":                `"document":{"type":"document_url","document_url":"https://example.com/a.pdf"}`,
		}
		for operation, fields := range operations {
			body := fmt.Sprintf(`{"model":%q,%s}`, selection.Models[0].Id, fields)
			upstream.request = nil
			upstream.response = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"usage":{"prompt_tokens":3}}`)),
			}
			request := httptest.NewRequest(http.MethodPost, "/api/inference/v1"+operation, strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+signed)
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)
			if response.Code != http.StatusOK || response.Body.String() != `{"usage":{"prompt_tokens":3}}` {
				t.Fatalf("%s returned %d: %s", operation, response.Code, response.Body)
			}
			if upstream.request.URL.Path != "/delegations/grant-1/models/0"+operation || upstream.request.Header.Get("Authorization") != "" {
				t.Fatalf("%s forwarded to %s with its credential", operation, upstream.request.URL.Path)
			}
			forwarded, err := io.ReadAll(upstream.request.Body)
			if err != nil || string(forwarded) != body {
				t.Fatalf("%s body changed: %s, %v", operation, forwarded, err)
			}
		}

		body := `{"model":"other","prompt":"a"}`
		upstream.request = nil
		request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/fim/completions", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+signed)
		response := httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if response.Code != http.StatusNotFound || upstream.request != nil {
			t.Fatalf("an unselected FIM model was forwarded: HTTP %d", response.Code)
		}

		upstream.response = &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     http.Header{"X-Diagnostic": {"private-credential"}},
			Body:       io.NopCloser(strings.NewReader("private-credential")),
		}
		body = fmt.Sprintf(`{"model":%q,"prompt":"a"}`, selection.Models[0].Id)
		request = httptest.NewRequest(http.MethodPost, "/api/inference/v1/completions", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+signed)
		response = httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "private-credential") {
			t.Fatalf("upstream refusal lost its status or leaked diagnostics: HTTP %d: %s", response.Code, response.Body)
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
		service.delegationRequests = make(chan struct{}, 1)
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
		mediaTypes := map[string]string{
			"/audio/transcriptions": "multipart/form-data",
			"/audio/translations":   "Multipart/Form-Data",
			"/images/edits":         "multipart/form-data",
			"/images/variations":    "MULTIPART/FORM-DATA",
		}
		for operation, mediaType := range mediaTypes {
			contentType, body := upload(selection.Models[0].Id)
			contentType = strings.Replace(contentType, "multipart/form-data", mediaType, 1)
			upstream.request = nil
			upstream.response = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"text":"hello"}`)),
			}
			response := send(operation, contentType, body)
			if response.Code != http.StatusOK || response.Body.String() != `{"text":"hello"}` {
				t.Fatalf("%s returned %d: %s", operation, response.Code, response.Body)
			}
			if upstream.request.URL.Path != "/delegations/grant-1/models/0"+operation || upstream.request.Header.Get("Content-Type") != contentType {
				t.Fatalf("%s forwarded to %s as %s", operation, upstream.request.URL.Path, upstream.request.Header.Get("Content-Type"))
			}
			forwarded, err := io.ReadAll(upstream.request.Body)
			if err != nil || !bytes.Equal(forwarded, body) {
				t.Fatalf("%s upload changed: %q, %v", operation, forwarded, err)
			}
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

	t.Run("speech streams binary audio with its content type", func(t *testing.T) {
		audio := []byte("ID3\x04\x00\xff\xfb\x90\x00binary")
		upstream.response = &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"audio/mpeg"}},
			Body:       io.NopCloser(bytes.NewReader(audio)),
		}
		body := fmt.Sprintf(`{"model":%q,"input":"hello","voice":"alloy"}`, selection.Models[0].Id)
		request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/audio/speech", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+signed)
		response := httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "audio/mpeg" || !bytes.Equal(response.Body.Bytes(), audio) {
			t.Fatalf("speech returned %d as %s: %q", response.Code, response.Header().Get("Content-Type"), response.Body)
		}
	})

	t.Run("FIM streams incrementally", func(t *testing.T) {
		events, writer := io.Pipe()
		upstream.response = &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       events,
		}
		server := httptest.NewServer(http.HandlerFunc(service.handleDelegatedRequest))
		defer server.Close()
		body := fmt.Sprintf(`{"model":%q,"prompt":"def f(","stream":true}`, selection.Models[0].Id)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/inference/v1/fim/completions", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+signed)
		go func() {
			_, _ = io.WriteString(writer, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
		}()
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		reader := bufio.NewReader(response.Body)
		first, err := reader.ReadString('\n')
		if err != nil || !strings.HasPrefix(first, "data: ") {
			t.Fatalf("first event was not delivered before the stream ended: %q, %v", first, err)
		}
		go func() {
			_, _ = io.WriteString(writer, "data: [DONE]\n\n")
			_ = writer.Close()
		}()
		rest, err := io.ReadAll(reader)
		if err != nil || !strings.Contains(string(rest), "data: [DONE]") {
			t.Fatalf("stream did not complete: %q, %v", rest, err)
		}
	})

	t.Run("Realtime upgrades through the private gateway", func(t *testing.T) {
		const key = "azk_realtime"
		queries.apiKeys = map[string]gatewaydb.GatewayGetDelegationAPIKeyGrantRow{
			delegationAPIKeyHash(key): {
				ID:       "grant-1",
				ClientID: "client-1",
				UserID:   testUserID,
				Scopes:   []string{"inference:use"},
			},
		}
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
		target := service.delegationTarget
		defer func() { service.delegationTarget = target }()
		service.delegationTarget, err = url.Parse(private.URL)
		if err != nil {
			t.Fatal(err)
		}
		service.delegationUpgrades = private.Client().Transport
		gateway := httptest.NewServer(http.HandlerFunc(service.handleDelegatedRequest))
		defer gateway.Close()

		model := url.Values{"model": {selection.Models[0].Id}}.Encode()
		conn, err := net.Dial("tcp", gateway.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		handshake := "GET /api/inference/v1/realtime?" + model + " HTTP/1.1\r\nHost: agentz.example\r\n" +
			"Authorization: Bearer " + key + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n" +
			"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
			"Sec-WebSocket-Protocol: realtime, openai-insecure-api-key." + key + ", openai-beta.realtime-v1\r\n" +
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
		if strings.Contains(fmt.Sprint(upgrade.Header), key) {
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
			{
				name:    "two models",
				query:   model + "&" + model,
				upgrade: true,
				want:    http.StatusBadRequest,
			},
			{
				name:    "revoked grant",
				query:   model,
				upgrade: true,
				revoked: true,
				want:    http.StatusForbidden,
			},
		}
		for _, refusal := range refusals {
			t.Run(refusal.name, func(t *testing.T) {
				queries.revoked = refusal.revoked
				defer func() { queries.revoked = false }()
				request := httptest.NewRequest(http.MethodGet, "/api/inference/v1/realtime?"+refusal.query, nil)
				request.Header.Set("Authorization", "Bearer "+key)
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
		const key = "azk_native-path"
		queries.apiKeys = map[string]gatewaydb.GatewayGetDelegationAPIKeyGrantRow{
			delegationAPIKeyHash(key): {
				ID:       "grant-1",
				ClientID: "client-1",
				UserID:   testUserID,
				Scopes:   []string{"inference:use"},
			},
		}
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
			if err := service.k8sClient.Update(t.Context(), provider); err != nil {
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
				name:   "owner's bucket",
				kind:   agentzv1alpha1.InferenceProviderKindBedrock,
				target: "/model/" + id + "/invoke",
				body:   `{"messages":[{"content":[{"image":{"source":{"s3Location":{"uri":"s3://owner"}}}}]}]}`,
				status: http.StatusBadRequest,
			},
			{
				name:   "Gemini route on OpenAI",
				kind:   agentzv1alpha1.InferenceProviderKindOpenAI,
				target: "/v1beta/models/" + id + ":generateContent",
				body:   gemini,
				status: http.StatusBadRequest,
			},
			{
				name:   "Bedrock path on Vertex",
				kind:   agentzv1alpha1.InferenceProviderKindVertexAI,
				target: "/model/" + id + "/converse",
				body:   bedrock,
				status: http.StatusBadRequest,
			},
			{
				name:   "Vertex path on Gemini",
				kind:   agentzv1alpha1.InferenceProviderKindGemini,
				target: "/projects/p/locations/l/publishers/google/models/" + id + ":rawPredict",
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
				request.Header.Set("X-Goog-Api-Key", key)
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

		t.Run("Google providers advertise translated chat formats", func(t *testing.T) {
			want := map[agentzv1alpha1.InferenceProviderKind]string{
				agentzv1alpha1.InferenceProviderKindGemini:   `"supported_endpoints":["/chat/completions","/responses","/messages","/messages/count_tokens","/embeddings","/decisions","/systemone",":generateContent",":streamGenerateContent",":countTokens","/fim/completions"`,
				agentzv1alpha1.InferenceProviderKindVertexAI: `"supported_endpoints":["/chat/completions","/responses","/messages","/messages/count_tokens","/embeddings","/rerank",":generateContent",":streamGenerateContent",":countTokens",":rawPredict",":streamRawPredict","/fim/completions"`,
			}
			for kind, endpoints := range want {
				configure(kind)
				request := httptest.NewRequest(http.MethodGet, "/api/inference/v1/models", nil)
				request.Header.Set("X-Goog-Api-Key", key)
				response := httptest.NewRecorder()
				service.handleDelegatedRequest(response, request)
				if !strings.Contains(response.Body.String(), endpoints) {
					t.Fatalf("%s models returned %d: %s", kind, response.Code, response.Body)
				}
			}
		})

		t.Run("router admits only model paths", func(t *testing.T) {
			configure(agentzv1alpha1.InferenceProviderKindBedrock)
			spec, err := gatewayapi.GetSwagger()
			if err != nil {
				t.Fatal(err)
			}
			service.openAPI = spec
			service.delegationRequests = make(chan struct{}, 1)
			router := service.routes()
			upstream.request = nil
			upstream.response = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("{}")),
			}
			request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/model/"+url.PathEscape(id)+"/invoke", strings.NewReader(bedrock))
			request.Header.Set("Authorization", "Bearer "+key)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK || upstream.request.URL.Path != "/delegations/grant-1/models/0/model/"+id+"/invoke" {
				t.Fatalf("routed model path returned %d: %s", response.Code, response.Body)
			}
			for _, path := range []string{"/api/inference/v1/unknown/thing", "/api/inference/v1/models/:generateContent"} {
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
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			target := server.URL + "/api/inference/v1/model/" + url.PathEscape(id) + "/converse-stream"
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(bedrock))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+key)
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

	t.Run("compatible providers follow declared formats", func(t *testing.T) {
		provider.Spec.Kind = agentzv1alpha1.InferenceProviderKindOpenAICompatible
		provider.Spec.OpenAI = nil
		provider.Spec.OpenAICompatible = &agentzv1alpha1.CompatibleProviderConfig{
			Formats: []agw.ProviderFormatConfig{{Type: agw.ProviderFormatMessages}},
		}
		if err := service.k8sClient.Update(t.Context(), provider); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			provider.Spec.Kind = agentzv1alpha1.InferenceProviderKindOpenAI
			provider.Spec.OpenAI = &agentzv1alpha1.OpenAIProviderConfig{}
			provider.Spec.OpenAICompatible = nil
			if err := service.k8sClient.Update(t.Context(), provider); err != nil {
				t.Fatal(err)
			}
		})
		request := httptest.NewRequest(http.MethodGet, "/api/inference/v1/models", nil)
		request.Header.Set("Authorization", "Bearer "+signed)
		response := httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		const endpoints = `"supported_endpoints":["/chat/completions","/messages","/messages/count_tokens","/fim/completions","/completions","/responses/compact","/images/generations","/images/edits","/images/variations","/ocr","/audio/transcriptions","/audio/translations","/audio/speech"]`
		if !strings.Contains(response.Body.String(), endpoints) {
			t.Fatalf("models returned %d: %s", response.Code, response.Body.String())
		}
		upstream.request = nil
		body := fmt.Sprintf(`{"model":%q,"store":false,"input":"hello"}`, selection.Models[0].Id)
		request = httptest.NewRequest(http.MethodPost, "/api/inference/v1/responses", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+signed)
		response = httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		if response.Code != http.StatusBadRequest || upstream.request != nil {
			t.Fatalf("undeclared Responses returned %d: %s", response.Code, response.Body.String())
		}
		body = fmt.Sprintf(`{"model":%q,"input":"hello"}`, selection.Models[0].Id)
		request = httptest.NewRequest(http.MethodPost, "/api/inference/v1/embeddings", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+signed)
		response = httptest.NewRecorder()
		service.handleDelegatedRequest(response, request)
		listed := strings.Contains(response.Body.String(), "this model supports /chat/completions, /messages, /messages/count_tokens, /fim/completions")
		if response.Code != http.StatusBadRequest || upstream.request != nil || !listed {
			t.Fatalf("undeclared embeddings returned %d: %s", response.Code, response.Body.String())
		}
	})

	t.Run("Claude subscription identities and tenant revocation", func(t *testing.T) {
		provider.Spec.Kind = agentzv1alpha1.InferenceProviderKindClaudeSubscription
		provider.Spec.OpenAI = nil
		if err := service.k8sClient.Update(t.Context(), provider); err != nil {
			t.Fatal(err)
		}
		tenant := &agentzv1alpha1.Tenant{}
		tenantName := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, testOrganizationID)
		err := service.k8sClient.Get(t.Context(), ctrlclient.ObjectKey{Name: tenantName}, tenant)
		if err != nil {
			t.Fatal(err)
		}
		tenant.Spec.AllowClaudeSubscription = true
		if err := service.k8sClient.Update(t.Context(), tenant); err != nil {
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
			ClientID: "client-1", UserID: testUserID, OrganizationID: testOrganizationID, WorkspaceID: testWorkspaceID,
		}
		queries.externalAgent.Kind = gatewaydb.ExternalAgentKindCodex
		if _, err := service.resolveDelegation(t.Context(), queries.grant, selection); err == nil {
			t.Fatal("a Codex agent used a Claude subscription")
		}
		kinds := []gatewaydb.ExternalAgentKind{gatewaydb.ExternalAgentKindClaude, gatewaydb.ExternalAgentKindClaudeDesktop}
		for _, kind := range kinds {
			queries.externalAgent.Kind = kind
			upstream.request = nil
			upstream.response = &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"type":"message"}`))}
			request := httptest.NewRequest(http.MethodPost, "/api/inference/v1/messages", strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+signed)
			request.Header.Set("Anthropic-Beta", "claude-code-20250219,thinking-display-updates-2026-08-18")
			request.Header.Set("X-Claude-Code-Agent-Id", "native-agent")
			response := httptest.NewRecorder()
			service.handleDelegatedRequest(response, request)

			if response.Code != http.StatusOK || upstream.request == nil {
				t.Fatalf("%s could not use a Claude subscription: HTTP %d: %s", kind, response.Code, response.Body.String())
			}
			if upstream.request.URL.RawQuery != "beta=true" || !strings.Contains(upstream.request.Header.Get("Anthropic-Beta"), "oauth-2025-04-20") {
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
			if upstream.request.ContentLength != int64(len(forwarded)) || upstream.request.Header.Get("Content-Encoding") != "" {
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
			if response.Code != http.StatusTooManyRequests || failure.Type != "error" || failure.Error.Type != "rate_limit_error" {
				t.Fatalf("unexpected Claude rate limit response: HTTP %d: %s", response.Code, response.Body)
			}
			leakedDiagnostics := response.Header().Get("X-Diagnostic") != "" || strings.Contains(response.Body.String(), "private-credential")
			if response.Header().Get("Retry-After") != "8" || leakedDiagnostics {
				t.Fatal("rate limit response lost its retry delay or exposed provider diagnostics")
			}
		})
		tenant.Spec.AllowClaudeSubscription = false
		if err := service.k8sClient.Update(t.Context(), tenant); err != nil {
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
		if err := service.k8sClient.Update(t.Context(), tenant); err != nil {
			t.Fatal(err)
		}
		if _, err := service.resolveDelegation(t.Context(), queries.grant, selection); err == nil {
			t.Fatal("an unregistered OAuth client used a Claude subscription")
		}
		provider.Spec.Kind = agentzv1alpha1.InferenceProviderKindOpenAI
		provider.Spec.OpenAI = &agentzv1alpha1.OpenAIProviderConfig{}
		if err := service.k8sClient.Update(t.Context(), provider); err != nil {
			t.Fatal(err)
		}
	})

	route := &gwv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "d-grant-1-model-0",
			Namespace: "private",
		},
	}
	if err := service.k8sClient.Delete(t.Context(), route); err != nil {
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
		if err := service.k8sClient.Update(t.Context(), provider); err != nil {
			t.Fatal(err)
		}
		if err := ciliumv2.AddToScheme(service.k8sClient.Scheme()); err != nil {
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
		err = service.projectDelegation(t.Context(), row, selection, resources)
		if err != nil {
			t.Fatal(err)
		}
		route := &gwv1.HTTPRoute{}
		key := ctrlclient.ObjectKey{Namespace: namespace, Name: "d-grant-1-model-0"}
		if err := service.k8sClient.Get(t.Context(), key, route); err != nil {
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
}

func TestDelegationCORSMethodsHeadersAndMissingOrigins(t *testing.T) {
	queries := &delegationQueries{}
	service := sandboxTestService(t, queries)
	service.delegationRequests = make(chan struct{}, 64)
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
			name:    "opaque origin",
			path:    "/api/mcp",
			origins: []string{"null"},
			method:  "POST",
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
			name:    "MCP DELETE",
			path:    "/api/mcp",
			origins: []string{"https://app.example"},
			method:  "DELETE",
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
		if err := service.k8sClient.Create(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}
	identity := sha256.Sum256([]byte(testWorkspaceID + "/" + string(connection.UID)))
	queries.grant.Selection, err = json.Marshal(gatewayapi.DelegationCatalog{
		Models: []gatewayapi.DelegationModel{},
		Mcp: []gatewayapi.DelegationMCP{{
			Id:          fmt.Sprintf("mcp-%x", identity[:16]),
			WorkspaceId: testWorkspaceID,
			Namespace:   namespace,
			Connection:  connection.Name,
			Uid:         string(connection.UID),
			Tools:       []string{"echo"},
			Prompts:     []string{},
			Resources:   []string{},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	service.cfg.ExternalJWTIssuer = issuer
	service.delegationBodies = semaphore.NewWeighted(128 << 20)
	service.externalJWTKeyfunc = func(*jwt.Token) (any, error) { return &key.PublicKey, nil }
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
		`{"jsonrpc":"2.0","id":1,"method":"tasks/get","METHOD":"ping"}`,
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
		if err := add(service.k8sClient.Scheme()); err != nil {
			t.Fatal(err)
		}
	}
	service.cfg.DelegationNamespace = "private"
	service.delegationTarget = &url.URL{Scheme: "http", Host: "private.example"}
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
						ParentRef:      gwv1.ParentReference{Name: "delegations"},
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
		if err := service.k8sClient.Create(t.Context(), object); err != nil {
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
			service.delegationTransport = upstream
			request := httptest.NewRequest(
				http.MethodPost,
				"/api/mcp?api_key=private-credential",
				strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`),
			)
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
			headers := []string{"Authorization", "X-AgentZ-Authorization", "Cookie", "X-Api-Key", "X-AgentZ-User-ID"}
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
			service.delegationTransport = &delegationUpstream{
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
