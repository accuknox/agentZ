package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/tmaxmax/go-sse"
	"golang.org/x/sync/errgroup"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	opencodePrefix              = "/api/opencode"
	opencodeAgentPath           = opencodePrefix + "/{agentName}"
	opencodeProxyBodyLimitBytes = 16 * 1024 * 1024
	opencodeActorMetadataKey    = "agentz.dev/actor"
	opencodeInputMetadataKey    = "agentz.dev/input-id"
	unprocessedStepsKey         = "agentz.dev/unprocessed-steps"
	// Attached files are rendered into the prompt text before the typed text.
	opencodeAttachmentsMetadataKey = "agentz.dev/attachments"
	opencodeLocationQuery          = "location[directory]"
	opencodeUser                   = "opencode"
)

var opencodeRouteMatcher, opencodeRouteIndex = func() (chi.Routes, map[opencodeRouteKey]opencodeRoute) {
	r := chi.NewRouter()
	routes := make(map[opencodeRouteKey]opencodeRoute, len(opencodeRoutes))
	for _, route := range opencodeRoutes {
		route.Path = strings.TrimPrefix(route.Path, opencodeAgentPath)
		r.MethodFunc(route.Method, route.Path, func(http.ResponseWriter, *http.Request) {})
		routes[opencodeRouteKey{method: route.Method, path: route.Path}] = route
	}
	return r, routes
}()

type opencodeRouteKey struct {
	method string
	path   string
}

type opencodeRoute struct {
	ID        string
	Method    string
	Path      string
	Operation authorization.Operation
}

type opencodeRouteMatch struct {
	ID        string
	Method    string
	Path      string
	Operation authorization.Operation
	Params    map[string]string
}

// handleOpenCodeProxy resolves and proxies supported OpenCode requests.
func (s *Service) handleOpenCodeProxy(w http.ResponseWriter, r *http.Request) {
	scopeAuth, _ := requestAuthState(r.Context())
	agentName := scopeAuth.apiKeyAgent
	prefix := ""
	if pathAgent := chi.URLParam(r, "agentName"); pathAgent != "" {
		agentName = pathAgent
		prefix = opencodePrefix + "/" + pathAgent
	}
	agentName, apiErr := validAgentName(agentName, "agentName")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, prefix)
	if path == "/api/pair" {
		// OpenCode shows messages only for the 400 and 401 this route declares.
		const message = "To connect another device, open this Agent's Connect tab in AgentZ."
		apiErr := apiutil.NewError(http.StatusBadRequest, "pairing_unavailable", message, nil)
		apiutil.WriteError(w, r, apiErr)
		return
	}
	route, methodAllowed := matchOpenCodeRoute(r.Method, path)
	if route == nil {
		if methodAllowed {
			apiErr := apiutil.NewError(http.StatusMethodNotAllowed, "method_not_allowed", "method is not allowed for this route", nil)
			apiutil.WriteError(w, r, apiErr)
			return
		}
		apiutil.WriteError(w, r, apiutil.NotFound("route not found", nil))
		return
	}
	endpoint := strings.TrimPrefix(route.Path, "/api")
	pty := endpoint == "/pty" || strings.HasPrefix(endpoint, "/pty/") ||
		strings.HasPrefix(endpoint, "/experimental/persistent-pty/")
	if pty {
		origin := r.Header.Get("Origin")
		if origin != "" && !s.openCodeOrigin(origin) {
			apiutil.WriteError(w, r, resourceForbidden(errors.New("terminal origin is not allowed")))
			return
		}
	}
	if route.ID == "event.subscribe" {
		ctx, cancel, apiErr := s.authorizeStream(r.Context())
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		defer cancel()
		r = r.WithContext(ctx)
	}
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, route.Operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	scopeAuth.workspaceID = access.workspaceID
	scopeAuth.tenantNamespace = access.namespace
	r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, scopeAuth))
	if scopeAuth.actorType == requestActorAPIKey {
		err := s.awaitAgent(r.Context(), access.namespace, agentName, route.ID != "event.subscribe")
		if err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("get agent", err))
			return
		}
	}
	switch r.Method {
	case http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
		if r.ContentLength > opencodeProxyBodyLimitBytes {
			message := "request body exceeds the maximum allowed size"
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusRequestEntityTooLarge, "request_too_large", message, nil))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, opencodeProxyBodyLimitBytes)
	}
	if route.ID == "session.create" {
		ctx, _, release, err := gatewayLocks(r.Context(), s.db.control)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		defer release()
		r = r.WithContext(ctx)
	}
	guardRelease, guardErr := s.guardChat(r, access, route, agentName)
	if guardRelease != nil {
		defer guardRelease()
	}
	if guardErr != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get conversation", guardErr))
		return
	}
	auth, authenticated := requestAuthState(r.Context())
	if authenticated && auth.actorType != requestActorSystem && route.ID == "session.interrupt" {
		s.stopOpenCodeSession(w, r, route, agentName)
		return
	}

	query := r.URL.Query()
	switch {
	case auth.workspaceType != agentzv1alpha1.WorkspaceTypeCoding:
		// Chats live in the agent home. Remote clients such as the TUI send
		// their own working directory, which does not exist in the agent.
		query.Set(opencodeLocationQuery, "/home/agentz")
		r.URL.RawQuery = query.Encode()
		r.Header.Del("X-Opencode-Directory")
	case query.Get(opencodeLocationQuery) == "" && r.Header.Get("X-Opencode-Directory") != "":
		directory, err := url.PathUnescape(r.Header.Get("X-Opencode-Directory"))
		if err != nil {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadRequest, "invalid_directory", "Invalid checkout directory", err))
			return
		}
		query.Set(opencodeLocationQuery, directory)
		r.URL.RawQuery = query.Encode()
		r.Header.Del("X-Opencode-Directory")
	}
	// Reserve one execution connection before taking admission. Stop and
	// events use separate capacity, including for non-Coding workspaces.
	input := openCodeInput(route.ID)
	if input {
		ctx, _, release, err := gatewayLocks(r.Context(), s.db.locks)
		if err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("submit input", err))
			return
		}
		defer release()
		r = r.WithContext(ctx)
	}
	if authenticated && auth.actorType != requestActorSystem {
		var release func()
		var apiErr *apiutil.APIError
		r, release, apiErr = s.enforceCodingSession(r, access, route, agentName)
		if release != nil {
			defer release()
		}
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}

	// Admission is short-lived for synchronous input so Stop and queue
	// controls remain available during generation. The execution lease lets
	// Stop drain requests that passed admission before it acquired the lock.
	changesInput := input || r.Method == http.MethodDelete
	switch route.ID {
	case "session.interrupt", "session.revert.stage", "session.revert.commit":
		changesInput = true
	}
	sessionID := route.Params["sessionID"]
	if sessionID != "" && changesInput {
		ctx, _, releaseLocks, err := gatewayLocks(r.Context(), s.db.control)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		defer releaseLocks()
		r = r.WithContext(ctx)
		release, err := s.lockChatInputs(r.Context(), access.workspaceID, agentName, sessionID, "")
		if err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("submit input", err))
			return
		}
		root, _, guardErr := s.authorizeChat(r.Context(), access, agentName, sessionID)
		if guardErr != nil {
			release()
			apiutil.WriteError(w, r, mapGatewayStoreError("get conversation", guardErr))
			return
		}
		if input || route.ID == "session.remove" {
			guardErr := s.guardThread(r.Context(), access, root, route.ID == "session.remove")
			if guardErr != nil {
				release()
				apiutil.WriteError(w, r, mapGatewayStoreError("update chat", guardErr))
				return
			}
		}
		// Any root session, a workflow run's too, is deleted without its Agent.
		if route.ID == "session.remove" && root.SessionID == sessionID && !root.ParentSessionID.Valid {
			_, err := s.db.queries.GatewayMarkChatDeleting(r.Context(), gatewaydb.GatewayMarkChatDeletingParams{
				WorkspaceID: access.workspaceID,
				AgentName:   agentName,
				SessionID:   sessionID,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				release()
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
			s.notifyChatInput(r.Context(), gatewaydb.ChatInput{
				WorkspaceID: access.workspaceID,
				AgentName:   agentName,
				SessionID:   sessionID,
			})
			release()
			if err := s.cleanChat(r.Context(), access, root); err != nil && !agentNotReady(err) {
				// The tombstone already accepted deletion. The cleanup worker retries it.
				slog.ErrorContext(r.Context(), "defer conversation cleanup", "session", sessionID, "error", err)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		switch {
		case !input:
			defer release()
		default:
			stopping, err := s.db.queries.GatewayChatInputsStopping(r.Context(), gatewaydb.GatewayChatInputsStoppingParams{
				WorkspaceID: access.workspaceID,
				AgentName:   agentName,
				SessionID:   sessionID,
			})
			if err != nil {
				release()
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
			if stopping {
				release()
				message := "The session is stopping. Retry Stop before sending another input"
				apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "session_stopping", message, nil))
				return
			}
			identity := "session-execution/" + access.workspaceID + "/" + agentName + "/" + sessionID
			_, finish, err := lockGatewayResource(r.Context(), s.db.locks, identity, true)
			release()
			if err != nil {
				apiutil.WriteError(w, r, mapGatewayStoreError("submit input", err))
				return
			}
			defer finish()
		}
	}

	if route.ID == "session.active" {
		identity := "session-status/" + access.workspaceID + "/" + agentName
		_, release, err := lockGatewayResource(r.Context(), s.db.control, identity, false)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		defer release()
	}

	ptyConnect := route.ID == "pty.connect"
	if r.Method != http.MethodGet || ptyConnect {
		if err := s.wakeAgent(r.Context(), access.namespace, agentName); err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("get agent", err))
			return
		}
	}
	target, err := s.openCodeTarget(r.Context(), access.namespace, agentName)
	if err != nil {
		// A ready Agent whose credential is not yet readable is still starting.
		_, reported := errors.AsType[*apiutil.APIError](err)
		if !reported && !errors.Is(err, errAgentNotFound) {
			err = apiutil.NewError(http.StatusServiceUnavailable, "agent_unavailable", "The agent is starting. Retry shortly", err)
		}
		apiutil.WriteError(w, r, mapGatewayStoreError("get agent", err))
		return
	}
	var releaseMetadata func()
	if route.ID == "session.get" {
		// A rename made while the Agent slept reaches it before the session is read.
		err := s.syncChatTitle(r.Context(), access, agentName, route.Params["sessionID"])
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			slog.WarnContext(r.Context(), "rename chat on Agent", "session", route.Params["sessionID"], "error", err)
		}
		// Read and persist the same snapshot under the cross-replica metadata lock.
		metadataKey := sessionMetadataKey(access.workspaceID, agentName, sessionID)
		q, release, err := lockGatewayResource(r.Context(), s.db.control, metadataKey, false)
		if err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("lock session metadata", err))
			return
		}
		releaseMetadata = sync.OnceFunc(release)
		defer releaseMetadata()
		r = r.WithContext(context.WithValue(r.Context(), gatewayLockKey{}, q))
	}
	if input {
		err := s.db.queries.GatewayMarkChatSessionBusy(r.Context(), gatewaydb.GatewayMarkChatSessionBusyParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agentName,
			SessionID:   sessionID,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	if ptyConnect {
		ctx := r.Context()
		wake := func() error { return s.wakeAgent(ctx, access.namespace, agentName) }
		w = ptyInput{ResponseWriter: w, wake: wake}
	}

	if route.ID == "event.subscribe" {
		s.streamOpenCodeEvents(w, r, target, access, agentName)
		return
	}

	if err := attributeOpenCodePrompt(r, route, auth); err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadRequest, "bad_request", "invalid OpenCode prompt", err))
		return
	}
	rawPath := strings.TrimPrefix(r.URL.EscapedPath(), prefix)
	modify := s.openCodeModifyResponse(r.Context(), route, target, auth, access.workspaceID, agentName)
	proxy := &httputil.ReverseProxy{
		BufferPool: &proxyBuffers,
		Transport:  openCodeTransport{next: s.agents.http.Transport, s: s},
		Rewrite: func(preq *httputil.ProxyRequest) {
			preq.Out.URL.Scheme = target.Scheme
			preq.Out.URL.Host = target.Host
			preq.Out.Host = target.Host
			preq.Out.URL.Path = path
			preq.Out.URL.RawPath = rawPath
			// the gateway terminates client auth. Upstream agent pods must
			// never receive caller credentials they do not verify.
			preq.Out.Header.Del("Proxy-Authorization")
			preq.Out.Header.Del("Cookie")
			password, _ := target.User.Password()
			preq.Out.SetBasicAuth(target.User.Username(), password)
			// The gateway validates browser origins. OpenCode sees a server
			// request because its allowlist does not include the public app.
			if pty {
				preq.Out.Header.Del("Origin")
			}
			// Let the transport negotiate and decode compression before
			// ModifyResponse reads session JSON for the sidebar catalog.
			preq.Out.Header.Del("Accept-Encoding")
			preq.SetXForwarded()
			preq.Out.Header.Set("X-Request-ID", requestID(preq.In))
		},
		ModifyResponse: func(resp *http.Response) error {
			if releaseMetadata != nil {
				defer releaseMetadata()
			}
			return modify(resp)
		},
		FlushInterval: -1,
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
			if _, ok := errors.AsType[*http.MaxBytesError](proxyErr); ok {
				message := "request body exceeds the maximum allowed size"
				apiutil.WriteError(rw, req, apiutil.NewError(http.StatusRequestEntityTooLarge, "request_too_large", message, proxyErr))
				return
			}
			if apiErr, ok := errors.AsType[*apiutil.APIError](proxyErr); ok {
				apiutil.WriteError(rw, req, apiErr)
				return
			}
			if errors.Is(proxyErr, errOpenCodeRefused) {
				message := "Agent refused the gateway's credential. Retry shortly"
				apiutil.WriteError(rw, req, apiutil.NewError(http.StatusBadGateway, apiutil.AgentUnreachableCode, message, proxyErr))
				return
			}
			if dialErr, ok := errors.AsType[*net.OpError](proxyErr); ok && dialErr.Op == "dial" {
				message := "Agent is not reachable"
				apiutil.WriteError(rw, req, apiutil.NewError(http.StatusBadGateway, apiutil.AgentUnreachableCode, message, proxyErr))
				return
			}
			apiutil.WriteError(rw, req, apiutil.NewError(http.StatusBadGateway, "proxy_error", "request failed", proxyErr))
		},
	}

	proxy.ServeHTTP(w, r)
}

// openCodeEvent holds the fields the gateway reads from every v2 event.
type openCodeEvent struct {
	Type     string                          `json:"type"`
	Location *gatewayapi.OpencodeLocationRef `json:"location"`
	Data     openCodeEventData               `json:"data"`
}

// openCodeSessionResponse is the native session.get response body.
type openCodeSessionResponse struct {
	Data gatewayapi.OpencodeSessionInfo `json:"data"`
}

// openCodeEventData holds the session an event belongs to, if any.
type openCodeEventData struct {
	SessionID string `json:"sessionID"`
}

// openCodeEventRead is one frame or error read from an Agent's event stream.
type openCodeEventRead struct {
	frame sse.Event
	err   error
}

// streamOpenCodeEvents relays the agent's event stream. v2 has one stream for
// every location, so Coding clients only receive their own checkout's events.
func (s *Service) streamOpenCodeEvents(w http.ResponseWriter, r *http.Request, target *url.URL, access resourceAccess, agentName string) {
	auth, _ := requestAuthState(r.Context())
	upstream := *target
	upstream.RawQuery = r.URL.RawQuery
	stream := upstream.JoinPath("api", "event")
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, stream.String(), nil)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	client := *s.agents.http
	client.Timeout = 0
	client.Transport = openCodeTransport{next: client.Transport, s: s}
	resp, err := client.Do(req)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadGateway, "event_failed", "Could not connect to agent events", err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	controller := http.NewResponseController(w)
	if err := controller.Flush(); err != nil {
		return
	}
	var directory string
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding {
		directory = path.Clean(r.URL.Query().Get(opencodeLocationQuery))
	}
	reads := make(chan openCodeEventRead)
	go func() {
		defer close(reads)
		for frame, err := range sse.Read(resp.Body, &sse.ReadConfig{MaxEventSize: opencodeProxyBodyLimitBytes}) {
			reads <- openCodeEventRead{frame, err}
		}
	}()
	// Closing the body ends a pending read and draining ends a pending send,
	// so the reader exits before this function returns.
	defer func() {
		resp.Body.Close()
		for range reads {
		}
	}()
	// Parsing drops upstream's heartbeat comments, and OpenCode clients
	// reconnect after 45 seconds without any bytes.
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	visible := make(map[string]bool)
	for {
		var frame sse.Event
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
				return
			}
			if err := controller.Flush(); err != nil {
				return
			}
			continue
		case next, ok := <-reads:
			if !ok || r.Context().Err() != nil {
				return
			}
			if next.err != nil {
				slog.ErrorContext(r.Context(), "read agent events", "agent", agentName, "error", next.err)
				return
			}
			frame = next.frame
		}
		var event openCodeEvent
		if err := json.Unmarshal([]byte(frame.Data), &event); err != nil {
			slog.ErrorContext(r.Context(), "decode agent event", "agent", agentName, "error", err)
			return
		}
		if directory != "" {
			show, err := s.codingEventVisible(r.Context(), access, agentName, directory, event, visible)
			if err != nil {
				slog.ErrorContext(r.Context(), "scope agent event", "agent", agentName, "error", err)
				return
			}
			if !show {
				continue
			}
		}
		sessionID := event.Data.SessionID
		var err error
		switch event.Type {
		case string(gatewayapi.SessionCreated), string(gatewayapi.SessionRenamed),
			string(gatewayapi.SessionMoved), string(gatewayapi.SessionMetadataUpdated),
			string(gatewayapi.SessionArchived), string(gatewayapi.SessionUnarchived):
			err = s.refreshOpenCodeSession(r.Context(), &upstream, access.workspaceID, agentName, sessionID)
			if errors.Is(err, pgx.ErrNoRows) {
				// Deleted sessions cannot be resurrected by delayed observations.
				continue
			}
		case string(gatewayapi.SessionDeleted):
			err = s.refreshOpenCodeSession(r.Context(), &upstream, access.workspaceID, agentName, sessionID)
			if errors.Is(err, pgx.ErrNoRows) {
				err = nil
			}
		case string(gatewayapi.SessionExecutionStarted), string(gatewayapi.SessionExecutionSucceeded),
			string(gatewayapi.SessionExecutionFailed), string(gatewayapi.SessionExecutionInterrupted):
			err = s.refreshOpenCodeStatus(r.Context(), &upstream, access.workspaceID, agentName)
		}
		if err != nil {
			slog.ErrorContext(r.Context(), "persist agent event", "agent", agentName, "session", sessionID, "error", err)
			return
		}
		if r.Context().Err() != nil {
			return
		}
		var message sse.Message
		message.AppendData(frame.Data)
		message.Type, err = sse.NewType(frame.Type)
		if err != nil {
			return
		}
		message.ID, err = sse.NewID(frame.LastEventID)
		if err != nil {
			return
		}
		if _, err := message.WriteTo(w); err != nil {
			return
		}
		if err := controller.Flush(); err != nil {
			return
		}
	}
}

// codingEventVisible keeps other checkouts out of a Coding stream. Session
// events without a location inherit the session's last observed location.
func (s *Service) codingEventVisible(ctx context.Context, access resourceAccess, agentName, directory string, event openCodeEvent, sessions map[string]bool) (bool, error) {
	sessionID := event.Data.SessionID
	if event.Location != nil {
		visible := event.Location.Directory == directory
		if sessionID != "" {
			sessions[sessionID] = visible
		}
		return visible, nil
	}
	if sessionID == "" {
		return true, nil
	}
	if visible, ok := sessions[sessionID]; ok {
		return visible, nil
	}
	row, err := s.resolveCodingSession(ctx, access, agentName, sessionID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	sessions[sessionID] = err == nil && "/home/agentz/"+row.CodingWorktree.Directory == directory
	return sessions[sessionID], nil
}

// refreshOpenCodeStatus reads runtime status after mutation and stream observations.
func (s *Service) refreshOpenCodeStatus(ctx context.Context, target *url.URL, workspaceID, agentName string) error {
	identity := "session-status/" + workspaceID + "/" + agentName
	_, release, err := lockGatewayResource(ctx, s.db.control, identity, false)
	if err != nil {
		return err
	}
	defer release()
	client, err := s.openCodeClient(target, agentName, s.agents.http)
	if err != nil {
		return err
	}
	result, err := client.SessionActiveWithResponse(ctx, agentName)
	if err != nil {
		return err
	}
	if result.JSON200 == nil {
		return fmt.Errorf("read active sessions: %s", result.Status())
	}
	return s.syncOpenCodeStatuses(ctx, result.JSON200.Data, workspaceID, agentName, codingDirectory(ctx, target))
}

// runningConfirmAfter is how long the mirror shows a turn running before the
// gateway asks its Agent, in case no reader saw the turn end.
const runningConfirmAfter = time.Minute

// runChatStatuses settles the turns that the mirror shows running and no
// reader has confirmed, such as prompts sent over the API or interrupted by
// sleep.
func (s *Service) runChatStatuses(ctx context.Context) {
	ticker := time.NewTicker(runningConfirmAfter)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if err := s.confirmChatStatuses(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "confirm chat statuses", "error", err)
		}
	}
}

func (s *Service) confirmChatStatuses(ctx context.Context) error {
	staleBefore := pgtype.Timestamptz{Time: time.Now().Add(-runningConfirmAfter), Valid: true}
	agents, err := s.db.queries.GatewayUnconfirmedRunningAgents(ctx, staleBefore)
	if err != nil {
		return err
	}
	for _, agent := range agents {
		err := s.confirmAgentStatuses(ctx, agent)
		if err != nil && !agentNotReady(err) && !errors.Is(err, errAgentNotFound) {
			slog.ErrorContext(ctx, "confirm agent chat statuses", "agent", agent.AgentName, "error", err)
		}
	}
	return nil
}

// confirmAgentStatuses syncs the mirror with the turns the Agent runs. A
// sleeping Agent runs none.
func (s *Service) confirmAgentStatuses(ctx context.Context, agent gatewaydb.GatewayUnconfirmedRunningAgentsRow) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	agt, err := s.kube.resolver.getAgent(ctx, agent.Namespace, agent.AgentName)
	if err != nil {
		return err
	}
	if status := agentStatus(agt); status != gatewayapi.SLEEPING {
		target, err := s.openCodeTarget(ctx, agent.Namespace, agent.AgentName)
		if err != nil {
			return err
		}
		return s.refreshOpenCodeStatus(ctx, target, agent.WorkspaceID, agent.AgentName)
	}
	identity := "session-status/" + agent.WorkspaceID + "/" + agent.AgentName
	_, release, err := lockGatewayResource(ctx, s.db.control, identity, false)
	if err != nil {
		return err
	}
	defer release()
	return s.syncOpenCodeStatuses(ctx, nil, agent.WorkspaceID, agent.AgentName, pgtype.Text{})
}

// codingDirectory is the caller's checkout relative to the agent home, or
// invalid outside Coding workspaces.
func codingDirectory(ctx context.Context, target *url.URL) pgtype.Text {
	auth, ok := requestAuthState(ctx)
	if !ok || auth.workspaceType != agentzv1alpha1.WorkspaceTypeCoding {
		return pgtype.Text{}
	}
	return pgtype.Text{
		String: strings.TrimPrefix(target.Query().Get(opencodeLocationQuery), "/home/agentz/"),
		Valid:  true,
	}
}

// syncOpenCodeStatuses records which sessions run. It removes sessions of
// other checkouts from active when directory is valid.
func (s *Service) syncOpenCodeStatuses(ctx context.Context, active map[string]gatewayapi.OpencodeSessionActive, workspaceID, agentName string, directory pgtype.Text) error {
	if directory.Valid && len(active) > 0 {
		auth, _ := requestAuthState(ctx)
		ids, err := s.db.queries.GatewayCodingSessionsInDirectory(ctx, gatewaydb.GatewayCodingSessionsInDirectoryParams{
			WorkspaceID: workspaceID,
			AgentName:   agentName,
			OwnerID:     auth.userID,
			Directory:   directory.String,
			SessionIds:  slices.Collect(maps.Keys(active)),
		})
		if err != nil {
			return err
		}
		visible := make(map[string]bool, len(ids))
		for _, id := range ids {
			visible[id] = true
		}
		maps.DeleteFunc(active, func(id string, _ gatewayapi.OpencodeSessionActive) bool { return !visible[id] })
	}
	err := s.db.queries.GatewaySyncAgentChatSessionStatuses(ctx, gatewaydb.GatewaySyncAgentChatSessionStatusesParams{
		CodingDirectory: directory,
		WorkspaceID:     workspaceID,
		AgentName:       agentName,
		RetrySessionIds: []string{},
		BusySessionIds:  slices.Collect(maps.Keys(active)),
	})
	if err != nil {
		return fmt.Errorf("sync chat session statuses: %w", err)
	}
	return nil
}

// replaceOpenCodeRequest keeps forwarded body framing consistent after typed edits.
func replaceOpenCodeRequest(r *http.Request, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if err := r.Body.Close(); err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	r.Header.Set("Content-Length", strconv.Itoa(len(raw)))
	return nil
}

// attributeOpenCodePrompt keeps actor and queue identity server-owned.
func attributeOpenCodePrompt(r *http.Request, route *opencodeRouteMatch, auth requestAuth) error {
	if r.Method != http.MethodPost || auth.actorID == "" {
		return nil
	}
	switch route.ID {
	case "session.prompt":
		var body gatewayapi.SessionPromptJSONRequestBody
		if err := apiutil.DecodeJSONBody(r, &body, false); err != nil {
			return err
		}
		body.Metadata = attributeMessage(body.Metadata, auth, "")
		return replaceOpenCodeRequest(r, body)
	case "session.synthetic":
		var body gatewayapi.SessionSyntheticJSONRequestBody
		if err := apiutil.DecodeJSONBody(r, &body, false); err != nil {
			return err
		}
		body.Metadata = attributeMessage(body.Metadata, auth, "")
		return replaceOpenCodeRequest(r, body)
	}
	return nil
}

func requestMessageActor(auth requestAuth) gatewayapi.MessageActor {
	actor := gatewayapi.MessageActor{
		Version: gatewayapi.MessageActorVersion1,
		Type:    auth.actorType,
		Id:      auth.actorID,
		Name:    cmp.Or(auth.actorName, auth.actorID),
	}
	// API keys identify their creator to the agent and other participants.
	// The request still retains the key actor for audit attribution.
	if auth.userID != "" && auth.actorType != requestActorSystem {
		actor.Type = requestActorUser
		actor.Id = auth.userID
		actor.Name = auth.userName
	}
	return actor
}

// attributeMessage replaces caller-supplied attribution in message metadata
// with the authenticated actor and the queued input, if any.
func attributeMessage(metadata *map[string]any, auth requestAuth, inputID string) *map[string]any {
	out := make(map[string]any)
	if metadata != nil {
		out = maps.Clone(*metadata)
	}
	delete(out, opencodeInputMetadataKey)
	delete(out, unprocessedStepsKey)
	delete(out, inputworkflow.RunMetadataKey)
	if inputID != "" {
		out[opencodeInputMetadataKey] = inputID
	}
	out[opencodeActorMetadataKey] = requestMessageActor(auth)
	return &out
}

// openCodeModifyResponse persists native mutations without changing their wire contracts.
func (s *Service) openCodeModifyResponse(ctx context.Context, route *opencodeRouteMatch, upstream *url.URL, auth requestAuth, workspaceID, agentName string) func(*http.Response) error {
	return func(resp *http.Response) error {
		stripOpenCodeCORSHeaders(resp)
		if resp.StatusCode == http.StatusSwitchingProtocols {
			if resp.Request.Header.Get("Sec-WebSocket-Protocol") == "agentz.pty" {
				resp.Header.Set("Sec-WebSocket-Protocol", "agentz.pty")
			}
			return nil
		}
		contentType := resp.Header.Get("Content-Type")
		if contentType == "text/event-stream" || strings.HasPrefix(contentType, "text/event-stream;") {
			return nil
		}

		// Upstream may already have committed when the client disconnects.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		target := *upstream
		target.RawQuery = resp.Request.URL.RawQuery
		sessionID := route.Params["sessionID"]
		success := resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices
		if _, ok := openCodeTicketConnects[route.ID]; ok {
			if !success || auth.actorType != requestActorAPIKey {
				return nil
			}
			return s.recordOpenCodeTicket(ctx, resp, route, auth, agentName)
		}
		if route.ID == "session.remove" && (success || resp.StatusCode == http.StatusNotFound) {
			err := s.refreshOpenCodeSession(ctx, &target, workspaceID, agentName, sessionID)
			if !errors.Is(err, pgx.ErrNoRows) {
				if err != nil {
					return err
				}
				return errors.New("OpenCode session still exists after deletion")
			}
			resp.Body.Close()
			resp.Body = http.NoBody
			resp.ContentLength = 0
			resp.Header.Del("Content-Length")
			resp.Header.Del("Content-Type")
			resp.StatusCode = http.StatusNoContent
			resp.Status = "204 No Content"
			return nil
		}
		if !success {
			// Mutations can commit before reporting an error.
			refresh := route.Method != http.MethodGet || resp.StatusCode == http.StatusNotFound
			if sessionID != "" && refresh {
				err := s.refreshOpenCodeSession(ctx, &target, workspaceID, agentName, sessionID)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
			return nil
		}
		if route.ID == "project.list" && auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding {
			directory := target.Query().Get(opencodeLocationQuery)
			projects, err := decodeOpenCodeResponse[[]gatewayapi.OpencodeProject](resp)
			if err != nil {
				return err
			}
			visible := projects[:0]
			for _, project := range projects {
				if project.Canonical == directory || slices.Contains(project.Sandboxes, directory) {
					project.Canonical = directory
					project.Sandboxes = []string{}
					visible = append(visible, project)
				}
			}
			return replaceOpenCodeResponse(resp, visible)
		}
		switch route.ID {
		case "session.create":
			result, err := gatewayapi.ParseSessionCreateResp(resp)
			if err != nil {
				return err
			}
			resp.Body = io.NopCloser(bytes.NewReader(result.Body))
			if result.JSON200 == nil {
				return errors.New("OpenCode returned an invalid session")
			}
			sessionID = result.JSON200.Data.Id
		case "session.fork":
			result, err := gatewayapi.ParseSessionForkResp(resp)
			if err != nil {
				return err
			}
			resp.Body = io.NopCloser(bytes.NewReader(result.Body))
			if result.JSON200 == nil {
				return errors.New("OpenCode returned an invalid session")
			}
			sessionID = result.JSON200.Data.Id
		case "session.list":
			result, err := decodeOpenCodeResponse[gatewayapi.OpencodeSessionsResponse](resp)
			if err != nil {
				return err
			}
			return s.refreshListedSessions(ctx, &target, workspaceID, agentName, result.Data)
		case "session.active":
			result, err := gatewayapi.ParseSessionActiveResp(resp)
			if err != nil {
				return err
			}
			if result.JSON200 == nil {
				return errors.New("invalid active sessions response")
			}
			err = s.syncOpenCodeStatuses(ctx, result.JSON200.Data, workspaceID, agentName, codingDirectory(ctx, &target))
			if err != nil {
				return err
			}
			return replaceOpenCodeResponse(resp, result.JSON200)
		}
		if sessionID == "" {
			return nil
		}
		// Transcript reads do not need another metadata request.
		if route.Method == http.MethodGet && route.ID != "session.get" {
			return nil
		}
		var err error
		switch route.ID {
		case "session.get":
			var result openCodeSessionResponse
			result, err = decodeOpenCodeResponse[openCodeSessionResponse](resp)
			if err == nil {
				err = s.persistSession(ctx, workspaceID, agentName, sessionID, result.Data)
			}
		default:
			err = s.refreshOpenCodeSession(ctx, &target, workspaceID, agentName, sessionID)
		}
		// Interrupting an already removed native session is successful. Do not
		// turn that idempotent cleanup into a persistence failure.
		if errors.Is(err, pgx.ErrNoRows) && route.ID == "session.interrupt" {
			return nil
		}
		if err != nil {
			message := fmt.Sprintf(
				"Could not save the workspace record for session %s. Read this session to retry persistence before creating another.",
				sessionID,
			)
			return apiutil.NewError(http.StatusBadGateway, "session_persistence_failed", message, err)
		}
		if err := s.recordOpenCodePrompt(ctx, route, auth, workspaceID, agentName); err != nil {
			return err
		}
		// An input's turn can still read idle here, which would undo the busy
		// mark its admission made.
		if route.Method == http.MethodPost && !openCodeInput(route.ID) {
			return s.refreshOpenCodeStatus(ctx, &target, workspaceID, agentName)
		}
		return nil
	}
}

// openCodeInput reports whether a route asks the agent to run.
func openCodeInput(routeID string) bool {
	switch routeID {
	case "session.prompt", "session.synthetic", "session.command", "session.shell":
		return true
	}
	return false
}

func (s *Service) recordOpenCodePrompt(ctx context.Context, route *opencodeRouteMatch, auth requestAuth, workspaceID, agentName string) error {
	if route.Method != http.MethodPost || auth.actorType == requestActorSystem || !openCodeInput(route.ID) {
		return nil
	}
	err := s.db.queries.GatewayTouchChatSessionParticipant(ctx, gatewaydb.GatewayTouchChatSessionParticipantParams{
		WorkspaceID: workspaceID,
		AgentName:   agentName,
		SessionID:   route.Params["sessionID"],
		UserID:      auth.userID,
		MessagedAt:  pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
	})
	if err != nil {
		return fmt.Errorf("record chat session participant: %w", err)
	}
	return nil
}

func sessionMetadataKey(workspace, agent, id string) string {
	return "session-metadata/" + workspace + "/" + agent + "/" + id
}

func (s *Service) refreshListedSessions(ctx context.Context, target *url.URL, workspace, agent string, sessions []gatewayapi.OpencodeSessionInfo) error {
	if len(sessions) == 0 {
		return nil
	}
	pending := make(map[string]gatewayapi.OpencodeSessionInfo, len(sessions))
	for _, session := range sessions {
		pending[session.Id] = session
	}
	auth, _ := requestAuthState(ctx)
	directory := codingDirectory(ctx, target)
	rows, err := s.db.queries.GatewaySessionMetadata(ctx, gatewaydb.GatewaySessionMetadataParams{
		WorkspaceID: workspace,
		AgentName:   agent,
		SessionIds:  slices.Collect(maps.Keys(pending)),
		OwnerID:     auth.userID,
		Directory:   directory.String,
	})
	if err != nil {
		return err
	}
	for _, row := range rows {
		session := pending[row.SessionID]
		elsewhere := directory.String == "" || session.Location.Directory != "/home/agentz/"+directory.String
		if directory.Valid && elsewhere {
			continue
		}
		params := sessionParams(workspace, agent, gatewaydb.ChatSessionKindChat, session)
		unchanged := params.ParentSessionID == row.ParentSessionID && params.Title == row.Title &&
			params.SourceCreatedAt.Time.Equal(row.SourceCreatedAt.Time) && !params.SourceUpdatedAt.Time.After(row.SourceUpdatedAt.Time)
		if unchanged {
			delete(pending, row.SessionID)
		}
	}
	// A changed list entry may predate a concurrent rename or deletion. Only
	// refresh it from the agent after acquiring its own metadata lock.
	group, refreshCtx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for _, session := range sessions {
		if _, ok := pending[session.Id]; !ok {
			continue
		}
		delete(pending, session.Id)
		if refreshCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			err := s.refreshOpenCodeSession(refreshCtx, target, workspace, agent, session.Id)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *Service) refreshOpenCodeSession(ctx context.Context, target *url.URL, workspaceID, agentName, sessionID string) error {
	identity := sessionMetadataKey(workspaceID, agentName, sessionID)
	_, release, err := lockGatewayResource(ctx, s.db.control, identity, false)
	if err != nil {
		return err
	}
	defer release()
	client, err := s.openCodeClient(target, agentName, s.agents.http)
	if err != nil {
		return err
	}
	result, err := client.SessionGetWithResponse(ctx, agentName, sessionID)
	if err != nil {
		return fmt.Errorf("refresh OpenCode session: %w", err)
	}
	if result.JSON404 != nil && result.JSON404.UnderscoreTag == gatewayapi.SessionNotFoundError {
		namespace, err := tenantNamespace(ctx)
		if err != nil {
			return err
		}
		err = s.db.queries.GatewayDeleteChatSession(ctx, gatewaydb.GatewayDeleteChatSessionParams{
			WorkspaceID:     workspaceID,
			AgentName:       agentName,
			SessionID:       pgtype.Text{String: sessionID, Valid: true},
			TenantNamespace: namespace,
		})
		if err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if result.JSON200 == nil {
		return fmt.Errorf("refresh OpenCode session: unexpected status %s", result.Status())
	}
	return s.persistSession(ctx, workspaceID, agentName, sessionID, result.JSON200.Data)
}

func (s *Service) persistSession(ctx context.Context, workspaceID, agentName, sessionID string, session gatewayapi.OpencodeSessionInfo) error {
	if session.Id == "" || session.Id != sessionID {
		return errors.New("OpenCode returned a different session")
	}
	kind := gatewaydb.ChatSessionKindChat
	if auth, ok := requestAuthState(ctx); ok && auth.actorType == requestActorSystem {
		kind = gatewaydb.ChatSessionKindWorkflowRun
	}
	return s.storeOpenCodeSession(ctx, workspaceID, agentName, kind, session)
}

func sessionParams(workspaceID, agentName string, kind gatewaydb.ChatSessionKind, session gatewayapi.OpencodeSessionInfo) gatewaydb.GatewayUpsertChatSessionParams {
	var parentID pgtype.Text
	if session.ParentID != nil {
		parentID = pgtype.Text{String: *session.ParentID, Valid: true}
	}
	created := time.UnixMilli(int64(session.Time.Created)).UTC()
	// OpenCode titles a session only after its first turn.
	title := "New chat"
	if session.Title != nil && strings.TrimSpace(*session.Title) != "" {
		title = *session.Title
	}
	return gatewaydb.GatewayUpsertChatSessionParams{
		WorkspaceID:     workspaceID,
		AgentName:       agentName,
		SessionID:       session.Id,
		ParentSessionID: parentID,
		Title:           title,
		Kind:            kind,
		Status:          gatewaydb.ChatSessionStatusIdle,
		SourceCreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
		SourceUpdatedAt: pgtype.Timestamptz{
			Time:  time.UnixMilli(int64(session.Time.Updated)),
			Valid: true,
		},
	}
}

func (s *Service) storeOpenCodeSession(ctx context.Context, workspaceID, agentName string, kind gatewaydb.ChatSessionKind, session gatewayapi.OpencodeSessionInfo) error {
	auth, _ := requestAuthState(ctx)
	userCodingSession := auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding &&
		auth.actorType != requestActorSystem
	params := sessionParams(workspaceID, agentName, kind, session)
	if !userCodingSession {
		return s.db.queries.GatewayUpsertChatSession(ctx, params)
	}
	tx, err := s.db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	q := gatewaydb.New(tx)

	tree, err := q.GatewayOwnedCodingDirectory(ctx, gatewaydb.GatewayOwnedCodingDirectoryParams{
		WorkspaceID: workspaceID,
		AgentName:   agentName,
		OwnerID:     auth.userID,
		Directory:   strings.TrimPrefix(session.Location.Directory, "/home/agentz/"),
	})
	if err != nil {
		return err
	}
	if tree.Deleting || !tree.Ready {
		return errors.New("checkout is unavailable")
	}
	if session.ParentID == nil {
		// Lock before the insertion statement so concurrent first bindings
		// see each other when deciding whether revert is still safe.
		if err := q.GatewayLockCodingWorktree(ctx, tree.ID); err != nil {
			return err
		}
		err = q.GatewayBindCodingSession(ctx, gatewaydb.GatewayBindCodingSessionParams{
			ID:          uuid.NewString(),
			WorkspaceID: workspaceID,
			AgentName:   agentName,
			WorktreeID:  tree.ID,
			SessionID:   pgtype.Text{String: session.Id, Valid: true},
		})
		if err != nil {
			return err
		}
	}
	err = q.GatewayUpsertChatSession(ctx, params)
	if err != nil {
		return fmt.Errorf("store OpenCode session: %w", err)
	}
	return tx.Commit(ctx)
}

// replaceOpenCodeResponse updates framing when ownership filtering changes JSON.
func replaceOpenCodeResponse(resp *http.Response, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	resp.ContentLength = int64(len(raw))
	resp.Header.Set("Content-Length", strconv.Itoa(len(raw)))
	return nil
}

func decodeOpenCodeResponse[T any](resp *http.Response) (T, error) {
	var value T
	raw, err := io.ReadAll(io.LimitReader(resp.Body, opencodeProxyBodyLimitBytes+1))
	if err != nil {
		return value, fmt.Errorf("read response: %w", err)
	}
	if len(raw) > opencodeProxyBodyLimitBytes {
		return value, errors.New("response exceeds catalog limit")
	}
	if err := resp.Body.Close(); err != nil {
		return value, fmt.Errorf("close response: %w", err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	resp.ContentLength = int64(len(raw))
	err = json.Unmarshal(raw, &value)
	return value, err
}

// stripOpenCodeCORSHeaders removes upstream CORS headers so the gateway writes
// a single browser-facing policy.
func stripOpenCodeCORSHeaders(resp *http.Response) {
	resp.Header.Del("Access-Control-Allow-Credentials")
	resp.Header.Del("Access-Control-Allow-Headers")
	resp.Header.Del("Access-Control-Allow-Methods")
	resp.Header.Del("Access-Control-Allow-Origin")
	resp.Header.Del("Access-Control-Expose-Headers")
	resp.Header.Del("Access-Control-Max-Age")
}

func matchOpenCodeRoute(method, path string) (*opencodeRouteMatch, bool) {
	rctx := chi.NewRouteContext()
	if opencodeRouteMatcher.Match(rctx, method, path) {
		params := make(map[string]string, len(rctx.URLParams.Keys))
		for i, key := range rctx.URLParams.Keys {
			params[key] = rctx.URLParams.Values[i]
		}
		route := opencodeRouteIndex[opencodeRouteKey{method: method, path: rctx.RoutePattern()}]
		return &opencodeRouteMatch{
			Method:    method,
			Path:      route.Path,
			ID:        route.ID,
			Operation: route.Operation,
			Params:    params,
		}, false
	}

	for _, route := range opencodeRoutes {
		if route.Method == method {
			continue
		}
		rctx = chi.NewRouteContext()
		if opencodeRouteMatcher.Match(rctx, route.Method, path) {
			return nil, true
		}
	}

	return nil, false
}

// openCodeCredential is the cached OpenCode password of one Agent.
type openCodeCredential struct {
	agent    *agentzv1alpha1.Agent
	password string
}

// openCodeTarget addresses an Agent's OpenCode server as its Basic auth user.
// Passwords are cached by server address and reread when the server refuses
// one. The Agent UID tells a recreated Agent apart.
func (s *Service) openCodeTarget(ctx context.Context, namespace, agentName string) (*url.URL, error) {
	resolved, err := s.kube.resolver.resolveAgent(ctx, namespace, agentName)
	if err != nil {
		return nil, err
	}
	password, err := s.agents.password(ctx, s.kube.client, resolved)
	if err != nil {
		return nil, err
	}
	return &url.URL{
		Scheme: "http",
		Host:   resolved.Target,
		User:   url.UserPassword(opencodeUser, password),
	}, nil
}

func (a *agentConnections) password(ctx context.Context, reader ctrlclient.Reader, resolved *resolvedAgent) (string, error) {
	if cached := a.cached(resolved); cached != "" {
		return cached, nil
	}
	return a.load(ctx, reader, resolved, "")
}

func (a *agentConnections) cached(resolved *resolvedAgent) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	cached := a.passwords[resolved.Target]
	if cached.agent == nil || cached.agent.UID != resolved.Agent.UID {
		return ""
	}
	return cached.password
}

// load reads the Agent's password from its Secret, unless the cache already
// holds one other than refused.
func (a *agentConnections) load(ctx context.Context, reader ctrlclient.Reader, resolved *resolvedAgent, refused string) (string, error) {
	agent := resolved.Agent
	result := a.loads.DoChan(resolved.Target+"/"+string(agent.UID), func() (any, error) {
		if cached := a.cached(resolved); cached != "" && cached != refused {
			return cached, nil
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		var secret corev1.Secret
		key := types.NamespacedName{
			Namespace: agent.Namespace,
			Name:      agent.Name + agentzv1alpha1.OpenCodeSecretSuffix,
		}
		if err := reader.Get(ctx, key, &secret); err != nil {
			return nil, fmt.Errorf("get OpenCode credential: %w", err)
		}
		password := string(secret.Data[agentzv1alpha1.OpenCodePasswordKey])
		if !metav1.IsControlledBy(&secret, agent) || password == "" {
			return nil, errors.New("OpenCode credential is not ready")
		}
		a.mu.Lock()
		if a.passwords == nil {
			a.passwords = make(map[string]openCodeCredential)
		}
		a.passwords[resolved.Target] = openCodeCredential{agent: agent, password: password}
		a.mu.Unlock()
		return password, nil
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case value := <-result:
		if value.Err != nil {
			return "", value.Err
		}
		return value.Val.(string), nil
	}
}

// errOpenCodeRefused reports an OpenCode server that refused the gateway's
// password for its Agent. The caller's own credential was accepted, so this is
// never the caller's 401.
var errOpenCodeRefused = errors.New("OpenCode refused the Agent password")

// refreshPassword rereads the password of the Agent served at host after the
// server refused it.
func (a *agentConnections) refreshPassword(ctx context.Context, reader ctrlclient.Reader, host, refused string) (string, error) {
	a.mu.Lock()
	agent := a.passwords[host].agent
	a.mu.Unlock()
	if agent == nil {
		return "", errors.New("no cached password to refresh")
	}
	return a.load(ctx, reader, &resolvedAgent{Target: host, Agent: agent}, refused)
}

// openCodeTransport answers a refused Agent password by rereading the Agent's
// Secret, which rotation may have changed, and replaying the request once.
// A request it cannot replay, or a second refusal, fails with
// errOpenCodeRefused.
type openCodeTransport struct {
	next http.RoundTripper
	s    *Service
}

// RoundTrip forwards req and retries it once with a reread password.
func (t openCodeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	next := cmp.Or[http.RoundTripper](t.next, http.DefaultTransport)
	resp, err := next.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	resp.Body.Close()
	_, refused, _ := req.BasicAuth()
	password, err := t.s.agents.refreshPassword(req.Context(), t.s.kube.client, req.URL.Host, refused)
	if err != nil {
		return nil, errors.Join(errOpenCodeRefused, err)
	}
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	if !replayable {
		return nil, errOpenCodeRefused
	}
	retry := req.Clone(req.Context())
	if req.GetBody != nil {
		if retry.Body, err = req.GetBody(); err != nil {
			return nil, err
		}
	}
	retry.SetBasicAuth(opencodeUser, password)
	resp, err = next.RoundTrip(retry)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	resp.Body.Close()
	return nil, errOpenCodeRefused
}

// openCodeClient calls the agent at target through the generated gateway
// routes, which mirror the native ones under the agent prefix.
func (s *Service) openCodeClient(target *url.URL, agentName string, httpClient *http.Client) (*gatewayapi.ClientWithResponses, error) {
	client := *httpClient
	client.Transport = openCodeTransport{next: client.Transport, s: s}
	stripPrefix := func(_ context.Context, req *http.Request) error {
		req.URL.Path = strings.TrimPrefix(req.URL.Path, opencodePrefix+"/"+agentName)
		return nil
	}
	options := []gatewayapi.ClientOption{gatewayapi.WithHTTPClient(&client), gatewayapi.WithRequestEditorFn(stripPrefix)}
	return gatewayapi.NewClientWithResponses(target.String(), options...)
}

// ptyWebsocketAuth carries a browser bearer in the WebSocket handshake rather
// than the URL. It is removed before proxying and uses the normal live grants.
func (s *Service) ptyWebsocketAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			// Pages cannot replay a ticket the way they replay ambient
			// credentials, so credential-less ticketed upgrades skip the
			// origin check.
			if _, _, ticketed := openCodeTicket(r); ticketed {
				next.ServeHTTP(w, r)
				return
			}
			allowed := slices.Contains(s.cfg.AllowedWebOrigins, r.Header.Get("Origin"))
			if !allowed {
				apiutil.WriteError(w, r, resourceForbidden(errors.New("WebSocket origin is not allowed")))
				return
			}
			for protocol := range strings.SplitSeq(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
				token, ok := strings.CutPrefix(strings.TrimSpace(protocol), "agentz.bearer.")
				if ok {
					r.Header.Set("Authorization", "Bearer "+token)
				}
			}
			r.Header.Set("Sec-WebSocket-Protocol", "agentz.pty")
		}
		next.ServeHTTP(w, r)
	})
}
