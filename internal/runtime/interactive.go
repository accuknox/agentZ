package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/native"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type interactive struct {
	pb.UnimplementedInteractiveServer
	stopping context.Context
	reader   client.Reader
	local    agentexec.Local
}

// Connect runs an interactive operation that moves no bulk content.
func (s *interactive) Connect(stream pb.Interactive_ConnectServer) error {
	return s.serve(stream, false)
}

// Transfer runs an interactive operation that moves bulk content.
func (s *interactive) Transfer(stream pb.Interactive_TransferServer) error {
	return s.serve(stream, true)
}

func interactiveBulk(open *pb.InteractiveOpen) bool {
	if b := open.GetBrowser(); b != nil {
		return b.Action == pb.BrowserCall_UPLOAD || b.Artifact != ""
	}
	return native.Lookup(open.GetNative().GetOperation()).Bulk()
}

const interactiveChunk = 64 << 10

// BrowserDisabled refuses a browser call to an agent without a browser.
const BrowserDisabled = "Browser use is disabled for this agent"

type interactiveReader struct {
	stream pb.Interactive_ConnectServer
	data   []byte
}

// Read copies the data frames of the stream.
func (r *interactiveReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		msg, err := r.stream.Recv()
		if err != nil {
			return 0, err
		}
		if msg.Open != nil || len(msg.Data) == 0 || len(msg.Data) > interactiveChunk {
			return 0, native.ErrArgument
		}
		r.data = msg.Data
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func (s *interactive) serve(stream pb.Interactive_ConnectServer, bulk bool) error {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	open := first.Open
	if open == nil || len(first.Data) > 0 || interactiveBulk(open) != bulk {
		return status.Error(codes.InvalidArgument, "Invalid interactive request")
	}
	input := ExchangeReader(stream)
	req, err := InteractiveRequest(ctx, open, io.NopCloser(input), true)
	if err != nil {
		return err
	}
	ref := open.Agent
	agent, err := BoundAgent(ctx, s.reader, ref)
	if err != nil {
		return err
	}
	route := native.Lookup(open.GetNative().GetOperation())
	if open.Upgrade != nil || route.Streaming(open.GetNative().GetParameters()) && !bulk {
		defer context.AfterFunc(s.stopping, cancel)()
	}
	external := open.GetNative().GetExternalClient()
	wake := func() error { return s.local.Wake(ctx, agent.Namespace, agent.Name, false) }
	browser := open.GetBrowser()
	active := req.Method != http.MethodGet || route.Terminal()
	if browser != nil {
		active = active && !browser.StatusOnly
	}
	needsWake := active || external && route.ID != "event.subscribe"
	until := time.Now().Add(2 * time.Minute)
	for {
		isReady := apimeta.IsStatusConditionTrue(agent.Status.Conditions, api.ConditionTypeReady.String())
		if needsWake {
			if err := wake(); err != nil {
				if !errors.Is(err, agentexec.ErrAsleep) {
					return status.Error(codes.Unavailable, "The agent could not be woken")
				}
				isReady = false
			}
		}
		if isReady {
			break
		}
		degraded := apimeta.IsStatusConditionTrue(agent.Status.Conditions, api.ConditionTypeDegraded.String())
		if !external || degraded || time.Now().After(until) {
			return status.Error(codes.FailedPrecondition, "The agent is not ready")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		agent, err = BoundAgent(ctx, s.reader, ref)
		if err != nil {
			return err
		}
	}
	var transport http.RoundTripper = nativeTransport
	switch {
	case browser != nil:
		if err := AuthorizeBrowser(ctx, s.reader, agent, req, ""); err != nil {
			return err
		}
	case needsWake:
		transport, err = AgentTransport(ctx, s.reader, agentexec.Target{
			Namespace: agent.Namespace,
			Agent:     agent.Name,
			AgentUID:  ref.Uid,
		})
	default:
		transport, err = readyAgentTransport(ctx, s.reader, agent)
	}
	if err != nil {
		return status.Error(codes.Unavailable, "The agent is starting")
	}
	if browser != nil || route.Streaming(open.GetNative().GetParameters()) {
		go s.monitor(ctx, cancel, ref, browser != nil)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return status.Error(codes.Unavailable, "The agent is unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return status.Error(codes.Unauthenticated, "Agent refused its credential")
	}
	if route.ID == "credential.list" {
		if err := emptyCredentialList(resp); err != nil {
			return err
		}
	}
	upgrade := resp.StatusCode == http.StatusSwitchingProtocols
	if upgrade && open.Upgrade == nil {
		return status.Error(codes.Internal, "Unexpected upgrade")
	}
	from := input
	if route.Terminal() {
		from = &native.TerminalInput{Reader: input, Wake: wake}
	}
	return SendExchange(ctx, cancel, stream, from, resp, NativeResult(resp, route.ID))
}

// DelegatedResponseHeaders are the response headers of a delegated request
// that may cross the worker link.
var DelegatedResponseHeaders = []string{
	"Mcp-Session-Id",
	"Mcp-Protocol-Version",
	"Retry-After",
	"X-Should-Retry",
	"X-Request-Id",
	"Sec-WebSocket-Protocol",
	"Sec-WebSocket-Extensions",
	"Content-Encoding",
}

// ExchangeReader reads the data frames following an operation's first frame.
func ExchangeReader(stream pb.Interactive_ConnectServer) io.Reader {
	return &interactiveReader{stream: stream}
}

// SendExchange copies the response and, on upgrade, the other half of the socket.
func SendExchange(ctx context.Context, cancel context.CancelFunc, stream pb.Interactive_ConnectServer, from io.Reader, resp *http.Response, result *pb.InteractiveResult) error {
	if err := stream.Send(&pb.InteractiveOutput{Result: result}); err != nil {
		return err
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		socket, ok := resp.Body.(io.ReadWriteCloser)
		if !ok {
			return status.Error(codes.Internal, "Invalid upgrade")
		}
		stop := context.AfterFunc(ctx, func() { socket.Close() })
		defer stop()
		go func() {
			defer cancel()
			_, _ = io.Copy(socket, from)
		}()
	}
	buf := make([]byte, interactiveChunk)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if sendErr := stream.Send(&pb.InteractiveOutput{Data: buf[:n]}); sendErr != nil {
				return sendErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return status.Error(codes.Unavailable, "The connection ended")
		}
	}
}

func (s *interactive) monitor(ctx context.Context, cancel context.CancelFunc, ref *pb.AgentRef, browser bool) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check, done := context.WithTimeout(ctx, 5*time.Second)
			agent, err := BoundAgent(check, s.reader, ref)
			done()
			if err != nil || browser && !agent.Spec.Browser.Enabled {
				cancel()
				return
			}
		}
	}
}

type credentialList struct {
	Data []json.RawMessage `json:"data"`
}

// A native credential list includes the values. Even on an upstream error,
// only a confirmed empty list may cross the worker boundary.
func emptyCredentialList(resp *http.Response) error {
	var result credentialList
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err == nil {
		err = json.Unmarshal(raw, &result)
	}
	empty := err == nil && result.Data != nil && len(result.Data) == 0
	if resp.StatusCode != http.StatusOK || !empty {
		return status.Error(codes.PermissionDenied, native.ManagedCredentials)
	}
	data := []byte(`{"data":[]}`)
	resp.Body = io.NopCloser(bytes.NewReader(data))
	resp.ContentLength = int64(len(data))
	resp.Header = http.Header{"Content-Type": {"application/json"}}
	return nil
}

// InteractiveRequest is shared by the in-process gateway and the worker.
// Only the local transport can supply a destination and a credential.
func InteractiveRequest(ctx context.Context, open *pb.InteractiveOpen, body io.ReadCloser, remote bool) (*http.Request, error) {
	var req *http.Request
	var err error
	var upgrade bool
	switch call := open.Service.(type) {
	case *pb.InteractiveOpen_Native:
		route := native.Lookup(call.Native.GetOperation())
		if reason := route.Restriction(); remote && reason != "" {
			return nil, status.Error(codes.PermissionDenied, reason)
		}
		req, err = route.Request(call.Native, remote)
		upgrade = route.Websocket
		if err == nil && call.Native.HasBody {
			req.Body = http.MaxBytesReader(nil, body, 16<<20)
		}
		if err == nil && remote && route.ID == "rpc.call" {
			if req.Body == nil {
				return nil, status.Error(codes.InvalidArgument, "Missing RPC input")
			}
			var data []byte
			data, err = io.ReadAll(req.Body)
			if err == nil {
				_, err = native.RPCSession(call.Native.Parameters["rpcID"], call.Native.Parameters["method"], data)
				req.Body = io.NopCloser(bytes.NewReader(data))
			}
		}
	case *pb.InteractiveOpen_Browser:
		req, err = browserRequest(open.Agent.GetScope().GetActorId(), call.Browser, body)
		upgrade = call.Browser.GetAction() == pb.BrowserCall_VIEW
	default:
		err = native.ErrArgument
	}
	if err != nil || open.Upgrade != nil && !upgrade {
		return nil, status.Error(codes.InvalidArgument, "Invalid interactive operation or arguments")
	}
	if ws := open.Upgrade; ws != nil {
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Key", ws.Key)
		req.Header.Set("Sec-WebSocket-Version", ws.Version)
	}
	return req.WithContext(ctx), nil
}

func browserRequest(actor string, b *pb.BrowserCall, body io.ReadCloser) (*http.Request, error) {
	missing := actor == "" || b.GetSession() == ""
	if missing || len(b.Session) > 128 || len(b.ViewerHash) != sha256.Size {
		return nil, native.ErrArgument
	}
	q := url.Values{"session": {b.Session}}
	req := &http.Request{URL: &url.URL{Scheme: "http", Path: "/"}, Header: http.Header{}}
	req.Header.Set("X-Browser-Viewer", fmt.Sprintf("%s:%x", actor, b.ViewerHash))
	req.Header.Set("X-Browser-Caller", b.Session)
	if b.TabId != "" {
		q.Set("tabId", b.TabId)
	}
	switch b.Action {
	case pb.BrowserCall_VIEW:
		req.Method = http.MethodGet
		if b.Artifact != "" {
			q.Set("artifact", b.Artifact)
		}
	case pb.BrowserCall_RUN:
		req.Method = http.MethodPost
		req.Body = http.MaxBytesReader(nil, body, 1<<20)
		req.Header.Set("Content-Type", "application/json")
	case pb.BrowserCall_UPLOAD:
		req.Method = http.MethodPut
		if b.Locator != "" {
			q.Set("locator", b.Locator)
		}
		if b.Name != "" {
			q.Set("name", b.Name)
		}
		limit := int64(90 << 20)
		if b.MultipartBoundary != "" {
			if multipart.NewWriter(io.Discard).SetBoundary(b.MultipartBoundary) != nil {
				return nil, native.ErrArgument
			}
			req.Header.Set("Content-Type", mime.FormatMediaType("multipart/form-data", map[string]string{"boundary": b.MultipartBoundary}))
			limit += 1 << 20
		}
		req.Body = http.MaxBytesReader(nil, body, limit)
	default:
		return nil, native.ErrArgument
	}
	req.URL.RawQuery = q.Encode()
	return req, nil
}

// AuthorizeBrowser directs a request to the agent's browser using its owned Secret.
func AuthorizeBrowser(ctx context.Context, reader client.Reader, agent *api.Agent, req *http.Request, override string) error {
	if !agent.Spec.Browser.Enabled {
		return status.Error(codes.FailedPrecondition, BrowserDisabled)
	}
	var secret corev1.Secret
	key := client.ObjectKey{
		Namespace: agent.Namespace,
		Name:      agent.Name + api.BrowserSecretSuffix,
	}
	err := reader.Get(ctx, key, &secret)
	owned := err == nil && metav1.IsControlledBy(&secret, agent) && secret.DeletionTimestamp.IsZero()
	if !owned || len(secret.Data[api.BrowserGatewayTokenKey]) == 0 {
		return status.Error(codes.Unavailable, "Browser is starting")
	}
	if override == "" {
		override = fmt.Sprintf("%s.%s.svc.cluster.local:%d", agent.Name, agent.Namespace, api.BrowserPort)
	}
	req.URL.Host, req.Host = override, override
	req.Header.Set("Authorization", "Bearer "+string(secret.Data[api.BrowserGatewayTokenKey]))
	return nil
}

// InteractiveResult selects the response metadata that can cross the worker link.
func InteractiveResult(resp *http.Response) *pb.InteractiveResult {
	h := resp.Header
	return &pb.InteractiveResult{
		Status:       int32(resp.StatusCode),
		ContentType:  h.Get("Content-Type"),
		Length:       resp.ContentLength,
		Disposition:  h.Get("Content-Disposition"),
		NextCursor:   h.Get("X-Next-Cursor"),
		SocketAccept: h.Get("Sec-WebSocket-Accept"),
		CacheControl: h.Get("Cache-Control"),
		ContentRange: h.Get("Content-Range"),
	}
}

// NativeResult includes the cache and content headers supported by the requested operation.
func NativeResult(resp *http.Response, operation string) *pb.InteractiveResult {
	result := InteractiveResult(resp)
	switch operation {
	case "fs.read":
		result.LastModified = resp.Header.Get("Last-Modified")
		fallthrough
	case "experimental.blob.get":
		result.AcceptsRanges = resp.Header.Get("Accept-Ranges") == "bytes"
		fallthrough
	case "experimental.media.get":
		result.Etag = resp.Header.Get("ETag")
		fallthrough
	case "experimental.artifacts.view":
		result.ContentSecurityPolicy = resp.Header.Get("Content-Security-Policy")
		result.Nosniff = resp.Header.Get("X-Content-Type-Options") == "nosniff"
	}
	return result
}
