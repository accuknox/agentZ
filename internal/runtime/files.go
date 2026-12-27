package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	filesystemPort       = 4097
	attachmentsDirectory = ".agentz/attachments"
	// contentChunk keeps one transfer from holding the connection for long.
	contentChunk = 32 << 10
	// agentDialLimit bounds how long a dial waits for an agent's Service to
	// route to its pod.
	agentDialLimit = 2 * time.Second
)

// AgentFiles runs operations on the home of an agent. It returns the HTTP
// response of the agent's filesystem server, or a gRPC status when none came.
type AgentFiles interface {
	Do(ctx context.Context, req *pb.AgentFileRequest, body io.Reader) (*http.Response, error)
}

type fileRoute struct {
	method, path string
	transfer     bool
}

var fileRoutes = map[pb.AgentFileOperation]fileRoute{
	pb.AgentFileOperation_AGENT_FILE_OPERATION_STAT:             {method: http.MethodGet, path: "/stat"},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_CREATE:           {method: http.MethodPost, path: "/file"},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_CREATE_DIRECTORY: {method: http.MethodPost, path: "/directory"},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_RENAME:           {method: http.MethodPost, path: "/rename"},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_DELETE:           {method: http.MethodDelete, path: "/entry"},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_READ_TEXT:        {method: http.MethodGet, path: "/file", transfer: true},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_WRITE_TEXT:       {method: http.MethodPut, path: "/file", transfer: true},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_READ:             {method: http.MethodGet, path: "/raw", transfer: true},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_WRITE:            {method: http.MethodPut, path: "/raw", transfer: true},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_LIST_SKILLS:      {method: http.MethodGet, path: "/skill"},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_DELETE_SKILLS:    {method: http.MethodDelete, path: "/skill"},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_EXPORT_SKILLS:    {method: http.MethodPost, path: "/skill/export", transfer: true},
	pb.AgentFileOperation_AGENT_FILE_OPERATION_IMPORT_SKILLS:    {method: http.MethodPost, path: "/skill/import", transfer: true},
}

// LocalFiles reaches agents in the cluster it runs in.
type LocalFiles struct {
	Execution agentexec.Local
	Transport http.RoundTripper
	// TargetOverride replaces every agent's address in local development.
	TargetOverride string
}

// Do runs req on agt, which the caller has authorized. Changes wake the agent.
func (f LocalFiles) Do(ctx context.Context, agt *api.Agent, req *pb.AgentFileRequest, body io.Reader) (*http.Response, error) {
	route, ok := fileRoutes[req.GetOperation()]
	if !ok {
		return nil, status.Error(codes.Unimplemented, "unknown file operation")
	}
	if route.method != http.MethodGet {
		err := f.Execution.Wake(ctx, agt.Namespace, agt.Name, false)
		if errors.Is(err, agentexec.ErrAsleep) {
			return nil, status.Error(codes.FailedPrecondition, "Agent is not ready")
		}
		if err != nil {
			return nil, status.Error(codes.Unavailable, err.Error())
		}
	}
	return f.send(ctx, agt, route, req, body)
}

func (f LocalFiles) send(ctx context.Context, agt *api.Agent, route fileRoute, req *pb.AgentFileRequest, body io.Reader) (*http.Response, error) {
	if !apimeta.IsStatusConditionTrue(agt.Status.Conditions, api.ConditionTypeReady.String()) {
		return nil, status.Error(codes.FailedPrecondition, "Agent is not ready")
	}
	target, err := FilesystemURL(agt, f.TargetOverride)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	target.Path = route.path
	query := url.Values{}
	params := map[string]string{
		"path":       req.Path,
		"limit":      req.GetPage().GetLimit(),
		"page_token": req.GetPage().GetPageToken(),
		"sort_by":    req.GetPage().GetSortBy(),
		"sort_order": req.GetPage().GetSortOrder(),
	}
	for name, value := range params {
		if value != "" {
			query.Set(name, value)
		}
	}
	target.RawQuery = query.Encode()
	if route.method == http.MethodGet {
		body = nil
	}
	out, err := http.NewRequestWithContext(ctx, route.method, target.String(), body)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if body != nil {
		out.ContentLength = -1
		if req.ContentLength != nil {
			out.ContentLength = *req.ContentLength
		}
		if out.ContentLength == 0 {
			out.Body = http.NoBody
		}
	}
	headers := map[string]string{
		"Range":         req.GetConditions().GetRange(),
		"If-Range":      req.GetConditions().GetIfRange(),
		"If-Match":      req.GetConditions().GetIfMatch(),
		"If-None-Match": req.GetConditions().GetIfNoneMatch(),

		"X-Agentz-Skill-Decisions": req.SkillDecisions,
	}
	for name, value := range headers {
		if value != "" {
			out.Header.Set(name, value)
		}
	}
	resp, err := f.Transport.RoundTrip(out)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		dial, ok := errors.AsType[*net.OpError](err)
		harmless := route.method == http.MethodGet || ok && dial.Op == "dial"
		if harmless && f.stopped(ctx, agt) {
			return nil, status.Error(codes.FailedPrecondition, "Agent is not ready")
		}
		return nil, status.Errorf(codes.Unavailable, "reach agent filesystem: %v", err)
	}
	return resp, nil
}

// stopped reports whether agt left readiness since the caller read it, as when
// a rollout takes its pod.
func (f LocalFiles) stopped(ctx context.Context, agt *api.Agent) bool {
	latest := &api.Agent{}
	err := f.Execution.Resources.Get(ctx, client.ObjectKeyFromObject(agt), latest)
	return err == nil && !apimeta.IsStatusConditionTrue(latest.Status.Conditions, api.ConditionTypeReady.String())
}

// DeleteChatAttachments removes the files uploaded to one chat of agt. It
// succeeds when they are already gone.
func (f LocalFiles) DeleteChatAttachments(ctx context.Context, agt *api.Agent, session string) error {
	if session == "" || strings.Contains(session, "/") {
		return fmt.Errorf("invalid session %q", session)
	}
	route := fileRoutes[pb.AgentFileOperation_AGENT_FILE_OPERATION_DELETE]
	req := &pb.AgentFileRequest{Path: path.Join(attachmentsDirectory, session)}
	resp, err := f.send(ctx, agt, route, req, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("delete chat attachments: %s", resp.Status)
	}
	return nil
}

// FilesystemURL locates the filesystem server of agt.
func FilesystemURL(agt *api.Agent, override string) (*url.URL, error) {
	address := strings.TrimSpace(override)
	if address == "" {
		service := cmp.Or(strings.TrimSpace(agt.Status.ServiceName), agt.Name)
		address = fmt.Sprintf("%s.%s.svc.cluster.local:%d", service, agt.Namespace, filesystemPort)
	}
	address = strings.TrimPrefix(strings.TrimPrefix(address, "https://"), "http://")
	target, err := url.Parse("http://" + address)
	if err != nil {
		return nil, fmt.Errorf("parse filesystem target: %w", err)
	}
	return target, nil
}

// NewAgentTransport carries traffic to agent pods. An agent's Service starts
// routing to a new pod a moment after the pod turns ready. Until then kube-proxy
// refuses connections and Cilium reports the host unreachable. Either dial sent
// nothing, so it is retried briefly for any request.
func NewAgentTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxIdleConnsPerHost = 32
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		start := time.Now()
		for wait := 50 * time.Millisecond; ; wait *= 2 {
			conn, err := dial(ctx, network, addr)
			unrouted := errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EHOSTUNREACH)
			if !unrouted || time.Since(start)+wait > agentDialLimit {
				return conn, err
			}
			select {
			case <-ctx.Done():
				return nil, err
			case <-time.After(wait):
			}
		}
	}
	return transport
}

// agentFiles serves agent files to the control plane.
type agentFiles struct {
	pb.UnimplementedAgentFilesServer
	local  LocalFiles
	reader client.Reader
}

type fileStream = grpc.BidiStreamingServer[pb.AgentFileInput, pb.Content]

// Manage runs operations that move no file content.
func (s *agentFiles) Manage(stream fileStream) error { return s.serve(stream, false) }

// Transfer runs operations that move file content.
func (s *agentFiles) Transfer(stream fileStream) error { return s.serve(stream, true) }

func (s *agentFiles) serve(stream fileStream, transfer bool) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	req := first.GetRequest()
	if route, ok := fileRoutes[req.GetOperation()]; !ok || route.transfer != transfer {
		return status.Error(codes.InvalidArgument, "the first message must name an operation of this method")
	}
	ctx := stream.Context()
	agt, err := BoundAgent(ctx, s.reader, req.GetAgent())
	if err != nil {
		return err
	}
	resp, err := s.local.Do(ctx, agt, req, &chunkReader{
		next: func() ([]byte, error) {
			input, err := stream.Recv()
			return input.GetData(), err
		},
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return sendContent(resp, stream.Send)
}

// RemoteFiles reaches agents through the runtime at the other end of Conn.
type RemoteFiles struct{ Conn grpc.ClientConnInterface }

// Do runs req on the cluster of the agent it names.
func (f RemoteFiles) Do(ctx context.Context, req *pb.AgentFileRequest, body io.Reader) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	runtime := pb.NewAgentFilesClient(f.Conn)
	call := runtime.Manage
	if fileRoutes[req.GetOperation()].transfer {
		call = runtime.Transfer
	}
	stream, err := call(ctx)
	if err == nil {
		err = stream.Send(&pb.AgentFileInput{Kind: &pb.AgentFileInput_Request{Request: req}})
	}
	if err != nil && !errors.Is(err, io.EOF) {
		cancel(err)
		return nil, err
	}
	go func() {
		err := sendChunks(body, func(data []byte) error {
			return stream.Send(&pb.AgentFileInput{Kind: &pb.AgentFileInput_Data{Data: data}})
		})
		// Only a complete body may end normally, or the agent would keep a
		// truncated file.
		var read readError
		if errors.As(err, &read) {
			cancel(read.error)
			return
		}
		_ = stream.CloseSend()
	}()
	return receiveContent(ctx, cancel, stream.Recv)
}

// readError is a failure of the source, not of the stream it is copied to.
type readError struct{ error }

func sendChunks(body io.Reader, send func([]byte) error) error {
	if body == nil {
		return nil
	}
	buffer := make([]byte, contentChunk)
	for {
		n, err := body.Read(buffer)
		if n > 0 {
			if err := send(buffer[:n]); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return readError{err}
		}
	}
}

func sendContent(resp *http.Response, send func(*pb.Content) error) error {
	head := &pb.ContentHeader{
		Status:             int32(resp.StatusCode),
		ContentType:        resp.Header.Get("Content-Type"),
		ContentRange:       resp.Header.Get("Content-Range"),
		Etag:               resp.Header.Get("ETag"),
		ContentDisposition: resp.Header.Get("Content-Disposition"),
		AcceptsRanges:      resp.Header.Get("Accept-Ranges") == "bytes",
	}
	if resp.ContentLength >= 0 {
		head.ContentLength = &resp.ContentLength
	}
	if modified, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		head.LastModified = timestamppb.New(modified)
	}
	if err := send(&pb.Content{Kind: &pb.Content_Header{Header: head}}); err != nil {
		return err
	}
	err := sendChunks(resp.Body, func(data []byte) error {
		return send(&pb.Content{Kind: &pb.Content_Data{Data: data}})
	})
	var read readError
	if errors.As(err, &read) {
		return status.Errorf(codes.DataLoss, "the content ended early: %v", read.error)
	}
	return err
}

func receiveContent(ctx context.Context, cancel context.CancelCauseFunc, receive func() (*pb.Content, error)) (*http.Response, error) {
	first, err := receive()
	head := first.GetHeader()
	if err == nil && head == nil {
		err = status.Error(codes.Internal, "the worker sent content without a header")
	}
	if err != nil {
		cancel(err)
		if errors.Is(err, io.EOF) {
			return nil, status.Error(codes.Internal, "the worker sent no response")
		}
		// The caller's own body may be what failed.
		if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			return nil, cause
		}
		return nil, err
	}
	resp := &http.Response{
		StatusCode:    int(head.Status),
		Status:        strconv.Itoa(int(head.Status)) + " " + http.StatusText(int(head.Status)),
		Header:        http.Header{},
		ContentLength: -1,
		Body: contentBody{
			cancel: cancel,
			Reader: &chunkReader{
				next: func() ([]byte, error) {
					content, err := receive()
					return content.GetData(), err
				},
			},
		},
	}
	if head.ContentLength != nil {
		resp.ContentLength = *head.ContentLength
		resp.Header.Set("Content-Length", strconv.FormatInt(*head.ContentLength, 10))
	}
	if head.LastModified != nil {
		resp.Header.Set("Last-Modified", head.LastModified.AsTime().UTC().Format(http.TimeFormat))
	}
	if head.AcceptsRanges {
		resp.Header.Set("Accept-Ranges", "bytes")
	}
	headers := map[string]string{
		"Content-Type":        head.ContentType,
		"Content-Range":       head.ContentRange,
		"ETag":                head.Etag,
		"Content-Disposition": head.ContentDisposition,
	}
	for name, value := range headers {
		if value != "" {
			resp.Header.Set(name, value)
		}
	}
	return resp, nil
}

// contentBody ends the call when its reader is done with it.
type contentBody struct {
	io.Reader
	cancel context.CancelCauseFunc
}

// Close cancels the rest of the transfer.
func (b contentBody) Close() error {
	b.cancel(context.Canceled)
	return nil
}

type chunkReader struct {
	next func() ([]byte, error)
	rest []byte
}

func (r *chunkReader) Read(p []byte) (int, error) {
	for len(r.rest) == 0 {
		data, err := r.next()
		if err != nil {
			return 0, err
		}
		r.rest = data
	}
	n := copy(p, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}
