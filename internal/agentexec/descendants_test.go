package agentexec_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

func TestStopChecksEveryPageAndDescendant(t *testing.T) {
	lab, in := newStopLab(t), input()
	lab.admit(in)
	local := lab.runtime()
	if _, err := local.Close(t.Context(), in.Target, in.DispatchID); err != nil {
		t.Fatal(err)
	}
	var busy atomic.Bool
	busy.Store(true)
	var mu sync.Mutex
	var interrupted, removed []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api/opencode/agent/api/")
		switch {
		case path == "session":
			switch {
			case r.URL.Query().Get("cursor") == "next":
				fmt.Fprint(w, `{"data":[{"id":"ses_3","parentID":"ses_1"}]}`)
			case r.URL.Query().Get("parentID") == "ses_1":
				fmt.Fprint(w, `{"data":[{"id":"ses_2","parentID":"ses_1"}],"cursor":{"next":"next"}}`)
			case r.URL.Query().Get("parentID") == "ses_3":
				fmt.Fprint(w, `{"data":[{"id":"ses_4","parentID":"ses_3"}]}`)
			default:
				fmt.Fprint(w, `{"data":[]}`)
			}
		case path == "session/active":
			body := `{"data":{}}`
			if busy.Load() {
				body = `{"data":{"ses_1":{"type":"running"},"ses_4":{"type":"running"}}}`
			}
			fmt.Fprint(w, body)
		case path == "experimental/job":
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(path, "/interrupt"):
			mu.Lock()
			interrupted = append(interrupted, strings.Split(path, "/")[1])
			mu.Unlock()
			fmt.Fprint(w, `{"data":{"interrupted":true}}`)
		case strings.HasPrefix(path, "session/") && r.Method == "DELETE":
			mu.Lock()
			removed = append(removed, strings.TrimPrefix(path, "session/"))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(path, "session/"):
			fmt.Fprint(w, `{"data":{}}`)
		default:
			t.Errorf("unexpected call: %s", path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	native, err := gatewayapi.NewClientWithResponses(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	local.Open = func(context.Context, agentexec.Target) (gatewayapi.ClientWithResponsesInterface, error) {
		return native, nil
	}
	if _, settled, err := local.InterruptClosed(t.Context(), in.Target, in.DispatchID); err != nil || settled {
		t.Fatalf("premature settlement: %v %v", settled, err)
	}
	mu.Lock()
	seen := slices.Clone(interrupted)
	mu.Unlock()
	if !slices.Equal(seen, []string{"ses_1", "ses_2", "ses_3", "ses_4"}) {
		t.Fatalf("interrupt order: %v", seen)
	}
	busy.Store(false)
	if _, settled, err := local.InterruptClosed(t.Context(), in.Target, in.DispatchID); err != nil || !settled {
		t.Fatalf("idle: %v %v", settled, err)
	}
	if err := agentexec.DeleteSession(t.Context(), native, in.Agent, in.Session); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(removed, []string{"ses_4", "ses_3", "ses_2", "ses_1"}) {
		t.Fatalf("retirement order: %v", removed)
	}
}
