package gateway

import (
	"encoding/json"
	"net/http"
	"testing"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// TestGetWorkflowRunDefinition reads the workflow a run froze, not the saved one.
func TestGetWorkflowRunDefinition(t *testing.T) {
	t.Parallel()
	g := newStepsGateway(t, helperUser)
	code, body := g.do(t, http.MethodGet, "definition", "")
	if code != http.StatusOK {
		t.Fatalf("status = %d: %s", code, body)
	}
	var definition gatewayapi.Workflow
	if err := json.Unmarshal([]byte(body), &definition); err != nil {
		t.Fatal(err)
	}
	if len(definition.Nodes) != 2 || definition.Nodes[0].Name != "collect" || definition.Nodes[1].Name != "report" {
		t.Fatalf("nodes = %+v, want the frozen collect, report", definition.Nodes)
	}
}
