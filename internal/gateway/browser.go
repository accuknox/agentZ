package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// RunBrowser executes a browser action after checking the Agent and chat
// access. Reads, such as a viewer polling the status, do not wake the Agent.
func (s *Service) RunBrowser(w http.ResponseWriter, r *http.Request, agent gatewayapi.AgentNamePath, session string, _ gatewayapi.RunBrowserParams) {
	var req gatewayapi.BrowserRequest
	body, err := io.ReadAll(r.Body)
	if err == nil {
		err = json.Unmarshal(body, &req)
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.BadRequest("Invalid browser request", err))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	op := req.Operation
	read := op == gatewayapi.BrowserRequestOperationStatus || op == gatewayapi.BrowserRequestOperationProfiles
	s.proxyBrowser(w, r, agent, session, !read)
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
	if !resolved.Agent.Spec.Browser.Enabled {
		apiErr := apiutil.NewError(http.StatusConflict, "browser_disabled", "Browser use is disabled for this agent", nil)
		apiutil.WriteError(w, r, apiErr)
		return
	}
	secret := &corev1.Secret{}
	key := types.NamespacedName{
		Namespace: resolved.Agent.Namespace,
		Name:      agent + agentzv1alpha1.BrowserSecretSuffix,
	}
	err = s.kube.client.Get(ctx, key, secret)
	if err != nil {
		apiErr := apiutil.NewError(http.StatusServiceUnavailable, "browser_unavailable", "Browser is starting", err)
		apiutil.WriteError(w, r, apiErr)
		return
	}
	owner := metav1.GetControllerOf(secret)
	if owner == nil || owner.UID != resolved.Agent.UID {
		apiErr := apiutil.NewError(http.StatusServiceUnavailable, "browser_unavailable", "Browser credential is starting", nil)
		apiutil.WriteError(w, r, apiErr)
		return
	}
	token := string(secret.Data[agentzv1alpha1.BrowserGatewayTokenKey])
	if token == "" {
		apiErr := apiutil.NewError(http.StatusServiceUnavailable, "browser_unavailable", "Browser credential is unavailable", nil)
		apiutil.WriteError(w, r, apiErr)
		return
	}
	viewer := r.URL.Query().Get("viewer")
	if !utf8.ValidString(viewer) || utf8.RuneCountInString(viewer) > 2048 {
		err := apiutil.NewError(http.StatusBadRequest, "invalid_viewer", "Invalid browser viewer ID", nil)
		apiutil.WriteError(w, r, err)
		return
	}
	// Viewer IDs are opaque query values. Hash them to a fixed-size header.
	viewerID := fmt.Sprintf("%s:%x", access.userID, sha256.Sum256([]byte(viewer)))
	target := &url.URL{
		Scheme: "http",
		Host:   fmt.Sprintf("%s.%s.svc.cluster.local:%d", agent, access.namespace, agentzv1alpha1.BrowserPort),
	}
	if s.cfg.BrowserTargetOverride != "" {
		override, err := url.Parse("http://" + s.cfg.BrowserTargetOverride)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		target = override
	}
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		started := time.Now()
		defer func() {
			if ctx.Err() == nil || r.Context().Err() != nil {
				return
			}
			reason := "access_check"
			switch {
			case auth.authority != s.streams.authority.Load():
				reason = "authority_reset"
			case errors.Is(ctx.Err(), context.DeadlineExceeded):
				reason = "session_expired"
			}
			slog.InfoContext(ctx, "browser stream ended by gateway", "reason", reason, "duration", time.Since(started))
		}()
		agentWake := make(chan struct{}, 1)
		agents := s.kube.resolver.agents.watch(ctx, access.namespace, func(agt *agentzv1alpha1.Agent) bool {
			return agt.Name == agent
		}, agentWake)
		chatEvents := make(chan struct{}, 1)
		s.streams.chat.subscribe(ctx, access.workspaceID+"/"+access.userID, chatEvents)
		go func() {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-agentWake:
					for _, c := range agents.take() {
						if c.deleted || !c.object.Spec.Browser.Enabled || c.object.UID != resolved.Agent.UID {
							cancel()
							return
						}
					}
					continue
				case <-chatEvents:
				case <-ticker.C:
				}
				check, done := context.WithTimeout(ctx, 5*time.Second)
				current, err := s.kube.resolver.resolveAgent(check, access.namespace, agent)
				if err != nil || !current.Agent.Spec.Browser.Enabled || current.Agent.UID != resolved.Agent.UID {
					done()
					cancel()
					return
				}
				_, _, _, err = s.chatAccess(check, agent, session)
				done()
				if err != nil {
					cancel()
					return
				}
			}
		}()
	}
	proxy := httputil.ReverseProxy{
		Transport: s.agents.http.Transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(target)
			req.Out.URL.Path = "/"
			req.Out.URL.RawPath = ""
			query := req.Out.URL.Query()
			query.Set("session", session)
			req.Out.URL.RawQuery = query.Encode()
			req.Out.Header.Set("Authorization", "Bearer "+token)
			req.Out.Header.Set("X-Browser-Viewer", viewerID)
			req.Out.Header.Set("X-Browser-Caller", session)
			req.Out.Header.Del("Origin")
			req.Out.Header.Del("Cookie")
		},
		ModifyResponse: func(response *http.Response) error {
			if response.StatusCode == http.StatusSwitchingProtocols {
				body := response.Body
				context.AfterFunc(ctx, func() {
					_ = body.Close()
				})
			}
			response.Header.Set("Cache-Control", "no-store")
			response.Header.Set("X-Content-Type-Options", "nosniff")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			apiErr := apiutil.NewError(http.StatusBadGateway, "browser_unavailable", "Browser is unavailable", err)
			apiutil.WriteError(w, r, apiErr)
		},
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
}
