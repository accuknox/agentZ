package observer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	tracev1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/link/linkpb"
	observerdb "github.com/accuknox/agentz/internal/observer/db"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Receiver indexes what the observers of customer clusters report.
type Receiver struct {
	Pool *pgxpool.Pool
}

// received is a batch of reports before its scope has been checked.
type received struct {
	batch      batch
	activity   []scopedActivity
	gaps       []scopedGap
	capturedAt time.Time
}

type scopedActivity struct {
	namespace string
	*linkpb.AgentActivity
}

type scopedGap struct {
	namespace string
	*linkpb.ObservationGap
}

// Receive stores reports with the checkpoint that proves it, and returns the
// checkpoint. Reports that are already stored are only acknowledged again.
func (r *Receiver) Receive(ctx context.Context, installation, enrollment uuid.UUID, reports *linkpb.ObservationBatch) (*linkpb.ObservationReceipt, error) {
	if reports.Contract != observationContract {
		return nil, status.Error(codes.Unimplemented, "Upgrade AgentZ to synchronize Lens history with this cluster")
	}
	source, err := uuid.FromBytes(reports.SourceId)
	if err != nil || reports.FirstSequence < 1 || len(reports.Reports) == 0 {
		return nil, status.Error(codes.InvalidArgument, "The reports have no valid source")
	}
	receipt := &linkpb.ObservationReceipt{SourceId: reports.SourceId}
	err = pgx.BeginFunc(ctx, r.Pool, func(tx pgx.Tx) error {
		q := observerdb.New(tx)
		stored, err := q.LockObserverSource(ctx, observerdb.LockObserverSourceParams{
			SourceID:       source,
			InstallationID: installation,
			EnrollmentID:   enrollment,
			Generation:     reports.Generation,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return status.Error(codes.FailedPrecondition, "This session is no longer current")
		}
		if err != nil {
			return fmt.Errorf("lock observer source: %w", err)
		}
		if reports.FirstSequence > stored+1 {
			return status.Errorf(codes.OutOfRange, "Report %d is missing", stored+1)
		}
		receipt.Through = stored
		fresh := reports.Reports[min(int(stored+1-reports.FirstSequence), len(reports.Reports)):]
		if len(fresh) == 0 {
			return nil
		}
		in, err := decodeReports(fresh, installation)
		if err != nil {
			slog.ErrorContext(ctx, "decode observations", slog.String("installation", installation.String()), slog.Any("err", err))
			return status.Error(codes.DataLoss, "The reports could not be read")
		}
		if err := in.store(ctx, tx, installation); err != nil {
			return err
		}
		receipt.Through = stored + int64(len(fresh))
		return q.AdvanceObserverSource(ctx, observerdb.AdvanceObserverSourceParams{
			Sequence:       receipt.Through,
			InstallationID: installation,
			SourceID:       source,
			CapturedAt:     pgtype.Timestamptz{Time: in.capturedAt, Valid: true},
		})
	})
	if err == nil {
		return receipt, nil
	}
	if _, ok := status.FromError(err); ok {
		return nil, err
	}
	slog.ErrorContext(ctx, "store observations", slog.String("installation", installation.String()), slog.Any("err", err))
	return nil, status.Error(codes.Unavailable, "AgentZ could not store the reports")
}

type encodedSpans struct {
	encoded []byte
	app     bool
}

func decodeReports(reports [][]byte, installation uuid.UUID) (*received, error) {
	in := &received{}
	for _, body := range reports {
		report := &linkpb.ObservationReport{}
		if err := decompress(reportDecoder, body, report); err != nil {
			return nil, err
		}
		in.capturedAt = report.CapturedAt.AsTime()
		sources := []encodedSpans{{report.NativeSpans, false}, {report.GatewaySpans, true}}
		for _, spans := range sources {
			req := &tracev1.ExportTraceServiceRequest{}
			if err := proto.Unmarshal(spans.encoded, req); err != nil {
				return nil, err
			}
			eachSpan(req, spans.app, func(_ *resourcepb.Resource, span *tracepb.Span, events []event) {
				for _, ev := range events {
					in.batch.add(remoteEvent(ev, span, installation))
				}
			})
		}
		for _, activity := range report.Activity {
			in.activity = append(in.activity, scopedActivity{namespace: report.Namespace, AgentActivity: activity})
		}
		for _, gap := range report.Gaps {
			known := slices.Contains([]string{"process", "file", "network"}, gap.Kind)
			if gap.Dropped < 1 || !known {
				return nil, errors.New("a gap is malformed")
			}
			in.gaps = append(in.gaps, scopedGap{namespace: report.Namespace, ObservationGap: gap})
		}
	}
	return in, nil
}

// remoteEvent records that the cluster holds what a span captured.
func remoteEvent(ev event, span *tracepb.Span, installation uuid.UUID) event {
	holder := pgtype.UUID{Bytes: installation, Valid: true}
	var expires pgtype.Timestamptz
	if at := attrsMap(span.GetAttributes())[attrDetailExpiresAt].GetIntValue(); at > 0 {
		expires = pgtype.Timestamptz{Time: time.Unix(at, 0), Valid: true}
	}
	switch {
	case ev.trace != nil && expires.Valid:
		ev.trace.span.InstallationID, ev.trace.span.DetailExpiresAt = holder, expires
	case ev.app != nil && expires.Valid:
		ev.app.InstallationID, ev.app.DetailExpiresAt = holder, expires
	case ev.guardrail != nil && len(ev.guardrail.request) > 0:
		ev.guardrail.request = nil
		ev.guardrail.row.InstallationID = holder
		ev.guardrail.row.DetailExpiresAt = pgtype.Timestamptz{
			Time:  ev.guardrail.row.OccurredAt.Add(guardrailRetention),
			Valid: true,
		}
	}
	return ev
}

// store writes what belongs to the installation. The rest is discarded, since
// repeating it could never succeed.
func (in *received) store(ctx context.Context, tx pgx.Tx, installation uuid.UUID) error {
	q := observerdb.New(tx)
	before := in.batch.count() + len(in.activity) + len(in.gaps)
	namespaces, err := in.checkScopes(ctx, q, installation)
	if err != nil {
		return err
	}
	if err := in.checkAgents(ctx, q); err != nil {
		return err
	}
	if err := in.checkTraces(ctx, q, namespaces); err != nil {
		return err
	}
	if err := in.checkApps(ctx, q, installation); err != nil {
		return err
	}
	if dropped := before - in.batch.count() - len(in.activity) - len(in.gaps); dropped > 0 {
		slog.WarnContext(ctx, "discard observations outside their installation, agent or grant",
			slog.String("installation", installation.String()), slog.Int("count", dropped))
	}
	for _, activity := range in.activity {
		in.batch.addActivity(activity)
	}

	// Savepoints let one record be refused without losing the others.
	w := writer{store: &dbStore{db: tx}, stats: &stats{}, b: in.batch}
	w.flush(ctx)
	if w.count() > 0 {
		return errors.New("the database refused the observations")
	}
	if len(in.gaps) == 0 {
		return nil
	}
	gaps := make([]observerdb.InsertObserverGapsParams, 0, len(in.gaps))
	for _, gap := range in.gaps {
		gaps = append(gaps, observerdb.InsertObserverGapsParams{
			TenantNamespace: gap.namespace,
			AgentName:       gap.AgentName,
			Kind:            gap.Kind,
			StartedAt:       gap.StartedAt.AsTime(),
			EndedAt:         gap.EndedAt.AsTime(),
			Dropped:         gap.Dropped,
		})
	}
	if _, err := q.InsertObserverGaps(ctx, gaps); err != nil {
		return fmt.Errorf("store observation gaps: %w", err)
	}
	return nil
}

// checkScopes keeps records of the workspaces placed on the installation, and
// of its organization.
func (in *received) checkScopes(ctx context.Context, q *observerdb.Queries, installation uuid.UUID) ([]string, error) {
	wanted := map[string]bool{}
	for _, ev := range in.batch.traces {
		wanted[ev.span.TenantNamespace] = true
	}
	for _, op := range in.batch.apps {
		wanted[api.ScopeNamespace(api.ResourceScopeWorkspace, op.WorkspaceID)] = true
	}
	for _, ev := range in.batch.guardrails {
		wanted[ev.namespace] = true
	}
	for _, activity := range in.activity {
		wanted[activity.namespace] = true
	}
	for _, gap := range in.gaps {
		wanted[gap.namespace] = true
	}
	params := observerdb.ListInstallationScopesParams{
		InstallationID: pgtype.UUID{Bytes: installation, Valid: true},
	}
	for namespace := range wanted {
		params.Namespaces = append(params.Namespaces, namespace)
	}
	allowed, err := q.ListInstallationScopes(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("resolve observation scopes: %w", err)
	}
	foreign := func(namespace string) bool { return !slices.Contains(allowed, namespace) }
	in.batch.traces = slices.DeleteFunc(in.batch.traces, func(ev traceSpanEvent) bool { return foreign(ev.span.TenantNamespace) })
	in.batch.apps = slices.DeleteFunc(in.batch.apps, func(op observerdb.InsertAppOperationParams) bool {
		return foreign(api.ScopeNamespace(api.ResourceScopeWorkspace, op.WorkspaceID))
	})
	in.batch.guardrails = slices.DeleteFunc(in.batch.guardrails, func(ev guardrailEvent) bool { return foreign(ev.namespace) })
	in.activity = slices.DeleteFunc(in.activity, func(a scopedActivity) bool { return foreign(a.namespace) })
	in.gaps = slices.DeleteFunc(in.gaps, func(gap scopedGap) bool { return foreign(gap.namespace) })
	return allowed, nil
}

// checkAgents keeps records of the agent that produced them, so that a late
// report never reaches a later agent of the same name.
func (in *received) checkAgents(ctx context.Context, q *observerdb.Queries) error {
	uids := map[types.NamespacedName]string{}
	for _, ev := range in.batch.traces {
		uids[types.NamespacedName{
			Namespace: ev.span.TenantNamespace,
			Name:      ev.span.AgentName,
		}] = ""
	}
	for _, activity := range in.activity {
		uids[types.NamespacedName{Namespace: activity.namespace, Name: activity.AgentName}] = ""
	}
	for _, gap := range in.gaps {
		uids[types.NamespacedName{Namespace: gap.namespace, Name: gap.AgentName}] = ""
	}
	if len(uids) == 0 {
		return nil
	}
	var params observerdb.LockActiveAgentsParams
	for key := range uids {
		params.Namespaces = append(params.Namespaces, key.Namespace)
		params.Names = append(params.Names, key.Name)
	}
	rows, err := q.LockActiveAgents(ctx, params)
	if err != nil {
		return fmt.Errorf("lock observed agents: %w", err)
	}
	for _, row := range rows {
		uids[types.NamespacedName{Namespace: row.TenantNamespace, Name: row.AgentName}] = row.KubernetesUid
	}
	replaced := func(namespace, name, uid string) bool {
		return uid == "" || uids[types.NamespacedName{Namespace: namespace, Name: name}] != uid
	}
	in.batch.traces = slices.DeleteFunc(in.batch.traces, func(ev traceSpanEvent) bool {
		return replaced(ev.span.TenantNamespace, ev.span.AgentName, ev.agentUID)
	})
	in.activity = slices.DeleteFunc(in.activity, func(a scopedActivity) bool { return replaced(a.namespace, a.AgentName, a.AgentUid) })
	in.gaps = slices.DeleteFunc(in.gaps, func(gap scopedGap) bool { return replaced(gap.namespace, gap.AgentName, gap.AgentUid) })
	return nil
}

func (in *received) checkTraces(ctx context.Context, q *observerdb.Queries, namespaces []string) error {
	if len(in.batch.traces) == 0 {
		return nil
	}
	params := observerdb.ListForeignTracesParams{Namespaces: namespaces}
	for _, ev := range in.batch.traces {
		params.TraceIds = append(params.TraceIds, ev.span.TraceID)
	}
	rows, err := q.ListForeignTraces(ctx, params)
	if err != nil {
		return fmt.Errorf("check trace ownership: %w", err)
	}
	foreign := make(map[string]bool, len(rows))
	for _, id := range rows {
		foreign[string(id)] = true
	}
	in.batch.traces = slices.DeleteFunc(in.batch.traces, func(ev traceSpanEvent) bool { return foreign[string(ev.span.TraceID)] })
	return nil
}

// checkApps keeps operations that a grant allowed. Guardrail evidence from the
// span of a refused one goes too, or Lens could find it another source.
func (in *received) checkApps(ctx context.Context, q *observerdb.Queries, installation uuid.UUID) error {
	refused := make(map[string]bool, len(in.batch.apps))
	for _, op := range in.batch.apps {
		refused[string(op.TraceID)+string(op.SpanID)] = true
	}
	kept, err := filterAppOperations(ctx, q, installation, in.batch.apps)
	if err != nil {
		return fmt.Errorf("check observed grants: %w", err)
	}
	for _, op := range kept {
		delete(refused, string(op.TraceID)+string(op.SpanID))
	}
	in.batch.apps = kept
	in.batch.guardrails = slices.DeleteFunc(in.batch.guardrails, func(ev guardrailEvent) bool {
		return refused[string(ev.row.TraceID)+string(ev.row.SpanID)]
	})
	return nil
}

type grantTarget struct{ grant, target string }

// filterAppOperations keeps the operations that a current grant of the
// installation allowed when they started.
func filterAppOperations(ctx context.Context, q *observerdb.Queries, installation uuid.UUID, ops []observerdb.InsertAppOperationParams) ([]observerdb.InsertAppOperationParams, error) {
	if len(ops) == 0 {
		return ops, nil
	}
	params := observerdb.ListAppObservationTargetsParams{InstallationID: installation}
	for _, op := range ops {
		params.GrantIds = append(params.GrantIds, op.GrantID)
	}
	rows, err := q.ListAppObservationTargets(ctx, params)
	if err != nil {
		return nil, err
	}
	targets := make(map[grantTarget]*observerdb.ListAppObservationTargetsRow, len(rows))
	for i := range rows {
		targets[grantTarget{rows[i].GrantID, rows[i].TargetID}] = &rows[i]
	}
	valid := ops[:0]
	for _, op := range ops {
		t := targets[grantTarget{op.GrantID, op.TargetID}]
		mismatch := t == nil || t.ClientID != op.ClientID || t.UserID != op.UserID || t.AgentKind != op.AgentKind ||
			t.OrganizationID != op.OrganizationID || t.WorkspaceID != op.WorkspaceID || t.ApiKeyID != op.ApiKeyID ||
			t.ResourceKind != op.ResourceKind || t.ResourceUid != op.ResourceUid || t.ResourceName != op.ResourceName ||
			op.StartTime.Before(t.ApprovedAt.Time) || t.RevokedAt.Valid && !op.StartTime.Before(t.RevokedAt.Time) ||
			t.ExpiresAt.Valid && !op.StartTime.Before(t.ExpiresAt.Time)
		if mismatch {
			continue
		}
		scope := api.ResourceScope(t.Scope)
		var id string
		switch scope {
		case api.ResourceScopeWorkspace:
			id = t.WorkspaceID
		case api.ResourceScopeOrganisation:
			id = t.OrganizationID
		default:
			continue
		}
		if op.ResourceNamespace != api.ScopeNamespace(scope, id) {
			continue
		}
		op.AppName = t.AppName
		valid = append(valid, op)
	}
	return valid, nil
}

func (b *batch) addActivity(a scopedActivity) {
	for _, e := range a.Processes {
		b.processes = append(b.processes, observerdb.InsertProcessEventsParams{
			TenantNamespace:   a.namespace,
			AgentName:         a.AgentName,
			EventTime:         e.Time.AsTime(),
			PodNamespace:      a.namespace,
			PodName:           e.PodName,
			Process:           e.Process,
			ParentProcess:     e.ParentProcess,
			CommandInvocation: e.Command,
			Action:            e.Action,
			Source:            e.Source,
		})
	}
	for _, e := range a.Files {
		b.files = append(b.files, observerdb.InsertFileEventsParams{
			TenantNamespace:   a.namespace,
			AgentName:         a.AgentName,
			EventTime:         e.Time.AsTime(),
			PodNamespace:      a.namespace,
			PodName:           e.PodName,
			FilePathAccessed:  e.Path,
			Process:           e.Process,
			CommandInvocation: e.Command,
			Action:            e.Action,
			Source:            e.Source,
		})
	}
	for _, e := range a.Networks {
		b.networks = append(b.networks, observerdb.InsertNetworkEventsParams{
			TenantNamespace:   a.namespace,
			AgentName:         a.AgentName,
			EventTime:         e.Time.AsTime(),
			PodNamespace:      a.namespace,
			PodName:           e.PodName,
			DestinationDomain: e.Domain,
			DestinationIp:     e.Ip,
			DestinationPort:   e.Port,
			Protocol:          e.Protocol,
			Action:            e.Action,
			Source:            e.Source,
		})
	}
}
