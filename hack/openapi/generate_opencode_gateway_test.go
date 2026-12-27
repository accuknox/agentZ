package main

import (
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

func TestGatewayOpenCodeRelease(t *testing.T) {
	spec, err := openapi3.NewLoader().LoadFromFile("../../openapi/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	schemas := spec.Components.Schemas
	if got := schemas["OpencodeWorkspace.ID"].Value.Pattern; got != "^wrk" {
		t.Errorf("Workspace.ID pattern = %q, want ^wrk", got)
	}
	config := schemas["OpencodeConfig.InfoEncoded"].Value.Properties
	experimental := config["experimental"].Value.Properties
	if field := experimental["recommended_api"]; field == nil || !field.Value.Type.Is("boolean") {
		t.Error("experimental.recommended_api must be boolean")
	}
	shell := spec.Paths.Value("/api/opencode/{agentName}/api/shell").Post
	if shell.Responses.Status(503) != nil {
		t.Error("shell.create declares 503, absent from v2.4.3")
	}
}

func TestGatewayOperationInventory(t *testing.T) {
	spec, err := readYAML("../../openapi/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkCoverage(spec); err != nil {
		t.Fatal(err)
	}
}
