package link

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/link/linkpb"
)

const (
	observeTimeout = 30 * time.Second
	// observeLimit is how many clusters a replica stores reports for at once.
	observeLimit = 4
	// observeRetryMax paces repeats of reports that cannot be stored yet.
	observeRetryMax = time.Minute
)

// ObserveHandler stores reports for the installation and enrollment that the
// gateway authenticated, and returns once they are durable.
type ObserveHandler func(ctx context.Context, installation, enrollment uuid.UUID, reports *linkpb.ObservationBatch) (*linkpb.ObservationReceipt, error)

// Observe stores a cluster's reports on any replica.
func (g *Gateway) Observe(ctx context.Context, reports *linkpb.ObservationBatch) (*linkpb.ObservationReceipt, error) {
	ctx, cancel, peer, err := authenticated(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	if g.cfg.Observe == nil {
		return nil, status.Error(codes.Unimplemented, "Upgrade AgentZ to synchronize Lens history with this cluster")
	}
	ctx, stop := context.WithTimeout(ctx, observeTimeout)
	defer stop()
	select {
	case g.observing <- struct{}{}:
		defer func() { <-g.observing }()
		return g.cfg.Observe(ctx, peer.installation, peer.enrollment, reports)
	case <-ctx.Done():
		return nil, status.Error(codes.ResourceExhausted, "AgentZ is storing reports for other clusters")
	}
}

// observing relays pending reports, one batch at a time, for as long as the
// session lasts. The observer keeps them, so nothing here has to survive.
func (s *workerSession) observing() error {
	retry := time.Second
	sender := observationSender{client: s.lanes[linkpb.Lane_LANE_BULK].client}
	for {
		progressed, err := s.relayObservations(&sender)
		if s.ctx.Err() != nil {
			return nil
		}
		if progressed {
			retry = time.Second
		}
		slog.WarnContext(s.ctx, "synchronize observations", slog.Any("err", err), slog.Duration("retry_in", retry))
		select {
		case <-s.ctx.Done():
			return nil
		case <-time.After(retry):
		}
		retry = min(2*retry, observeRetryMax)
	}
}

func (s *workerSession) relayObservations(sender *observationSender) (progressed bool, err error) {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	local, err := s.connector.Observer.Drain(ctx)
	if err != nil {
		return false, err
	}
	for {
		reports, err := local.Recv()
		if err != nil {
			return progressed, err
		}
		reports.Generation = s.generation
		receipt, err := sender.send(ctx, reports)
		if err != nil {
			return progressed, err
		}
		if err := local.Send(receipt); err != nil {
			return progressed, err
		}
		progressed = true
	}
}

type observationSender struct {
	client linkpb.LinkClient
	limit  int
}

func (s *observationSender) send(ctx context.Context, batch *linkpb.ObservationBatch) (*linkpb.ObservationReceipt, error) {
	// Retry the same prefix once, then halve it on further timeouts.
	// The observer keeps everything beyond the receipt's checkpoint.
	if s.limit > 0 && len(batch.Reports) > s.limit {
		batch.Reports = batch.Reports[:s.limit]
	}
	call, cancel := context.WithTimeout(ctx, observeTimeout)
	defer cancel()
	receipt, err := s.client.Observe(call, batch)
	if err == nil {
		s.limit = 0
		return receipt, nil
	}
	expired := status.Code(err) == codes.DeadlineExceeded || call.Err() == context.DeadlineExceeded
	if !expired {
		return receipt, err
	}
	retries := s.limit > 0
	s.limit = len(batch.Reports)
	if retries {
		s.limit = max(1, len(batch.Reports)/2)
	}
	return receipt, err
}
