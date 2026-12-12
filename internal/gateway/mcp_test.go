package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	baoapi "github.com/openbao/openbao/api/v2"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// baoStore is an in-memory OpenBao KV v2 mount.
type baoStore struct {
	mu      sync.Mutex
	secrets map[string]json.RawMessage
}

// baoWrite is the body of an OpenBao KV v2 write.
type baoWrite struct {
	Data json.RawMessage `json:"data"`
}

// RoundTrip serves the KV v2 reads, writes, and deletes the tests use.
func (b *baoStore) RoundTrip(r *http.Request) (*http.Response, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	status, body := http.StatusOK, []byte(`{}`)
	data, isData := strings.CutPrefix(r.URL.Path, "/v1/secrets/data/")
	metadata, isMetadata := strings.CutPrefix(r.URL.Path, "/v1/secrets/metadata/")
	switch {
	case isData && (r.Method == http.MethodPut || r.Method == http.MethodPost):
		var write baoWrite
		if err := json.NewDecoder(r.Body).Decode(&write); err != nil {
			return nil, err
		}
		b.secrets[data] = write.Data
		body = []byte(`{"data":{"version":1}}`)
	case isData:
		secret, found := b.secrets[data]
		if !found {
			status, body = http.StatusNotFound, []byte(`{"errors":[]}`)
			break
		}
		body, _ = json.Marshal(map[string]any{
			"data": map[string]any{"data": secret, "metadata": map[string]any{}},
		})
	case isMetadata && r.Method == http.MethodDelete:
		delete(b.secrets, metadata)
		status, body = http.StatusNoContent, nil
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
	}, nil
}

// TestRetriedMCPConnectionCreateKeepsCredentials re-sends a create whose
// response was lost: the existing connection keeps working credentials.
func TestRetriedMCPConnectionCreateKeepsCredentials(t *testing.T) {
	t.Parallel()
	permissions := []gatewaydb.GatewayResolvePermissionsRow{{
		Active: true,
		Resource: gatewaydb.NullPermissionResource{
			PermissionResource: gatewaydb.PermissionResourceMcpConnection,
			Valid:              true,
		},
		Action: gatewaydb.NullPermissionAction{
			PermissionAction: gatewaydb.PermissionActionCreate,
			Valid:            true,
		},
	}}
	svc := sandboxTestService(t, &sandboxQueries{permissions: permissions})
	store := &baoStore{secrets: map[string]json.RawMessage{}}
	bao, err := baoapi.NewClient(&baoapi.Config{
		Address:    "http://bao.invalid",
		HttpClient: &http.Client{Transport: store},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.baoKV = bao.KVv2("secrets")

	create := func(token string) int {
		body, err := json.Marshal(gatewayapi.CreateMCPConnectionRequest{
			Name:     "tracker",
			Endpoint: gatewayapi.MCPConnectionEndpoint{Url: "https://mcp.example.com/mcp"},
			Auth:     gatewayapi.MCPConnectionAuth{Bearer: &gatewayapi.MCPConnectionBearerAuth{}},
			Credentials: gatewayapi.MCPConnectionCredentials{
				Bearer: &gatewayapi.MCPConnectionBearerCredentials{Token: token},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/mcp-connection", bytes.NewReader(body))
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			scope, _ := authorization.OperationCreateMCPConnection.BearerScope()
			ctx := context.WithValue(r.Context(), gatewayapi.GatewayBearerScopes, []string{scope}) //nolint:staticcheck
			svc.CreateMCPConnection(w, r.WithContext(ctx), gatewayapi.CreateMCPConnectionParams{})
		})
		sandboxTestAuth(handler).ServeHTTP(response, request)
		return response.Code
	}

	if code := create("first"); code != http.StatusCreated {
		t.Fatalf("create returned %d", code)
	}
	if code := create("second"); code != http.StatusConflict {
		t.Fatalf("retried create returned %d, want 409", code)
	}
	conn := &agentzv1alpha1.MCPConnection{}
	err = svc.kube.client.Get(t.Context(), ctrlclient.ObjectKey{Namespace: testOrgNamespace, Name: "tracker"}, conn)
	if err != nil {
		t.Fatal(err)
	}
	stored := store.secrets[conn.Spec.Auth.Bearer.SecretRef.Path]
	if len(store.secrets) != 1 || !strings.Contains(string(stored), "first") {
		t.Fatalf("connection credentials = %s, store holds %d secrets", stored, len(store.secrets))
	}
}
