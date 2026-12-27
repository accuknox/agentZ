package gateway

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/native"
	"github.com/accuknox/agentz/internal/runtime"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type nativeEndpoint struct {
	s *Service
	url.URL
	ref          *pb.AgentRef
	browser      *pb.BrowserCall
	localBrowser *api.Agent
	external     bool
}

func (s *Service) nativeEndpoint(ctx context.Context, a resourceAccess, name string) (*nativeEndpoint, error) {
	if a.installationID == "" {
		target, err := s.openCodeTarget(ctx, a.namespace, name)
		if err != nil {
			return nil, err
		}
		return &nativeEndpoint{s: s, URL: *target}, nil
	}
	ref, apiErr := s.agentRef(ctx, a, name)
	if apiErr != nil {
		return nil, apiErr
	}
	return &nativeEndpoint{s: s, ref: ref, URL: url.URL{Scheme: "http", Host: "opencode"}}, nil
}

func (s *Service) remoteAgentClient(ctx context.Context, a resourceAccess, name string) (*gatewayapi.ClientWithResponses, error) {
	target, err := s.nativeEndpoint(ctx, a, name)
	if err != nil {
		return nil, err
	}
	return target.client(name)
}

func (e *nativeEndpoint) client(agent string) (*gatewayapi.ClientWithResponses, error) {
	strip := func(_ context.Context, r *http.Request) error {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, opencodePrefix+"/"+agent)
		return nil
	}
	return gatewayapi.NewClientWithResponses("http://opencode", gatewayapi.WithHTTPClient(e), gatewayapi.WithRequestEditorFn(strip))
}

func (e *nativeEndpoint) Do(req *http.Request) (*http.Response, error) { return e.RoundTrip(req) }

func (e *nativeEndpoint) RoundTrip(req *http.Request) (*http.Response, error) {
	open := &pb.InteractiveOpen{Agent: e.ref}
	if strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
		open.Upgrade = &pb.WebSocketHandshake{
			Key:     req.Header.Get("Sec-WebSocket-Key"),
			Version: req.Header.Get("Sec-WebSocket-Version"),
		}
	}
	if e.browser != nil {
		open.Service = &pb.InteractiveOpen_Browser{Browser: e.browser}
	} else {
		m, _ := native.Resolve(req.Method, req.URL.Path)
		if m == nil {
			return nil, native.ErrArgument
		}
		call := m.Call(req)
		call.ExternalClient = e.external
		open.Service = &pb.InteractiveOpen_Native{Native: call}
	}
	var resp *http.Response
	var err error
	if e.ref.GetScope().GetInstallationId() != "" {
		resp, err = e.s.remoteInteractive(req, open)
	} else {
		resp, err = e.hosted(req, open)
	}
	if err != nil {
		auth, _ := requestAuthState(req.Context())
		if req.Context().Err() != nil && auth.authority != nil && auth.authority.ctx.Err() != nil {
			return nil, apiutil.NewError(503, "authorization_unavailable", "Permissions changed while connecting. Try again.", err)
		}
		return nil, err
	}
	resp.Request = req
	return resp, nil
}

func (e *nativeEndpoint) hosted(in *http.Request, open *pb.InteractiveOpen) (*http.Response, error) {
	req, err := runtime.InteractiveRequest(in.Context(), open, in.Body, false)
	if err != nil {
		return nil, interactiveError(err)
	}
	var transport http.RoundTripper
	if e.browser != nil {
		err = runtime.AuthorizeBrowser(in.Context(), e.s.kube.client, e.localBrowser, req, e.s.cfg.BrowserTargetOverride)
		if err != nil {
			return nil, interactiveError(err)
		}
		transport = e.s.agents.http.Transport
	} else {
		req.URL.Scheme, req.URL.Host, req.Host = e.Scheme, e.Host, e.Host
		if e.User != nil {
			password, _ := e.User.Password()
			req.SetBasicAuth(e.User.Username(), password)
		}
		transport = openCodeTransport{
			next:     e.s.agents.http.Transport,
			s:        e.s,
			noReplay: in.Body != nil && in.Body != http.NoBody,
		}
	}
	if req.Body != nil {
		req.ContentLength = in.ContentLength
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusSwitchingProtocols && open.Upgrade == nil {
		resp.Body.Close()
		return nil, native.ErrArgument
	}
	operation := open.GetNative().GetOperation()
	resp.Header = runtime.ResultHeaders(runtime.NativeResult(resp, operation), operation)
	return resp, nil
}

func interactiveError(err error) *apiutil.APIError {
	if link.Undelivered(err) {
		return clusterCallError(err)
	}
	switch status.Code(err) {
	case codes.PermissionDenied:
		return apiutil.NewError(403, "native_operation_unavailable", status.Convert(err).Message(), err)
	case codes.InvalidArgument:
		return apiutil.BadRequest("Invalid interactive request", err)
	case codes.NotFound:
		return apiutil.NotFound("The agent was deleted or replaced", err)
	case codes.FailedPrecondition:
		if status.Convert(err).Message() == runtime.BrowserDisabled {
			return apiutil.NewError(409, "browser_disabled", status.Convert(err).Message(), err)
		}
		return agentNotReadyError()
	case codes.Unauthenticated:
		return apiutil.NewError(502, apiutil.AgentUnreachableCode, "Agent refused the gateway's credential. Retry shortly", err)
	}
	return apiutil.NewError(503, "agent_unavailable", "The agent is unavailable. Check the connection and try again.", err)
}

func (s *Service) remoteInteractive(req *http.Request, open *pb.InteractiveOpen) (*http.Response, error) {
	conn, err := s.clusterConn(open.Agent.Scope.InstallationId)
	if err != nil {
		return nil, interactiveError(err)
	}
	client := pb.NewInteractiveClient(conn)
	resp, err := runtime.OpenInteractive(req, open, client)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return nil, err
		}
		return nil, interactiveError(err)
	}
	return resp, nil
}

// A lost client must release its exchange even after HTTP has handed the
// connection to the WebSocket relay. Bound each write, not the session.
type interactiveWriter struct {
	http.ResponseWriter
	ctx context.Context
}

// newInteractiveWriter also interrupts a write that is still blocked when ctx
// ends. Call release before canceling ctx, or a finished response leaves an
// expired deadline on its connection.
func newInteractiveWriter(ctx context.Context, w http.ResponseWriter) (writer interactiveWriter, release func()) {
	rc := http.NewResponseController(w)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = rc.SetWriteDeadline(time.Now())
		close(done)
	})
	return interactiveWriter{w, ctx}, func() {
		if !stop() {
			<-done
			_ = rc.SetWriteDeadline(time.Time{})
		}
	}
}

func (w interactiveWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w interactiveWriter) Write(p []byte) (int, error) {
	rc := http.NewResponseController(w.ResponseWriter)
	_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
	defer rc.SetWriteDeadline(time.Time{})
	// Extending the deadline first keeps it from undoing a cancellation.
	if w.ctx.Err() != nil {
		return 0, w.ctx.Err()
	}
	return w.ResponseWriter.Write(p)
}

func (w interactiveWriter) FlushError() error {
	rc := http.NewResponseController(w.ResponseWriter)
	_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
	defer rc.SetWriteDeadline(time.Time{})
	if w.ctx.Err() != nil {
		return w.ctx.Err()
	}
	return rc.Flush()
}

func (w interactiveWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	context.AfterFunc(w.ctx, func() { conn.Close() })
	return interactiveConn{conn}, rw, nil
}

type interactiveConn struct{ net.Conn }

func (c interactiveConn) Write(p []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

// A canceled gRPC call cannot interrupt a client stalled midway through
// an HTTP upload. Apply a fresh deadline on each read of the request body.
type interactiveUpload struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (u interactiveUpload) Read(p []byte) (int, error) {
	_ = u.rc.SetReadDeadline(time.Now().Add(30 * time.Second))
	defer u.rc.SetReadDeadline(time.Time{})
	return u.ReadCloser.Read(p)
}
