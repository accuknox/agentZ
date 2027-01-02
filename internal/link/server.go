package link

import (
	"context"
	"errors"
	"io"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

// RegisterService binds generated handlers directly to exchanges before Run.
func (c *Connector) RegisterService(desc *grpc.ServiceDesc, impl any) {
	if c.handlers == nil {
		c.handlers = make(map[string]func(grpc.ServerStream) error)
	}
	prefix := "/" + desc.ServiceName + "/"
	for _, method := range desc.Methods {
		c.handlers[prefix+method.MethodName] = func(stream grpc.ServerStream) error {
			reply, err := method.Handler(impl, stream.Context(), stream.RecvMsg, nil)
			if err != nil {
				return err
			}
			return stream.SendMsg(reply)
		}
	}
	for _, method := range desc.Streams {
		c.handlers[prefix+method.StreamName] = func(stream grpc.ServerStream) error {
			return method.Handler(impl, stream)
		}
	}
}

func (c *Connector) dispatch(stream grpc.ServerStream, call *linkpb.Call) error {
	method := call.GetMethod()
	operation, ok := runtimepb.Lookup(method)
	if !ok {
		return undelivered(codes.FailedPrecondition, incompatible, upgradeGuidance("this feature", true))
	}
	if operation.Contract != call.Contract {
		guidance := upgradeGuidance(runtimepb.Label(operation.Service), operation.Contract < call.Contract)
		return undelivered(codes.FailedPrecondition, incompatible, guidance)
	}
	handler := c.handlers[method]
	if handler == nil {
		return undelivered(codes.Unimplemented, incompatible, "This operation is unavailable on the worker")
	}
	return handler(stream)
}

func (c *Connector) serve(ctx context.Context, x *exchange, call *linkpb.Call) {
	if call.GetTimeout() != nil {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, call.Timeout.AsDuration())
		defer stop()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream := &serverStream{ctx: ctx, x: x, input: make(chan *linkpb.Frame, 1)}
	received := make(chan struct{})
	go func() {
		defer close(received)
		defer cancel()
		for {
			frame, err := x.Recv()
			if err != nil {
				return
			}
			stalled := time.AfterFunc(stallLimit, cancel)
			select {
			case stream.input <- frame:
			case <-ctx.Done():
			}
			stalled.Stop()
		}
	}()
	err := c.dispatch(stream, call)
	cancel()
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		err = status.FromContextError(err).Err()
	}
	if x.send(endFrame(err)) != nil {
		return
	}
	// Leaving first would reset the stream and could drop the end frame.
	defer time.AfterFunc(stallLimit, x.release).Stop()
	<-received
}

// serverStream is the worker end of one call. Only an explicit half-close
// finishes an upload. Losing the exchange cancels it.
type serverStream struct {
	ctx   context.Context
	x     *exchange
	input chan *linkpb.Frame
	ended bool
}

func (s *serverStream) Context() context.Context   { return s.ctx }
func (*serverStream) SetHeader(metadata.MD) error  { return nil }
func (*serverStream) SendHeader(metadata.MD) error { return nil }
func (*serverStream) SetTrailer(metadata.MD)       {}

func (s *serverStream) RecvMsg(m any) error {
	if s.ended {
		return io.EOF
	}
	select {
	case <-s.ctx.Done():
		return status.FromContextError(s.ctx.Err()).Err()
	case frame := <-s.input:
		switch kind := frame.Kind.(type) {
		case *linkpb.Frame_HalfClose:
			s.ended = true
			return io.EOF
		case *linkpb.Frame_Message:
			if len(kind.Message) > MaxMessage {
				return status.Error(codes.ResourceExhausted, "Request exceeds the message limit")
			}
			if err := proto.Unmarshal(kind.Message, m.(proto.Message)); err != nil {
				return status.Error(codes.InvalidArgument, err.Error())
			}
			return nil
		default:
			return status.Error(codes.InvalidArgument, "Unexpected request frame")
		}
	}
}

func (s *serverStream) SendMsg(m any) error {
	if err := s.ctx.Err(); err != nil {
		return status.FromContextError(err).Err()
	}
	data, err := proto.Marshal(m.(proto.Message))
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	if len(data) > MaxMessage {
		return status.Error(codes.ResourceExhausted, "Response exceeds the message limit")
	}
	return s.x.send(&linkpb.Frame{Kind: &linkpb.Frame_Message{Message: data}})
}
