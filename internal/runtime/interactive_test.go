package runtime

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/native"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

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
	lists := []string{
		`{"data":[{"value":"private"}]}`,
		`{"other":"private"}`,
		`{"data":null}`,
		`{"data":[],"other":"private"}`,
	}
	for _, raw := range lists {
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
	ranged := req.Header.Get("Range") == "bytes=6-" && req.Header.Get("If-None-Match") == `W/"old"`
	if !ranged || req.Header.Get("Authorization") != "" {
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
	if err != nil {
		t.Fatal(err)
	}
	query := req.URL.Query()
	scoped := query.Get("session") == "s" && query.Get("name") == b.Name && strings.HasPrefix(req.Header.Get("X-Browser-Viewer"), "user:")
	if !scoped || !interactiveBulk(open) || req.Method != http.MethodPut || req.URL.Host != "" {
		t.Fatal("upload scope changed")
	}
	b.MultipartBoundary = "bad\r\n"
	_, err = InteractiveRequest(t.Context(), open, http.NoBody, true)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatal("invalid multipart boundary")
	}
	b.MultipartBoundary = ""
	open.Upgrade = &pb.WebSocketHandshake{}
	_, err = InteractiveRequest(t.Context(), open, http.NoBody, true)
	if status.Code(err) != codes.InvalidArgument {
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
	ambiguous := io.NopCloser(strings.NewReader(`{"input":{"sessionID":"a","sessionID":"b"}}`))
	_, err = InteractiveRequest(t.Context(), open, ambiguous, true)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatal("ambiguous session")
	}
}
