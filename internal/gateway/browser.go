package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// RunBrowser executes a browser action after checking the Agent and chat
// access. Reads, such as a viewer polling the status, do not wake the Agent.
func (s *Service) RunBrowser(w http.ResponseWriter, r *http.Request, agent gatewayapi.AgentNamePath, session string, _ gatewayapi.RunBrowserParams) {
	var req gatewayapi.BrowserRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	wake := true
	switch req.Operation {
	case gatewayapi.BrowserRequestOperationStatus:
		wake = false
	case gatewayapi.BrowserRequestOperationSites, gatewayapi.BrowserRequestOperationClearSite,
		gatewayapi.BrowserRequestOperationClearData, gatewayapi.BrowserRequestOperationResetProfile:
		_, apiErr := s.resolveAgentAccess(r.Context(), agent, authorization.OperationUpdateAgent)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		wake = req.Operation != gatewayapi.BrowserRequestOperationSites
	case gatewayapi.BrowserRequestOperationFinish, gatewayapi.BrowserRequestOperationCloseSession,
		gatewayapi.BrowserRequestOperationLogin:
		apiutil.WriteError(w, r, resourceForbidden(errors.New("operation requires the agent")))
		return
	}
	// Forward the exact operation we authorized, even when JSON keys differ in case.
	body, err := json.Marshal(req)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.BadRequest("Invalid browser request", err))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	s.proxyBrowser(w, r, agent, session, wake)
}

// StreamBrowser serves authenticated browser state, artifacts and live views.
func (s *Service) StreamBrowser(w http.ResponseWriter, r *http.Request, agent gatewayapi.AgentNamePath, session string, _ gatewayapi.StreamBrowserParams) {
	s.proxyBrowser(w, r, agent, session, false)
}

// UploadBrowserFile transfers a file to the session's current browser chooser.
func (s *Service) UploadBrowserFile(w http.ResponseWriter, r *http.Request, agent gatewayapi.AgentNamePath, session string, _ gatewayapi.UploadBrowserFileParams) {
	s.proxyBrowser(w, r, agent, session, true)
}

func (s *Service) proxyBrowser(w http.ResponseWriter, r *http.Request, agent, session string, wake bool) {
	ctx := r.Context()
	auth, _ := requestAuthState(ctx)
	signedIn := auth.actorType == requestActorUser && auth.claims != nil
	if !signedIn || auth.claims.BrowserSessionID == "" {
		err := errors.New("browser control requires a signed-in user")
		apiutil.WriteError(w, r, resourceForbidden(err))
		return
	}
	origin := r.Header.Get("Origin")
	if origin != "" && !slices.Contains(s.cfg.AllowedWebOrigins, origin) {
		err := errors.New("browser origin is not allowed")
		apiutil.WriteError(w, r, resourceForbidden(err))
		return
	}
	ctx, cancel, apiErr := s.authorizeStream(ctx)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	defer cancel()

	access, _, _, err := s.chatAccess(ctx, agent, session)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get browser session", err))
		return
	}
	query := r.URL.Query()
	viewer := query.Get("viewer")
	if !utf8.ValidString(viewer) || utf8.RuneCountInString(viewer) > 2048 {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadRequest, "invalid_viewer", "Invalid browser viewer ID", nil))
		return
	}
	hash := sha256.Sum256([]byte(viewer))
	call := &pb.BrowserCall{Session: session, ViewerHash: hash[:], TabId: query.Get("tabId")}
	switch r.Method {
	case http.MethodPost:
		call.Action = pb.BrowserCall_RUN
		call.StatusOnly = !wake
	case http.MethodGet:
		call.Action = pb.BrowserCall_VIEW
		call.Artifact = query.Get("artifact")
	case http.MethodPut:
		r.Body = interactiveUpload{r.Body, http.NewResponseController(w)}
		call.Action = pb.BrowserCall_UPLOAD
		call.Name, call.Locator = query.Get("name"), query.Get("locator")
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || params["boundary"] == "" {
				apiutil.WriteError(w, r, apiutil.BadRequest("Missing multipart boundary", err))
				return
			}
			call.MultipartBoundary = params["boundary"]
		}
	}
	endpoint := &nativeEndpoint{s: s, browser: call}
	switch {
	case access.installationID != "":
		endpoint.ref, apiErr = s.agentRef(ctx, access, agent)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	default:
		if wake {
			if err := s.wakeAgent(ctx, access.namespace, agent); err != nil {
				apiutil.WriteError(w, r, mapGatewayStoreError("get browser agent", err))
				return
			}
		}
		resolved, err := s.kube.resolver.resolveAgent(ctx, access.namespace, agent)
		if err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("get browser agent", err))
			return
		}
		endpoint.localBrowser = resolved.Agent
		endpoint.ref = &pb.AgentRef{
			Scope: access.configurationScope(),
			Name:  agent,
			Uid:   string(resolved.Agent.UID),
		}
	}
	upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	if upgrade || call.Action == pb.BrowserCall_UPLOAD || call.Artifact != "" {
		chatEvents := make(chan struct{}, 1)
		s.streams.chat.subscribe(ctx, access.workspaceID+"/"+access.userID, chatEvents)
		if endpoint.localBrowser != nil {
			named := func(agt *agentzv1alpha1.Agent) bool { return agt.Name == agent }
			s.kube.resolver.agents.notify(ctx, access.namespace, named, chatEvents)
		}
		go func() {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-chatEvents:
				case <-ticker.C:
				}
				check, done := context.WithTimeout(ctx, 5*time.Second)
				current, _, _, err := s.chatAccess(check, agent, session)
				valid := err == nil && current.workspaceID == access.workspaceID && current.installationID == access.installationID
				if valid && endpoint.localBrowser != nil {
					resolved, err := s.kube.resolver.resolveAgent(check, access.namespace, agent)
					valid = err == nil && resolved.Agent.Spec.Browser.Enabled && resolved.Agent.UID == endpoint.localBrowser.UID
				}
				done()
				if !valid {
					cancel()
					return
				}
			}
		}()
	}
	proxy := httputil.ReverseProxy{
		Transport:  endpoint,
		BufferPool: &proxyBuffers,
		Rewrite:    func(req *httputil.ProxyRequest) { req.Out.URL.RawQuery = "" },
		ModifyResponse: func(response *http.Response) error {
			pty := r.Header.Get("Sec-WebSocket-Protocol") == "agentz.pty"
			if response.StatusCode == http.StatusSwitchingProtocols && pty {
				response.Header.Set("Sec-WebSocket-Protocol", "agentz.pty")
			}
			response.Header.Set("Cache-Control", "no-store")
			response.Header.Set("X-Content-Type-Options", "nosniff")
			return nil
		},
		// Use the outer writer: a canceled stream's own writer drops the reason it failed.
		ErrorHandler: func(_ http.ResponseWriter, r *http.Request, err error) {
			apiErr, ok := errors.AsType[*apiutil.APIError](err)
			if !ok {
				apiErr = apiutil.NewError(http.StatusBadGateway, "browser_unavailable", "Browser is unavailable", err)
			}
			apiutil.WriteError(w, r, apiErr)
		},
	}
	writer, release := newInteractiveWriter(ctx, w)
	defer release()
	proxy.ServeHTTP(writer, r.WithContext(ctx))
}
