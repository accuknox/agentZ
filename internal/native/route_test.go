package native

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

func TestNativeRegistry(t *testing.T) {
	param := regexp.MustCompile(`\{([^}]+)\}`)
	for _, reviewed := range Routes {
		t.Run(reviewed.ID, func(t *testing.T) {
			route := Lookup(reviewed.ID)
			path := strings.ReplaceAll(param.ReplaceAllString(route.Path, "id"), "*", "folder/file")
			if route.ID == "rpc.call" {
				path = "/api/rpc/opencode.goal/get"
			}
			match, _ := Resolve(route.Method, path)
			resolved := match != nil && match.ID == reviewed.ID && match.Operation == reviewed.Operation
			if !resolved {
				t.Fatalf("missing operation for %s %s", route.Method, path)
			}
			in := httptest.NewRequest(route.Method, path+"?auth_token=private&location[directory]=/outside&extra=private", nil)
			in.Header.Set("Authorization", "Bearer private")
			in.Header.Set("Cookie", "private")
			in.Header.Set("X-Opencode-Directory", "private")
			in.Header.Set("Sec-WebSocket-Protocol", "agentz.bearer.private")
			call := match.Call(in)
			req, err := route.Request(call, true)
			if err != nil || req.URL.Path != path || req.Method != route.Method {
				t.Fatalf("%s: %v", path, err)
			}
			leaked := strings.Contains(call.String(), "private") || strings.Contains(req.URL.RawQuery, "outside")
			if leaked || req.URL.Host != "" || req.URL.User != nil {
				t.Fatal("unscoped client data crossed the boundary")
			}
		})
	}
}

func TestNativeRejectsSubstitution(t *testing.T) {
	calls := []*pb.NativeCall{
		{Operation: "server.connect"},
		{
			Operation: "agent.list",
			Query:     []*pb.QueryArgument{{Name: "auth_token", Value: "caller"}},
		},
		{Operation: "agent.list", Conditions: &pb.ReadConditions{Range: "bytes=0-1"}},
		{
			Operation:  "experimental.media.get",
			Parameters: map[string]string{"hash": "abc"},
			Conditions: &pb.ReadConditions{Range: "bytes=0-1"},
		},
		{
			Operation:       "experimental.blob.get",
			Parameters:      map[string]string{"id": "blob"},
			IfModifiedSince: "Wed, 23 Dec 2026 11:00:00 GMT",
		},
		{
			Operation:  "agent.get",
			Parameters: map[string]string{"agentID": "../credential"},
		},
		{Operation: "session.get", Parameters: map[string]string{"sessionID": "active"}},
		{Operation: "session.get", Parameters: map[string]string{"sessionID": "s%2f.."}},
		{
			Operation:  "session.get",
			Parameters: map[string]string{"sessionID": "session", "extra": "id"},
		},
		{
			Operation:  "experimental.artifacts.view",
			Parameters: map[string]string{"artifactID": "a", "*": "../../credential"},
		},
		{
			Operation:  "rpc.call",
			Parameters: map[string]string{"rpcID": "opencode.goal", "method": "tunnel.open"},
		},
		{
			Operation:  "pty.connect",
			Parameters: map[string]string{"ptyID": "p"},
			Query:      []*pb.QueryArgument{{Name: "ticket", Value: "one"}, {Name: "ticket", Value: "two"}},
		},
	}
	for _, call := range calls {
		if _, err := Lookup(call.Operation).Request(call, true); err == nil {
			t.Errorf("accepted %s", call)
		}
	}
}

type argumentScopeCase struct{ domain, method, input string }

func TestNativeRPCArgumentScope(t *testing.T) {
	tests := []argumentScopeCase{
		{"opencode.goal", "get", `{"input":{"sessionID":"ses_a","sessionID":"ses_b"}}`},
		{"opencode.goal", "get", `{"input":{"sessionId":"wrong-case"}}`},
		{"experimental.browser", "attach", `{"input":{"sessionID":"ses_a","connectionID":"c","version":2}}`},
		{"experimental.browser", "tunnel.ticket", `{"input":{"sessionID":"ses_a","protocol":1}}`},
		{"experimental.browser", "tunnel.open", `{"input":{"sessionID":"ses_a","connectionID":"c","target":{"host":"https://untrusted","port":443}}}`},
		{"experimental.browser", "tunnel.grant", `{"input":{"sessionID":"ses_a","connectionID":"c","target":{"host":"example.test","port":443},"ports":[0]}}`},
		{"experimental.browser", "tunnel.write", `{"input":{"sessionID":"ses_a","connectionID":"c","tunnelID":"t","data":"not-base64"}}`},
		{"other", "get", `{"input":{"sessionID":"ses_a"}}`},
	}
	for _, test := range tests {
		if _, err := RPCSession(test.domain, test.method, []byte(test.input)); err == nil {
			t.Errorf("accepted %s.%s %s", test.domain, test.method, test.input)
		}
	}
}
