package skill

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestVersionDescription reads a version's description from its SKILL.md, so
// switching versions restores that version's description.
func TestVersionDescription(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/skills/ws/immutable-skills/demo/v1/SKILL.md" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code></Error>`))
			return
		}
		_, _ = w.Write([]byte("---\nname: demo\ndescription: \"  Revision 1. \"\n---\nBody\n"))
	}))
	t.Cleanup(server.Close)
	c, err := New(t.Context(), Config{
		Endpoint:        server.URL,
		Region:          "us-east-1",
		Bucket:          "skills",
		AccessKeyID:     "id",
		SecretAccessKey: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}

	description, err := c.VersionDescription(t.Context(), "ws", "demo", 1)
	if err != nil || description != "Revision 1." {
		t.Fatalf("VersionDescription(v1) = %q, %v, want %q", description, err, "Revision 1.")
	}
	if _, err := c.VersionDescription(t.Context(), "ws", "demo", 2); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("VersionDescription(v2) error = %v, want fs.ErrNotExist", err)
	}
}
