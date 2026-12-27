package link

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/accuknox/agentz/internal/link/linkpb"
)

const (
	authorContract     = 1
	authorTimeout      = 45 * time.Second
	authorSlots        = 4
	authorRequestLimit = 2 << 20
	// The runtime's local gRPC channel also has a 4 MiB per-message limit.
	AuthorReplyLimit = 4<<20 - 1024
)

// AuthorHandler executes a reviewed tool operation for the installation and
// enrollment authenticated by the gateway.
type AuthorHandler func(ctx context.Context, installation, enrollment uuid.UUID, call *pb.AuthorCall, body []byte) (*pb.AuthorReply, error)

// Authoring connects the worker's authenticated tools to its connector. Calls
// are never queued for replay across a session change.
type Authoring struct {
	pb.UnimplementedAuthoringServer
	done  <-chan struct{}
	calls chan authorAttempt
}

type authorAttempt struct {
	ctx     context.Context
	request *pb.AuthorRequest
	reply   chan *pb.AuthorReply
}

// NewAuthoring accepts tool calls until the connector context ends.
func NewAuthoring(ctx context.Context) *Authoring {
	return &Authoring{done: ctx.Done(), calls: make(chan authorAttempt)}
}

// Call distinguishes a missing connector from a lost response after handoff.
func (a *Authoring) Call(ctx context.Context, call *pb.AuthorCall, body []byte) (*pb.AuthorReply, error) {
	if a == nil {
		return nil, errDisconnected
	}
	call.Contract = authorContract
	if proto.Size(call) > maxHeaders || len(body) > authorRequestLimit {
		return nil, status.Error(codes.InvalidArgument, "Tool input is too large")
	}
	ctx, cancel := context.WithTimeout(ctx, authorTimeout)
	defer cancel()
	attempt := authorAttempt{
		ctx:     ctx,
		request: &pb.AuthorRequest{Call: call, Body: body, Last: true},
		reply:   make(chan *pb.AuthorReply, 1),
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

// Take serves one connector offer. Closing the stream cancels the CP call.
func (a *Authoring) Take(stream grpc.BidiStreamingServer[pb.AuthorReply, pb.AuthorRequest]) error {
	var attempt authorAttempt
	select {
	case <-a.done:
		return nil
	case <-stream.Context().Done():
		return stream.Context().Err()
	case <-time.After(time.Minute):
		// Renew idle offers before a new call could outlive its stream.
		return nil
	case attempt = <-a.calls:
	}
	var reply *pb.AuthorReply
	defer func() { attempt.reply <- reply }()
	received := make(chan *pb.AuthorReply, 1)
	go func() {
		if stream.Send(attempt.request) != nil {
			received <- nil
			return
		}
		result, _ := stream.Recv()
		received <- result
	}()
	select {
	case reply = <-received:
		return nil
	case <-a.done:
		return nil
	case <-attempt.ctx.Done():
		return attempt.ctx.Err()
	case <-stream.Context().Done():
		return stream.Context().Err()
	}
}

func (s *workerSession) authoring() error {
	local := pb.NewAuthoringClient(s.connector.Runtime)
	for s.ctx.Err() == nil {
		if err := s.takeAuthoring(local); err != nil {
			select {
			case <-s.ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
		}
	}
	return nil
}

func (s *workerSession) takeAuthoring(local pb.AuthoringClient) error {
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
	defer cancel()
	offer, err := local.Take(ctx)
	if err != nil {
		return err
	}
	req, err := offer.Recv()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	if req.Call == nil || len(req.Body) > authorRequestLimit || proto.Size(req.Call) > maxHeaders {
		return errLost
	}
	// The runtime can cancel while the connector waits for the control plane.
	go func() { _, _ = offer.Recv(); cancel() }()
	ctx, stop := context.WithTimeout(ctx, authorTimeout)
	defer stop()
	req.Call.Generation = s.generation
	remote, err := s.lanes[pb.Lane_LANE_BULK].client.Author(ctx)
	if err != nil {
		return err
	}
	err = remote.Send(&pb.AuthorRequest{Call: req.Call, Last: len(req.Body) == 0})
	for chunk := range slices.Chunk(req.Body, MaxMessage) {
		if err != nil {
			break
		}
		req.Body = req.Body[len(chunk):]
		err = remote.Send(&pb.AuthorRequest{Body: chunk, Last: len(req.Body) == 0})
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if err = remote.CloseSend(); err != nil {
		return err
	}
	response := new(pb.AuthorReply)
	for {
		frame, err := remote.Recv()
		if err != nil {
			if status.Code(err) == codes.Unimplemented {
				break
			}
			return err
		}
		if len(response.Body)+len(frame.Body) > AuthorReplyLimit {
			return errLost
		}
		response.Body = append(response.Body, frame.Body...)
		if frame.Last {
			response.Status = frame.Status
			response.RetryAfterSeconds = frame.RetryAfterSeconds
			break
		}
	}
	if err := offer.Send(response); err != nil {
		return err
	}
	// Let the runtime receive the reply before closing our side.
	<-ctx.Done()
	return nil
}

// Author accepts one bounded call on the bulk lane. Even when a load balancer
// picks another replica, PostgreSQL fences the active generation.
func (g *Gateway) Author(stream grpc.BidiStreamingServer[pb.AuthorRequest, pb.AuthorReply]) error {
	ctx, cancel, peer, err := authenticated(stream.Context())
	if err != nil {
		return err
	}
	defer cancel()
	// Recv blocks on the stream's own deadline, even when the identity expires.
	if deadline, ok := stream.Context().Deadline(); !ok || time.Until(deadline) > 2*authorTimeout {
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
		if frame.Call != nil || len(frame.Body) == 0 || len(frame.Body) > MaxMessage || (!frame.Last && len(frame.Body) != MaxMessage) || len(body)+len(frame.Body) > authorRequestLimit {
			return status.Error(codes.InvalidArgument, "Invalid tool input")
		}
		body = append(body, frame.Body...)
		last = frame.Last
	}
	reply, err := g.cfg.Author(ctx, peer.installation, peer.enrollment, call, body)
	if err != nil {
		return err
	}
	if len(reply.Body) > AuthorReplyLimit {
		return status.Error(codes.ResourceExhausted, "Tool response is too large")
	}
	for len(reply.Body) > MaxMessage {
		if err := stream.Send(&pb.AuthorReply{Body: reply.Body[:MaxMessage]}); err != nil {
			return err
		}
		reply.Body = reply.Body[MaxMessage:]
	}
	reply.Last = true
	return stream.Send(reply)
}
