// Package link carries runtime calls from the control plane to workers that
// only make outbound connections.
//
// A worker keeps one session with one gateway replica and offers it exchanges,
// each a stream that serves a single call. Other replicas reach the worker
// through the replica PostgreSQL names as the session's owner.
package link

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	spb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

// The link protocol versions this build speaks.
const (
	ProtocolMin = 1
	ProtocolMax = 1
)

// MaxMessage bounds one runtime message. Stream anything larger.
const MaxMessage = 256 << 10

const (
	maxFrame   = MaxMessage + 1<<10
	maxHeaders = 8 << 10
	// workerWindow bounds the data in flight on each worker connection, because
	// transfers share the customer's link with Stop and interactive calls.
	workerWindow = 128 << 10

	handshakeTimeout  = 10 * time.Second
	heartbeatInterval = 15 * time.Second
	// silenceLimit allows two lost heartbeats.
	silenceLimit = 45 * time.Second
	// stallLimit ends a call whose reader has stopped.
	stallLimit = 30 * time.Second
)

// laneLimits bounds the exchanges a session may hold open in each lane.
var laneLimits = [...]int{
	linkpb.Lane_LANE_INTERACTIVE: 16,
	linkpb.Lane_LANE_BULK:        4,
	linkpb.Lane_LANE_CONTROL:     4,
}

func laneOf(method runtimepb.Method) linkpb.Lane {
	switch {
	case method.Control:
		return linkpb.Lane_LANE_CONTROL
	case method.Bulk:
		return linkpb.Lane_LANE_BULK
	}
	return linkpb.Lane_LANE_INTERACTIVE
}

const errorDomain = "link.agentz.accuknox.com"

type undeliveredReason string

const (
	notConnected undeliveredReason = "NOT_CONNECTED"
	staleRoute   undeliveredReason = "STALE_ROUTE"
	busy         undeliveredReason = "BUSY"
	incompatible undeliveredReason = "INCOMPATIBLE"
)

func undelivered(code codes.Code, reason undeliveredReason, message string) error {
	st, err := status.New(code, message).WithDetails(&errdetails.ErrorInfo{Domain: errorDomain, Reason: string(reason)})
	if err != nil {
		return err
	}
	return st.Err()
}

func whyUndelivered(err error) undeliveredReason {
	for _, detail := range status.Convert(err).Details() {
		switch info := detail.(type) {
		case *runtimepb.ContractMismatch:
			return incompatible
		case *errdetails.ErrorInfo:
			if info.Domain == errorDomain {
				return undeliveredReason(info.Reason)
			}
		}
	}
	return ""
}

// Undelivered reports whether the worker never received the call, which makes
// it safe to repeat. Any other transport error leaves the outcome unknown.
func Undelivered(err error) bool { return whyUndelivered(err) != "" }

var (
	errDisconnected = undelivered(codes.Unavailable, notConnected, "This cluster is not connected")
	errStaleRoute   = undelivered(codes.Unavailable, staleRoute, "This cluster is reconnecting. Try again shortly")
	errLost         = status.Error(codes.Unavailable, "The connection to this cluster was lost before it answered")
	errStalled      = status.Error(codes.ResourceExhausted, "The call ended because its reader stopped")
)

func endFrame(err error) *linkpb.Frame {
	st := status.Convert(err).Proto()
	return &linkpb.Frame{
		Kind: &linkpb.Frame_End{
			End: &linkpb.End{
				Code:    st.GetCode(),
				Message: st.GetMessage(),
				Details: st.GetDetails(),
			},
		},
	}
}

func endError(end *linkpb.End) error {
	return status.ErrorProto(&spb.Status{Code: end.Code, Message: end.Message, Details: end.Details})
}

func upgradeGuidance(label string, clusterIsOlder bool) string {
	if clusterIsOlder {
		return fmt.Sprintf("This worker is too old for %s. Ask the cluster's administrator to upgrade it.", label)
	}
	return fmt.Sprintf(
		"This worker is too new for %s. Ask the control plane administrator to upgrade or install a matching worker version in the cluster.",
		label,
	)
}

// frames is either end of a stream that carries one call.
type frames interface {
	Send(*linkpb.Frame) error
	Recv() (*linkpb.Frame, error)
}

// exchange is a stream offered for one call. Releasing it ends the stream.
type exchange struct {
	frames
	release func()
}

// send releases the exchange if the other side stops reading.
func (x *exchange) send(frame *linkpb.Frame) error {
	defer time.AfterFunc(stallLimit, x.release).Stop()
	return x.Send(frame)
}

// splice joins a stream this process serves to an exchange until either ends.
// On clean EOF without an end frame it returns onEOF.
func splice(ctx context.Context, served frames, x *exchange, onEOF error) error {
	defer x.release()
	// Returning from the RPC handler is what unblocks these goroutines.
	done := make(chan error, 2)
	go func() {
		for {
			frame, err := served.Recv()
			if err != nil || x.send(frame) != nil {
				return
			}
		}
	}()
	go func() {
		for {
			frame, err := x.Recv()
			if err != nil {
				if errors.Is(err, io.EOF) {
					done <- onEOF
				} else {
					done <- errLost
				}
				return
			}
			stalled := time.AfterFunc(stallLimit, func() { done <- errStalled })
			err = served.Send(frame)
			stalled.Stop()
			if err != nil || frame.GetEnd() != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
