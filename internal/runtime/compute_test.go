package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/compute"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

// TestComputeHistory tells a monitoring gap apart from an agent that is gone,
// and never reads metrics for a replacement.
func TestComputeHistory(t *testing.T) {
	f := newAgentFixture(t, 5)
	staged, err := f.Stage(t.Context(), agentCreate("one", "helper", "1"))
	if err != nil {
		t.Fatal(err)
	}
	write := agentCreate("one", "helper", "1")
	write.Change.Uid, write.Change.Generation = staged.Uid, staged.Generation
	if _, err := f.Save(t.Context(), write); err != nil {
		t.Fatal(err)
	}
	var broken atomic.Bool
	var queries atomic.Int32
	metrics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		queries.Add(1)
		if broken.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
	}))
	defer metrics.Close()
	source, err := compute.New(metrics.URL)
	if err != nil {
		t.Fatal(err)
	}
	server := &computeServer{reader: f.client, source: source}
	ref := &pb.AgentRef{
		Scope:      agentScope("one"),
		Name:       "helper",
		Uid:        staged.Uid,
		ResourceId: "resource-1",
	}

	broken.Store(true)
	got, err := server.History(t.Context(), &pb.ComputeRequest{Agent: ref, Range: "1h"})
	if err != nil || got.Gap != pb.ComputeHistory_UNAVAILABLE {
		t.Fatalf("failing metrics = %v, %v", got, err)
	}
	broken.Store(false)
	got, err = server.History(t.Context(), &pb.ComputeRequest{Agent: ref, Range: "1h"})
	if err != nil || got.Gap != pb.ComputeHistory_NONE || got.ObservedAt == nil || strings.Contains(string(got.PointsJson), "cpu") {
		t.Fatalf("history without samples = %v, %v", got, err)
	}

	queries.Store(0)
	replaced := &pb.AgentRef{
		Scope:      ref.Scope,
		Name:       ref.Name,
		Uid:        "another",
		ResourceId: ref.ResourceId,
	}
	if _, err := server.History(t.Context(), &pb.ComputeRequest{Agent: replaced, Range: "1h"}); status.Code(err) != codes.NotFound {
		t.Fatalf("a replaced agent = %v", err)
	}
	if _, err := server.History(t.Context(), &pb.ComputeRequest{Agent: ref, Range: "7d"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("an unsupported range = %v", err)
	}
	if queries.Load() != 0 {
		t.Fatal("a refused request reached the metrics")
	}
	server.source = nil
	got, err = server.History(t.Context(), &pb.ComputeRequest{Agent: ref, Range: "1h"})
	if err != nil || got.Gap != pb.ComputeHistory_NOT_CONFIGURED {
		t.Fatalf("a cluster without metrics = %v, %v", got, err)
	}
}
