package link

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/link/linkpb"
)

type slowObserver struct {
	linkpb.LinkClient
	limit int
}

func (o *slowObserver) Observe(_ context.Context, batch *linkpb.ObservationBatch, _ ...grpc.CallOption) (*linkpb.ObservationReceipt, error) {
	if len(batch.Reports) > o.limit {
		return nil, status.Error(codes.DeadlineExceeded, "write timed out")
	}
	return &linkpb.ObservationReceipt{
		SourceId: batch.SourceId,
		Through:  batch.FirstSequence + int64(len(batch.Reports)) - 1,
	}, nil
}

func TestObservationRetriesKeepUnacknowledgedReports(t *testing.T) {
	client := &slowObserver{limit: 1}
	sender := observationSender{client: client}
	reports := [][]byte{{1}, {2}, {3}, {4}}
	first := int64(1)
	for i, size := range []int{4, 4, 2, 1, 3} {
		batch := &linkpb.ObservationBatch{FirstSequence: first, Reports: reports[first-1:]}
		receipt, err := sender.send(t.Context(), batch)
		if len(batch.Reports) != size || int64(batch.Reports[0][0]) != first {
			t.Fatalf("attempt %d sent %v, want %d reports starting at %d", i, batch.Reports, size, first)
		}
		if size > client.limit {
			if status.Code(err) != codes.DeadlineExceeded || receipt != nil {
				t.Fatalf("unexpected receipt %v or error %v", receipt, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		first = receipt.Through + 1
		client.limit = len(reports)
	}
	if first != 5 {
		t.Fatalf("next sequence = %d, want 5", first)
	}
}
