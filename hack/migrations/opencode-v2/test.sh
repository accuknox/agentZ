#!/usr/bin/env bash
# Tests the migration on a realistic v1 fixture, all in Docker: the per-volume Job
# steps offline, the Postgres, node phase and evaluation phases, and the rollback.
# Usage: V1_IMAGE=<main-line agent image> V2_IMAGE=<OpenCode v2 agent image> ./test.sh [TEST...]
# Needs Bun and web's dependencies (bun install in web) to check the chat timeline.
set -euo pipefail
shopt -s inherit_errexit

POSTGRES_IMAGE=${POSTGRES_IMAGE:-postgres:17-alpine}
ETCD_IMAGE=${ETCD_IMAGE:-registry.k8s.io/etcd:3.6.6-0}
APISERVER_IMAGE=${APISERVER_IMAGE:-registry.k8s.io/kube-apiserver:v1.35.0}
# shellcheck source=migrate.sh
source "$(dirname "$0")/migrate.sh"
repo=$(git -C "$here" rev-parse --show-toplevel)
id=opencode-v2-test-$$
tmp=$(mktemp -d)
trap 'docker rm -f "$id-llm" "$id-v1" "$id-v2" "$id-crash" "$id-pg" "$id-etcd" "$id-api" >/dev/null 2>&1
  docker network rm "$id" >/dev/null 2>&1; rm -rf "$tmp"' EXIT
chmod 755 "$tmp"
mkdir -m 777 "$tmp/fixture" "$tmp/config"
install -m 666 /dev/null "$tmp/termination-log"
fixture=$tmp/fixture
data=.local/share/opencode
export LC_ALL=C
actor='{"version": 1, "type": "user", "id": "fixture-user", "name": "Fixture User"}'
files='[{"id": "att_1", "filename": "notes.txt", "mediaType": "text/plain", "path": ".agentz/attachments/notes.txt", "size": 5},
  {"id": "att_2", "filename": "data.csv", "mediaType": "text/csv", "path": ".agentz/attachments/data.csv", "size": 8}]'

ok() { printf 'ok %s\n' "$*"; }
fail() { printf 'FAIL %s\n' "$*" >&2; exit 1; }
wait_http() {
  for _ in {1..150}; do
    curl -fsS --max-time 5 -o /dev/null "$@" 2>/dev/null && return
    sleep 0.2
  done
  fail "$* never answered"
}

# Runs one job.sh step the way the migration Job does: offline, unprivileged, with
# a read-only root, an empty /etc/opencode and the volume as the Agent home.
step() {
  local home=$1 name=$2
  shift 2
  docker run --rm --network none --user 1000:1000 --read-only --tmpfs /tmp:uid=1000 --tmpfs /etc/opencode:uid=1000 \
    -v "$home:/home/agentz" -v "$here:/migration:ro" -v "$tmp/termination-log:/dev/termination-log" \
    -e HOME=/home/agentz -e OPENCODE_DB=opencode.db -e XDG_CONFIG_HOME=/tmp -e OPENCODE_DISABLE_CLAUDE_CODE=1 \
    -w /tmp "$@" --entrypoint bash "$V2_IMAGE" /migration/job.sh "$name"
}

# Runs SQL against a database of a fixture home: QUERY's rows, or a script on stdin.
sqlite() {
  docker run --rm -i --network none --user 1000:1000 -v "$1/$data:/data" -v "$here:/migration:ro" -e BUN_BE_BUN=1 \
    --entrypoint opencode "$V2_IMAGE" /migration/sqlite.js "/data/$2" "${@:3}"
}
digest() { sqlite "$1" opencode.db "SELECT id, session_id, type, seq, data FROM session_message ORDER BY id" | sha256sum; }

serve_v1() {
  docker run -d --name "$id-v1" --network "$id" -p 127.0.0.1::4096 --user 1000:1000 --tmpfs /etc/opencode \
    -v "$1:/home/agentz" -v "$tmp/config:/config:ro" -e OPENCODE_CONFIG=/config/opencode.json -w /home/agentz \
    "$V1_IMAGE" serve --hostname 0.0.0.0 --port 4096 >/dev/null
  v1=http://$(docker port "$id-v1" 4096)
  wait_http "$v1/session"
}

serve_v2() {
  local password
  password=$(head -c 24 /dev/urandom | base64)
  docker run -d --name "$id-v2" -p 127.0.0.1::4096 --user 1000:1000 --tmpfs /tmp:uid=1000 --tmpfs /etc/opencode:uid=1000 \
    -v "$fixture:/home/agentz" -e HOME=/home/agentz -e OPENCODE_DB=opencode.db -e XDG_CONFIG_HOME=/tmp \
    -e OPENCODE_PASSWORD="$password" -w /tmp --entrypoint opencode "$V2_IMAGE" serve --hostname 0.0.0.0 --port 4096 >/dev/null
  port=$(docker port "$id-v2" 4096 | cut -d: -f2)
  (umask 077 && printf 'user = "opencode:%s"\n' "$password" > "$tmp/curlrc")
  wait_http -K "$tmp/curlrc" "http://127.0.0.1:$port/api/session"
}

# Sends an attributed user message with a caller-chosen id, then applies the jq filter $4.
# There, attach(indexes) puts those of $files ahead of the typed text, as the v1 gateway did.
v1_say() {
  jq -n --arg text "$2" --arg id "$3" --argjson actor "$actor" --argjson files "$files" '
  def attach(indexes): .parts = [$files[indexes] as $file | .parts[0] | .synthetic = true | .metadata.agentz_attachment = $file
    | .text = "<attached_file>\npath: \"/home/agentz/\($file.path)\"\nname: \"\($file.filename)\"\n</attached_file>"] + .parts;
  {
    messageID: $id, model: {providerID: "fake", modelID: "fake"},
    parts: [{type: "text", text: $text, metadata: {"agentz.dev/actor": $actor, "agentz.dev/input-id": ("input-" + $id)}}]
  } | '"${4:-.}" | curl -fsS "$v1/session/$1/message" -H 'content-type: application/json' -d @- >/dev/null
}
v1_session() { curl -fsS "$v1/session" -H 'content-type: application/json' -d "$1" | jq -r .id; }

# Every session with its parent, and every message, as v1 serves them.
v1_snapshot() {
  local session
  for session in $(curl -fsS "$v1/session" | jq -r '.[].id'); do
    curl -fsS "$v1/session/$session" | jq -c '{id, parentID}'
    curl -fsS "$v1/session/$session/message" | jq -c --arg session "$session" '.[] | {session: $session, id: .info.id}'
  done | sort
}

seed() {
  local chat run judge parent attachments synthetic n
  : "${V1_IMAGE:?set V1_IMAGE to an OpenCode v1 agent image}"
  : "${V2_IMAGE:?set V2_IMAGE to the OpenCode v2 agent image}"
  docker network create "$id" >/dev/null
  jq -n --arg url "http://$id-llm:8080/v1" '{
    model: "fake/fake", small_model: "fake/fake", permission: "allow",
    provider: {fake: {npm: "@ai-sdk/openai-compatible", name: "Fake", options: {baseURL: $url, apiKey: "fixture"},
      models: {fake: {name: "fake", limit: {context: 128000, output: 8192}}}}}
  }' > "$tmp/config/opencode.json"
  docker run -d --name "$id-llm" --network "$id" -e BUN_BE_BUN=1 -v "$here/test:/test:ro" \
    --entrypoint opencode "$V2_IMAGE" /test/fake-llm.js >/dev/null
  serve_v1 "$fixture"
  chat=$(v1_session '{"title": "multi-turn chat"}')
  for n in 1 2 3; do v1_say "$chat" "turn $n" "msg_fixture_chat_$n"; done
  run=$(v1_session '{"title": "workflow run", "permission": [
    {"permission": "*", "pattern": "*", "action": "allow"}, {"permission": "question", "pattern": "*", "action": "deny"}]}')
  v1_say "$run" DO_BASH msg_fixture_run_1
  judge=$(v1_session '{"title": "judge", "permission": [{"permission": "*", "pattern": "*", "action": "deny"}]}')
  v1_say "$judge" "judge this" msg_fixture_judge_1
  parent=$(v1_session '{"title": "delegation"}')
  v1_say "$parent" DO_TASK msg_fixture_task_1
  attachments=$(v1_session '{"title": "attachments"}')
  v1_say "$attachments" "compare these" msg_fixture_attach_1 'attach(0, 1)'
  v1_say "$attachments" "" msg_fixture_attach_2 'attach(1)'
  synthetic=$(v1_session '{"title": "synthetic"}')
  v1_say "$synthetic" "workflow result" msg_fixture_synthetic_1 '.parts[0].synthetic = true'
  large=$(v1_session '{"title": "large"}')
  for n in $(seq -w 1 300); do v1_say "$large" "note $n" "msg_fixture_large_$n" '.noReply = true'; done
  v1_snapshot > "$tmp/v1.snapshot"
  docker rm -f "$id-v1" >/dev/null
  delegation=$parent
  child=$(jq -r 'select(.parentID != null) | .id' "$tmp/v1.snapshot")
  [[ -n $child ]] || fail "fixture has no subagent session"
  ok "seeded v1 fixture: $(grep -c parentID "$tmp/v1.snapshot") sessions, $(grep -c '"session"' "$tmp/v1.snapshot") messages"
}

test_job_steps() {
  local backup report rows
  cp -a "$fixture" "$tmp/crash"
  [[ $(step "$fixture" preflight) == *'backup created'* ]] || fail "preflight did not create a backup"
  backup=$(sha256sum < "$fixture/$data/opencode.v1-backup.db")
  [[ $(sqlite "$fixture" opencode.v1-backup.db "PRAGMA integrity_check") == ok ]] || fail "backup is corrupt"
  [[ $(step "$fixture" preflight) == *'backup exists'* ]] || fail "preflight did not keep the backup"
  ok "preflight backs up once and validates the backup"

  step "$fixture" migrate -v "$here/test:/test:ro" -e PATH=/test/stub:/bin > "$tmp/stub.log"
  grep -q '"numerator":7,"denominator":7' "$tmp/stub.log" && [[ $(tail -n1 "$tmp/stub.log") == '{"status":"completed"}' ]] ||
    fail "migration step finished before completed: $(cat "$tmp/stub.log")"
  ok "full progress is not completion; only status completed is"

  [[ $(step "$fixture" migrate | tail -n1) == '{"status":"completed"}' ]] || fail "migration did not complete"
  report=$(step "$fixture" backfill)
  [[ $(cat "$tmp/termination-log") == "$report" ]] || fail "report missing from the termination log"
  [[ $(jq .attributed <<< "$report") == "$(grep -c '"id":"msg_fixture_' "$tmp/v1.snapshot")" ]] || fail "attribution count: $report"
  [[ $(jq .attachments <<< "$report") == 2 ]] || fail "attachment count: $report"
  rows=$(digest "$fixture")
  step "$fixture" preflight >/dev/null
  [[ $(step "$fixture" migrate | tail -n1) == '{"status":"completed"}' ]] || fail "migration rerun did not complete"
  [[ $(step "$fixture" backfill) == "$report" && $(digest "$fixture") == "$rows" ]] || fail "rerun changed the migrated database"
  [[ $(sha256sum < "$fixture/$data/opencode.v1-backup.db") == "$backup" ]] || fail "rerun changed the backup"
  ok "migrated and backfilled offline; reruns leave database and backup unchanged: $report"
}

# A volume without a database passes through; one with only opencode-stable.db stops.
test_empty_volume() {
  local empty=$tmp/empty
  mkdir -m 777 "$empty"
  [[ $(step "$empty" preflight) == *'no database'* && -z $(step "$empty" migrate) ]] || fail "empty volume preflight or migrate"
  [[ $(step "$empty" backfill) == '{"database":false}' && ! -e $empty/$data/opencode.db ]] || fail "empty volume backfill"
  mkdir -p "$empty/$data"
  cp "$fixture/$data/opencode.v1-backup.db" "$empty/$data/opencode-stable.db"
  ! step "$empty" preflight 2>/dev/null || fail "preflight accepted a volume with only opencode-stable.db"
  [[ $(cat "$tmp/termination-log") == *opencode-stable.db* ]] || fail "stable-only failure not reported"
  ok "an empty volume passes through; a stable-only volume stops at preflight"
}

# The migrated sessions, read through the v2 API, keep v1's ids, parents and attribution.
test_v2_api() {
  local session
  serve_v2
  for session in $(jq -r 'select(.session == null) | .id' "$tmp/v1.snapshot"); do
    transcript_session "$session"
  done > "$tmp/v2.transcripts"
  jq -c '{id: .session_id, parentID: .session.parentID}, (.session_id as $session | .messages[] | {session: $session, id})' \
    "$tmp/v2.transcripts" | sort > "$tmp/v2.snapshot"
  [[ -z $(comm -23 "$tmp/v1.snapshot" "$tmp/v2.snapshot") ]] || fail "v1 data missing from v2: $(comm -23 "$tmp/v1.snapshot" "$tmp/v2.snapshot" | head)"
  jq -se --argjson count "$(grep -c '"id":"msg_fixture_' "$tmp/v1.snapshot")" '[.[].messages[] | select(.id | startswith("msg_fixture_"))]
    | length == $count and all(.metadata."agentz.dev/actor" == $actor and .metadata."agentz.dev/input-id" == "input-" + .id)' \
    --argjson actor "$actor" "$tmp/v2.transcripts" >/dev/null || fail "attribution not restored in the v2 API"
  ok "v2 API serves every v1 session and message id, parent link and attribution"

  bun "$here/test/timeline.ts" < <(jq -c . "$tmp/v2.transcripts") > "$tmp/timeline"
  jq -se --slurpfile v2 "$tmp/v2.transcripts" --argjson actor "$actor" --argjson files "$files" '
    map(select(.messageID | startswith("msg_fixture_")))
    | length == ([$v2[].messages[] | select(.type == "user" and (.id | startswith("msg_fixture_")))] | length)
    and all(.actor == $actor)
    and map(select(.messageID | startswith("msg_fixture_attach_")) | {messageID, attachments, text}) == [
      {messageID: "msg_fixture_attach_1", attachments: $files, text: "compare these"},
      {messageID: "msg_fixture_attach_2", attachments: $files[1:], text: ""}]
    and ([$v2[].messages[] | select(.type == "synthetic" and (.text | startswith("<attached_file>")))] == [])' \
    "$tmp/timeline" >/dev/null || fail "web timeline rejects migrated prompts: $(cat "$tmp/timeline")"
  ok "web timeline shows migrated prompts with their actor and attachments"
}

# A migration killed mid-way resumes on the next run.
test_crash() {
  local partial report
  sqlite "$tmp/crash" opencode.db <<SQL
CREATE TEMP TABLE copies AS WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 200) SELECT i FROM n;
CREATE TEMP TABLE s AS SELECT session.*, i FROM session, copies WHERE id = '$large';
UPDATE s SET id = id || '_stress' || i, slug = slug || '-' || i;
ALTER TABLE s DROP COLUMN i;
INSERT INTO session SELECT * FROM s;
CREATE TEMP TABLE m AS SELECT message.*, i FROM message, copies WHERE session_id = '$large';
UPDATE m SET id = id || '_stress' || i, session_id = session_id || '_stress' || i;
ALTER TABLE m DROP COLUMN i;
INSERT INTO message SELECT * FROM m;
CREATE TEMP TABLE p AS SELECT part.*, i FROM part, copies WHERE session_id = '$large';
UPDATE p SET id = id || '_stress' || i, message_id = message_id || '_stress' || i, session_id = session_id || '_stress' || i;
ALTER TABLE p DROP COLUMN i;
INSERT INTO part SELECT * FROM p;
SQL
  step "$tmp/crash" preflight >/dev/null
  step "$tmp/crash" migrate -d --name "$id-crash" >/dev/null
  grep -qm1 '"numerator":[1-9]' < <(timeout 120 docker logs -f "$id-crash" 2>&1) || fail "never saw the migration running"
  docker kill "$id-crash" >/dev/null
  partial=$(sqlite "$tmp/crash" opencode.db "SELECT (SELECT count(*) FROM session_message) || '/' || (SELECT count(*) FROM message)")
  ((${partial%/*} > 0 && ${partial%/*} < ${partial#*/})) || fail "kill was not mid-migration: $partial"
  [[ $(step "$tmp/crash" migrate | tail -n1) == '{"status":"completed"}' ]] || fail "migration did not resume"
  report=$(step "$tmp/crash" backfill)
  ok "killed at $partial migrated messages, resumed: $report"
}

test_postgres() {
  local before after evaluation=00000000-0000-4000-8000-000000000001
  docker run -d --name "$id-pg" -e POSTGRES_PASSWORD=fixture "$POSTGRES_IMAGE" >/dev/null
  PSQL="docker exec -i -e PGOPTIONS=--client-min-messages=warning $id-pg psql -U postgres"
  until docker exec "$id-pg" pg_isready -h 127.0.0.1 -U postgres -q; do sleep 0.5; done
  cat "$repo/web/db/schema.sql" "$repo/internal/gateway/db/schema.sql" "$repo/internal/gateway/workflow/db/schema.sql" |
    sql -q >/dev/null
  sql -q <<SQL
SET session_replication_role = replica;
INSERT INTO chat_sessions (workspace_id, agent_name, session_id, title, status, source_created_at, source_updated_at)
VALUES ('ws', 'fixture', 'ses_busy', 'busy', 'busy', now(), now()), ('ws', 'fixture', 'ses_retry', 'retry', 'retry', now(), now()),
  ('ws', 'fixture', 'ses_idle', 'idle', 'idle', now(), now());
INSERT INTO workflow_node_preferred_tools VALUES ('ns', 'fixture', 'wf', 'node', 0, 'bash'), ('ns', 'fixture', 'wf', 'node', 1, 'task'),
  ('ns', 'fixture', 'wf', 'node', 2, 'apply_patch'), ('ns', 'fixture', 'wf', 'node', 3, 'read');
INSERT INTO workflow_run_evaluations (id, tenant_namespace, workspace_id, organization_id, owner_id, agent_name, workflow_name, state, request, result)
VALUES ('$evaluation', 'ns', 'ws', 'org', 'owner', 'fixture', 'wf', 'completed', '{}', '{"executions": [
  {"run_name": "kept", "state": "judged", "transcript": [{"session_id": "$delegation", "session": {"id": "$delegation"}, "messages": [{"info": {}, "parts": []}]},
    {"session_id": "$child", "session": {"id": "$child"}, "messages": [{"info": {}, "parts": []}]}]},
  {"run_name": "gone", "state": "judged", "transcript": [{"session_id": "ses_gone", "session": {"id": "ses_gone"}, "messages": [{"info": {}, "parts": []}]}]},
  {"run_name": "none", "state": "error", "message": "The run ended before a transcript was recorded."}]}'),
  ('00000000-0000-4000-8000-000000000002', 'ns', 'ws', 'org', 'owner', 'removed', 'wf', 'completed', '{}', '{"executions": [
  {"run_name": "orphan", "state": "judged", "transcript": [{"session_id": "$delegation", "session": {}, "messages": []}]}]}');
SQL
  before=$(sql -At -c "SELECT result FROM workflow_run_evaluations WHERE id = '$evaluation'")
  phase_postgres >/dev/null
  phase_postgres >/dev/null
  [[ $(sql -At -c "SELECT string_agg(status::text, ',') FROM chat_sessions") == idle,idle,idle ]] || fail "busy flags not reset"
  [[ $(sql -At -c "SELECT string_agg(tool_name, ',' ORDER BY ordinal) FROM workflow_node_preferred_tools") == shell,subagent,patch,read ]] ||
    fail "preferred tools not renamed"
  ok "Postgres phase resets busy flags and renames preferred tools, idempotently"

  # The fixture Agent is served by the v2 container; the Agent "removed" no longer exists.
  connect() { :; }
  kubectl() { [[ $5 != fixture ]] || echo "agent/$5"; }
  phase_resnapshot 2>/dev/null
  after=$(sql -At -c "SELECT result FROM workflow_run_evaluations WHERE id = '$evaluation'")
  phase_resnapshot 2>/dev/null
  [[ $(sql -At -c "SELECT result FROM workflow_run_evaluations WHERE id = '$evaluation'") == "$after" ]] || fail "re-snapshot is not idempotent"
  [[ $(sql -At -c "SELECT result->'executions'->0->>'message' FROM workflow_run_evaluations WHERE agent_name = 'removed'") == "Transcript unavailable." ]] ||
    fail "transcript of a deleted Agent not marked unavailable"
  jq -e --slurpfile v2 "$tmp/v2.transcripts" --arg parent "$delegation" --arg child "$child" --argjson before "$before" '
    .executions[0].transcript == [($v2[] | select(.session_id == $parent)), ($v2[] | select(.session_id == $child))]
    and (.executions[1] | has("transcript") | not) and .executions[1].message == "Transcript unavailable."
    and .executions[2] == $before.executions[2]' <<< "$after" >/dev/null || fail "re-snapshot result: $after"
  ok "evaluation transcripts re-snapshotted from the v2 API; missing sessions or Agents are marked unavailable"

  phase_revert_postgres >/dev/null
  [[ $(sql -At -c "SELECT result FROM workflow_run_evaluations WHERE id = '$evaluation'") == "$before" ]] || fail "rollback did not restore the evaluation"
  [[ $(sql -At -c "SELECT string_agg(tool_name, ',' ORDER BY ordinal) FROM workflow_node_preferred_tools") == bash,task,apply_patch,read ]] ||
    fail "rollback did not restore preferred tools"
  ok "Postgres rollback restores evaluation results and tool names"
}

# Rollback restores the backup with writers stopped, and v1 serves the original data.
test_rollback() {
  docker rm -f "$id-v2" >/dev/null
  local restored
  [[ $(step "$fixture" restore) == *'restored opencode.db'* ]] || fail "restore did not run"
  restored=$(sha256sum < "$fixture/$data/opencode.db")
  [[ $(step "$fixture" restore) == 'no unrestored v1 backup' && $(sha256sum < "$fixture/$data/opencode.db") == "$restored" ]] ||
    fail "restore rerun was not a no-op"
  cmp -s "$fixture/$data/opencode.db" "$fixture/$data"/opencode.v1-backup-restored-*.db || fail "restored database differs from the backup"
  serve_v1 "$fixture"
  diff "$tmp/v1.snapshot" <(v1_snapshot) >/dev/null || fail "v1 does not serve the original sessions after rollback"
  ok "rollback restores the v1 database and v1 serves every original session and message"
}

# A bare API server: etcd and kube-apiserver, reached with a static admin token.
api_server() {
  mkdir -m 755 "$tmp/api"
  openssl genrsa -out "$tmp/api/sa.key" 2048 2>/dev/null
  chmod 644 "$tmp/api/sa.key"
  echo fixture,admin,admin,system:masters > "$tmp/api/tokens"
  docker run -d --name "$id-etcd" -p 127.0.0.1::6443 "$ETCD_IMAGE" etcd --data-dir /tmp/etcd \
    --listen-client-urls http://127.0.0.1:2379 --advertise-client-urls http://127.0.0.1:2379 >/dev/null
  docker run -d --name "$id-api" --network "container:$id-etcd" -v "$tmp/api:/api:ro" "$APISERVER_IMAGE" kube-apiserver \
    --etcd-servers http://127.0.0.1:2379 --token-auth-file /api/tokens --authorization-mode AlwaysAllow --cert-dir /tmp \
    --service-account-issuer https://fixture --service-account-key-file /api/sa.key \
    --service-account-signing-key-file /api/sa.key --service-cluster-ip-range 10.0.0.0/24 >/dev/null
  export KUBECONFIG=$tmp/kubeconfig
  kubectl config set-cluster fixture --server "https://$(docker port "$id-etcd" 6443)" --insecure-skip-tls-verify >/dev/null
  kubectl config set-credentials fixture --token fixture >/dev/null
  kubectl config set-context fixture --cluster fixture --user fixture >/dev/null
  kubectl config use-context fixture >/dev/null
  for _ in {1..120}; do
    kubectl get --raw /readyz >/dev/null 2>&1 && return
    sleep 0.5
  done
  fail "API server never became ready: $(docker logs --tail 20 "$id-api" 2>&1)"
}

# True when the live CRD accepts every stored node phase.
valid() {
  jq -en --argjson crd "$(kubectl get crd workflowruns.agentz.accuknox.com -o json)" \
    --argjson runs "$(kubectl get workflowruns -A -o json)" \
    "[\$crd | ${NODE_PHASES}[]] as \$enum | all(\$runs.items[].status.nodes[]?; .phase | IN(\$enum[]))" >/dev/null
}
nodes() { kubectl -n fixture get workflowrun "$1" -o json | jq -c '[.status.nodes[] | [.name, .phase, .message]]'; }
set_nodes() { kubectl -n fixture patch workflowrun "$1" --subresource=status --type=merge -p "{\"status\": {\"nodes\": $2}}" >/dev/null; }
versions() { kubectl get workflowruns -A -o json | jq -c '[.items[].metadata.resourceVersion]'; }

# The API server validates every write, and between the phases every stored node
# phase is one the live CRD accepts: no WorkflowRun is ever invalid.
test_skipped() {
  local release=$repo/deploy/helm/charts/manager/crds/agentz.accuknox.com_workflowruns.yaml name before
  api_server
  kubectl create --dry-run=client -o json -f "$release" |
    jq "$NODE_PHASES |= map(if . == \"Skipped\" then \"Disabled\" else . end)" | kubectl create -f - >/dev/null
  kubectl wait crd/workflowruns.agentz.accuknox.com --for condition=Established >/dev/null
  kubectl create namespace fixture >/dev/null
  for name in branch unacked empty; do
    kubectl -n fixture create -f - >/dev/null <<EOF
{"apiVersion": "agentz.accuknox.com/v1alpha1", "kind": "WorkflowRun", "metadata": {"name": "$name"},
  "spec": {"agentName": "fixture", "workflowName": "triage"}}
EOF
  done
  set_nodes branch '[{"name": "fetch", "phase": "Succeeded"}, {"name": "escalate", "phase": "Disabled"},
    {"name": "reply", "phase": "Disabled", "message": "not needed"}]'
  set_nodes unacked '[{"name": "fetch", "phase": "Unacked"}]'
  ! set_nodes empty '[{"name": "fetch", "phase": "Skipped"}]' 2>/dev/null || fail "the v1 CRD accepted Skipped"
  valid || fail "v1 fixture invalid"

  # A writer racing the rename fails it, and a rerun finishes it.
  (
    kubectl() {
      if [[ $* == "-n fixture patch workflowrun branch "* ]]; then
        unset -f kubectl
        kubectl -n fixture annotate workflowrun branch raced=1 >/dev/null
      fi
      command kubectl "$@"
    }
    phase_skipped 2>/dev/null
  ) &
  ! wait $! || fail "a rename that raced another writer succeeded"
  valid || fail "invalid after a failed rename"
  phase_skipped
  valid || fail "invalid after the rename"
  before=$(versions)
  phase_skipped
  [[ $(versions) == "$before" ]] || fail "rename rerun wrote WorkflowRuns"
  [[ $(nodes branch) == '[["fetch","Succeeded",null],["escalate","Skipped",null],["reply","Skipped","not needed"]]' &&
    $(nodes unacked) == '[["fetch","Unacked",null]]' ]] || fail "renamed nodes: $(nodes branch) $(nodes unacked)"

  helm() { cat "$release"; }
  CHART=release phase_crds
  valid || fail "invalid under the release CRD"
  ! set_nodes empty '[{"name": "fetch", "phase": "Disabled"}]' 2>/dev/null || fail "the release CRD accepted Disabled"
  set_nodes empty '[{"name": "fetch", "phase": "Skipped"}]'
  ok "stored Disabled node phases renamed to Skipped, idempotently, with every WorkflowRun valid throughout"

  phase_revert_skipped
  valid || fail "invalid after the rollback"
  [[ $(nodes branch) == '[["fetch","Succeeded",null],["escalate","Disabled",null],["reply","Disabled","not needed"]]' ]] ||
    fail "rollback nodes: $(nodes branch)"
  ok "rollback renames Skipped node phases back to Disabled"
}

tests=("$@")
((${#tests[@]})) || tests=(test_skipped seed test_job_steps test_empty_volume test_v2_api test_crash test_postgres test_rollback)
for test in "${tests[@]}"; do "$test"; done
