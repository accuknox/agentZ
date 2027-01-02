package gateway

import (
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

type inheritanceCase struct {
	access       resourceAccess
	kind, action string
	request      proto.Message
	want         bool
}

func TestMayInherit(t *testing.T) {
	placed := resourceAccess{installationID: "cluster", workspaceID: "ws"}
	tests := map[string]inheritanceCase{
		"agent":              {placed, "Agent", "create", &pb.AgentWrite{}, true},
		"agent settings":     {placed, "Agent", "edit", &pb.AgentWrite{}, true},
		"agent tool":         {placed, "Agent", "edit", &pb.AgentWrite{Tool: &pb.AgentToolChange{}}, false},
		"sandbox":            {placed, "Sandbox", "edit", &pb.SandboxWrite{}, true},
		"sandbox hosts":      {placed, "Sandbox", "edit", &pb.SandboxWrite{AddHosts: []string{"example.com"}}, false},
		"sandbox deletion":   {placed, "Sandbox", "delete", nil, false},
		"guardrail policy":   {placed, "GuardrailPolicy", "create", &pb.GuardrailWrite{}, true},
		"guardrail provider": {placed, "GuardrailConnection", "create", &pb.GuardrailWrite{}, false},
		"inference pool":     {placed, "InferencePool", "create", &pb.InferenceWrite{}, true},
		"inference provider": {placed, "InferenceProvider", "create", &pb.InferenceWrite{}, false},
		"organization":       {resourceAccess{installationID: "cluster"}, "Sandbox", "create", &pb.SandboxWrite{}, false},
		"Hosted":             {resourceAccess{workspaceID: "ws"}, "Sandbox", "create", &pb.SandboxWrite{}, false},
	}
	for name, tt := range tests {
		if got := tt.access.mayInherit(tt.kind, tt.action, tt.request); got != tt.want {
			t.Errorf("%s = %v, want %v", name, got, tt.want)
		}
	}
}
