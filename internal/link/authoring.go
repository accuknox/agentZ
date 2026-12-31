package link

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/workflow"
)

const (
	authorContract = 1
	authorTimeout  = 45 * time.Second
	authorSlots    = 4
	// WorkflowBodyLimit leaves room for publication metadata around a full graph.
	WorkflowBodyLimit = workflow.MaxDefinitionBytes + 1<<20
)

func authorRequestLimit(op linkpb.Operation) int {
	if op == linkpb.Operation_CREATE_WORKFLOW {
		return WorkflowBodyLimit
	}
	return 2 << 20
}

// AuthorReplyLimit bounds the assembled tool response.
func AuthorReplyLimit(op linkpb.Operation) int {
	if op == linkpb.Operation_CREATE_WORKFLOW {
		return WorkflowBodyLimit
	}
	return 4 << 20
}

// AuthorHandler executes a reviewed tool operation for the installation and
// enrollment authenticated by the gateway.
type AuthorHandler func(ctx context.Context, installation, enrollment uuid.UUID, call *linkpb.AuthorCall, body []byte) (*linkpb.AuthorReply, error)

// Authoring connects the worker's authenticated tools to its connector. Calls
// are never queued for replay across a session change.
type Authoring struct {
	calls chan authorAttempt
}

type authorAttempt struct {
	ctx   context.Context
	call  *linkpb.AuthorCall
	body  []byte
	reply chan *linkpb.AuthorReply
}

// NewAuthoring creates an unbuffered handoff to the current session.
func NewAuthoring() *Authoring {
	return &Authoring{calls: make(chan authorAttempt)}
}

// Call distinguishes a missing connector from a lost response after handoff.
func (a *Authoring) Call(ctx context.Context, call *linkpb.AuthorCall, body []byte) (*linkpb.AuthorReply, error) {
	if a == nil {
		return nil, errDisconnected
	}
	call.Contract = authorContract
	if proto.Size(call) > maxHeaders || len(body) > authorRequestLimit(call.Operation) {
		return nil, status.Error(codes.InvalidArgument, "Tool input is too large")
	}
	ctx, cancel := context.WithTimeout(ctx, authorTimeout)
	defer cancel()
	attempt := authorAttempt{
		ctx:   ctx,
		call:  call,
		body:  body,
		reply: make(chan *linkpb.AuthorReply, 1),
	}
	select {
	case a.calls <- attempt:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(250 * time.Millisecond):
		return nil, errDisconnected
	}
	select {
	case response := <-attempt.reply:
		if response == nil {
			return nil, errLost
		}
		return response, nil
	case <-ctx.Done():
		return nil, errLost
	}
}

func (s *workerSession) authoring() error {
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case attempt := <-s.connector.Authoring.calls:
			attempt.reply <- s.author(attempt)
		}
	}
}

func (s *workerSession) author(attempt authorAttempt) *linkpb.AuthorReply {
	ctx, cancel := context.WithCancel(attempt.ctx)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	attempt.call.Generation = s.generation
	remote, err := s.lanes[linkpb.Lane_LANE_BULK].client.Author(ctx)
	if err != nil {
		return nil
	}
	err = remote.Send(&linkpb.AuthorRequest{Call: attempt.call, Last: len(attempt.body) == 0})
	for len(attempt.body) > 0 && err == nil {
		n := min(len(attempt.body), MaxMessage)
		chunk := attempt.body[:n]
		attempt.body = attempt.body[n:]
		err = remote.Send(&linkpb.AuthorRequest{Body: chunk, Last: len(attempt.body) == 0})
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil
	}
	if err := remote.CloseSend(); err != nil {
		return nil
	}
	response := new(linkpb.AuthorReply)
	for {
		frame, err := remote.Recv()
		if err != nil {
			if status.Code(err) == codes.Unimplemented {
				break
			}
			return nil
		}
		if len(response.Body)+len(frame.Body) > AuthorReplyLimit(attempt.call.Operation) {
			return nil
		}
		response.Body = append(response.Body, frame.Body...)
		if frame.Last {
			response.Status = frame.Status
			response.RetryAfterSeconds = frame.RetryAfterSeconds
			break
		}
	}
	return response
}

// Author accepts one bounded call on the bulk lane. Even when a load balancer
// picks another replica, PostgreSQL fences the active generation.
func (g *Gateway) Author(stream grpc.BidiStreamingServer[linkpb.AuthorRequest, linkpb.AuthorReply]) error {
	ctx, cancel, peer, err := authenticated(stream.Context())
	if err != nil {
		return err
	}
	defer cancel()
	// Recv blocks on the stream's own deadline, even when the identity expires.
	deadline, bounded := stream.Context().Deadline()
	if !bounded || time.Until(deadline) > 2*authorTimeout {
		return status.Error(codes.InvalidArgument, "A bounded tool deadline is required")
	}
	ctx, stop := context.WithTimeout(ctx, authorTimeout)
	defer stop()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	call := first.Call
	if call == nil || proto.Size(call) > maxHeaders || call.Generation <= 0 || len(first.Body) > 0 {
		return status.Error(codes.InvalidArgument, "Invalid tool request")
	}
	if call.Contract != authorContract || g.cfg.Author == nil {
		return status.Error(codes.Unimplemented, "Upgrade AgentZ to use these tools")
	}
	var body []byte
	for last := first.Last; !last; {
		frame, err := stream.Recv()
		if err != nil {
			return err
		}
		size := len(frame.Body)
		// Only the last chunk can be shorter than a full message.
		chunk := size > 0 && size <= MaxMessage && (frame.Last || size == MaxMessage)
		if frame.Call != nil || !chunk || len(body)+size > authorRequestLimit(call.Operation) {
			return status.Error(codes.InvalidArgument, "Invalid tool input")
		}
		body = append(body, frame.Body...)
		last = frame.Last
	}
	reply, err := g.cfg.Author(ctx, peer.installation, peer.enrollment, call, body)
	if err != nil {
		return err
	}
	if len(reply.Body) > AuthorReplyLimit(call.Operation) {
		return status.Error(codes.ResourceExhausted, "Tool response is too large")
	}
	for len(reply.Body) > MaxMessage {
		if err := stream.Send(&linkpb.AuthorReply{Body: reply.Body[:MaxMessage]}); err != nil {
			return err
		}
		reply.Body = reply.Body[MaxMessage:]
	}
	reply.Last = true
	return stream.Send(reply)
}
