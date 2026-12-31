package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

const (
	contentTimeout = 30 * time.Second
	// maxContent bounds what one response holds in memory.
	maxContent = 32 << 20
)

var (
	errContentTooLarge = errors.New("captured content exceeds the response limit")
	errContentInvalid  = errors.New("cluster returned captured content out of order")
)

// contentSource is where a customer cluster keeps the content of one operation.
type contentSource struct {
	kind            pb.ObservedValue_Kind
	owner           string
	traceID, spanID []byte
	start           time.Time
	expires         pgtype.Timestamptz
}

type wantedContent struct {
	value   *pb.ObservedValue
	expires pgtype.Timestamptz
	set     func([]byte)
	gap     **gatewayapi.CapturedContentGap
}

// contentRequest gathers the values that one response needs from a cluster.
type contentRequest []wantedContent

// add asks for one value. When it cannot be read, gap says why.
func (r *contentRequest) add(from contentSource, value *pb.ObservedValue, gap **gatewayapi.CapturedContentGap, set func([]byte)) {
	value.Kind, value.Owner = from.kind, from.owner
	value.TraceId, value.SpanId = from.traceID, from.spanID
	value.StartTime = timestamppb.New(from.start)
	*r = append(*r, wantedContent{value: value, expires: from.expires, set: set, gap: gap})
}

// field asks for a value that was captured as it is returned.
func (r *contentRequest) field(from contentSource, field pb.ObservedValue_Field, gap **gatewayapi.CapturedContentGap, set func([]byte)) {
	r.add(from, &pb.ObservedValue{Part: &pb.ObservedValue_Field_{Field: field}}, gap, set)
}

// readContent fills in content from the cluster that access is placed on. An
// unreachable cluster only leaves gaps. Reading takes time, so the content is
// withheld unless authorize still accepts the caller afterwards. That includes
// content already read from the control plane.
func (s *Service) readContent(ctx context.Context, access resourceAccess, request contentRequest, authorize func(context.Context) *apiutil.APIError) *apiutil.APIError {
	now := time.Now()
	wanted := make([]wantedContent, 0, len(request))
	for _, item := range request {
		if item.expires.Valid && !now.Before(item.expires.Time) {
			setContentGap(item, &gatewayapi.CapturedContentGap{
				Code:    gatewayapi.ContentGapExpired,
				Message: "This content passed its retention period and was deleted.",
			})
			continue
		}
		wanted = append(wanted, item)
	}
	if len(wanted) == 0 {
		return authorize(ctx)
	}
	read, err := s.streamContent(ctx, access, wanted)
	if err != nil {
		gap := s.contentGap(ctx, access, err)
		for _, item := range wanted[read:] {
			setContentGap(item, gap)
		}
	}
	return authorize(ctx)
}

// streamContent returns how many of the wanted values it settled.
func (s *Service) streamContent(ctx context.Context, access resourceAccess, wanted []wantedContent) (int, error) {
	conn, err := s.clusterConn(access.installationID)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, contentTimeout)
	defer cancel()
	request := &pb.ReadObservationsRequest{Workspace: access.configurationScope().Workspace}
	for _, item := range wanted {
		request.Values = append(request.Values, item.value)
	}
	stream, err := pb.NewObservationsClient(conn).Read(ctx, request)
	if err != nil {
		return 0, err
	}
	var data []byte
	size := 0
	for read := 0; read < len(wanted); {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			return read, err
		}
		item := wanted[read]
		if int(chunk.Index) != read {
			return read, errContentInvalid
		}
		if size += len(chunk.Data); size > maxContent {
			return read, errContentTooLarge
		}
		data = append(data, chunk.Data...)
		if !chunk.Missing && !chunk.Last {
			continue
		}
		text := item.value.GetField() == pb.ObservedValue_ERROR_MESSAGE
		switch {
		case chunk.Missing || !text && !json.Valid(data):
			setContentGap(item, missingContent())
		default:
			item.set(data)
		}
		data = nil
		read++
	}
	return len(wanted), nil
}

func missingContent() *gatewayapi.CapturedContentGap {
	return &gatewayapi.CapturedContentGap{
		Code:    gatewayapi.ContentGapMissing,
		Message: "Your cluster no longer has some of this content. It may have been removed early to free storage.",
	}
}

// setContentGap keeps the first gap of an operation.
func setContentGap(item wantedContent, gap *gatewayapi.CapturedContentGap) {
	if *item.gap == nil {
		*item.gap = gap
	}
}

func (s *Service) contentGap(ctx context.Context, access resourceAccess, err error) *gatewayapi.CapturedContentGap {
	code := status.Code(err)
	switch {
	case errors.Is(err, errContentTooLarge):
		return &gatewayapi.CapturedContentGap{
			Code:    gatewayapi.ContentGapTooLarge,
			Message: "This content is too large to load in one request.",
		}
	case link.Undelivered(err) && code == codes.FailedPrecondition:
		return &gatewayapi.CapturedContentGap{
			Code:    gatewayapi.ContentGapIncompatible,
			Message: status.Convert(err).Message(),
		}
	case link.Undelivered(err) && code == codes.Unavailable:
		gap := &gatewayapi.CapturedContentGap{
			Code:    gatewayapi.ContentGapOffline,
			Message: "This content is on your cluster, which is offline. Try again when it reconnects.",
		}
		synced, err := s.lastObservation(ctx, access.installationID)
		if err != nil {
			slog.WarnContext(ctx, "read last observation", slog.Any("err", err))
		}
		gap.SyncedAt = synced
		return gap
	}
	slog.WarnContext(ctx, "read captured content", slog.String("installation", access.installationID), slog.Any("err", err))
	return &gatewayapi.CapturedContentGap{
		Code:    gatewayapi.ContentGapUnavailable,
		Message: "Your cluster did not return all of this content. Try again.",
	}
}

func (s *Service) lastObservation(ctx context.Context, installation string) (*time.Time, error) {
	id, err := uuid.Parse(installation)
	if err != nil {
		return nil, err
	}
	captured, err := s.db.queries.GatewayGetLastObservation(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &captured, err
}

type purgeExternalAgentArgs struct {
	InstallationID uuid.UUID `json:"installation_id"`
	OrganizationID string    `json:"organization_id"`
	WorkspaceID    string    `json:"workspace_id"`
	WorkspaceUID   string    `json:"workspace_uid"`
	ClientID       string    `json:"client_id"`
}

// Kind identifies the removal of an external agent's observations from its cluster.
func (purgeExternalAgentArgs) Kind() string { return "purge_external_agent" }

func (s *Service) purgeExternalAgent(ctx context.Context, job *river.Job[purgeExternalAgentArgs]) error {
	a := job.Args
	ws, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		OrganizationID: a.OrganizationID,
		ID:             a.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	same := ws.InstallationID.Bytes == a.InstallationID && ws.WorkerUid.String == a.WorkspaceUID
	if ws.DeletedAt.Valid || !same {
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
