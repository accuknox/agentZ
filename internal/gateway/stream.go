package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

// A stream is what a watch endpoint sends as server-sent events.
type stream struct {
	// update sends whatever changed since its last call. It runs when the
	// stream opens and after every wake, or after the delay it returns if
	// nothing wakes it sooner. Zero waits for a wake. io.EOF ends the stream
	// quietly.
	update func(ctx context.Context, out sseWriter) (time.Duration, error)
	// recheck, if set, must keep passing for the stream to stay open. It
	// runs before every keep-alive.
	recheck func(ctx context.Context) *apiutil.APIError
}

type sseWriter struct {
	ctx context.Context
	w   http.ResponseWriter
}

// send writes one event. An empty name sends a message event.
func (e sseWriter) send(name string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := e.ctx.Err(); err != nil {
		return err
	}
	if name != "" {
		if _, err := fmt.Fprintf(e.w, "event: %s\n", name); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(e.w, "data: %s\n\n", raw); err != nil {
		return err
	}
	return http.NewResponseController(e.w).Flush()
}

func (e sseWriter) keepAlive() error {
	if _, err := fmt.Fprint(e.w, ": keep-alive\n\n"); err != nil {
		return err
	}
	return http.NewResponseController(e.w).Flush()
}

// serveStream serves server-sent events while the caller's login session
// stays live. open authorizes the request and subscribes to wakes under that
// binding, so a revocation cannot slip in between. Subscriptions end with the
// request's context.
func (s *Service) serveStream(w http.ResponseWriter, r *http.Request, open func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError)) {
	ctx, cancel, apiErr := s.authorizeStream(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	defer cancel()
	wake := make(chan struct{}, 1)
	st, apiErr := open(r.WithContext(ctx), wake)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if ctx.Err() != nil {
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	out := sseWriter{ctx, w}
	controller := http.NewResponseController(w)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = controller.SetWriteDeadline(time.Now())
		close(done)
	})
	defer func() {
		if !stop() {
			<-done
			_ = controller.SetWriteDeadline(time.Time{})
		}
	}()
	// The first event can be far off.
	if err := controller.Flush(); err != nil {
		return
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	refresh := time.NewTimer(0)
	defer refresh.Stop()
	update := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		next, err := st.update(ctx, out)
		refresh.Stop()
		if next > 0 {
			refresh.Reset(next)
		}
		return err
	}
	err := update()
	for err == nil {
		select {
		case <-ctx.Done():
			return
		case <-s.ctx.Done():
			return
		case <-wake:
			err = update()
		case <-refresh.C:
			err = update()
		case <-heartbeat.C:
			if st.recheck != nil && st.recheck(ctx) != nil {
				return
			}
			err = out.keepAlive()
		}
	}
	if ctx.Err() == nil && !errors.Is(err, io.EOF) {
		apiutil.RecordRequestError(w, "internal_error", err)
	}
}

// invalidations sends a new revision on every update, telling readers to
// refetch.
func invalidations(event func(revision string) any) func(context.Context, sseWriter) (time.Duration, error) {
	var revision uint64
	return func(_ context.Context, out sseWriter) (time.Duration, error) {
		err := out.send("", event(strconv.FormatUint(revision, 10)))
		revision++
		return 0, err
	}
}

// snapshots sends the whole list on every update that changes it.
func snapshots[T any](list func(context.Context) ([]T, error), event func([]T) any) func(context.Context, sseWriter) (time.Duration, error) {
	var sent []T
	started := false
	return func(ctx context.Context, out sseWriter) (time.Duration, error) {
		items, err := list(ctx)
		if err != nil || started && reflect.DeepEqual(sent, items) {
			return 0, err
		}
		sent, started = items, true
		return 0, out.send("", event(items))
	}
}

// sentItems remembers what a stream sent for each key.
type sentItems[T any] map[string]sentItem[T]

type sentItem[T any] struct {
	item T
	raw  string
}

// sendChanges starts with a full list, then sends only removals and changed rows.
func (sent *sentItems[T]) sendChanges(out sseWriter, items []T, key func(T) string, event func([]T) any) error {
	if *sent == nil {
		*sent = make(sentItems[T], len(items))
		if len(items) == 0 {
			return out.send("", event([]T{}))
		}
	}
	changed, err := sent.changed(items, key)
	if err != nil {
		return err
	}
	current := make(map[string]struct{}, len(items))
	for _, item := range items {
		current[key(item)] = struct{}{}
	}
	var deleted []T
	for k, prev := range *sent {
		if _, ok := current[k]; !ok {
			deleted = append(deleted, prev.item)
			delete(*sent, k)
		}
	}
	if len(deleted) != 0 {
		if err := out.send("DELETE", event(deleted)); err != nil {
			return err
		}
	}
	if len(changed) == 0 {
		return nil
	}
	return out.send("", event(changed))
}

// changed returns the items that differ from what was sent for their keys,
// and remembers them as sent.
func (sent sentItems[T]) changed(items []T, key func(T) string) ([]T, error) {
	var changed []T
	for _, item := range items {
		raw, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		k := key(item)
		if prev, ok := sent[k]; ok && prev.raw == string(raw) {
			continue
		}
		sent[k] = sentItem[T]{item: item, raw: string(raw)}
		changed = append(changed, item)
	}
	return changed, nil
}

// forget returns what was sent for key, if anything, and forgets it.
func (sent sentItems[T]) forget(key string) (T, bool) {
	item, ok := sent[key]
	delete(sent, key)
	return item.item, ok
}

// nudge wakes a stream without blocking. A pending wake already covers it.
func nudge(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

// Requests capture the listener's authority before middleware checks permissions.
// Rotating it cancels established streams and invalidates checks still in flight.
type streamAuthority struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (s *streamHub) resetAuthority(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	if previous := s.authority.Swap(&streamAuthority{ctx, cancel}); previous != nil {
		previous.cancel()
	}
}

// authorizeStream binds browser streams to their live login session. Other
// bearers retain their expiry. Authority changes reconnect all streams.
func (s *Service) authorizeStream(ctx context.Context) (context.Context, context.CancelFunc, *apiutil.APIError) {
	auth, _ := requestAuthState(ctx)
	deadline := auth.apiKeyExpiry
	if auth.claims != nil && auth.claims.ExpiresAt != nil {
		deadline = auth.claims.ExpiresAt.Time
	}
	browser := auth.claims != nil && auth.claims.BrowserSessionID != ""
	var revoked chan struct{}
	if browser {
		// Subscribe before reading the session so a concurrent logout cannot be missed.
		revoked = make(chan struct{}, 1)
		session := fmt.Sprintf("%x", sha256.Sum256([]byte(auth.claims.BrowserSessionID)))
		s.streams.revocations.subscribe(ctx, session, revoked)
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		expiry, err := s.db.queries.GatewayGetBrowserSessionExpiry(checkCtx, gatewaydb.GatewayGetBrowserSessionExpiryParams{
			ID:     auth.claims.BrowserSessionID,
			UserID: auth.claims.UserID,
		})
		cancel()
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, apiutil.Unauthorized("Browser session has expired", err)
		}
		if err != nil {
			return nil, nil, apiutil.NewError(
				http.StatusServiceUnavailable,
				"authorization_unavailable",
				"Stream authorization is unavailable",
				err,
			)
		}
		deadline = expiry
	}
	if auth.authority == nil || auth.authority != s.streams.authority.Load() {
		return nil, nil, apiutil.NewError(
			http.StatusServiceUnavailable,
			"authorization_unavailable",
			"Stream authorization is unavailable",
			nil,
		)
	}
	var cancel context.CancelFunc
	switch {
	case deadline.IsZero():
		ctx, cancel = context.WithCancel(ctx)
	default:
		ctx, cancel = context.WithDeadline(ctx, deadline)
	}
	stop := context.AfterFunc(auth.authority.ctx, cancel)
	if browser {
		go func() {
			select {
			case <-ctx.Done():
			case <-revoked:
				cancel()
			}
		}()
	}
	return ctx, func() { stop(); cancel() }, nil
}

func (s *Service) runStreamNotifications(ctx context.Context) {
	for {
		err := s.listenForStreamNotifications(ctx)
		if ctx.Err() != nil {
			return
		}
		slog.ErrorContext(ctx, "listen for stream notifications", slog.Any("err", err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *Service) listenForStreamNotifications(ctx context.Context) error {
	conn, err := s.db.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire postgres notification connection: %w", err)
	}
	defer conn.Release()

	queries := gatewaydb.New(conn.Conn())
	if err := queries.GatewayListenChatSessions(ctx); err != nil {
		return fmt.Errorf("listen for postgres stream notifications: %w", err)
	}
	if err := queries.GatewayListenStreamAuthorization(ctx); err != nil {
		return fmt.Errorf("listen for stream authorization changes: %w", err)
	}
	if err := queries.GatewayListenCoding(ctx); err != nil {
		return err
	}
	if err := queries.GatewayListenExternalAgents(ctx); err != nil {
		return err
	}
	if err := queries.GatewayListenClusters(ctx); err != nil {
		return err
	}
	if err := queries.GatewayListenClusterHealth(ctx); err != nil {
		return err
	}
	// A cluster may have been disconnected while nothing was listening.
	s.clusters.Recheck(ctx)
	s.streams.resetAuthority(ctx)
	defer func() { s.streams.authority.Swap(nil).cancel() }()
	nudge(s.delegation.wake)
	s.chat.policiesDirty.Store(true)
	nudge(s.chat.expiryWake)
	for {
		notification, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return fmt.Errorf("wait for postgres stream notification: %w", err)
		}
		switch notification.Channel {
		case "agentz_stream_authorization":
			if session, ok := strings.CutPrefix(notification.Payload, "session:"); ok {
				s.streams.revocations.publish(session)
				continue
			}
			s.streams.resetAuthority(ctx)
			nudge(s.delegation.wake)
		case "agentz_clusters":
			installation, err := uuid.Parse(notification.Payload)
			if err != nil {
				return fmt.Errorf("parse cluster notification: %w", err)
			}
			// A slow database must not hold up every other subscriber.
			go s.clusters.Recheck(ctx, installation)
			s.streams.clusters.publish(notification.Payload)
		case "agentz_cluster_health":
			s.streams.clusters.publish(notification.Payload)
		case "agentz_coding":
			s.streams.coding.publish(notification.Payload)
		case "agentz_external_agents":
			s.streams.externalAgents.publish(notification.Payload)
			nudge(s.delegation.wake)
		case "agentz_chat_sessions":
			if notification.Payload == "" {
				s.chat.policiesDirty.Store(true)
				nudge(s.chat.expiryWake)
			}
			s.streams.chat.publish(notification.Payload)
		}
	}
}

// topicEvents signals the streams subscribed to a key when it changes.
// Publishing a key without "/" signals every key under it too.
type topicEvents struct {
	mu       sync.Mutex
	watchers map[string]map[chan<- struct{}]struct{}
}

// subscribe signals wake on every publish to key until ctx ends.
func (e *topicEvents) subscribe(ctx context.Context, key string, wake chan<- struct{}) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.watchers == nil {
		e.watchers = make(map[string]map[chan<- struct{}]struct{})
	}
	if e.watchers[key] == nil {
		e.watchers[key] = make(map[chan<- struct{}]struct{})
	}
	e.watchers[key][wake] = struct{}{}
	context.AfterFunc(ctx, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		delete(e.watchers[key], wake)
		if len(e.watchers[key]) == 0 {
			delete(e.watchers, key)
		}
	})
}

func (e *topicEvents) publish(scope string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	broadcast := !strings.Contains(scope, "/")
	for key, watchers := range e.watchers {
		if key != scope && (!broadcast || !strings.HasPrefix(key, scope+"/")) {
			continue
		}
		for wake := range watchers {
			nudge(wake)
		}
	}
}
