package observer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	tracev1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// observationContract covers the meaning of an ObservationReport.
	observationContract = 1
	// guardrailRetention matches the control plane's.
	guardrailRetention = 30 * 24 * time.Hour
	maintainInterval   = 30 * time.Second
	ownerSweepInterval = 5 * time.Minute
)

// WorkerConfig describes the observer of a customer cluster.
type WorkerConfig struct {
	Config
	// Dir is a volume that no other observer mounts, and Capacity its size.
	Dir      string
	Capacity int64
	// Retention is how long captured model and tool content is kept.
	Retention time.Duration
	// Cached and Live read the cluster that is observed.
	Cached client.Reader
	Live   client.Reader
	// Server answers the connector and the runtime on Listener.
	Server   *grpc.Server
	Listener net.Listener
}

type worker struct {
	runtimepb.UnimplementedObservationsServer
	linkpb.UnimplementedObservationReportsServer
	archive   *archive
	retention time.Duration
	cached    client.Reader
	live      client.Reader
}

// ServeWorker keeps captured content on the cluster and offers its index to the
// connector, until ctx ends.
func ServeWorker(ctx context.Context, cfg WorkerConfig) error {
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate config: %w", err)
	}
	if cfg.Retention <= 0 {
		return errors.New("retention must be greater than zero")
	}
	store, err := openArchive(ctx, cfg.Dir, cfg.Capacity)
	if err != nil {
		return err
	}
	defer store.close()
	w := &worker{
		archive:   store,
		retention: cfg.Retention,
		cached:    cfg.Cached,
		live:      cfg.Live,
	}
	runtimepb.RegisterObservationsServer(cfg.Server, w)
	linkpb.RegisterObservationReportsServer(cfg.Server, w)

	// Accepted samples are stored after ctx ends, so the writer outlives it.
	writing, stopWriting := context.WithCancel(context.WithoutCancel(ctx))
	var writes sync.WaitGroup
	defer writes.Wait()
	defer stopWriting()
	writes.Go(func() { store.run(writing) })

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var tasks sync.WaitGroup
	defer tasks.Wait()
	defer cfg.Server.Stop()
	tasks.Go(func() {
		if err := cfg.Server.Serve(cfg.Listener); err != nil {
			cancel(fmt.Errorf("serve observations: %w", err))
		}
	})
	tasks.Go(func() { w.maintain(ctx) })
	defer cancel(nil)
	return collect(ctx, cfg.Config, w, w.export)
}

// installation returns the identity this cluster is bound to.
func (w *worker) installation(ctx context.Context) (*api.InstallationIdentity, error) {
	var current api.Installation
	if err := w.cached.Get(ctx, client.ObjectKey{Name: api.InstallationName}, &current); err != nil {
		return nil, status.Error(codes.Unavailable, "The cluster's installation could not be read")
	}
	if current.Spec.Identity == nil {
		return nil, status.Error(codes.Unavailable, "The cluster has not joined AgentZ")
	}
	return current.Spec.Identity, nil
}

// agent returns the current agent of a name, or nil.
func (w *worker) agent(ctx context.Context, namespace, name string) *metav1.PartialObjectMetadata {
	agent := agentMetadata()
	err := w.cached.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, agent)
	if err != nil {
		return nil
	}
	return agent
}

// uidAt returns an agent's UID, unless it was created after an event that an
// earlier agent of the same name must have caused.
func uidAt(agent *metav1.PartialObjectMetadata, at time.Time) string {
	if agent == nil || at.Before(agent.CreationTimestamp.Time) {
		return ""
	}
	return string(agent.UID)
}

func agentMetadata() *metav1.PartialObjectMetadata {
	agent := &metav1.PartialObjectMetadata{}
	agent.SetGroupVersionKind(api.SchemeGroupVersion.WithKind("Agent"))
	return agent
}

// observation is one span as it is stored and reported.
type observation struct {
	namespace string
	client    string
	detail    []detailRow
	span      *tracepb.ResourceSpans
}

// export stores a request's content with the reports that index it.
func (w *worker) export(ctx context.Context, req *tracev1.ExportTraceServiceRequest, app bool) (int, error) {
	installation, err := w.installation(ctx)
	if err != nil {
		return 0, err
	}
	var observations []observation
	rejected := 0
	rejected += eachSpan(req, app, func(resource *resourcepb.Resource, span *tracepb.Span, events []event) {
		if o, ok := w.observe(ctx, resource, span, events); ok {
			observations = append(observations, o)
		} else {
			rejected++
		}
	})
	if len(observations) == 0 {
		return rejected, nil
	}
	err = w.archive.update(ctx, func(tx *archiveTx) error {
		var accepted []observation
		for _, o := range observations {
			ok, err := tx.accepts(installation.InstallationID, o.namespace, o.client)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			for _, row := range o.detail {
				if err := tx.keep(row); err != nil {
					return err
				}
			}
			accepted = append(accepted, o)
		}
		return reportSpans(tx, accepted, app)
	})
	if errors.Is(err, errArchiveFull) {
		slog.ErrorContext(ctx, "refuse telemetry", slog.Any("err", err))
		full, detailErr := status.New(codes.ResourceExhausted, err.Error()).
			WithDetails(&errdetails.RetryInfo{RetryDelay: durationpb.New(5 * time.Second)})
		if detailErr != nil {
			return 0, detailErr
		}
		return 0, full.Err()
	}
	if err != nil {
		slog.ErrorContext(ctx, "store telemetry", slog.Any("err", err))
		return 0, status.Error(codes.Unavailable, "The observer could not store this telemetry")
	}
	return rejected, nil
}

// observe separates a span's content from its index. It refuses a span whose
// agent is unknown, since a later agent could take the same name.
func (w *worker) observe(ctx context.Context, resource *resourcepb.Resource, span *tracepb.Span, events []event) (observation, bool) {
	var o observation
	var extra []*commonpb.KeyValue
	var uid string
	start := unixNano(span.GetStartTimeUnixNano())
	expires := earlier(start, time.Now()).Add(w.retention)
	keep := func(row detailRow) bool {
		if proto.Size(row.content) == 0 || !row.expires.After(time.Now()) {
			return false
		}
		row.traceID, row.spanID, row.start = span.GetTraceId(), span.GetSpanId(), start
		o.detail = append(o.detail, row)
		return true
	}
	for _, ev := range events {
		var row detailRow
		switch {
		case ev.trace != nil:
			record := ev.trace.span
			uid = ev.trace.agentUID
			if ev.trace.mcpGateway {
				uid = uidAt(w.agent(ctx, record.TenantNamespace, record.AgentName), start)
			}
			if uid == "" {
				return observation{}, false
			}
			o.namespace = record.TenantNamespace
			row = detailRow{
				detailKey: detailKey{namespace: o.namespace, kind: kindTrace},
				owner:     uid,
				content: &runtimepb.ObservationDetail{
					InputMessages:  content(ev.trace.payload.InputMessages),
					OutputMessages: content(ev.trace.payload.OutputMessages),
					ToolArguments:  content(ev.trace.payload.ToolArguments),
					ToolResult:     content(ev.trace.payload.ToolResult),
					ErrorMessage:   shortened(record.ErrorMessage),
				},
			}
			if record.SpanClass == spanClassTool {
				row.content.ToolError = content(jsonValue(anyValue(attrsMap(span.GetAttributes())[attrToolError])))
			}
		case ev.app != nil:
			o.namespace = api.ScopeNamespace(api.ResourceScopeWorkspace, ev.app.WorkspaceID)
			o.client = ev.app.ClientID
			row = detailRow{
				detailKey: detailKey{namespace: o.namespace, kind: kindApp},
				owner:     ev.app.ClientID,
				content: &runtimepb.ObservationDetail{
					InputMessages:  content(ev.app.InputMessages),
					OutputMessages: content(ev.app.OutputMessages),
					ToolArguments:  content(ev.app.ToolArguments),
					ToolResult:     content(ev.app.ToolResult),
					ToolError:      content(ev.app.ToolError),
					ErrorMessage:   shortened(ev.app.ErrorMessage),
				},
			}
		case ev.guardrail != nil:
			o.namespace = cmp.Or(o.namespace, ev.guardrail.namespace)
			o.client = ev.guardrail.row.ClientID
			// Every intervention on a span shares one captured request.
			if !slices.ContainsFunc(o.detail, func(row detailRow) bool { return row.kind == kindGuardrail }) {
				keep(detailRow{
					detailKey: detailKey{namespace: ev.guardrail.namespace, kind: kindGuardrail},
					owner:     ev.guardrail.row.ClientID,
					expires:   ev.guardrail.row.OccurredAt.Add(guardrailRetention),
					content:   &runtimepb.ObservationDetail{GuardrailRequest: ev.guardrail.request},
				})
			}
			continue
		}
		if row.expires = expires; keep(row) {
			extra = append(extra, &commonpb.KeyValue{
				Key: attrDetailExpiresAt,
				Value: &commonpb.AnyValue{
					Value: &commonpb.AnyValue_IntValue{IntValue: expires.Unix()},
				},
			})
		}
	}
	o.span = projectSpan(resource, span, events, extra...)
	if uid != "" {
		// The MCP gateway reports an agent's name, which a later one may take.
		o.span.Resource.Attributes = setAttribute(o.span.Resource.Attributes, attrAgentZAgentUID, uid)
	}
	return o, true
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func content(raw []byte) []byte {
	if !hasPayloadValue(raw) {
		return nil
	}
	return raw
}

// shortened returns text only if its indexed copy is incomplete.
func shortened(text string) string {
	if len(text) <= maxText {
		return ""
	}
	return text
}

// reportSpans queues the index of stored spans, by namespace.
func reportSpans(tx *archiveTx, observations []observation, app bool) error {
	flush := func(namespace string, spans []*tracepb.ResourceSpans) error {
		if len(spans) == 0 {
			return nil
		}
		encoded, err := proto.Marshal(&tracev1.ExportTraceServiceRequest{ResourceSpans: spans})
		if err != nil {
			return err
		}
		report := &linkpb.ObservationReport{Namespace: namespace, NativeSpans: encoded}
		if app {
			report.NativeSpans, report.GatewaySpans = nil, encoded
		}
		_, err = tx.report(report, false)
		if errors.Is(err, errTooLarge) {
			slog.ErrorContext(tx.ctx, "discard a span too large to index", slog.String("namespace", namespace))
			return nil
		}
		return err
	}
	slices.SortStableFunc(observations, func(a, b observation) int { return cmp.Compare(a.namespace, b.namespace) })
	var spans []*tracepb.ResourceSpans
	size := 0
	for i, o := range observations {
		next := proto.Size(o.span)
		if i > 0 && (observations[i-1].namespace != o.namespace || size+next > maxReport) {
			if err := flush(observations[i-1].namespace, spans); err != nil {
				return err
			}
			spans, size = nil, 0
		}
		spans, size = append(spans, o.span), size+next
	}
	if len(observations) == 0 {
		return nil
	}
	return flush(observations[len(observations)-1].namespace, spans)
}

// insertBatch stores samples of process, file and network activity.
func (w *worker) insertBatch(ctx context.Context, b *batch) error {
	installation, err := w.installation(ctx)
	if err != nil {
		return err
	}
	s := samples{byNamespace: map[string][]*linkpb.AgentActivity{}}
	agents := map[client.ObjectKey]*metav1.PartialObjectMetadata{}
	owner := func(namespace, name string, at time.Time) string {
		key := client.ObjectKey{Namespace: namespace, Name: name}
		if _, ok := agents[key]; !ok {
			agents[key] = w.agent(ctx, namespace, name)
		}
		return uidAt(agents[key], at)
	}
	for _, e := range b.processes {
		if uid := owner(e.TenantNamespace, e.AgentName, e.EventTime); uid != "" {
			item := &linkpb.ProcessEvent{
				Time:          timestamppb.New(e.EventTime),
				PodName:       e.PodName,
				Process:       shorten(e.Process),
				ParentProcess: shorten(e.ParentProcess),
				Command:       shorten(e.CommandInvocation),
				Action:        e.Action,
				Source:        e.Source,
			}
			activity := s.agent(e.TenantNamespace, e.AgentName, uid, proto.Size(item))
			activity.Processes = append(activity.Processes, item)
		}
	}
	for _, e := range b.files {
		if uid := owner(e.TenantNamespace, e.AgentName, e.EventTime); uid != "" {
			item := &linkpb.FileEvent{
				Time:    timestamppb.New(e.EventTime),
				PodName: e.PodName,
				Path:    shorten(e.FilePathAccessed),
				Process: shorten(e.Process),
				Command: shorten(e.CommandInvocation),
				Action:  e.Action,
				Source:  e.Source,
			}
			activity := s.agent(e.TenantNamespace, e.AgentName, uid, proto.Size(item))
			activity.Files = append(activity.Files, item)
		}
	}
	for _, e := range b.networks {
		if uid := owner(e.TenantNamespace, e.AgentName, e.EventTime); uid != "" {
			item := &linkpb.NetworkEvent{
				Time:     timestamppb.New(e.EventTime),
				PodName:  e.PodName,
				Domain:   shorten(e.DestinationDomain),
				Ip:       e.DestinationIp,
				Port:     e.DestinationPort,
				Protocol: e.Protocol,
				Action:   e.Action,
				Source:   e.Source,
			}
			activity := s.agent(e.TenantNamespace, e.AgentName, uid, proto.Size(item))
			activity.Networks = append(activity.Networks, item)
		}
	}
	if len(s.byNamespace) == 0 {
		return nil
	}
	return w.archive.update(ctx, func(tx *archiveTx) error {
		for namespace, activities := range s.byNamespace {
			open, err := tx.accepts(installation.InstallationID, namespace, "")
			if err != nil {
				return err
			}
			if !open {
				continue
			}
			for _, activity := range activities {
				report := &linkpb.ObservationReport{
					Namespace: namespace,
					Activity:  []*linkpb.AgentActivity{activity},
				}
				stored, err := tx.report(report, true)
				if err != nil {
					return err
				}
				if stored {
					continue
				}
				for _, gap := range missing(activity) {
					if err := tx.drop(namespace, gap); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

// samples groups activity by agent, starting another group when one is large.
type samples struct {
	byNamespace map[string][]*linkpb.AgentActivity
	current     map[string]*linkpb.AgentActivity
	sizes       map[string]int
}

func (s *samples) agent(namespace, name, uid string, size int) *linkpb.AgentActivity {
	if s.current == nil {
		s.current, s.sizes = map[string]*linkpb.AgentActivity{}, map[string]int{}
	}
	if s.current[uid] == nil || s.sizes[uid]+size > maxReport {
		s.current[uid], s.sizes[uid] = &linkpb.AgentActivity{AgentName: name, AgentUid: uid}, 0
		s.byNamespace[namespace] = append(s.byNamespace[namespace], s.current[uid])
	}
	s.sizes[uid] += size
	return s.current[uid]
}

// missing describes activity that is being dropped.
func missing(activity *linkpb.AgentActivity) []*linkpb.ObservationGap {
	var gaps []*linkpb.ObservationGap
	gaps = appendGap(gaps, activity, "process", activity.Processes)
	gaps = appendGap(gaps, activity, "file", activity.Files)
	return appendGap(gaps, activity, "network", activity.Networks)
}

func appendGap[T interface{ GetTime() *timestamppb.Timestamp }](gaps []*linkpb.ObservationGap, activity *linkpb.AgentActivity, kind string, items []T) []*linkpb.ObservationGap {
	if len(items) == 0 {
		return gaps
	}
	order := func(a, b T) int { return a.GetTime().AsTime().Compare(b.GetTime().AsTime()) }
	return append(gaps, &linkpb.ObservationGap{
		AgentName: activity.AgentName,
		AgentUid:  activity.AgentUid,
		Kind:      kind,
		Dropped:   int64(len(items)),
		StartedAt: slices.MinFunc(items, order).GetTime(),
		EndedAt:   slices.MaxFunc(items, order).GetTime(),
	})
}

// Drain offers the oldest reports until the connector leaves.
func (w *worker) Drain(stream grpc.BidiStreamingServer[linkpb.ObservationReceipt, linkpb.ObservationBatch]) error {
	ctx := stream.Context()
	for {
		batch, err := w.archive.next(ctx)
		if err != nil {
			slog.ErrorContext(ctx, "read pending reports", slog.Any("err", err))
			return status.Error(codes.Unavailable, "Pending reports could not be read")
		}
		if batch == nil {
			select {
			case <-w.archive.pending:
			// A connector that just left can have taken the signal.
			case <-time.After(5 * time.Second):
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		if err := stream.Send(batch); err != nil {
			return err
		}
		receipt, err := stream.Recv()
		if err != nil {
			return err
		}
		if string(receipt.SourceId) != string(batch.SourceId) || receipt.Through < batch.FirstSequence {
			return status.Error(codes.FailedPrecondition, "The receipt does not cover the reports that were sent")
		}
		if err := w.archive.acknowledge(ctx, receipt); err != nil {
			slog.ErrorContext(ctx, "acknowledge reports", slog.Any("err", err))
			return status.Error(codes.Unavailable, "The receipt could not be stored")
		}
	}
}

// Retire closes intake for a workspace, or for the installation when the
// reference names none, and says when nothing of it is left.
func (w *worker) Retire(ctx context.Context, ref *runtimepb.WorkspaceRef) (*runtimepb.ObservationRetirement, error) {
	if (ref.WorkspaceId == "") != (ref.Uid == "") || ref.OrganizationId == "" || ref.InstallationId == "" {
		return nil, status.Error(codes.InvalidArgument, "Name either a workspace and its UID, or only the installation")
	}
	scope, namespace := ref.InstallationId, ""
	if ref.WorkspaceId != "" {
		if err := w.workspace(ctx, ref); err != nil {
			return nil, err
		}
		namespace = api.ScopeNamespace(api.ResourceScopeWorkspace, ref.WorkspaceId)
		scope = namespace
	} else {
		var current api.Installation
		if err := w.live.Get(ctx, client.ObjectKey{Name: api.InstallationName}, &current); err != nil {
			return nil, status.Error(codes.Unavailable, "The cluster's installation could not be read")
		}
		identity := current.Spec.Identity
		if identity == nil || identity.InstallationID != ref.InstallationId || identity.OrganizationID != ref.OrganizationId {
			return nil, status.Error(codes.PermissionDenied, "The installation does not match this cluster")
		}
	}
	pending, err := w.archive.retire(ctx, scope, namespace)
	if err != nil {
		slog.ErrorContext(ctx, "retire observations", slog.Any("err", err))
		return nil, status.Error(codes.Unavailable, "Captured detail could not be removed")
	}
	return &runtimepb.ObservationRetirement{Settled: pending == 0, PendingReports: pending}, nil
}

// Read streams captured values. Only the control plane decides who may ask.
func (w *worker) Read(req *runtimepb.ReadObservationsRequest, stream grpc.ServerStreamingServer[runtimepb.ObservedChunk]) error {
	if err := w.workspace(stream.Context(), req.GetWorkspace()); err != nil {
		return err
	}
	return w.archive.read(req, stream)
}

// Purge removes what an external agent or app left in a workspace.
func (w *worker) Purge(ctx context.Context, owner *runtimepb.ObservationOwner) (*emptypb.Empty, error) {
	ref := owner.GetWorkspace()
	if owner.ClientId == "" || ref.GetUid() == "" || ref.GetInstallationId() == "" {
		return nil, status.Error(codes.InvalidArgument, "A workspace and a client are required")
	}
	if err := w.workspace(ctx, ref); err != nil {
		return nil, err
	}
	namespace := api.ScopeNamespace(api.ResourceScopeWorkspace, ref.WorkspaceId)
	if err := w.archive.purgeClient(ctx, namespace, owner.ClientId); err != nil {
		slog.ErrorContext(ctx, "purge observations", slog.Any("err", err))
		return nil, status.Error(codes.Unavailable, "Captured detail could not be removed")
	}
	return &emptypb.Empty{}, nil
}

// workspace checks that ref names the Workspace on this cluster.
func (w *worker) workspace(ctx context.Context, ref *runtimepb.WorkspaceRef) error {
	err := runtime.CheckWorkspace(ctx, w.live, ref)
	if _, ok := status.FromError(err); ok {
		return err
	}
	slog.WarnContext(ctx, "check workspace", slog.Any("err", err))
	return status.Error(codes.Unavailable, "The workspace could not be checked")
}

// maintain expires detail, reports gaps and forgets agents that were removed.
func (w *worker) maintain(ctx context.Context) {
	ticker := time.NewTicker(maintainInterval)
	defer ticker.Stop()
	var swept time.Time
	for {
		err := w.archive.purge(ctx, "expires_at <= ?", time.Now().Unix())
		if err == nil {
			err = w.archive.update(ctx, func(tx *archiveTx) error { return tx.reportGaps("") })
		}
		if err == nil && time.Since(swept) >= ownerSweepInterval {
			err = w.sweepAgents(ctx)
			swept = time.Now()
		}
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "maintain captured detail", slog.Any("err", err))
		}
		w.archive.logBacklog(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweepAgents removes the detail of agents that no longer exist, whenever and
// however they were deleted.
func (w *worker) sweepAgents(ctx context.Context) error {
	owners, err := w.archive.agents(ctx)
	if err != nil {
		return err
	}
	for namespace, uids := range owners {
		var current metav1.PartialObjectMetadataList
		current.SetGroupVersionKind(api.SchemeGroupVersion.WithKind("AgentList"))
		if err := w.live.List(ctx, &current, client.InNamespace(namespace)); err != nil {
			return fmt.Errorf("list agents: %w", err)
		}
		for _, uid := range uids {
			if slices.ContainsFunc(current.Items, func(agent metav1.PartialObjectMetadata) bool { return string(agent.UID) == uid }) {
				continue
			}
			err := w.archive.purge(ctx, "namespace = ? AND kind = 'trace' AND owner = ?", namespace, uid)
			if err != nil {
				return err
			}
		}
	}
	return nil
}
