package observer

import (
	"cmp"
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/accuknox/agentz/internal/link/linkpb"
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

//go:embed archive.sql
var archiveSchema string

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
	dsn := "file:" + filepath.Join(dir, "observer.db") +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=journal_size_limit(67108864)"
	var err error
	if a.db, err = sql.Open("sqlite", dsn+"&_txlock=immediate"); err != nil {
		return err
	}
	a.db.SetMaxOpenConns(1)
	if a.reads, err = sql.Open("sqlite", dsn+"&_pragma=query_only(1)"); err != nil {
		return err
	}
	a.reads.SetMaxOpenConns(4)

	var version, pageSize int64
	if err := a.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("open observer database: %w", err)
	}
	if err := a.db.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, fmt.Sprintf("PRAGMA max_page_count = %d", capacity/10*9/pageSize)); err != nil {
		return err
	}
	switch version {
	case 0:
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, archiveSchema+"PRAGMA user_version = 1;"); err != nil {
			return fmt.Errorf("create observer database: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	case 1:
	default:
		return fmt.Errorf("the observer database has version %d, from a newer release", version)
	}
	return a.load(ctx)
}

func (a *archive) load(ctx context.Context) error {
	a.usage = usage{samples: map[string]int64{}, detail: map[string]int64{}}
	rows, err := a.db.QueryContext(ctx, `
		SELECT 'evidence', '', COALESCE(SUM(size), 0) FROM reports WHERE sample = 0
		UNION ALL SELECT 'evidence', '', COALESCE(SUM(size), 0) FROM detail WHERE kind = 'guardrail'
		UNION ALL SELECT 'samples', namespace, SUM(size) FROM reports WHERE sample = 1 GROUP BY namespace
		UNION ALL SELECT 'detail', namespace, SUM(size) FROM detail WHERE kind <> 'guardrail' GROUP BY namespace
		UNION ALL SELECT 'retired', scope, 0 FROM retired`)
	if err != nil {
		return fmt.Errorf("measure observer database: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var class, scope string
		var size int64
		if err := rows.Scan(&class, &scope, &size); err != nil {
			return err
		}
		switch class {
		case "evidence":
			a.usage.evidence += size
		case "samples":
			a.usage.samples[scope] = size
		case "detail":
			a.usage.detail[scope] = size
		case "retired":
			a.retired[scope] = true
		}
	}
	return rows.Err()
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
	*sql.Tx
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
		Tx:     sqlTx,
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
	if err := tx.Commit(); err != nil {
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
	var purged bool
	err := tx.QueryRowContext(tx.ctx, "SELECT EXISTS (SELECT 1 FROM purged WHERE namespace = ? AND client_id = ?)", namespace, client).Scan(
		&purged,
	)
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
	// A replayed export keeps what it stored first.
	result, err := tx.ExecContext(tx.ctx, `
		INSERT INTO detail (namespace, kind, owner, trace_id, span_id, start_time, expires_at, size, body)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		row.namespace, row.kind, row.owner, row.traceID, row.spanID, row.start.UnixMicro(), row.expires.Unix(), size, body)
	if err != nil {
		return fmt.Errorf("store captured detail: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if row.kind == kindGuardrail {
		tx.usage.evidence += size
	} else {
		tx.usage.detail[row.namespace] += size
	}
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
		n, err := tx.remove(`id IN (SELECT id FROM detail WHERE namespace = ? AND kind <> 'guardrail'
			ORDER BY expires_at LIMIT ?)`, largest, evictBatch)
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("the observer's counters disagree with its database for %s", largest)
		}
	}
	return nil
}

// remove deletes the detail that matches where and returns how many rows went.
func (tx *archiveTx) remove(where string, args ...any) (int, error) {
	rows, err := tx.QueryContext(tx.ctx, "DELETE FROM detail WHERE "+where+" RETURNING namespace, kind, size", args...)
	if err != nil {
		return 0, fmt.Errorf("remove captured detail: %w", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var namespace, kind string
		var size int64
		if err := rows.Scan(&namespace, &kind, &size); err != nil {
			return 0, err
		}
		n++
		if kind == kindGuardrail {
			tx.usage.evidence -= size
			continue
		}
		if tx.usage.detail[namespace] -= size; tx.usage.detail[namespace] <= 0 {
			delete(tx.usage.detail, namespace)
		}
	}
	return n, rows.Err()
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
	var sequence int64
	err = tx.QueryRowContext(tx.ctx, `INSERT INTO sources (id, sequence) VALUES (?, 1)
		ON CONFLICT (id) DO UPDATE SET sequence = sequence + 1 RETURNING sequence`, tx.source[:]).Scan(&sequence)
	if err != nil {
		return false, fmt.Errorf("number the report: %w", err)
	}
	_, err = tx.ExecContext(tx.ctx, `INSERT INTO reports (source_id, sequence, namespace, sample, size, body)
		VALUES (?, ?, ?, ?, ?, ?)`, tx.source[:], sequence, report.Namespace, sample, size, body)
	if err != nil {
		return false, fmt.Errorf("store the report: %w", err)
	}
	if sample {
		tx.usage.samples[report.Namespace] += size
	} else {
		tx.usage.evidence += size
	}
	tx.reported = true
	return true, nil
}

// drop extends the interval whose samples are missing.
func (tx *archiveTx) drop(namespace string, gap *linkpb.ObservationGap) error {
	_, err := tx.ExecContext(tx.ctx, `
		INSERT INTO gaps (namespace, agent_name, agent_uid, kind, started_at, ended_at, dropped, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (namespace, agent_uid, kind) DO UPDATE SET
			started_at = MIN(started_at, excluded.started_at), ended_at = MAX(ended_at, excluded.ended_at),
			dropped = dropped + excluded.dropped, updated_at = excluded.updated_at`,
		namespace, gap.AgentName, gap.AgentUid, gap.Kind,
		gap.StartedAt.AsTime().UnixMicro(), gap.EndedAt.AsTime().UnixMicro(), gap.Dropped, time.Now().UnixMicro())
	if err != nil {
		return fmt.Errorf("record dropped samples: %w", err)
	}
	return nil
}

// reportGaps reports the intervals that have ended. namespace limits it to one
// workspace and includes intervals that are still open.
func (tx *archiveTx) reportGaps(namespace string) error {
	rows, err := tx.QueryContext(tx.ctx, `
		DELETE FROM gaps WHERE namespace = ? OR (? = '' AND updated_at < ?)
		RETURNING namespace, agent_name, agent_uid, kind, started_at, ended_at, dropped`,
		namespace, namespace, time.Now().Add(-gapQuiet).UnixMicro())
	if err != nil {
		return fmt.Errorf("read dropped samples: %w", err)
	}
	defer rows.Close()
	reports := map[string]*linkpb.ObservationReport{}
	for rows.Next() {
		var scope string
		var started, ended int64
		gap := &linkpb.ObservationGap{}
		err := rows.Scan(&scope, &gap.AgentName, &gap.AgentUid, &gap.Kind, &started, &ended, &gap.Dropped)
		if err != nil {
			return err
		}
		gap.StartedAt = timestamppb.New(time.UnixMicro(started))
		gap.EndedAt = timestamppb.New(time.UnixMicro(ended))
		if reports[scope] == nil {
			reports[scope] = &linkpb.ObservationReport{Namespace: scope}
		}
		reports[scope].Gaps = append(reports[scope].Gaps, gap)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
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
	// The rows must come from the index in order. A sort can need a temporary
	// file, and the observer has nowhere to create one.
	rows, err := a.reads.QueryContext(ctx, `
		SELECT source_id, sequence, body FROM reports
		WHERE source_id = (SELECT source_id FROM reports ORDER BY id LIMIT 1)
		ORDER BY sequence LIMIT 256`)
	if err != nil {
		return nil, fmt.Errorf("read pending reports: %w", err)
	}
	defer rows.Close()
	var batch *linkpb.ObservationBatch
	size := 0
	for rows.Next() {
		var source, body []byte
		var sequence int64
		if err := rows.Scan(&source, &sequence, &body); err != nil {
			return nil, err
		}
		if batch == nil {
			batch = &linkpb.ObservationBatch{
				Contract:      observationContract,
				SourceId:      source,
				FirstSequence: sequence,
			}
		}
		if size += len(body); size > maxBatch && len(batch.Reports) > 0 {
			break
		}
		batch.Reports = append(batch.Reports, body)
	}
	return batch, rows.Err()
}

// acknowledge forgets reports that the control plane has stored. The detail
// they describe stays.
func (a *archive) acknowledge(ctx context.Context, receipt *linkpb.ObservationReceipt) error {
	return a.update(ctx, func(tx *archiveTx) error {
		rows, err := tx.QueryContext(tx.ctx, `DELETE FROM reports WHERE source_id = ? AND sequence <= ?
			RETURNING namespace, sample, size`, receipt.SourceId, receipt.Through)
		if err != nil {
			return fmt.Errorf("forget stored reports: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var namespace string
			var sample bool
			var size int64
			if err := rows.Scan(&namespace, &sample, &size); err != nil {
				return err
			}
			if !sample {
				tx.usage.evidence -= size
			} else if tx.usage.samples[namespace] -= size; tx.usage.samples[namespace] <= 0 {
				delete(tx.usage.samples, namespace)
			}
		}
		return rows.Err()
	})
}

// detail returns the content captured with one operation of an owner.
func (a *archive) detail(ctx context.Context, key detailKey, owner string) (*runtimepb.ObservationDetail, error) {
	var body []byte
	err := a.reads.QueryRowContext(ctx, `SELECT body FROM detail
		WHERE namespace = ? AND kind = ? AND trace_id = ? AND span_id = ? AND start_time = ? AND owner = ? AND expires_at > ?`,
		key.namespace, key.kind, key.traceID, key.spanID, key.start.UnixMicro(), owner, time.Now().Unix()).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoDetail
	}
	if err != nil {
		return nil, fmt.Errorf("read captured detail: %w", err)
	}
	content := &runtimepb.ObservationDetail{}
	return content, decompress(detailDecoder, body, content)
}

// purge removes the detail that matches where, a little at a time so that
// exports keep committing in between.
func (a *archive) purge(ctx context.Context, where string, args ...any) error {
	for {
		var n int
		err := a.update(ctx, func(tx *archiveTx) error {
			var err error
			n, err = tx.remove("id IN (SELECT id FROM detail WHERE "+where+" LIMIT ?)", append(args[:len(args):len(args)], sweepBatch)...)
			return err
		})
		if err != nil || n < sweepBatch {
			return err
		}
	}
}

// purgeClient removes an app's detail and refuses what arrives for it later.
func (a *archive) purgeClient(ctx context.Context, namespace, client string) error {
	err := a.update(ctx, func(tx *archiveTx) error {
		_, err := tx.ExecContext(
			tx.ctx, "INSERT INTO purged (namespace, client_id) VALUES (?, ?) ON CONFLICT DO NOTHING", namespace,
			client,
		)
		return err
	})
	if err != nil {
		return err
	}
	return a.purge(ctx, "namespace = ? AND kind = 'app' AND owner = ?", namespace, client)
}

// retire closes intake for a namespace, or for all of them when it is empty,
// and removes what is left once every report has been stored. scope is what
// stays closed.
func (a *archive) retire(ctx context.Context, scope, namespace string) (pending int64, err error) {
	err = a.update(ctx, func(tx *archiveTx) error {
		if _, err := tx.ExecContext(tx.ctx, `INSERT INTO retired (scope) VALUES (?) ON CONFLICT DO NOTHING`, scope); err != nil {
			return fmt.Errorf("close intake: %w", err)
		}
		tx.retired = append(tx.retired, scope)
		if namespace != "" {
			if err := tx.reportGaps(namespace); err != nil {
				return err
			}
		} else if err := tx.reportAllGaps(); err != nil {
			return err
		}
		return tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM reports WHERE ? = '' OR namespace = ?`, namespace, namespace).Scan(&pending)
	})
	if err != nil || pending > 0 {
		return pending, err
	}
	return 0, a.purge(ctx, "? = '' OR namespace = ?", namespace, namespace)
}

func (tx *archiveTx) reportAllGaps() error {
	if _, err := tx.ExecContext(tx.ctx, "UPDATE gaps SET updated_at = 0"); err != nil {
		return fmt.Errorf("close dropped intervals: %w", err)
	}
	return tx.reportGaps("")
}

// logBacklog reports what is waiting for the control plane.
func (a *archive) logBacklog(ctx context.Context) {
	var reports, size int64
	var oldest []byte
	err := a.reads.QueryRowContext(
		ctx, `SELECT COUNT(*), COALESCE(SUM(size), 0), (SELECT body FROM reports ORDER BY id LIMIT 1) FROM reports`,
	).
		Scan(&reports, &size, &oldest)
	if err != nil {
		slog.WarnContext(ctx, "measure report backlog", slog.Any("err", err))
		return
	}
	attrs := []any{slog.Int64("reports", reports), slog.Int64("bytes", size)}
	report := &linkpb.ObservationReport{}
	if reports > 0 && decompress(reportDecoder, oldest, report) == nil {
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
	rows, err := a.reads.QueryContext(ctx, "SELECT DISTINCT namespace, owner FROM detail WHERE kind = 'trace'")
	if err != nil {
		return nil, fmt.Errorf("list owners of captured detail: %w", err)
	}
	defer rows.Close()
	owners := map[string][]string{}
	for rows.Next() {
		var namespace, owner string
		if err := rows.Scan(&namespace, &owner); err != nil {
			return nil, err
		}
		owners[namespace] = append(owners[namespace], owner)
	}
	return owners, rows.Err()
}
