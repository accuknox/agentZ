package artifactplugin

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/argoproj/argo-workflows/v4/pkg/apiclient/artifact"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/steps"
)

// fakes is a gateway that grants every request after failing the first
// `failures` ones, and the bucket its URLs point at.
type fakes struct {
	mu       sync.Mutex
	failures int
	refuse   bool
	asked    []steps.ArtifactRequest
	stored   map[string]string
	lengths  []int64
	chunked  bool
}

func newPlugin(t *testing.T, f *fakes) *Plugin {
	t.Helper()
	f.stored = map[string]string{"in": "input bytes"}
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/")
		switch r.Method {
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			f.stored[key] = string(body)
			f.lengths = append(f.lengths, r.ContentLength)
			f.chunked = f.chunked || len(r.TransferEncoding) > 0
		case http.MethodGet:
			_, _ = io.WriteString(w, f.stored[key])
		}
	}))
	t.Cleanup(bucket.Close)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path != steps.ArtifactRoute || r.Header.Get("Authorization") != "Bearer pod-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req steps.ArtifactRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.asked = append(f.asked, req)
		switch {
		case f.refuse:
			http.Error(w, "forbidden", http.StatusForbidden)
		case f.failures > 0:
			f.failures--
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		default:
			_ = json.NewEncoder(w).Encode(gatewayapi.ArtifactURL{Url: bucket.URL + "/" + req.Key})
		}
	}))
	t.Cleanup(gateway.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("pod-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &Plugin{Gateway: gateway.URL, TokenPath: token, Client: http.DefaultClient}
}

func ref(key, kind string) *artifact.Artifact {
	plugin := &artifact.PluginArtifact{Name: "agentz", Configuration: kind, Key: key}
	return &artifact.Artifact{Plugin: plugin}
}

// outputs lays out a step's outputs directory beside a secret it must
// never read.
func outputs(t *testing.T) (dir, secret string) {
	t.Helper()
	base := t.TempDir()
	secret = filepath.Join(base, "token")
	dir = filepath.Join(base, "outputs")
	if err := os.WriteFile(secret, []byte("secret token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, secret
}

func TestSaveSendsTheExactLength(t *testing.T) {
	t.Parallel()
	f := &fakes{failures: 2}
	p := newPlugin(t, f)
	path := filepath.Join(t.TempDir(), "summary")
	if err := os.WriteFile(path, []byte("seven b"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := p.Save(t.Context(), &artifact.SaveArtifactRequest{Path: path, OutputArtifact: ref("out", "file")})
	if err != nil {
		t.Fatal(err)
	}
	if f.stored["out"] != "seven b" || len(f.lengths) != 1 || f.lengths[0] != 7 {
		t.Fatalf("bucket got %q with lengths %v", f.stored["out"], f.lengths)
	}
	// Each attempt asks for a fresh URL.
	want := steps.ArtifactRequest{Key: "out", Save: true, Size: 7}
	if len(f.asked) != 3 || f.asked[2] != want {
		t.Fatalf("gateway asked %+v", f.asked)
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	p := newPlugin(t, &fakes{})
	path := filepath.Join(t.TempDir(), "in.tmp")
	_, err := p.Load(t.Context(), &artifact.LoadArtifactRequest{Path: path, InputArtifact: ref("in", "file")})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "input bytes" {
		t.Fatalf("loaded %q", got)
	}
}

func TestRefusalIsFinal(t *testing.T) {
	t.Parallel()
	f := &fakes{refuse: true}
	p := newPlugin(t, f)
	_, err := p.Load(t.Context(), &artifact.LoadArtifactRequest{
		Path:          filepath.Join(t.TempDir(), "x"),
		InputArtifact: ref("in", "file"),
	})
	if err == nil || !strings.Contains(err.Error(), "403") || len(f.asked) != 1 {
		t.Fatalf("err = %v after %d requests, want one refused request", err, len(f.asked))
	}
}

func TestSaveRejectsADirectory(t *testing.T) {
	t.Parallel()
	f := &fakes{}
	p := newPlugin(t, f)
	_, err := p.Save(t.Context(), &artifact.SaveArtifactRequest{
		Path:           t.TempDir(),
		OutputArtifact: ref("out", "file"),
	})
	if err == nil || !strings.Contains(err.Error(), "type directory") || len(f.asked) != 0 {
		t.Fatalf("err = %v", err)
	}
}

func TestSaveNeverFollowsALink(t *testing.T) {
	t.Parallel()
	dir, secret := outputs(t)
	if err := os.WriteFile(filepath.Join(dir, "real"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"absolute":  secret,
		"relative":  "../token",
		"inside":    "real",
		"directory": "..",
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for name := range links {
		for _, out := range []*artifact.Artifact{ref(name, "file"), ref(name, "directory")} {
			f := &fakes{}
			p := newPlugin(t, f)
			_, err := p.Save(t.Context(), &artifact.SaveArtifactRequest{
				Path:           filepath.Join(dir, name),
				OutputArtifact: out,
			})
			if err == nil || len(f.asked) != 0 {
				t.Fatalf(
					"%s (%s): err = %v after %d requests, want a refusal",
					name,
					out.GetPlugin().GetConfiguration(),
					err,
					len(f.asked),
				)
			}
		}
	}
}

func TestSaveArchivesADirectoryWithoutFollowingLinks(t *testing.T) {
	t.Parallel()
	dir, secret := outputs(t)
	tree := filepath.Join(dir, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := os.WriteFile(filepath.Join(tree, "sub", "a.txt"), []byte("alpha"), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"stolen": secret,
		"dir":    "/var/run/secrets",
		"near":   "sub/a.txt",
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(tree, name)); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakes{}
	p := newPlugin(t, f)
	_, err = p.Save(t.Context(), &artifact.SaveArtifactRequest{
		Path:           tree,
		OutputArtifact: ref("out", "directory"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.lengths[0] != int64(len(f.stored["out"])) {
		t.Fatalf("signed %d bytes, sent %d", f.lengths[0], len(f.stored["out"]))
	}
	zr, err := gzip.NewReader(strings.NewReader(f.stored["out"]))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	tr := tar.NewReader(zr)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		got[header.Name] = fmt.Sprintf("%c %s%s", header.Typeflag, header.Linkname, body)
	}
	want := map[string]string{
		"tree":           "5 ",
		"tree/sub":       "5 ",
		"tree/sub/a.txt": "0 alpha",
		"tree/stolen":    "2 " + secret,
		"tree/dir":       "2 /var/run/secrets",
		"tree/near":      "2 sub/a.txt",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("archive = %q, want %q", got, want)
	}
}

func TestSaveRejectsAFileForADirectory(t *testing.T) {
	t.Parallel()
	dir, _ := outputs(t)
	path := filepath.Join(dir, "tree")
	if err := os.WriteFile(path, []byte("flat"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakes{}
	p := newPlugin(t, f)
	_, err := p.Save(t.Context(), &artifact.SaveArtifactRequest{
		Path:           path,
		OutputArtifact: ref("out", "directory"),
	})
	if err == nil || !strings.Contains(err.Error(), "not a directory") || len(f.asked) != 0 {
		t.Fatalf("err = %v", err)
	}
}

// TestSaveAnEmptyFile sends an explicit zero length. A chunked body would
// not match the length the URL is signed for.
func TestSaveAnEmptyFile(t *testing.T) {
	t.Parallel()
	f := &fakes{}
	p := newPlugin(t, f)
	path := filepath.Join(t.TempDir(), "main.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := p.Save(t.Context(), &artifact.SaveArtifactRequest{Path: path, OutputArtifact: ref("log", "file")})
	if err != nil {
		t.Fatal(err)
	}
	if f.chunked || len(f.lengths) != 1 || f.lengths[0] != 0 {
		t.Fatalf("chunked %v, lengths %v", f.chunked, f.lengths)
	}
}
