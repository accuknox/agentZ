package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
