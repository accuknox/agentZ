#!/usr/bin/env bash
# One step of an Agent volume's offline migration Job. Runs in the OpenCode v2
# agent image with the Agent home volume at $HOME, no credentials and no network.
# Every step is safe to rerun after any failure.
set -euo pipefail

data=$HOME/.local/share/opencode
db=$data/opencode.db
backup=$data/opencode.v1-backup.db
here=$(dirname "$0")

sql() { BUN_BE_BUN=1 opencode "$here/sqlite.js" "$@"; }
fail() { echo "$*" | tee /dev/termination-log >&2; exit 1; }
intact() { [[ $(sql "$1" "PRAGMA integrity_check") == ok ]]; }
has_table() { [[ $(sql "$1" "SELECT count(*) FROM pragma_table_list WHERE name = '$2'") == 1 ]]; }

preflight() {
  if [[ ! -e $db ]]; then
    [[ ! -e $data/opencode-stable.db ]] || fail "only opencode-stable.db exists but v1 used opencode.db: decide which history to keep"
    echo "no database: nothing to migrate"
    return
  fi
  [[ ! -e $data/opencode-stable.db ]] || echo "ignoring opencode-stable.db left by an older build"
  # Room for the backup and for v2's copy of every message, with WAL headroom.
  local size=0 file copies=2 free table rows
  for file in "$db" "$db-wal"; do
    [[ ! -e $file ]] || size=$((size + $(stat -c %s "$file")))
  done
  [[ ! -e $backup ]] || copies=1
  free=$(df --output=avail -B1 "$data" | tail -n1)
  ((free >= size * copies + 64 * 1024 * 1024)) || fail "need $((size * copies)) bytes plus headroom, $free free"
  if [[ -e $backup ]]; then
    intact "$backup" || fail "existing backup failed its integrity check"
    echo "backup exists: $backup"
    return
  fi
  for table in session_message session_input session_context_epoch; do
    has_table "$db" "$table" || continue
    rows=$(sql "$db" "SELECT count(*) FROM $table")
    ((rows == 0)) || fail "v1 experimental table $table has $rows rows that v2 would not migrate"
  done
  rm -f "$backup.partial"
  sql "$db" "VACUUM INTO '$backup.partial'"
  intact "$backup.partial" || fail "new backup failed its integrity check"
  mv "$backup.partial" "$backup"
  echo "backup created: $backup"
}

migrate() {
  [[ -e $db ]] || return 0
  local password auth server response body
  password=$(head -c 32 /dev/urandom | base64 -w0)
  auth=$(printf 'opencode:%s' "$password" | base64 -w0)
  OPENCODE_PASSWORD=$password opencode serve --hostname 127.0.0.1 --port 4096 &
  server=$!
  trap 'kill "$server" 2>/dev/null; wait "$server"' EXIT
  while kill -0 "$server" 2>/dev/null; do
    sleep 1
    # Refused connections and "service starting" mean the server is still booting.
    { exec 3<>/dev/tcp/127.0.0.1/4096; } 2>/dev/null || continue
    printf 'GET /api/experimental/migration/v1 HTTP/1.0\r\nAuthorization: Basic %s\r\n\r\n' "$auth" >&3
    response=$(timeout 10 cat <&3) || true
    exec 3<&-
    body=${response##*$'\r\n\r\n'}
    echo "$body"
    case $response in
      'HTTP/1.'?' 503 '*) [[ $body == *'"code":"service_starting"'* ]] || fail "OpenCode is unavailable: $body" ;;
      'HTTP/1.'?' 200 '*)
        [[ $body != *'"status":"error"'* ]] || fail "OpenCode v1 migration failed: $body"
        # Only the status endpoint's "completed" means done, never a full progress bar.
        if [[ $body == '{"status":"completed"}' ]]; then
          kill "$server"
          wait "$server" || true
          trap - EXIT
          return
        fi
        ;;
      *) fail "OpenCode answered the migration status with ${response%%$'\r\n'*}: $body" ;;
    esac
  done
  fail "OpenCode exited before the migration completed"
}

backfill() {
  if [[ ! -e $db ]]; then
    echo '{"database":false}' | tee /dev/termination-log
    return
  fi
  sql "$db" < "$here/backfill.sql"
  intact "$db" || fail "migrated database failed its integrity check"
  local report problems
  IFS=$'\t' read -r report problems < <(sql "$db" "$(cat <<'SQL'
WITH attributed AS (
  SELECT message_id AS id, data -> '$.metadata."agentz.dev/actor"' AS actor,
    data -> '$.metadata."agentz.dev/input-id"' AS input_id
  FROM part
  WHERE json_extract(data, '$.type') = 'text'
    AND (json_type(data, '$.metadata."agentz.dev/actor"') IS NOT NULL
      OR json_type(data, '$.metadata."agentz.dev/input-id"') IS NOT NULL)
), attached AS (
  SELECT DISTINCT message_id AS id FROM part WHERE json_type(data, '$.metadata.agentz_attachment') = 'object'
), counts AS (
  SELECT
    (SELECT count(*) FROM session_v2) AS sessions,
    (SELECT count(*) FROM session_message) AS messages,
    (SELECT count(*) FROM session s WHERE NOT EXISTS (SELECT 1 FROM session_v2 v WHERE v.id = s.id)) AS missing_sessions,
    (SELECT count(*) FROM message m WHERE NOT EXISTS (SELECT 1 FROM session_message v WHERE v.id = m.id)) AS missing_messages,
    (SELECT count(*) FROM session s JOIN session_v2 v USING (id) WHERE v.parent_id IS NOT s.parent_id) AS parent_mismatches,
    (SELECT count(DISTINCT id) FROM attributed) AS legacy_attributed,
    (SELECT count(DISTINCT id) FROM session_message v JOIN attributed a USING (id)
      WHERE v.data -> '$.metadata."agentz.dev/actor"' IS a.actor
        AND v.data -> '$.metadata."agentz.dev/input-id"' IS a.input_id) AS attributed,
    (SELECT count(*) FROM attached) AS legacy_attachments,
    (SELECT count(*) FROM session_message v JOIN attached USING (id)
      WHERE json_type(v.data, '$.metadata."agentz.dev/attachments"') = 'array') AS attachments
)
SELECT json_object('database', json('true'), 'sessions', sessions, 'messages', messages,
    'missingSessions', missing_sessions, 'missingMessages', missing_messages,
    'parentMismatches', parent_mismatches, 'attributed', attributed, 'legacyAttributed', legacy_attributed,
    'attachments', attachments, 'legacyAttachments', legacy_attachments),
  missing_sessions + missing_messages + parent_mismatches + legacy_attributed - attributed + legacy_attachments - attachments
FROM counts
SQL
)")
  ((problems == 0)) || fail "migration lost data: $report"
  echo "$report" | tee /dev/termination-log
}

# Rollback: puts the pristine v1 database back, keeping the v2 one aside. Every
# writer must be stopped. The used backup is archived, so a later migration
# backs up the then-current v1 database again.
restore() {
  local file
  if [[ -e $db ]] && has_table "$db" session_v2; then
    for file in "$db-wal" "$db-shm" "$db"; do
      [[ ! -e $file ]] || mv "$file" "$data/opencode.v2-rolled-back.db${file#"$db"}"
    done
    echo "moved the v2 database aside"
  fi
  if [[ ! -e $backup ]]; then
    echo "no unrestored v1 backup" | tee /dev/termination-log
    return
  fi
  intact "$backup" || fail "backup failed its integrity check"
  if [[ ! -e $db ]]; then
    cp "$backup" "$db.partial"
    mv "$db.partial" "$db"
  fi
  mv "$backup" "$data/opencode.v1-backup-restored-$(date +%s).db"
  echo "restored opencode.db from the v1 backup" | tee /dev/termination-log
}

"$1"
