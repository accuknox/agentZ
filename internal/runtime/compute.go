package runtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/compute"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

type computeServer struct {
	pb.UnimplementedComputeServer
	reader client.Reader
	source *compute.Client
}

// History keeps a monitoring gap apart from a failure of the cluster.
func (s *computeServer) History(ctx context.Context, req *pb.ComputeRequest) (*pb.ComputeHistory, error) {
	span := gatewayapi.GetAgentComputeParamsRange(req.GetRange())
	if !compute.Supported(span) {
		return nil, status.Error(codes.InvalidArgument, "This time range is not supported")
	}
	agt, err := BoundAgent(ctx, s.reader, req.GetAgent())
	if err != nil {
		return nil, err
	}
	if s.source == nil {
		return &pb.ComputeHistory{Gap: pb.ComputeHistory_NOT_CONFIGURED}, nil
	}
	points, observedAt, err := s.source.History(ctx, agt, span, time.Now())
	if err != nil {
		slog.WarnContext(ctx, "read compute history", slog.Any("err", err))
		return &pb.ComputeHistory{Gap: pb.ComputeHistory_UNAVAILABLE}, nil
	}
	raw, err := json.Marshal(points)
	if err != nil {
		return nil, err
	}
	return &pb.ComputeHistory{ObservedAt: timestamppb.New(observedAt), PointsJson: raw}, nil
}
