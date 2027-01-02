package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

func TestCodingWorkspaceRejectsCustomerPlacement(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "/api/workspace", strings.NewReader(`{
   "type": "coding",
   "name": "Development",
   "admin_member_ids": [],
   "selected_organization_resources": {
     "guardrail_connections": [], "guardrail_policies": [], "skills": [],
     "sandboxes": [], "mcp_connections": [], "inference_providers": []
   },
   "installation_id": "aa8d77a1-a4dd-4bf8-a205-abc47884d153"
 }`))
	req.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	sandboxTestRouter(new(Service)).ServeHTTP(out, req)
	if out.Code != http.StatusBadRequest || !strings.Contains(out.Body.String(), "Coding") {
		t.Fatalf("got %d %s", out.Code, out.Body)
	}
}

type placementOverrideCase struct{ path, body string }

func TestWorkspaceRejectsPlacementOverrides(t *testing.T) {
	t.Parallel()
	const id = "aa8d77a1-a4dd-4bf8-a205-abc47884d153"
	tests := []placementOverrideCase{
		{"/api/workspace?installation_id=" + id, `{"type":"general","name":"Test"}`},
		{"/api/workspace/test/retry?installation_id=" + id, ""},
		{"/api/workspace/test/retry", `{"installation_id":"` + id + `"}`},
	}
	for _, tc := range tests {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		sandboxTestRouter(new(Service)).ServeHTTP(out, req)
		if out.Code != http.StatusBadRequest {
			t.Errorf("%s got %d %s", tc.path, out.Code, out.Body)
		}
	}
}

func TestWorkspaceCreationRetry(t *testing.T) {
	claims := gatewayClaims{OrganizationID: "org", UserID: "one"}
	key := uuid.New()
	req := gatewayapi.CreateWorkspaceRequest{Name: "dev"}
	id, digest, err := workspaceCreation(claims, &key, req)
	if err != nil || !digest.Valid {
		t.Fatalf("creation: %v", err)
	}
	retry, again, err := workspaceCreation(claims, &key, req)
	if err != nil || retry != id || again != digest {
		t.Fatal("retry lost its workspace")
	}
	req.Name = "other"
	retry, changed, err := workspaceCreation(claims, &key, req)
	if err != nil || retry != id || changed == digest {
		t.Fatal("reused key did not detect a changed request")
	}
	claims.UserID = "two"
	other, _, err := workspaceCreation(claims, &key, req)
	if err != nil || other == id {
		t.Fatal("creation was not scoped to the actor")
	}
}
