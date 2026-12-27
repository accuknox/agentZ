package skill_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/skill/skilltest"
)

type manifestOverlapCase struct {
	fail      bool
	listings  int32
	installed string
}

// TestDownloadManifestOverlap answers no listing until four skills wait for
// one. The first install fails and must keep the previous skills.
func TestDownloadManifestOverlap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	source, store := skilltest.New(t)
	manifest := skill.Manifest{Namespace: "ws"}
	for i := range 6 {
		name := fmt.Sprintf("skill-%d", i)
		content := fmt.Sprintf("---\nname: %s\ndescription: demo\n---\n", name)
		tree := skill.Tree{
			Name:  name,
			Files: []skill.File{{Path: "SKILL.md", Content: []byte(content)}},
		}
		if err := source.UploadVersion(ctx, "ws", tree, 1); err != nil {
			t.Fatal(err)
		}
		manifest.Skills = append(manifest.Skills, skill.ManifestSkill{
			Name:        name,
			Version:     1,
			StoragePath: source.StoragePath("ws", name, 1),
		})
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path, target := filepath.Join(dir, "manifest.json"), filepath.Join(dir, "skills")
	if err := errors.Join(os.WriteFile(path, raw, 0o600), os.MkdirAll(filepath.Join(target, "previous"), 0o755)); err != nil {
		t.Fatal(err)
	}

	tests := []manifestOverlapCase{
		{true, 4, "previous"},
		{false, 6, "skill-0 skill-1 skill-2 skill-3 skill-4 skill-5"},
	}
	for _, tc := range tests {
		var listings atomic.Int32
		overlap := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if prefix := r.URL.Query().Get("prefix"); prefix != "" {
				if listings.Add(1) == 4 {
					close(overlap)
				}
				select {
				case <-overlap:
				case <-r.Context().Done():
					return
				}
				if tc.fail && strings.Contains(prefix, "/skill-2/") {
					http.Error(w, "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden)
					return
				}
				if tc.fail {
					<-r.Context().Done()
					return
				}
			}
			store.ServeHTTP(w, r)
		}))
		client, err := skill.New(ctx, skill.Config{
			Endpoint:        server.URL,
			Region:          "us-east-1",
			Bucket:          "skills",
			AccessKeyID:     "id",
			SecretAccessKey: "secret",
		})
		if err != nil {
			t.Fatal(err)
		}
		err = client.DownloadManifest(ctx, path, target)
		server.Close()
		if (err != nil) != tc.fail || tc.fail && !strings.Contains(err.Error(), `"skill-2"`) {
			t.Fatalf("fail %t: DownloadManifest() error = %v", tc.fail, err)
		}
		if n := listings.Load(); n != tc.listings {
			t.Errorf("fail %t: listed %d skills, want %d", tc.fail, n, tc.listings)
		}
		if got := names(t, target); got != tc.installed {
			t.Errorf("fail %t: installed %q, want %q", tc.fail, got, tc.installed)
		}
		if got := names(t, dir); got != "manifest.json skills" {
			t.Errorf("fail %t: left %q", tc.fail, got)
		}
	}
}

func names(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return strings.Join(names, " ")
}
