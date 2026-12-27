package runtime

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/native"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

type upgradeStream struct{ pb.Interactive_ConnectClient }

func (upgradeStream) Send(*pb.InteractiveInput) error { return nil }
func (upgradeStream) Recv() (*pb.InteractiveOutput, error) {
	return &pb.InteractiveOutput{
		Result: &pb.InteractiveResult{Status: http.StatusSwitchingProtocols},
	}, nil
}

func TestInteractiveUpgradeStatusLine(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	open := &pb.InteractiveOpen{Upgrade: &pb.WebSocketHandshake{}}
	resp, err := OpenExchange(req, open, func(context.Context, ...grpc.CallOption) (pb.Interactive_ConnectClient, error) {
		return upgradeStream{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	resp.Body = nil // ReverseProxy writes the handshake before relaying the duplex stream.
	var wire strings.Builder
	if err := resp.Write(&wire); err != nil {
		t.Fatal(err)
	}
	if line, _, _ := strings.Cut(wire.String(), "\r\n"); line != "HTTP/1.1 101 Switching Protocols" {
		t.Fatalf("upgrade status line = %q", line)
	}
}

func TestInteractiveNativeRestrictions(t *testing.T) {
	blocked := 0
	for _, route := range native.Routes {
		if route.Restriction() == "" {
			continue
		}
		blocked++
		open := &pb.InteractiveOpen{
			Service: &pb.InteractiveOpen_Native{Native: &pb.NativeCall{Operation: route.ID}},
		}
		req, err := InteractiveRequest(t.Context(), open, nil, true)
		if req != nil || status.Code(err) != codes.PermissionDenied {
			t.Errorf("expected blocked %s, got %v", route.ID, err)
		}
	}
	if blocked != 19 {
		t.Fatalf("expected 16 native credential operations, two pairing operations and a diagnostic, got %d", blocked)
	}
	for _, raw := range []string{`{"data":[{"value":"private"}]}`, `{"other":"private"}`, `{"data":null}`, `{"data":[],"other":"private"}`} {
		resp := &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Set-Cookie": {"private"}},
			Body:       io.NopCloser(strings.NewReader(raw)),
		}
		err := emptyCredentialList(resp)
		if strings.Contains(raw, `"data":[]`) {
			body, _ := io.ReadAll(resp.Body)
			if err != nil || string(body) != `{"data":[]}` || resp.Header.Get("Set-Cookie") != "" {
				t.Fatal("unexpected list response")
			}
			continue
		}
		if status.Code(err) != codes.PermissionDenied || strings.Contains(err.Error(), "private") {
			t.Fatal("unsafe list response")
		}
	}
}

func TestInteractiveNativeReadHeaders(t *testing.T) {
	in := httptest.NewRequest(http.MethodGet, "/api/fs/read/report.txt", nil)
	in.Header.Set("Range", "bytes=6-")
	in.Header.Set("If-None-Match", `W/"old"`)
	in.Header.Set("Authorization", "private")
	match, _ := native.Resolve(in.Method, in.URL.Path)
	open := &pb.InteractiveOpen{Service: &pb.InteractiveOpen_Native{Native: match.Call(in)}}
	req, err := InteractiveRequest(t.Context(), open, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if req.Header.Get("Range") != "bytes=6-" || req.Header.Get("If-None-Match") != `W/"old"` || req.Header.Get("Authorization") != "" {
		t.Fatal("unexpected native read headers")
	}
	result := &pb.InteractiveResult{
		Status:                200,
		Length:                -1,
		Etag:                  `"v1"`,
		AcceptsRanges:         true,
		ContentSecurityPolicy: "sandbox",
		Nosniff:               true,
	}
	if len(ResultHeaders(result, "agent.list")) != 0 {
		t.Fatal("native file headers affected an unrelated operation")
	}
}

func TestInteractiveArguments(t *testing.T) {
	open := &pb.InteractiveOpen{
		Agent: &pb.AgentRef{Scope: &pb.ConfigurationScope{ActorId: "user"}},
	}
	b := &pb.BrowserCall{
		Action:     pb.BrowserCall_UPLOAD,
		ViewerHash: make([]byte, 32),
		Session:    "s",
		TabId:      "tab",
		Name:       "file&session=other",
		Locator:    "#file",
	}
	open.Service = &pb.InteractiveOpen_Browser{Browser: b}
	req, err := InteractiveRequest(t.Context(), open, http.NoBody, true)
	if err != nil || !interactiveBulk(open) || req.Method != "PUT" || req.URL.Host != "" || req.URL.Query().Get("session") != "s" || req.URL.Query().Get("name") != b.Name || !strings.HasPrefix(req.Header.Get("X-Browser-Viewer"), "user:") {
		t.Fatal("upload scope changed", err)
	}
	b.MultipartBoundary = "bad\r\n"
	if _, err := InteractiveRequest(t.Context(), open, http.NoBody, true); status.Code(err) != codes.InvalidArgument {
		t.Fatal("invalid multipart boundary")
	}
	b.MultipartBoundary = ""
	open.Upgrade = &pb.WebSocketHandshake{}
	if _, err := InteractiveRequest(t.Context(), open, http.NoBody, true); status.Code(err) != codes.InvalidArgument {
		t.Fatal("upload upgraded")
	}
	open.Upgrade = nil
	open.Service = &pb.InteractiveOpen_Native{
		Native: &pb.NativeCall{
			Operation:  "rpc.call",
			Parameters: map[string]string{"rpcID": "opencode.goal", "method": "get"},
			HasBody:    true,
		},
	}
	if _, err := InteractiveRequest(t.Context(), open, io.NopCloser(strings.NewReader(`{"input":{"sessionID":"a","sessionID":"b"}}`)), true); status.Code(err) != codes.InvalidArgument {
		t.Fatal("ambiguous session")
	}
}
