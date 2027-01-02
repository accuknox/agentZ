package launcher

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestRefreshSurvivesDisconnectAndLostResponse(t *testing.T) {
	t.Parallel()
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("refresh_token") != "original" {
			t.Error("expected replay of the original refresh token")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if attempts.Add(1) == 1 {
			// The grant rotated, but the caller disconnected and the response was lost.
			disconnect()
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"access_token":"renewed","refresh_token":"rotated","token_type":"Bearer","expires_in":300}`)
	}))
	defer server.Close()
	upstream, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	p := profile{
		Provider: "github-copilot-cli",
		ClientID: "client",
		dir:      t.TempDir(),
		upstream: upstream,
	}
	expired := oauth2.Token{TokenType: "Bearer", RefreshToken: "original", Expiry: time.Unix(1, 0)}
	if err := p.saveCredential("inference", profileCredential{Token: expired}); err != nil {
		t.Fatal(err)
	}

	if _, err := p.accessToken(ctx, "inference", ""); err != nil {
		t.Fatal(err)
	}
	stored, err := p.readCredential("inference")
	if err != nil {
		t.Fatal(err)
	}
	if stored.RefreshToken != "rotated" || stored.AccessToken != "renewed" || !stored.Valid() {
		t.Fatal("replayed grant was not persisted")
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("refresh attempts = %d, want 2", got)
	}
}
