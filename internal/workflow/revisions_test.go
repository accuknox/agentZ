package workflow

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/accuknox/agentz/internal/skill"
)

// TestRevisionReplay covers the retry after a worker stored a graph but lost the reply.
func TestRevisionReplay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	key := Revision{
		Namespace: "workspace",
		Agent:     "helper",
		Workflow:  "digest",
		UID:       uuid.NewString(),
		ID:        uuid.NewString(),
	}
	saved := []byte(`{"agent_name":"helper","workflow_name":"digest","title":"original"}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/private/workflow-revisions/workspace/"+key.UID+"/"+key.ID {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPut {
			if r.Header.Get("If-None-Match") != "*" {
				t.Error("a retry could overwrite the original revision")
			}
			http.Error(w, "<Error><Code>PreconditionFailed</Code></Error>", http.StatusPreconditionFailed)
			return
		}
		_, _ = w.Write(saved)
	}))
	defer server.Close()
	config := skill.Config{
		Endpoint:        server.URL,
		Bucket:          "private",
		Region:          "us-east-1",
		AccessKeyID:     "test",
		SecretAccessKey: "test",
	}
	files, err := config.S3(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store := Objects{Bucket: config.Bucket, Files: files}
	if err := store.Put(ctx, key, saved); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ctx, key, []byte("{}")); err == nil {
		t.Fatal("accepted conflicting bytes for the same revision")
	}
	other := key
	other.Agent = "other"
	if _, err := store.Get(ctx, other); err == nil {
		t.Fatal("read another agent's graph")
	}
	other = key
	other.UID = uuid.NewString()
	if _, err := store.Get(ctx, other); err == nil {
		t.Fatal("a replacement read the previous workflow's graph")
	}
}
