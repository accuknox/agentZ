package launcher

import (
	"cmp"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"net/http"
	"net/http/httputil"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
	"github.com/golang-jwt/jwt/v5"
	"github.com/tmaxmax/go-sse"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type discovery struct {
	Issuer        string `json:"issuer"`
	DeviceURL     string `json:"device_authorization_endpoint"`
	TokenURL      string `json:"token_endpoint"`
	RevocationURL string `json:"revocation_endpoint"`
}

type relayErrorDetail struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type relayError struct {
	Type  string           `json:"type"`
	Error relayErrorDetail `json:"error"`
}

// serve runs the relay until its owner stops it or nothing needs it anymore.
func (p *profile) serve(ctx context.Context) error {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second
	defer transport.CloseIdleConnections()
	// Bound sign-in and metadata calls independently from model requests.
	// The gateway already applies its own inference deadline.
	messagesTransport := transport.Clone()
	messagesTransport.ResponseHeaderTimeout = 0
	defer messagesTransport.CloseIdleConnections()

	client := &http.Client{Transport: transport, CheckRedirect: refuseRedirect}
	api, err := gatewayapi.NewClientWithResponses(p.upstream.String(), gatewayapi.WithHTTPClient(client))
	if err != nil {
		return err
	}
	host := strings.TrimPrefix(p.address, "http://")
	listener, err := net.Listen("tcp4", host)
	if err != nil {
		return fmt.Errorf("listen for the AgentZ relay: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	control := func(w http.ResponseWriter, r *http.Request) { p.serveControl(w, r, cancel) }
	oauth := func(w http.ResponseWriter, r *http.Request) { p.forwardOAuth(w, r, client) }
	catalog := func(w http.ResponseWriter, r *http.Request) { p.serveCatalog(w, r, api) }
	proxy := p.newProxy(transport)
	messages := p.newProxy(messagesTransport)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /relay/status", control)
	mux.HandleFunc("POST /relay/stop", control)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", p.serveDiscovery)
	mux.HandleFunc("POST /oauth/device_authorization", oauth)
	mux.HandleFunc("POST /oauth/token", oauth)
	mux.HandleFunc("POST /oauth/revoke", oauth)
	mux.HandleFunc("GET /managed/settings", catalog)
	mux.HandleFunc("POST /v1/metrics", catalog)
	mux.HandleFunc("POST /v1/logs", catalog)
	mux.Handle("POST /v1/messages", messages)
	mux.Handle("POST /v1/messages/count_tokens", messages)
	mux.Handle("POST /v1/chat/completions", proxy)
	mux.Handle("POST /v1/responses", proxy)
	mux.Handle("/mcp", proxy)
	switch p.Provider {
	case providerCopilot, providerCopilotDesktop:
		mux.Handle("POST /v1/traces", proxy)
	default:
		mux.HandleFunc("GET /v1/models", catalog)
		mux.HandleFunc("GET /v1/models/{id...}", catalog)
		mux.HandleFunc("POST /v1/traces", catalog)
	}

	server := &http.Server{
		Handler:           p.guard(host, mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	shutdownTimeout := 5 * time.Second
	if p.Provider != providerCodex && p.Provider != providerChatGPTDesktop {
		// Let relay-owned credentials finish their lock wait and rotation.
		shutdownTimeout += oauthRequestTimeout + oauthRefreshTries*oauthRefreshTimeout
	}

	var shutdown sync.WaitGroup
	shutdown.Go(func() {
		owners := flock.New(filepath.Join(p.dir, "relay.lock"))
		defer owners.Close()
		p.awaitIdle(ctx, owners)

		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			server.Close()
		}
	})

	err = server.Serve(listener)
	cancel()
	shutdown.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (p *profile) newProxy(transport http.RoundTripper) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Transport:      transport,
		FlushInterval:  -1,
		ModifyResponse: p.restoreCopilotOutput,
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(p.upstream)
			request.Out.URL.Path = "/api/inference" + request.In.URL.Path
			if request.In.URL.Path == "/mcp" {
				request.Out.URL.Path = "/api/mcp"
			}
			request.Out.URL.RawPath = ""
			request.Out.Header.Del("Cookie")
			request.Out.Header.Del("Origin")
			request.Out.Header.Del("X-Api-Key")
			request.Out.Header.Del("Api-Key")
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			writeError(w, http.StatusBadGateway, "api_error", "AgentZ is unreachable. Check your network connection.")
		},
	}
}

// restoreCopilotOutput completes Responses streams for Copilot's telemetry.
func (p *profile) restoreCopilotOutput(response *http.Response) error {
	copilot := p.Provider == providerCopilot || p.Provider == providerCopilotDesktop
	responses := strings.HasSuffix(response.Request.URL.Path, "/responses")
	streaming := strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream")
	if !copilot || !responses || !streaming || response.StatusCode != http.StatusOK {
		return nil
	}

	next, stop := iter.Pull2(sse.Read(response.Body, &sse.ReadConfig{MaxEventSize: 32 << 20}))
	response.Body = &copilotStream{
		ReadCloser: response.Body,
		next:       next,
		stop:       stop,
		items:      make(map[int]json.RawMessage),
	}
	response.ContentLength = -1
	response.Header.Del("Content-Length")
	return nil
}

func (p *profile) serveDiscovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, discovery{
		Issuer:        p.address,
		DeviceURL:     p.address + "/oauth/device_authorization",
		TokenURL:      p.address + "/oauth/token",
		RevocationURL: p.address + "/oauth/revoke",
	})
}

// guard admits only local native clients and authorizes the routes whose
// upstream credential the relay holds.
func (p *profile) guard(host string, next http.Handler) http.Handler {
	copilot := p.Provider == providerCopilot || p.Provider == providerCopilotDesktop
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-transform")
		// Reject browser origins and hostile Host values before routing, even
		// when DNS resolves to loopback. Only native clients use this relay.
		if r.Host != host || r.Header.Get("Origin") != "" {
			http.Error(w, "This relay accepts local native-client requests only.", http.StatusForbidden)
			return
		}

		// Copilot's service catalog has no hosted models or Fusion routing.
		// Approved models use explicit BYOK providers with native protocols.
		// This public metadata contains no grant or account information, and
		// Copilot may request it with its separate GitHub credentials.
		if copilot && r.Method == http.MethodGet {
			switch r.URL.Path {
			case "/v1/meta":
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"models":{"data":[],"object":"list"},"object":"meta","service_messages":[]}`)
				return
			case "/v1/models":
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"data":[],"object":"list"}`)
				return
			}
		}

		if p.holdsCredential(r.URL.Path) && !p.authorize(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// holdsCredential reports whether the relay holds the upstream credential for
// a route. Codex presents its own grant, and Claude Code signs in through the
// relay's OAuth routes. Other clients present the local client key everywhere.
func (p *profile) holdsCredential(path string) bool {
	switch p.Provider {
	case providerCodex, providerChatGPTDesktop:
		return false
	case providerClaude:
		return strings.HasPrefix(path, "/v1/") || path == "/managed/settings"
	default:
		return !strings.HasPrefix(path, "/relay/")
	}
}

// authorize verifies a relay-minted credential and replaces it with the
// upstream one. It writes the response and returns false on failure.
func (p *profile) authorize(w http.ResponseWriter, r *http.Request) bool {
	claude := p.Provider == providerClaude
	credential, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")

	var sessionID string
	switch {
	case claude:
		var claims jwt.RegisteredClaims
		key := func(_ *jwt.Token) (any, error) { return []byte(p.ownerKey), nil }
		_, err := jwt.ParseWithClaims(credential, &claims, key,
			jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(p.address),
			jwt.WithSubject(p.ClientID), jwt.WithExpirationRequired(), jwt.WithStrictDecoding(),
		)
		if !bearer || err != nil || claims.ID == "" {
			http.Error(w, "Run /login in Claude Code to connect to AgentZ.", http.StatusUnauthorized)
			return false
		}
		sessionID = claims.ID
	default:
		credential = cmp.Or(credential, r.Header.Get("X-Api-Key"))
		if !hmac.Equal([]byte(credential), []byte(p.clientKey)) {
			http.Error(w, "Local AgentZ credential required.", http.StatusUnauthorized)
			return false
		}
	}

	resource := "inference"
	if r.URL.Path == "/mcp" {
		resource = "mcp"
	}
	token, err := p.accessToken(r.Context(), resource, sessionID)
	if claude && err != nil && !errors.Is(err, errCredentialRequired) {
		writeError(w, http.StatusServiceUnavailable, "api_error", err.Error())
		return false
	}
	if err != nil {
		w.Header().Set("x-should-retry", "false")
		writeError(w, http.StatusUnauthorized, "authentication_error", err.Error())
		return false
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Del("X-AgentZ-Authorization")

	// Return upstream rejections before a native client finishes its upload.
	// HTTP/1 otherwise drains the body before writing headers.
	err = http.NewResponseController(w).EnableFullDuplex()
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		http.Error(w, "The AgentZ relay is unavailable.", http.StatusServiceUnavailable)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, kind, message string) {
	writeJSON(w, status, relayError{
		Type:  "error",
		Error: relayErrorDetail{Type: kind, Message: message},
	})
}

// refuseRedirect keeps credentials from following a redirect to another host.
func refuseRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}
