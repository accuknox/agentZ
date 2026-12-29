package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/accuknox/agentz/internal/custody"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type credentialQueries struct {
	sandboxQueries
	grants     []gatewaydb.AgentShareCapability
	credential gatewaydb.CredentialOperation
}

// GatewayListAgentRelationships shares another person's Agent with the caller.
func (q *credentialQueries) GatewayListAgentRelationships(context.Context, gatewaydb.GatewayListAgentRelationshipsParams) ([]gatewaydb.GatewayListAgentRelationshipsRow, error) {
	rows := make([]gatewaydb.GatewayListAgentRelationshipsRow, 0, len(q.grants))
	for _, grant := range q.grants {
		rows = append(rows, gatewaydb.GatewayListAgentRelationshipsRow{
			AgentName:   "researcher",
			OwnerUserID: "owner",
			Capability:  gatewaydb.NullAgentShareCapability{AgentShareCapability: grant, Valid: true},
		})
	}
	return rows, nil
}

// GatewayGetAgentForDeletion returns the shared Agent.
func (q *credentialQueries) GatewayGetAgentForDeletion(context.Context, gatewaydb.GatewayGetAgentForDeletionParams) (gatewaydb.Agent, error) {
	return gatewaydb.Agent{AgentName: "researcher", KubernetesUid: "agent-uid"}, nil
}

// GatewayGetCredential returns the only credential.
func (q *credentialQueries) GatewayGetCredential(_ context.Context, id uuid.UUID) (gatewaydb.CredentialOperation, error) {
	if id != q.credential.ID {
		return gatewaydb.CredentialOperation{}, pgx.ErrNoRows
	}
	return q.credential, nil
}

type customerSecretCase struct {
	name         string
	grants       []gatewaydb.AgentShareCapability
	method, path string
	body         map[string]any
	change       func(*gatewaydb.CredentialOperation)
	status       int
	code         string
}

// TestCustomerSecretRoutes checks who may use each route for an Agent on a
// customer cluster, and that none of them takes a plaintext value.
func TestCustomerSecretRoutes(t *testing.T) {
	t.Parallel()
	const marker = "synthetic-marker-c0de"
	installation := uuid.New()
	credential := gatewaydb.CredentialOperation{
		ID:             uuid.New(),
		InstallationID: installation,
		OrganizationID: testOrganizationID,
		WorkspaceID:    pgtype.Text{String: testWorkspaceID, Valid: true},
		Kind:           string(custody.KindAgentSecret),
		AgentUid:       "agent-uid",
		Purpose:        gatewaydb.CredentialPurposeCreate,
		State:          gatewaydb.CredentialStateQueued,
	}
	read := []gatewaydb.AgentShareCapability{gatewaydb.AgentShareCapabilityUseShared, gatewaydb.AgentShareCapabilityReadSharedSecret}
	write := append(slices.Clone(read), gatewaydb.AgentShareCapabilityWriteSharedSecret)
	path := "/api/secret/researcher/credential/" + credential.ID.String()
	plaintext := map[string]any{
		"type":  "static",
		"key":   "API_KEY",
		"value": marker,
		"hosts": []string{"api.example.com"},
	}
	envelope := map[string]any{"envelope": "a.a.a.a.a"}
	create := map[string]any{
		"id":      uuid.NewString(),
		"purpose": "create",
		"key":     "API_KEY",
		"hosts":   []string{"api.example.com"},
	}

	tests := []customerSecretCase{
		{
			name:   "reader sees progress",
			grants: read,
			method: http.MethodGet,
			path:   path,
			status: http.StatusOK,
		},
		{
			name:   "reader cannot prepare",
			grants: read,
			method: http.MethodPost,
			path:   "/api/secret/researcher/credential",
			body:   create,
			status: http.StatusForbidden,
		},
		{
			name:   "reader cannot submit",
			grants: read,
			method: http.MethodPut,
			path:   path,
			body:   envelope,
			status: http.StatusForbidden,
		},
		{
			name:   "reader cannot cancel",
			grants: read,
			method: http.MethodPost,
			path:   path + "/cancel",
			status: http.StatusForbidden,
		},
		{
			name:   "no access",
			method: http.MethodGet,
			path:   path,
			status: http.StatusForbidden,
		},
		{
			name:   "plaintext is refused",
			grants: write,
			method: http.MethodPost,
			path:   "/api/secret/researcher",
			body:   plaintext,
			status: http.StatusConflict,
			code:   "encryption_required",
		},
		{
			name:   "plaintext next to an envelope is refused",
			grants: write,
			method: http.MethodPut,
			path:   path,
			body:   map[string]any{"envelope": "a.a.a.a.a", "value": marker},
			status: http.StatusBadRequest,
		},
		{
			name:   "a new secret replaces nothing",
			grants: write,
			method: http.MethodPost,
			path:   "/api/secret/researcher/credential",
			body: map[string]any{
				"id":                uuid.NewString(),
				"purpose":           "create",
				"key":               "API_KEY",
				"hosts":             []string{"api.example.com"},
				"expected_revision": uuid.NewString(),
			},
			status: http.StatusBadRequest,
			code:   "expected_revision",
		},
		{
			name:   "a new value must name the one it replaces",
			grants: write,
			method: http.MethodPost,
			path:   "/api/secret/researcher/credential",
			body:   map[string]any{"id": uuid.NewString(), "purpose": "replace", "key": "API_KEY"},
			status: http.StatusBadRequest,
			code:   "expected_revision",
		},
		{
			name:   "another agent's credential",
			grants: write,
			method: http.MethodGet,
			path:   path,
			status: http.StatusNotFound,
			change: func(op *gatewaydb.CredentialOperation) { op.AgentUid = "replaced-agent" },
		},
		{
			name:   "another installation's credential",
			grants: write,
			method: http.MethodGet,
			path:   path,
			status: http.StatusNotFound,
			change: func(op *gatewaydb.CredentialOperation) { op.InstallationID = uuid.New() },
		},
		{
			name:   "another kind of credential",
			grants: write,
			method: http.MethodGet,
			path:   path,
			status: http.StatusNotFound,
			change: func(op *gatewaydb.CredentialOperation) { op.Kind = "mcp_connection" },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			queries := &credentialQueries{grants: test.grants, credential: credential}
			queries.workspace = gatewaydb.Workspace{
				ID:             testWorkspaceID,
				OrganizationID: testOrganizationID,
				State:          gatewaydb.WorkspaceStateReady,
				InstallationID: pgtype.UUID{Bytes: installation, Valid: true},
				WorkerUid:      pgtype.Text{String: "workspace-uid", Valid: true},
			}
			actions := []gatewaydb.PermissionAction{
				gatewaydb.PermissionActionReadSharedSecret, gatewaydb.PermissionActionWriteSharedSecret, gatewaydb.PermissionActionUseShared,
			}
			for _, action := range actions {
				queries.permissions = append(queries.permissions, gatewaydb.GatewayResolvePermissionsRow{
					Active:      true,
					WorkspaceID: pgtype.Text{String: testWorkspaceID, Valid: true},
					Resource: gatewaydb.NullPermissionResource{
						PermissionResource: gatewaydb.PermissionResourceAgent,
						Valid:              true,
					},
					Action: gatewaydb.NullPermissionAction{PermissionAction: action, Valid: true},
				})
			}
			if test.change != nil {
				test.change(&queries.credential)
			}
			svc := sandboxTestService(t, queries)
			router := gatewayapi.HandlerWithOptions(svc, gatewayapi.ChiServerOptions{
				Middlewares: []gatewayapi.MiddlewareFunc{sandboxTestAuth, requirePlacedRoute, requireAgentBoundAccess(svc)},
			})
			body, err := json.Marshal(test.body)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequestWithContext(t.Context(), test.method, test.path, bytes.NewReader(body))
			request.Header.Set("X-AgentZ-Workspace-ID", testWorkspaceID)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			matched := strings.Contains(response.Body.String(), test.code)
			if response.Code != test.status || !matched {
				t.Fatalf("status = %d, want %d %s: %s", response.Code, test.status, test.code, response.Body)
			}
			if strings.Contains(response.Body.String(), marker) {
				t.Fatal("the response repeats the plaintext value")
			}
		})
	}
}
