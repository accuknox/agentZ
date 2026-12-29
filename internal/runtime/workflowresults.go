package runtime

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/workflow/results"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// WorkflowResults reports pending deliveries independently of Kubernetes retention.
type WorkflowResults struct {
	pb.UnimplementedWorkflowResultsServer
	Store   results.Store
	pending atomic.Bool
	mu      sync.Mutex
	after   string
}

// Monitor keeps storage reads off the readiness path. Losing a report only delays the next sweep.
func (s *WorkflowResults) Monitor(ctx context.Context) error {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		pending, err := s.backlog(ctx)
		switch {
		case err == nil:
			s.pending.Store(pending)
		case ctx.Err() == nil:
			slog.WarnContext(ctx, "check workflow result backlog", slog.Any("err", err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (s *WorkflowResults) backlog(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	id, err := s.Store.Identity(ctx)
	if err != nil {
		return false, err
	}
	page, err := s.Store.List(ctx, id, "", 1)
	if err != nil {
		return false, err
	}
	return len(page.Contents) > 0, nil
}

func (s *WorkflowResults) scope(ctx context.Context, ref *pb.WorkflowResultScope) (api.InstallationIdentity, error) {
	id, err := s.Store.Identity(ctx)
	if err != nil {
		return id, status.Error(codes.Unavailable, "Worker identity unavailable")
	}
	sameScope := id.InstallationID == ref.GetInstallationId() && id.OrganizationID == ref.GetOrganizationId()
	if !sameScope {
		return id, status.Error(codes.PermissionDenied, "Workflow result scope changed")
	}
	return id, nil
}

// Pending bounds both object reads and response bytes. Rotate past a damaged object without retiring it.
func (s *WorkflowResults) Pending(ctx context.Context, ref *pb.WorkflowResultScope) (*pb.PendingWorkflowResults, error) {
	id, err := s.scope(ctx, ref)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	page, err := s.Store.List(ctx, id, s.after, 16)
	if err != nil {
		return nil, status.Error(codes.Unavailable, "Cannot list workflow results")
	}
	out := &pb.PendingWorkflowResults{More: aws.ToBool(page.IsTruncated)}
	remaining := results.MaxBytes
	for _, item := range page.Contents {
		key := aws.ToString(item.Key)
		if len(out.Results) > 0 && aws.ToInt64(item.Size) > int64(remaining) {
			out.More = true
			return out, nil
		}
		data, etag, err := s.Store.Read(ctx, id, key)
		switch {
		case err != nil:
			slog.WarnContext(ctx, "read pending workflow result", slog.Any("err", err))
		case len(data) > remaining:
			out.More = true
			return out, nil
		default:
			out.Results = append(out.Results, &pb.PendingWorkflowResult{ResultJson: data, Etag: etag})
			remaining -= len(data)
		}
		s.after = key
	}
	if !aws.ToBool(page.IsTruncated) {
		s.after = ""
	}
	return out, nil
}

// Acknowledge applies the committed control-plane receipt to this version of the pending object.
func (s *WorkflowResults) Acknowledge(ctx context.Context, req *pb.WorkflowResultReceipt) (*emptypb.Empty, error) {
	id, err := s.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	if err := s.Store.Acknowledge(ctx, id, req.WorkspaceUid, req.RunUid, req.Etag); err != nil {
		slog.WarnContext(ctx, "acknowledge stored workflow result", slog.Any("err", err))
		return nil, status.Error(codes.Unavailable, "Cannot confirm workflow receipt")
	}
	return &emptypb.Empty{}, nil
}
