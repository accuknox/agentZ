package filesystem

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type routeRequest struct {
	method, target string
	body           any
}

type gitPathCase struct {
	req  GitRequest
	want string
}

// newTestService roots a service at home and places a secret beside it, linked
// from inside the root as both a file and a directory.
func newTestService(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	outside := filepath.Join(dir, "outside")
	for _, d := range []string{home, outside} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(home, "secret-link")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return (&service{root: root}).routes(), home, outside
}

func serve(t *testing.T, h http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	switch b := body.(type) {
	case nil:
		reader = bytes.NewReader(nil)
	case string:
		reader = bytes.NewReader([]byte(b))
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, reader))
	return rec
}

func assertOutsideUntouched(t *testing.T, outside string) {
	t.Helper()
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "secret.txt" {
		t.Fatalf("outside entries = %v, want only secret.txt", entries)
	}
	data, err := os.ReadFile(filepath.Join(outside, "secret.txt"))
	if err != nil || string(data) != "secret" {
		t.Fatalf("outside secret = %q, %v, want it unchanged", data, err)
	}
}

func TestCheckPath(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"notes.md", "a/b/c.txt", ".hidden", "a/..b", "dir/.config"} {
		if ferr := checkPath(name); ferr != nil {
			t.Errorf("checkPath(%q) = %+v, want valid", name, ferr)
		}
	}
	invalid := []string{
		"", "/etc/passwd", "..", "../home", "a/../../b", "a/..", "./a", "a/.", "a//b", "a/", "a\x00b",
		strings.Repeat("a", 4097),
	}
	for _, name := range invalid {
		if ferr := checkPath(name); ferr == nil || ferr.code != "invalid_path" {
			t.Errorf("checkPath(%q) = %+v, want invalid_path", name, ferr)
		}
	}
}

func TestFileRoutesStayInsideRoot(t *testing.T) {
	t.Parallel()
	h, home, outside := newTestService(t)
	if err := os.WriteFile(filepath.Join(home, "inside.txt"), []byte("inside"), 0o600); err != nil {
		t.Fatal(err)
	}
	requests := []routeRequest{
		{http.MethodGet, "/file?path=../outside/secret.txt", nil},
		{http.MethodGet, "/file?path=secret-link", nil},
		{http.MethodGet, "/raw?path=secret-link", nil},
		{http.MethodGet, "/raw?path=escape/secret.txt", nil},
		{http.MethodGet, "/stat?path=escape/secret.txt", nil},
		{http.MethodPut, "/raw?path=escape/new.txt", "planted"},
		{http.MethodPost, "/file", gatewayapi.CreateAgentFileRequest{Path: "escape/new.txt"}},
		{http.MethodPost, "/directory", gatewayapi.CreateAgentDirectoryRequest{Path: "escape/new"}},
		{http.MethodPut, "/file", gatewayapi.WriteAgentFileRequest{
			Path:            "secret-link",
			Content:         "x",
			ExpectedVersion: "v",
		}},
		{http.MethodPost, "/rename", gatewayapi.RenameAgentEntryRequest{
			Path:   "inside.txt",
			Target: "escape/moved.txt",
		}},
		{http.MethodPost, "/rename", gatewayapi.RenameAgentEntryRequest{
			Path:   "escape/secret.txt",
			Target: "stolen.txt",
		}},
		{http.MethodDelete, "/entry?path=escape/secret.txt", nil},
		{http.MethodDelete, "/entry?path=../outside", nil},
	}
	for _, req := range requests {
		rec := serve(t, h, req.method, req.target, req.body)
		if rec.Code < 400 {
			t.Errorf("%s %s = %d %s, want a refusal", req.method, req.target, rec.Code, rec.Body)
		}
	}
	assertOutsideUntouched(t, outside)
	if _, err := os.Stat(filepath.Join(home, "inside.txt")); err != nil {
		t.Fatalf("inside.txt was moved: %v", err)
	}

	rec := serve(t, h, http.MethodPut, "/raw?path=secret-link", "replaced")
	if rec.Code != http.StatusOK {
		t.Fatalf("write over link = %d %s, want the link replaced in place", rec.Code, rec.Body)
	}
	info, err := os.Lstat(filepath.Join(home, "secret-link"))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("secret-link = %v, %v, want a regular file inside the root", info, err)
	}
	assertOutsideUntouched(t, outside)

	rec = serve(t, h, http.MethodDelete, "/entry?path=escape", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete link = %d %s, want 204", rec.Code, rec.Body)
	}
	if _, err := os.Lstat(filepath.Join(home, "escape")); !os.IsNotExist(err) {
		t.Fatalf("escape link still present: %v", err)
	}
	assertOutsideUntouched(t, outside)
}

func TestWriteFileRequiresCurrentVersion(t *testing.T) {
	t.Parallel()
	h, home, _ := newTestService(t)
	rec := serve(t, h, http.MethodPut, "/raw?path=notes/todo.md", "first")
	if rec.Code != http.StatusOK {
		t.Fatalf("write raw = %d %s", rec.Code, rec.Body)
	}
	var meta gatewayapi.AgentFileMetadata
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}

	stale := gatewayapi.WriteAgentFileRequest{
		Path:            "notes/todo.md",
		Content:         "lost",
		ExpectedVersion: "stale",
	}
	rec = serve(t, h, http.MethodPut, "/file", stale)
	var conflict gatewayapi.AgentFileConflict
	err := json.Unmarshal(rec.Body.Bytes(), &conflict)
	if err != nil || rec.Code != http.StatusConflict || conflict.Current.Version != meta.Version {
		t.Fatalf("stale write = %d %s, want 409 with the current version", rec.Code, rec.Body)
	}

	current := gatewayapi.WriteAgentFileRequest{
		Path:            "notes/todo.md",
		Content:         "second",
		ExpectedVersion: meta.Version,
	}
	if rec = serve(t, h, http.MethodPut, "/file", current); rec.Code != http.StatusOK {
		t.Fatalf("current write = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec = serve(t, h, http.MethodPut, "/file", current); rec.Code != http.StatusConflict {
		t.Fatalf("replayed write = %d %s, want 409 once the version moved", rec.Code, rec.Body)
	}

	data, err := os.ReadFile(filepath.Join(home, "notes", "todo.md"))
	if err != nil || string(data) != "second" {
		t.Fatalf("content = %q, %v, want second", data, err)
	}
	entries, err := os.ReadDir(filepath.Join(home, "notes"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("notes entries = %v, %v, want no leftover temporary files", entries, err)
	}
}

func TestGitStaysInsideManagedProjects(t *testing.T) {
	t.Parallel()
	h, home, outside := newTestService(t)
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	s := &service{root: root}
	if err := os.Mkdir(filepath.Join(home, "Projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "Projects", "linked")); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(filepath.Join(home, "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	cases := []gitPathCase{
		{GitRequest{Root: "Other/p", Directory: "Other/p/wt"}, "managed project path"},
		{GitRequest{Root: "/Projects/p", Directory: "/Projects/p/wt"}, "managed project path"},
		{GitRequest{
			Root:      "Projects/../notes",
			Directory: "Projects/../notes/wt",
			Prepare:   true,
		}, "managed project path"},
		{GitRequest{Root: "Projects/p", Directory: "Projects/p/../../notes"}, "managed project path"},
		{GitRequest{Root: "Projects/p", Directory: "Projects/q/wt"}, "does not belong to project"},
		{GitRequest{Root: "Projects/linked", Directory: "Projects/linked/wt"}, "escapes agent home"},
		{GitRequest{
			Root:      "Projects/linked",
			Directory: "Projects/linked/wt",
			Prepare:   true,
		}, "escapes"},
	}
	for _, tt := range cases {
		_, err := s.runGit(t.Context(), tt.req)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("runGit(%+v) = %v, want %q", tt.req, err, tt.want)
		}
	}
	entries, err := os.ReadDir(filepath.Join(home, "notes"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("notes entries = %v, %v, want nothing created outside Projects", entries, err)
	}
	assertOutsideUntouched(t, outside)

	invalidRoots := []string{
		"Projects/u/github", "Projects/u/gitlab/p", "Projects/u/github/p/x", "Projects/u/github/../p",
		"Projects/linked/github/p",
	}
	for _, projectRoot := range invalidRoots {
		rec := serve(t, h, http.MethodDelete, "/project", GitRequest{Root: projectRoot})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("delete %q = %d %s, want 400", projectRoot, rec.Code, rec.Body)
		}
	}
	assertOutsideUntouched(t, outside)

	project := filepath.Join(home, "Projects", "u", "github", "p")
	if err := os.MkdirAll(filepath.Join(project, "repo"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec := serve(t, h, http.MethodDelete, "/project", GitRequest{Root: "Projects/u/github/p"})
	if rec.Code != http.StatusOK {
		t.Fatalf("delete project = %d %s, want 200", rec.Code, rec.Body)
	}
	if _, err := os.Stat(project); !os.IsNotExist(err) {
		t.Fatalf("project still present: %v", err)
	}
}

func TestUploadsAreStagedAndCleaned(t *testing.T) {
	h, home, _ := newTestService(t)
	uploads := filepath.Join(home, uploadsDir)
	if err := os.MkdirAll(uploads, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{uploadPrefix + "ABANDONED", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(uploads, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := (&service{root: root}).removeAbandonedUploads(); err != nil {
		t.Fatal(err)
	}
	rec := serve(t, h, http.MethodPut, "/raw?path=new/file.bin", "content")
	if rec.Code != http.StatusOK {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
	left, err := os.ReadDir(uploads)
	if err != nil || len(left) != 1 || left[0].Name() != "notes.txt" {
		t.Fatalf("uploads hold %v, %v; want only the agent's own file", left, err)
	}
}

func TestReadStopsWhenTheFileChanges(t *testing.T) {
	name := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(name, make([]byte, 64<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	reader := unchangedFile{File: f, identity: identity(info)}
	if _, err := reader.Read(make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("replaced in place"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := reader.Read(make([]byte, 1024)); err == nil {
		t.Fatalf("read %d bytes of a changed file", n)
	}
}
