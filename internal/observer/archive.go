package observer

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"github.com/pressly/goose/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/observer/archivedb"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

const (
	// maxReport bounds the encoded report before compression. Only a single
	// large span exceeds it.
	maxReport = 128 << 10
	// maxBatch bounds the reports sent at once, within one link message.
	maxBatch = 240 << 10

	// rowOverhead approximates what SQLite stores beyond each body.
	rowOverhead = 256
	pageSize    = 4096
	groupLimit  = 64
	evictBatch  = 64
	sweepBatch  = 500
	gapQuiet    = 30 * time.Second

	kindTrace     = "trace"
	kindApp       = "app"
	kindGuardrail = "guardrail"
)

var (
	errArchiveFull = errors.New("the observer's volume has no room for required evidence")
	errTooLarge    = errors.New("the record is too large to report")
	errNoDetail    = errors.New("the cluster no longer keeps this detail")
)

// Reports come from other machines, so their limit stops a decompression bomb.
// Detail is this observer's own, and as large as an export can be.
var (
	encoder, _       = zstd.NewWriter(nil)
	reportDecoder, _ = zstd.NewReader(nil, zstd.WithDecoderMaxMemory(16<<20))
	detailDecoder, _ = zstd.NewReader(nil, zstd.WithDecoderMaxMemory(2*DefaultOTLPTraceMaxMessageSize))
)

// archive keeps captured content on this cluster, and what the control plane
// indexes until it confirms receipt. One goroutine writes, so its counters are
// authoritative and concurrent exports share a commit.
type archive struct {
	db      *sql.DB
	reads   *sql.DB
	lock    *os.File
	limit   int64
	writes  chan *write
	pending chan struct{}

	source  uuid.UUID
	usage   usage
	retired map[string]bool
}

// usage counts stored bytes. Evidence covers reports of spans and guardrail
// detail, which nothing may displace.
type usage struct {
	evidence int64
	samples  map[string]int64
	detail   map[string]int64
}

// required counts what cannot be removed to make room.
func (u usage) required() int64 {
	n := u.evidence
	for _, size := range u.samples {
		n += size
	}
	return n
}

func (u usage) total() int64 {
	n := u.required()
	for _, size := range u.detail {
		n += size
	}
	return n
}

func (u usage) clone() usage {
	return usage{
		evidence: u.evidence,
		samples:  maps.Clone(u.samples),
		detail:   maps.Clone(u.detail),
	}
}

type detailKey struct {
	namespace string
	kind      string
	traceID   []byte
	spanID    []byte
	start     time.Time
}

type detailRow struct {
	detailKey
	owner   string
	expires time.Time
	content *runtimepb.ObservationDetail
}

// openArchive opens the database in dir, and fails while another process has it.
func openArchive(ctx context.Context, dir string, capacity int64) (*archive, error) {
	lock, err := os.OpenFile(filepath.Join(dir, "observer.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open observer volume: %w", err)
	}
	a := &archive{
		lock:    lock,
		source:  uuid.New(),
		writes:  make(chan *write),
		pending: make(chan struct{}, 1),
		retired: map[string]bool{},
		// The rest of the volume is for the write-ahead log and page overhead.
		limit: capacity / 4 * 3,
	}
	if err := a.open(ctx, dir, capacity); err != nil {
		a.close()
		return nil, err
	}
	return a, nil
}

func (a *archive) open(ctx context.Context, dir string, capacity int64) error {
	if err := syscall.Flock(int(a.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another observer is using this volume: %w", err)
	}
	// page_size takes effect only when the database is created, so it comes first.
	dsn := "file:" + filepath.Join(dir, "observer.db") + "?_pragma=page_size(4096)&_pragma=busy_timeout(5000)" +
		"&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=journal_size_limit(67108864)"
	pages := fmt.Sprintf("&_pragma=max_page_count(%d)", capacity/10*9/pageSize)
	var err error
	if a.db, err = sql.Open("sqlite", dsn+pages+"&_txlock=immediate"); err != nil {
		return err
	}
	a.db.SetMaxOpenConns(1)
	if a.reads, err = sql.Open("sqlite", dsn+"&_pragma=query_only(1)"); err != nil {
		return err
	}
	a.reads.SetMaxOpenConns(4)
	if err := migrate(ctx, a.db); err != nil {
		return fmt.Errorf("open observer database: %w", err)
	}
	return a.load(ctx)
}

// migrate brings the schema up to date, and refuses a database that a newer
// release has changed.
func migrate(ctx context.Context, db *sql.DB) error {
	migrations, err := fs.Sub(archivedb.Migrations, "migrations")
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrations, goose.WithDisableGlobalRegistry(true))
	if err != nil {
		return err
	}
	if _, err := provider.Up(ctx); err != nil {
		return err
	}
	current, err := provider.GetDBVersion(ctx)
	if err != nil {
		return err
	}
	sources := provider.ListSources()
	if known := sources[len(sources)-1].Version; current > known {
		return fmt.Errorf("the observer database has version %d, from a newer release", current)
	}
	return nil
}

func (a *archive) load(ctx context.Context) error {
	q := archivedb.New(a.db)
	evidence, err := q.EvidenceSize(ctx)
	if err != nil {
		return fmt.Errorf("measure observer database: %w", err)
	}
	samples, err := q.SampleSizes(ctx)
	if err != nil {
		return fmt.Errorf("measure observer database: %w", err)
	}
	detail, err := q.DetailSizes(ctx)
	if err != nil {
		return fmt.Errorf("measure observer database: %w", err)
	}
	retired, err := q.RetiredScopes(ctx)
	if err != nil {
		return fmt.Errorf("measure observer database: %w", err)
	}
	a.usage = usage{evidence: evidence, samples: map[string]int64{}, detail: map[string]int64{}}
	for _, row := range samples {
		a.usage.samples[row.Namespace] = row.Size
	}
	for _, row := range detail {
		a.usage.detail[row.Namespace] = row.Size
	}
	for _, scope := range retired {
		a.retired[scope] = true
	}
	return nil
}

func (a *archive) close() {
	if a.db != nil {
		_ = a.db.Close()
	}
	if a.reads != nil {
		_ = a.reads.Close()
	}
	_ = a.lock.Close()
}

type write struct {
	ctx   context.Context
	apply func(*archiveTx) error
	done  chan error
}

// archiveTx is one write. Counters take effect with the commit.
type archiveTx struct {
	q     *archivedb.Queries
	ctx   context.Context
	usage usage
	// closed is shared by every write. Scopes join it with the commit.
	closed   map[string]bool
	retired  []string
	reported bool
	limit    int64
	source   uuid.UUID
}

// update runs apply in a durable transaction, alone or with other writes.
// apply can run more than once.
func (a *archive) update(ctx context.Context, apply func(*archiveTx) error) error {
	w := &write{ctx: ctx, apply: apply, done: make(chan error, 1)}
	select {
	case a.writes <- w:
	case <-ctx.Done():
		return ctx.Err()
	}
	// The outcome is known only once the transaction ends.
	return <-w.done
}

// run writes until ctx ends.
func (a *archive) run(ctx context.Context) {
	for {
		var group []*write
		select {
		case w := <-a.writes:
			group = append(group, w)
		case <-ctx.Done():
			return
		}
	more:
		for len(group) < groupLimit {
			select {
			case w := <-a.writes:
				group = append(group, w)
			default:
				break more
			}
		}
		if err := a.commit(group); err == nil || len(group) == 1 {
			for _, w := range group {
				w.done <- err
			}
			continue
		}
		// One write must not fail the others that shared its transaction.
		for _, w := range group {
			w.done <- a.commit([]*write{w})
		}
	}
}

func (a *archive) commit(group []*write) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sqlTx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("write to the observer's volume: %w", err)
	}
	defer sqlTx.Rollback()
	tx := &archiveTx{
		q:      archivedb.New(sqlTx),
		ctx:    ctx,
		usage:  a.usage.clone(),
		closed: a.retired,
		limit:  a.limit,
		source: a.source,
	}
	for _, w := range group {
		if err := cmp.Or(w.ctx.Err(), w.apply(tx)); err != nil {
			return full(err)
		}
	}
	if err := sqlTx.Commit(); err != nil {
		return full(fmt.Errorf("commit to the observer's volume: %w", err))
	}
	a.usage = tx.usage
	for _, scope := range tx.retired {
		a.retired[scope] = true
	}
	if tx.reported {
		select {
		case a.pending <- struct{}{}:
		default:
		}
	}
	return nil
}

func full(err error) error {
	failure, ok := errors.AsType[*sqlite.Error](err)
	if ok && failure.Code()&0xff == sqlite3.SQLITE_FULL {
		return errArchiveFull
	}
	return err
}

// accepts reports whether intake is open for a client, or for an agent when
// client is empty.
func (tx *archiveTx) accepts(installation, namespace, client string) (bool, error) {
	gone := tx.closed[installation] || tx.closed[namespace] ||
		slices.Contains(tx.retired, installation) || slices.Contains(tx.retired, namespace)
	if gone {
		return false, nil
	}
	if client == "" {
		return true, nil
	}
	purged, err := tx.q.Purged(tx.ctx, archivedb.PurgedParams{Namespace: namespace, ClientID: client})
	return !purged, err
}

// keep stores captured content, making room by removing the oldest content of
// the workspace that holds the most. Model and tool content that could not fit
// even then is left out, so that it never costs the operation its index.
func (tx *archiveTx) keep(row detailRow) error {
	body, err := compress(row.content)
	if err != nil {
		return err
	}
	size := int64(len(body)) + rowOverhead
	if row.kind != kindGuardrail && tx.usage.required()+size > tx.detailLimit() {
		slog.WarnContext(tx.ctx, "no room for captured content", slog.String("namespace", row.namespace), slog.Int64("bytes", size))
		return nil
	}
	if err := tx.reserve(size, row.kind == kindGuardrail); err != nil {
		return err
	}
	stored, err := tx.q.KeepDetail(tx.ctx, archivedb.KeepDetailParams{
		Namespace: row.namespace,
		Kind:      row.kind,
		Owner:     row.owner,
		TraceID:   row.traceID,
		SpanID:    row.spanID,
		StartTime: row.start.UnixMicro(),
		ExpiresAt: row.expires.Unix(),
		Size:      size,
		Body:      body,
	})
	if err != nil {
		return fmt.Errorf("store captured detail: %w", err)
	}
	if stored == 0 {
		return nil
	}
	if row.kind == kindGuardrail {
		tx.usage.evidence += size
		return nil
	}
	tx.usage.detail[row.namespace] += size
	return nil
}

func (tx *archiveTx) detailLimit() int64 { return tx.limit / 10 * 9 }

// reserve makes room for size bytes. Detail leaves a tenth of the space free,
// so evidence rarely has to wait for an eviction.
func (tx *archiveTx) reserve(size int64, evidence bool) error {
	limit := tx.limit
	if !evidence {
		limit = tx.detailLimit()
	}
	for tx.usage.total()+size > limit {
		var largest string
		for namespace, held := range tx.usage.detail {
			if held > tx.usage.detail[largest] {
				largest = namespace
			}
		}
		if largest == "" {
			return errArchiveFull
		}
		rows, err := tx.q.EvictDetail(tx.ctx, archivedb.EvictDetailParams{Namespace: largest, Limit: evictBatch})
		if err != nil {
			return fmt.Errorf("remove captured detail: %w", err)
		}
		if forget(&tx.usage, rows) == 0 {
			return fmt.Errorf("the observer's counters disagree with its database for %s", largest)
		}
	}
	return nil
}

// removedDetail is what every deletion of detail returns.
type removedDetail interface {
	~struct {
		Namespace string
		Kind      string
		Size      int64
	}
}

// forget subtracts removed detail from u and returns how many rows went.
func forget[R removedDetail](u *usage, rows []R) int {
	for _, row := range rows {
		removed := archivedb.EvictDetailRow(row)
		if removed.Kind == kindGuardrail {
			u.evidence -= removed.Size
			continue
		}
		if u.detail[removed.Namespace] -= removed.Size; u.detail[removed.Namespace] <= 0 {
			delete(u.detail, removed.Namespace)
		}
	}
	return len(rows)
}

// report queues what the control plane will index. It says false for samples
// that there was no room for.
func (tx *archiveTx) report(report *linkpb.ObservationReport, sample bool) (bool, error) {
	report.CapturedAt = timestamppb.Now()
	body, err := compress(report)
	if err != nil {
		return false, err
	}
	if len(body) > maxBatch {
		return false, errTooLarge
	}
	size := int64(len(body)) + rowOverhead
	if sample {
		// Each workspace may hold as much as is still free, so one that floods
		// always leaves room for the others.
		free := tx.limit / 8
		for _, held := range tx.usage.samples {
			free -= held
		}
		if tx.usage.samples[report.Namespace]+size > free {
			return false, nil
		}
	}
	if err := tx.reserve(size, !sample); err != nil {
		if sample && errors.Is(err, errArchiveFull) {
			return false, nil
		}
		return false, err
	}
	sequence, err := tx.q.NextSequence(tx.ctx, tx.source[:])
	if err != nil {
		return false, fmt.Errorf("number the report: %w", err)
	}
	queued := archivedb.QueueReportParams{
		SourceID:  tx.source[:],
		Sequence:  sequence,
		Namespace: report.Namespace,
		Size:      size,
		Body:      body,
	}
	if sample {
		queued.Sample = 1
	}
	if err := tx.q.QueueReport(tx.ctx, queued); err != nil {
		return false, fmt.Errorf("store the report: %w", err)
	}
	tx.reported = true
	if !sample {
		tx.usage.evidence += size
		return true, nil
	}
	tx.usage.samples[report.Namespace] += size
	return true, nil
}

// drop extends the interval whose samples are missing.
func (tx *archiveTx) drop(namespace string, gap *linkpb.ObservationGap) error {
	err := tx.q.DropSamples(tx.ctx, archivedb.DropSamplesParams{
		Namespace: namespace,
		AgentName: gap.AgentName,
		AgentUid:  gap.AgentUid,
		Kind:      gap.Kind,
		StartedAt: gap.StartedAt.AsTime().UnixMicro(),
		EndedAt:   gap.EndedAt.AsTime().UnixMicro(),
		Dropped:   gap.Dropped,
		UpdatedAt: time.Now().UnixMicro(),
	})
	if err != nil {
		return fmt.Errorf("record dropped samples: %w", err)
	}
	return nil
}

// reportGaps reports the intervals that have ended. namespace limits it to one
// workspace and includes intervals that are still open.
func (tx *archiveTx) reportGaps(namespace string) error {
	gaps, err := tx.q.TakeGaps(tx.ctx, archivedb.TakeGapsParams{
		Namespace:   namespace,
		QuietBefore: time.Now().Add(-gapQuiet).UnixMicro(),
	})
	if err != nil {
		return fmt.Errorf("read dropped samples: %w", err)
	}
	reports := map[string]*linkpb.ObservationReport{}
	for _, row := range gaps {
		if reports[row.Namespace] == nil {
			reports[row.Namespace] = &linkpb.ObservationReport{Namespace: row.Namespace}
		}
		gap := &linkpb.ObservationGap{
			AgentName: row.AgentName,
			AgentUid:  row.AgentUid,
			Kind:      row.Kind,
			StartedAt: timestamppb.New(time.UnixMicro(row.StartedAt)),
			EndedAt:   timestamppb.New(time.UnixMicro(row.EndedAt)),
			Dropped:   row.Dropped,
		}
		reports[row.Namespace].Gaps = append(reports[row.Namespace].Gaps, gap)
	}
	for _, report := range reports {
		if _, err := tx.report(report, false); err != nil {
			return err
		}
	}
	return nil
}

// next returns the oldest pending reports, or nil when there are none.
func (a *archive) next(ctx context.Context) (*linkpb.ObservationBatch, error) {
	rows, err := archivedb.New(a.reads).PendingReports(ctx)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	batch := &linkpb.ObservationBatch{
		Contract:      observationContract,
		SourceId:      rows[0].SourceID,
		FirstSequence: rows[0].Sequence,
	}
	size := 0
	for _, row := range rows {
		if size += len(row.Body); size > maxBatch && len(batch.Reports) > 0 {
			break
		}
		batch.Reports = append(batch.Reports, row.Body)
	}
	return batch, nil
}

// acknowledge forgets reports that the control plane has stored. The detail
// they describe stays.
func (a *archive) acknowledge(ctx context.Context, receipt *linkpb.ObservationReceipt) error {
	return a.update(ctx, func(tx *archiveTx) error {
		arg := archivedb.AcknowledgeReportsParams{SourceID: receipt.SourceId, Sequence: receipt.Through}
		rows, err := tx.q.AcknowledgeReports(tx.ctx, arg)
		if err != nil {
			return fmt.Errorf("forget stored reports: %w", err)
		}
		for _, row := range rows {
			if row.Sample == 0 {
				tx.usage.evidence -= row.Size
				continue
			}
			if tx.usage.samples[row.Namespace] -= row.Size; tx.usage.samples[row.Namespace] <= 0 {
				delete(tx.usage.samples, row.Namespace)
			}
		}
		return nil
	})
}

// detail returns the content captured with one operation of an owner.
func (a *archive) detail(ctx context.Context, key detailKey, owner string) (*runtimepb.ObservationDetail, error) {
	body, err := archivedb.New(a.reads).Detail(ctx, archivedb.DetailParams{
		Namespace: key.namespace,
		Kind:      key.kind,
		TraceID:   key.traceID,
		SpanID:    key.spanID,
		StartTime: key.start.UnixMicro(),
		Owner:     owner,
		ExpiresAt: time.Now().Unix(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoDetail
	}
	if err != nil {
		return nil, fmt.Errorf("read captured detail: %w", err)
	}
	content := &runtimepb.ObservationDetail{}
	return content, decompress(detailDecoder, body, content)
}

// purge removes detail in batches that remove chooses, a little at a time so
// that exports keep committing in between.
func (a *archive) purge(ctx context.Context, remove func(tx *archiveTx) (int, error)) error {
	for {
		var n int
		err := a.update(ctx, func(tx *archiveTx) error {
			var err error
			n, err = remove(tx)
			if err != nil {
				return fmt.Errorf("remove captured detail: %w", err)
			}
			return nil
		})
		if err != nil || n < sweepBatch {
			return err
		}
	}
}

// purgeExpired removes the detail whose retention has ended.
func (a *archive) purgeExpired(ctx context.Context) error {
	now := time.Now().Unix()
	return a.purge(ctx, func(tx *archiveTx) (int, error) {
		arg := archivedb.PurgeExpiredDetailParams{ExpiresAt: now, Limit: sweepBatch}
		rows, err := tx.q.PurgeExpiredDetail(tx.ctx, arg)
		return forget(&tx.usage, rows), err
	})
}

// purgeOwner removes the detail of one agent or app.
func (a *archive) purgeOwner(ctx context.Context, namespace, kind, owner string) error {
	return a.purge(ctx, func(tx *archiveTx) (int, error) {
		arg := archivedb.PurgeOwnerDetailParams{Namespace: namespace, Kind: kind, Owner: owner, Limit: sweepBatch}
		rows, err := tx.q.PurgeOwnerDetail(tx.ctx, arg)
		return forget(&tx.usage, rows), err
	})
}

// purgeClient removes an app's detail and refuses what arrives for it later.
func (a *archive) purgeClient(ctx context.Context, namespace, client string) error {
	err := a.update(ctx, func(tx *archiveTx) error {
		return tx.q.PurgeClient(tx.ctx, archivedb.PurgeClientParams{Namespace: namespace, ClientID: client})
	})
	if err != nil {
		return err
	}
	return a.purgeOwner(ctx, namespace, kindApp, client)
}

// retire closes intake for a namespace, or for all of them when it is empty,
// and removes what is left once every report has been stored. scope is what
// stays closed.
func (a *archive) retire(ctx context.Context, scope, namespace string) (pending int64, err error) {
	err = a.update(ctx, func(tx *archiveTx) error {
		if err := tx.q.Retire(tx.ctx, scope); err != nil {
			return fmt.Errorf("close intake: %w", err)
		}
		tx.retired = append(tx.retired, scope)
		if namespace == "" {
			// Every interval is reported, including those still open.
			if err := tx.q.CloseGaps(tx.ctx); err != nil {
				return fmt.Errorf("close dropped intervals: %w", err)
			}
		}
		if err := tx.reportGaps(namespace); err != nil {
			return err
		}
		pending, err = tx.q.CountReports(tx.ctx, namespace)
		return err
	})
	if err != nil || pending > 0 {
		return pending, err
	}
	return 0, a.purge(ctx, func(tx *archiveTx) (int, error) {
		arg := archivedb.PurgeNamespaceDetailParams{Namespace: namespace, Max: sweepBatch}
		rows, err := tx.q.PurgeNamespaceDetail(tx.ctx, arg)
		return forget(&tx.usage, rows), err
	})
}

// logBacklog reports what is waiting for the control plane.
func (a *archive) logBacklog(ctx context.Context) {
	q := archivedb.New(a.reads)
	backlog, err := q.Backlog(ctx)
	if err != nil {
		slog.WarnContext(ctx, "measure report backlog", slog.Any("err", err))
		return
	}
	attrs := []any{slog.Int64("reports", backlog.Reports), slog.Int64("bytes", backlog.Size)}
	oldest, err := q.OldestReport(ctx)
	report := &linkpb.ObservationReport{}
	if err == nil && decompress(reportDecoder, oldest, report) == nil {
		attrs = append(attrs, slog.Duration("oldest", time.Since(report.CapturedAt.AsTime()).Round(time.Second)))
	}
	slog.InfoContext(ctx, "observer backlog", attrs...)
}

func compress(m proto.Message) ([]byte, error) {
	raw, err := proto.Marshal(m)
	if err != nil {
		return nil, err
	}
	return encoder.EncodeAll(raw, nil), nil
}

func decompress(decoder *zstd.Decoder, body []byte, m proto.Message) error {
	raw, err := decoder.DecodeAll(body, nil)
	if err != nil {
		return err
	}
	return proto.Unmarshal(raw, m)
}

// agents returns the UIDs that own captured detail, by namespace.
func (a *archive) agents(ctx context.Context) (map[string][]string, error) {
	rows, err := archivedb.New(a.reads).DetailOwners(ctx)
	if err != nil {
		return nil, fmt.Errorf("list owners of captured detail: %w", err)
	}
	owners := map[string][]string{}
	for _, row := range rows {
		owners[row.Namespace] = append(owners[row.Namespace], row.Owner)
	}
	return owners, nil
}
