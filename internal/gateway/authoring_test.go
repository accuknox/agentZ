package gateway

import (
	"testing"

	pb "github.com/accuknox/agentz/internal/link/linkpb"
)

func TestAuthoringScope(t *testing.T) {
	calls := []*pb.AuthorCall{
		{Operation: pb.Operation(999), AgentName: "helper"},
		{
			Operation:     pb.Operation_GET_DASHBOARD,
			AgentName:     "helper",
			DashboardName: "../share",
		},
		{
			Operation:     pb.Operation_GET_DASHBOARD,
			AgentName:     "helper",
			DashboardName: "orders",
			WorkflowName:  "other",
		},
		{Operation: pb.Operation_CREATE_WORKFLOW, AgentName: "helper/schedule"},
		{
			Operation:    pb.Operation_DELETE_SCHEDULE,
			AgentName:    "helper",
			WorkflowName: "digest",
		},
	}
	for _, call := range calls {
		if _, err := authorRequest(t.Context(), call, nil); err == nil {
			t.Fatalf("unexpected operation allowed: %v", call)
		}
	}
	for _, route := range authorRoutes {
		name := route.method + " " + route.pattern
		if !placedAgentRoutes[name] || agentRouteVerbs[name] == "" {
			t.Errorf("missing access policy for %s", name)
		}
	}
}
