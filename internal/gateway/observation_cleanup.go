package gateway

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	db "github.com/accuknox/agentz/internal/gateway/db"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

type purgeExternalAgentArgs struct {
	InstallationID uuid.UUID `json:"installation_id"`
	OrganizationID string    `json:"organization_id"`
	WorkspaceID    string    `json:"workspace_id"`
	WorkspaceUID   string    `json:"workspace_uid"`
	ClientID       string    `json:"client_id"`
}

func (purgeExternalAgentArgs) Kind() string { return "purge_external_agent" }

func (s *Service) purgeExternalAgent(ctx context.Context, job *river.Job[purgeExternalAgentArgs]) error {
	a := job.Args
	ws, err := s.db.queries.GatewayGetWorkspace(ctx, db.GatewayGetWorkspaceParams{
		OrganizationID: a.OrganizationID,
		ID:             a.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if ws.DeletedAt.Valid || ws.InstallationID.Bytes != a.InstallationID || ws.WorkerUid.String != a.WorkspaceUID {
		return nil
	}
	if s.clusters == nil {
		return river.JobSnooze(time.Minute)
	}
	call, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = pb.NewObservationsClient(s.clusters.Conn(a.InstallationID)).Purge(call, &pb.ObservationOwner{
		Workspace: workerWorkspaceRef(ws),
		ClientId:  a.ClientID,
	})
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded:
		return river.JobSnooze(time.Minute)
	case codes.FailedPrecondition, codes.NotFound:
		return river.JobCancel(err)
	}
	return err
}
