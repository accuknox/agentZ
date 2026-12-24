package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"golang.org/x/oauth2"
)

const testCatalog = `{"mcp":[],"models":[{"id":"route","model":"claude-opus","api_compatibility":[{"api":"Messages","support":"native"}]}]}`

func eventually(t *testing.T, failure string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(failure)
		}
	}
}

// serveTestRelay runs a relay in front of upstream until the test ends.
func serveTestRelay(t *testing.T, provider string, upstream http.HandlerFunc) *profile {
	t.Helper()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	config := "serverURL: " + server.URL + "\nexternalAgents: [{test: {provider: " + provider + ", clientID: client}}]"
	p, err := loadProfile(t.Context(), writeConfig(t, config), "", "")
	if err != nil {
		t.Fatal(err)
	}
	owner := flock.New(filepath.Join(p.dir, "relay.lock"))
	if err := owner.RLock(); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	var relay sync.WaitGroup
	relay.Go(func() {
		if err := p.serve(ctx); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(func() {
		stop()
		relay.Wait()
		owner.Close()
	})
	eventually(t, "relay did not start", func() bool {
		_, err := p.relayPID(ctx)
		return err == nil
	})
	return p
}

func send(t *testing.T, request *http.Request) (*http.Response, string) {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, string(body)
}

func newRequest(t *testing.T, method, target, bearer, body string) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	return request
}

func TestRelayExchangesLocalCredential(t *testing.T) {
	p := serveTestRelay(t, "claude-desktop", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.Header.Get("X-Api-Key") != "" {
			t.Error("relay forwarded client credentials")
		}
		io.WriteString(w, r.URL.Path+" "+r.Header.Get("Authorization"))
	})
	token := oauth2.Token{AccessToken: "upstream", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}
	if err := p.saveCredential("inference", profileCredential{Token: token}); err != nil {
		t.Fatal(err)
	}
	messages := p.address + "/v1/messages"

	request := newRequest(t, http.MethodPost, messages, p.clientKey, "{}")
	request.Header.Set("Cookie", "session=1")
	request.Header.Set("X-Api-Key", "leak")
	response, body := send(t, request)
	if response.StatusCode != http.StatusOK || body != "/api/inference/v1/messages Bearer upstream" {
		t.Fatalf("messages = %d %s", response.StatusCode, body)
	}

	response, body = send(t, newRequest(t, http.MethodPost, messages, "wrong", "{}"))
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong credential = %d %s", response.StatusCode, body)
	}

	response, body = send(t, newRequest(t, http.MethodPost, p.address+"/mcp", p.clientKey, "{}"))
	hint := "agentz login claude-desktop --profile NAME --mcp"
	if response.StatusCode != http.StatusUnauthorized || !strings.Contains(body, hint) {
		t.Fatalf("mcp without its own grant = %d %s", response.StatusCode, body)
	}

	request = newRequest(t, http.MethodPost, messages, p.clientKey, "{}")
	request.Header.Set("Origin", "https://evil.invalid")
	response, _ = send(t, request)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("browser origin = %d", response.StatusCode)
	}

	request = newRequest(t, http.MethodPost, messages, p.clientKey, "{}")
	request.Host = "evil.invalid"
	response, _ = send(t, request)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("rebound host = %d", response.StatusCode)
	}
}

// TestClaudeSession follows a Claude Code sign-in through use, renewal and
// revocation. Claude must only ever hold credentials minted by the relay.
func TestClaudeSession(t *testing.T) {
	p := serveTestRelay(t, "claude", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/auth/oauth2/token":
			io.WriteString(w,
				`{"access_token":"upstream-access","refresh_token":"upstream-refresh","token_type":"Bearer","expires_in":300}`)
		case "/api/auth/oauth2/revoke":
			if r.PostFormValue("token") != "upstream-refresh" {
				t.Error("relay did not revoke the upstream grant")
			}
		case "/api/inference/v1/catalog":
			if r.Header.Get("Authorization") != "Bearer upstream-access" {
				t.Error("relay did not present the upstream credential")
			}
			io.WriteString(w, testCatalog)
		}
	})
	post := func(path string, form url.Values) (*http.Response, string) {
		request := newRequest(t, http.MethodPost, p.address+path, "", form.Encode())
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return send(t, request)
	}
	settings := p.address + "/managed/settings"

	response, _ := send(t, newRequest(t, http.MethodGet, settings, p.clientKey, ""))
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("settings before sign-in = %d", response.StatusCode)
	}

	response, body := post("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {"client"}})
	if response.StatusCode != http.StatusOK || strings.Contains(body, "upstream") {
		t.Fatalf("sign-in = %d %s", response.StatusCode, body)
	}
	var session oauth2.Token
	if err := json.Unmarshal([]byte(body), &session); err != nil {
		t.Fatal(err)
	}

	response, body = send(t, newRequest(t, http.MethodGet, settings, session.AccessToken, ""))
	if response.StatusCode != http.StatusOK {
		t.Fatalf("settings = %d %s", response.StatusCode, body)
	}

	response, body = post("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {session.RefreshToken}})
	if response.StatusCode != http.StatusOK || strings.Contains(body, "upstream") {
		t.Fatalf("renewal = %d %s", response.StatusCode, body)
	}

	response, body = post("/oauth/revoke", url.Values{"token": {session.RefreshToken}})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("revocation = %d %s", response.StatusCode, body)
	}
	response, _ = send(t, newRequest(t, http.MethodGet, settings, session.AccessToken, ""))
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("settings after revocation = %d", response.StatusCode)
	}
	response, body = post("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {session.RefreshToken}})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(body, "invalid_grant") {
		t.Fatalf("renewal after revocation = %d %s", response.StatusCode, body)
	}
}

func TestRelayControlAuthenticatesBothSides(t *testing.T) {
	relay := &profile{ownerKey: "owner"}
	var stopped atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relay.serveControl(w, r, func() { stopped.Store(true) })
	}))
	defer server.Close()

	stranger := &profile{address: server.URL, ownerKey: "stranger"}
	_, err := stranger.controlRelay(t.Context(), "stop")
	if !errors.Is(err, errRelayOwnership) || stopped.Load() {
		t.Fatalf("stranger stopped the relay: %v", err)
	}

	owner := &profile{address: server.URL, ownerKey: "owner"}
	response, err := owner.controlRelay(t.Context(), "status")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if stopped.Load() {
		t.Fatal("status stopped the relay")
	}
	response, err = owner.controlRelay(t.Context(), "stop")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if !stopped.Load() {
		t.Fatal("owner did not stop the relay")
	}

	// An impostor on the port cannot prove that it holds the owner key.
	impostor := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer impostor.Close()
	owner.address = impostor.URL
	if _, err := owner.controlRelay(t.Context(), "status"); !errors.Is(err, errRelayOwnership) {
		t.Fatalf("impostor was accepted: %v", err)
	}
}
