package workflow

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// A restarted OpenCode lists no jobs or active sessions until it resumes the
// interrupted turn. Only the busy mark shows that the turn has not ended.
func TestSessionSettledWaitsForInterruptedTurn(t *testing.T) {
	t.Parallel()
	replies := map[string]string{
		"/api/opencode/helper/api/experimental/job": `{"data":[]}`,
		"/api/opencode/helper/api/session/active":   `{"data":{}}`,
		"/api/opencode/helper/api/session/ses_one":  `{"data":{"id":"ses_one","time":{"idle":1,"busy":2}}}`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, replies[r.URL.Path])
	}))
	defer server.Close()
	client, err := gatewayapi.NewClientWithResponses(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	settled, err := SessionSettled(t.Context(), client, "helper", "ses_one")
	if err != nil || settled {
		t.Fatalf("SessionSettled() = %v, %v, want an unfinished session", settled, err)
	}
}
