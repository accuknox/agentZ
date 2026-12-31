package link

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

// unaryTimeout applies to unary calls whose caller set no deadline.
const unaryTimeout = 30 * time.Second

type conn struct {
	gateway      *Gateway
	installation uuid.UUID
}

// Conn returns the channel for runtime clients of one installation. Use
// Undelivered to tell whether a failed call can be repeated.
func (g *Gateway) Conn(installation uuid.UUID) grpc.ClientConnInterface {
	return conn{gateway: g, installation: installation}
}

// Invoke makes a unary call.
func (c conn) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, unaryTimeout)
		defer cancel()
	}
	stream, err := c.NewStream(ctx, &grpc.StreamDesc{}, method, opts...)
	if err != nil {
		return err
	}
	if err := stream.SendMsg(args); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if err := stream.CloseSend(); err != nil {
		return err
	}
	return stream.RecvMsg(reply)
}

// NewStream starts a call on an exchange the worker opened.
func (c conn) NewStream(ctx context.Context, desc *grpc.StreamDesc, name string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
	method, ok := runtimepb.Lookup(name)
	if !ok {
		return nil, status.Errorf(codes.Unimplemented, "%s is not a runtime operation", name)
	}
	ctx, cancel := context.WithCancel(ctx)
	x, err := c.gateway.open(ctx, c.installation, method)
	if whyUndelivered(err) == staleRoute && ctx.Err() == nil {
		x, err = c.gateway.open(ctx, c.installation, method)
	}
	if ctx.Err() != nil {
		if x != nil {
			x.release()
		}
		cancel()
		return nil, errEnded(ctx)
	}
	if err != nil {
		cancel()
		return nil, refusal(ctx, err)
	}
	stream := &clientStream{ctx: ctx, cancel: cancel, desc: desc, x: x}
	// Releasing the exchange is what interrupts a blocked send or receive.
	context.AfterFunc(ctx, x.release)

	call := &linkpb.Call{Method: name, Contract: method.Contract}
	if deadline, ok := ctx.Deadline(); ok {
		call.Timeout = durationpb.New(time.Until(deadline))
	}
	if err := x.send(&linkpb.Frame{Kind: &linkpb.Frame_Call{Call: call}}); err != nil {
		cancel()
		return nil, refusal(ctx, errStaleRoute)
	}
	return stream, nil
}

// refusal is err, unless the call's deadline explains a stale route. gRPC can
// act on a deadline before ctx reports it.
func refusal(ctx context.Context, err error) error {
	deadline, ok := ctx.Deadline()
	if ok && !time.Now().Before(deadline) && whyUndelivered(err) == staleRoute {
		return endedBy(context.DeadlineExceeded)
	}
	return err
}

// clientStream is the control plane's end of one call.
type clientStream struct {
	ctx    context.Context
	cancel context.CancelFunc
	desc   *grpc.StreamDesc
	x      *exchange
	ended  bool
}

// Header returns nothing, since runtime operations define no metadata.
func (s *clientStream) Header() (metadata.MD, error) { return nil, nil }

// Trailer returns nothing, since runtime operations define no metadata.
func (s *clientStream) Trailer() metadata.MD { return nil }

// Context returns the context of the call.
func (s *clientStream) Context() context.Context { return s.ctx }

// CloseSend ends the request stream.
func (s *clientStream) CloseSend() error {
	// RecvMsg reports why a send failed, as in grpc-go.
	_ = s.x.send(&linkpb.Frame{Kind: &linkpb.Frame_HalfClose{HalfClose: &linkpb.HalfClose{}}})
	return nil
}

// SendMsg sends one request message.
func (s *clientStream) SendMsg(m any) error {
	message, err := proto.Marshal(m.(proto.Message))
	if err == nil && len(message) > MaxMessage {
		err = fmt.Errorf("the request is %d bytes, over the limit of %d", len(message), MaxMessage)
	}
	if err != nil {
		s.cancel()
		return status.Error(codes.InvalidArgument, err.Error())
	}
	frame := &linkpb.Frame{Kind: &linkpb.Frame_Message{Message: message}}
	if s.ctx.Err() != nil || s.x.send(frame) != nil {
		return io.EOF
	}
	return nil
}

// RecvMsg receives one response message, or io.EOF once the call has succeeded.
func (s *clientStream) RecvMsg(m any) error {
	message, err := s.receive()
	if err != nil {
		return err
	}
	if err := proto.Unmarshal(message, m.(proto.Message)); err != nil {
		s.cancel()
		return status.Error(codes.Internal, err.Error())
	}
	if s.desc.ServerStreams {
		return nil
	}
	// A single response counts only once the call has ended successfully.
	switch _, err := s.receive(); {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		return err
	}
	s.cancel()
	return status.Error(codes.Internal, "the worker sent more than one response")
}

func (s *clientStream) receive() ([]byte, error) {
	if s.ended {
		return nil, io.EOF
	}
	frame, err := s.x.Recv()
	if err != nil {
		defer s.cancel()
		if s.ctx.Err() != nil {
			return nil, status.FromContextError(s.ctx.Err()).Err()
		}
		if Undelivered(err) {
			return nil, err
		}
		return nil, errLost
	}
	switch kind := frame.Kind.(type) {
	case *linkpb.Frame_Message:
		return kind.Message, nil
	case *linkpb.Frame_End:
		s.cancel()
		s.ended = true
		if err := endError(kind.End); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	s.cancel()
	return nil, status.Error(codes.Internal, "the worker sent an unexpected frame")
}
