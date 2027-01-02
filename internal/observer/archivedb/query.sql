-- name: EvidenceSize :one
SELECT CAST(
  (SELECT COALESCE(SUM(size), 0) FROM reports WHERE sample = 0)
  + (SELECT COALESCE(SUM(size), 0) FROM detail WHERE kind = 'guardrail')
AS INTEGER);

-- name: SampleSizes :many
SELECT namespace, CAST(SUM(size) AS INTEGER) AS size FROM reports WHERE sample = 1 GROUP BY namespace;

-- name: DetailSizes :many
SELECT namespace, CAST(SUM(size) AS INTEGER) AS size FROM detail WHERE kind <> 'guardrail' GROUP BY namespace;

-- name: RetiredScopes :many
SELECT scope FROM retired;

-- name: Purged :one
SELECT EXISTS (SELECT 1 FROM purged WHERE namespace = ? AND client_id = ?);

-- A replayed export keeps what it stored first.
-- name: KeepDetail :execrows
INSERT INTO detail (namespace, kind, owner, trace_id, span_id, start_time, expires_at, size, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING;

-- name: EvictDetail :many
DELETE FROM detail WHERE id IN (
  SELECT d.id FROM detail d WHERE d.namespace = ? AND d.kind <> 'guardrail' ORDER BY d.expires_at LIMIT ?
) RETURNING namespace, kind, size;

-- name: PurgeExpiredDetail :many
DELETE FROM detail WHERE id IN (SELECT d.id FROM detail d WHERE d.expires_at <= ? LIMIT ?)
RETURNING namespace, kind, size;

-- name: PurgeOwnerDetail :many
DELETE FROM detail WHERE id IN (
  SELECT d.id FROM detail d WHERE d.namespace = ? AND d.kind = ? AND d.owner = ? LIMIT ?
) RETURNING namespace, kind, size;

-- An empty namespace purges every workspace.
-- name: PurgeNamespaceDetail :many
DELETE FROM detail WHERE id IN (
  SELECT d.id FROM detail d WHERE d.namespace = sqlc.arg(namespace) OR sqlc.arg(namespace) = '' LIMIT sqlc.arg(max)
) RETURNING namespace, kind, size;

-- name: NextSequence :one
INSERT INTO sources (id, sequence) VALUES (?, 1)
ON CONFLICT (id) DO UPDATE SET sequence = sequence + 1 RETURNING sequence;

-- name: QueueReport :exec
INSERT INTO reports (source_id, sequence, namespace, sample, size, body) VALUES (?, ?, ?, ?, ?, ?);

-- name: DropSamples :exec
INSERT INTO gaps (namespace, agent_name, agent_uid, kind, started_at, ended_at, dropped, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (namespace, agent_uid, kind) DO UPDATE SET
  started_at = MIN(started_at, excluded.started_at),
  ended_at = MAX(ended_at, excluded.ended_at),
  dropped = dropped + excluded.dropped,
  updated_at = excluded.updated_at;

-- An empty namespace takes the intervals of every workspace that have ended.
-- name: TakeGaps :many
DELETE FROM gaps
WHERE namespace = sqlc.arg(namespace) OR (sqlc.arg(namespace) = '' AND updated_at < sqlc.arg(quiet_before))
RETURNING namespace, agent_name, agent_uid, kind, started_at, ended_at, dropped;

-- name: CloseGaps :exec
UPDATE gaps SET updated_at = 0;

-- The rows must come from the index in order. A sort can need a temporary
-- file, and the observer has nowhere to create one.
-- name: PendingReports :many
SELECT source_id, sequence, body FROM reports
WHERE source_id = (SELECT source_id FROM reports ORDER BY id LIMIT 1)
ORDER BY sequence LIMIT 256;

-- name: AcknowledgeReports :many
DELETE FROM reports WHERE source_id = ? AND sequence <= ? RETURNING namespace, sample, size;

-- name: Detail :one
SELECT body FROM detail
WHERE namespace = ? AND kind = ? AND trace_id = ? AND span_id = ? AND start_time = ? AND owner = ? AND expires_at > ?;

-- name: PurgeClient :exec
INSERT INTO purged (namespace, client_id) VALUES (?, ?) ON CONFLICT DO NOTHING;

-- name: Retire :exec
INSERT INTO retired (scope) VALUES (?) ON CONFLICT DO NOTHING;

-- name: CountReports :one
SELECT COUNT(*) FROM reports WHERE namespace = sqlc.arg(namespace) OR sqlc.arg(namespace) = '';

-- name: Backlog :one
SELECT COUNT(*) AS reports, CAST(COALESCE(SUM(size), 0) AS INTEGER) AS size FROM reports;

-- name: OldestReport :one
SELECT body FROM reports ORDER BY id LIMIT 1;

-- name: DetailOwners :many
SELECT DISTINCT namespace, owner FROM detail WHERE kind = 'trace';
