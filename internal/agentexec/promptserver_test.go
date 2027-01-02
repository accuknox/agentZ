package agentexec_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// promptServer accepts every prompt. during runs before it answers one.
type promptServer struct {
	client          gatewayapi.ClientWithResponsesInterface
	sent            atomic.Int32
	failSelection   atomic.Bool
	cancelSelection context.CancelFunc
	inbox           atomic.Pointer[gatewayapi.OpencodeSessionInboxUser]
	during          func()
	// session is what the agent reports it uses. Switches replace it.
	session  atomic.Pointer[gatewayapi.OpencodeSessionInfo]
	switches atomic.Int32
	// reading runs before the agent answers a session read.
	reading func()
}

func newPromptServer(t *testing.T) *promptServer {
	t.Helper()
	p := &promptServer{during: func() {}, reading: func() {}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/session/{session}", func(w http.ResponseWriter, _ *http.Request) {
		p.reading()
		session := p.session.Load()
		if session == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": session})
	})
	mux.HandleFunc("POST /api/session/{session}/agent", func(w http.ResponseWriter, _ *http.Request) {
		p.switches.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /api/session/{session}/model", func(w http.ResponseWriter, _ *http.Request) {
		p.switches.Add(1)
		if p.cancelSelection != nil {
			p.cancelSelection()
		}
		if p.failSelection.Swap(false) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/session/{session}/message/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("GET /api/session/{session}/inbox", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		items := []gatewayapi.OpencodeSessionInboxUser{}
		if item := p.inbox.Load(); item != nil {
			items = append(items, *item)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": items})
	})
	mux.HandleFunc("POST /api/session/{session}/prompt", func(w http.ResponseWriter, r *http.Request) {
		var body gatewayapi.SessionPromptJSONRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		p.sent.Add(1)
		p.during()
		w.Header().Set("Content-Type", "application/json")
		receipt := map[string]any{
			"id":        body.Id,
			"sessionID": r.PathValue("session"),
			"payload":   body,
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": receipt})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	direct := gatewayapi.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/opencode/agent")
		return nil
	})
	client, err := gatewayapi.NewClientWithResponses(server.URL, direct)
	if err != nil {
		t.Fatal(err)
	}
	p.client = client
	return p
}
