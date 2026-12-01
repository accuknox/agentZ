#!/usr/bin/env bash
# One-off OpenCode v1 -> v2 release migration. Delete after the release.
# Usage: migrate.sh migrate|rollback [-- HELM_UPGRADE_ARGS...]. See README.md.
set -euo pipefail
shopt -s inherit_errexit

RELEASE=${RELEASE:-agentz}
NAMESPACE=${NAMESPACE:-agentz-system}
MANAGER=${MANAGER:-$RELEASE-manager}
PSQL=${PSQL:-psql}
DEADLINE=${DEADLINE:-3600}
STATE=opencode-v2-migration
NAME_LABEL=app.kubernetes.io/name=$STATE
AGENT_LABEL=app.kubernetes.io/name=agentz-agent
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

MIGRATE=(suspend stop migrate postgres skipped crds release resnapshot resume)
ROLLBACK=(suspend stop restore revert_postgres revert_skipped downgrade resume)

log() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" >&2; }
die() { log "$*"; exit 1; }
rows() { [[ -z $1 ]] || printf '%s\n' "$1"; }
sql() { $PSQL -X -v ON_ERROR_STOP=1 "$@"; }

# Progress lives in a ConfigMap so any operator machine can resume a run. It is
# read once and kept current by record, so state lookups cannot fail halfway.
load() { data=$(kubectl -n "$NAMESPACE" get configmap "$STATE" -o json | jq -c '.data // {}'); }
state() { jq -r --arg key "$1" '.[$key] // empty' <<< "$data"; }
record() {
  data=$(kubectl -n "$NAMESPACE" patch configmap "$STATE" --type merge -o json \
    -p "$(jq -n --arg key "$1" --arg value "$2" '{data: {($key): $value}}')" | jq -c '.data // {}')
}

# Waits until no pod matches the selector, in every namespace.
gone() {
  local pods
  until pods=$(kubectl get pods -A -l "$1" -o name) && [[ -z $pods ]]; do sleep 2; done
}

phase_suspend() {
  local recorded current ns name cronjob
  recorded=$(state schedules)
  current=$(kubectl get workflowschedules -A -o json |
    jq -r '.items[] | "\(.metadata.namespace) \(.metadata.name) \(.spec.suspend // false)"')
  # The first recorded state wins: a rerun sees schedules this script suspended.
  record schedules "$(printf '%s\n%s\n' "$recorded" "$current" | awk 'NF && !seen[$1 " " $2]++')"
  while read -r ns name _; do
    kubectl -n "$ns" patch workflowschedule "$name" --type merge -p '{"spec":{"suspend":true}}' >/dev/null
  done < <(rows "$current")
  # The manager must suspend every CronJob before it stops.
  while read -r ns name _; do
    cronjob=$(kubectl -n "$ns" get workflowschedule "$name" -o jsonpath='{.status.cronJobName}')
    [[ -z $cronjob ]] || kubectl -n "$ns" wait cronjob "$cronjob" --for=jsonpath='{.spec.suspend}'=true --timeout=2m >/dev/null
  done < <(rows "$current")
}

phase_stop() {
  local replicas revision selector live deployments ns name
  replicas=$(kubectl -n "$NAMESPACE" get deployment "$MANAGER" -o jsonpath='{.spec.replicas}')
  revision=$(helm -n "$NAMESPACE" status "$RELEASE" -o json | jq -e .version)
  [[ -n $(state manager) ]] || record manager "$replicas"
  [[ -n $(state revision) ]] || record revision "$revision"
  selector=$(kubectl -n "$NAMESPACE" get deployment "$MANAGER" -o json |
    jq -r '.spec.selector.matchLabels | to_entries | map("\(.key)=\(.value)") | join(",")')
  kubectl -n "$NAMESPACE" scale deployment "$MANAGER" --replicas=0 >/dev/null
  gone "$selector"
  # With the manager and its admission webhooks gone, no Agent can appear or change.
  live=$(kubectl get agents -A -o json | jq -r '.items[] | "\(.metadata.namespace) \(.metadata.name) \(.spec.image)"')
  [[ -n $(state agents) ]] || record agents "$live"
  # Fence: no Agent pod may start until the platform is back on the right image.
  # Every other pod, such as the manager's package Jobs, stays free to run.
  kubectl apply -f - >/dev/null <<EOF
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata: {name: $STATE, labels: {${NAME_LABEL/=/: }}}
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules: [{apiGroups: [""], apiVersions: [v1], operations: [CREATE], resources: [pods]}]
    objectSelector: {matchLabels: {${AGENT_LABEL/=/: }}}
  validations: [{expression: "false", message: "Agents are fenced by the OpenCode v2 migration"}]
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata: {name: $STATE, labels: {${NAME_LABEL/=/: }}}
spec: {policyName: $STATE, validationActions: [Deny]}
EOF
  deployments=$(kubectl get deployments -A -l "$AGENT_LABEL" -o jsonpath='{range .items[*]}{.metadata.namespace} {.metadata.name}{"\n"}{end}')
  while read -r ns name; do
    kubectl -n "$ns" scale deployment "$name" --replicas=0 >/dev/null
  done < <(rows "$deployments")
  gone "$AGENT_LABEL"
}

container() {
  cat <<EOF
      - name: $1
        image: $AGENT_IMAGE
        command: [bash, /migration/job.sh, $1]
        workingDir: /tmp
        env:
        - {name: HOME, value: /home/agentz}
        - {name: OPENCODE_DB, value: opencode.db}
        - {name: XDG_CONFIG_HOME, value: /tmp}
        - {name: OPENCODE_DISABLE_CLAUDE_CODE, value: "1"}
        terminationMessagePolicy: FallbackToLogsOnError
        securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
        volumeMounts:
        - {name: home, mountPath: /home/agentz, subPath: home}
        - {name: migration, mountPath: /migration, readOnly: true}
        - {name: tmp, mountPath: /tmp}
        - {name: empty, mountPath: /etc/opencode}
EOF
}

# A Job running job.sh steps in order on one Agent's home volume, offline. The empty
# /etc/opencode and config home mean no providers, MCP servers or plugins load.
job() {
  local ns=$1 agent=$2 key=$3 step
  shift 3
  cat <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  generateName: ${agent:0:40}-opencode-v2-
  namespace: $ns
  labels: {${NAME_LABEL/=/: }, $key: $agent}
spec:
  backoffLimit: 2
  activeDeadlineSeconds: $DEADLINE
  template:
    metadata:
      labels: {${NAME_LABEL/=/: }, $key: $agent}
    spec:
      restartPolicy: Never
      automountServiceAccountToken: false
      enableServiceLinks: false
      securityContext: {runAsUser: 1000, runAsGroup: 1000, runAsNonRoot: true, seccompProfile: {type: RuntimeDefault}}
      initContainers:
$(for step in "${@:1:$#-1}"; do container "$step"; done)
      containers:
$(container "${@: -1}")
      volumes:
      - {name: home, persistentVolumeClaim: {claimName: $agent-nix}}
      - {name: migration, configMap: {name: $STATE}}
      - {name: tmp, emptyDir: {}}
      - {name: empty, emptyDir: {}}
EOF
}

# Prints "Running", "Complete" or "Failed" for an Agent's latest Job, nothing without one.
job_state() {
  kubectl -n "$1" get jobs -l "$2=$3" -o json | jq -r '.items | sort_by(.metadata.creationTimestamp) | last // empty
    | [.status.conditions[]? | select(.status == "True") | .type]
    | if index("Complete") then "Complete" elif index("Failed") then "Failed" else "Running" end'
}

# Prints an Agent's latest Job's result: the last container's report, or the failure.
job_result() {
  kubectl -n "$1" get pods -l "$2=$3" -o json | jq -r '.items | sort_by(.metadata.creationTimestamp) | last // empty
    | [.status.initContainerStatuses[]?, .status.containerStatuses[]?]
    | (map(select((.state.terminated.exitCode // 0) != 0)) | first) as $failed
    | if $failed then "\($failed.name) failed: \($failed.state.terminated.message // $failed.state.terminated.reason)"
      else (last | .state.terminated.message) // "no result" end
    | gsub("\\s+"; " ") | ltrimstr(" ") | rtrimstr(" ")'
}

# Runs one Job per recorded Agent volume in parallel, resuming finished and running ones.
run_jobs() {
  local kind=$1 key=agentz.accuknox.com/opencode-v2-$1 agents ns name current states report
  shift
  agents=$(state agents)
  for ns in $(rows "$agents" | cut -d' ' -f1 | sort -u); do
    kubectl -n "$ns" create configmap "$STATE" --from-file="$here/job.sh" --from-file="$here/sqlite.js" \
      --from-file="$here/backfill.sql" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
    kubectl apply -f - >/dev/null <<EOF
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: $STATE, namespace: $ns}
spec:
  podSelector: {matchLabels: {${NAME_LABEL/=/: }}}
  policyTypes: [Ingress, Egress]
EOF
  done
  while read -r ns name _; do
    current=$(job_state "$ns" "$key" "$name")
    [[ $current == Complete || $current == Running ]] || job "$ns" "$name" "$key" "$@" | kubectl create -f - >/dev/null
  done < <(rows "$agents")
  while :; do
    states=$(rows "$agents" | while read -r ns name _; do job_state "$ns" "$key" "$name"; done | sort | uniq -c | xargs)
    log "$kind jobs: ${states:-none}"
    [[ $states == *Running* ]] || break
    sleep 10
  done
  report=$(rows "$agents" | while read -r ns name _; do
    printf '%s/%s %s %s\n' "$ns" "$name" "$(job_state "$ns" "$key" "$name")" "$(job_result "$ns" "$key" "$name")"
  done)
  record "$kind-report" "$report"
  rows "$report" >&2
  [[ $states != *Failed* ]] || die "$kind failed for some Agents; fix them, then rerun to retry only those"
}

phase_migrate() { run_jobs migrate preflight migrate backfill; }
phase_restore() { run_jobs restore restore; }
phase_postgres() { sql < "$here/postgres.sql"; }
phase_revert_postgres() { sql < "$here/postgres-rollback.sql"; }
phase_crds() { helm show crds "$CHART" | kubectl apply --server-side --force-conflicts -f - >/dev/null; }
phase_skipped() { rename_node_phase Disabled Skipped; }
phase_revert_skipped() { rename_node_phase Skipped Disabled; }

NODE_PHASES=.spec.versions[].schema.openAPIV3Schema.properties.status.properties.nodes.items.properties.phase.enum

# Renames stored WorkflowRun node phase $1 to $2 through the status subresource,
# which no webhook intercepts. The live CRD accepts $2 before the first patch,
# and only the release CRDs drop Disabled, so no stored WorkflowRun is ever
# invalid. A patch that raced another writer fails on its resourceVersion; rerun.
rename_node_phase() {
  local crd runs ns name patch
  crd=$(kubectl get crd workflowruns.agentz.accuknox.com -o json)
  jq --arg phase "$2" "$NODE_PHASES |= . + ([\$phase] - .)" <<< "$crd" | kubectl replace -f - >/dev/null
  runs=$(kubectl get workflowruns -A -o json | jq -r --arg from "$1" --arg to "$2" '.items[]
    | select(any(.status.nodes[]?; .phase == $from))
    | [.metadata.namespace, .metadata.name, ({metadata: {resourceVersion: .metadata.resourceVersion},
        status: {nodes: [.status.nodes[] | if .phase == $from then .phase = $to else . end]}} | tojson)] | @tsv')
  while IFS=$'\t' read -r ns name patch; do
    kubectl -n "$ns" patch workflowrun "$name" --subresource=status --type=merge -p "$patch" >/dev/null
  done < <(rows "$runs")
}

# True once the manager has reconciled an Agent's spec and its Deployment rolls
# out the image: a reconcile that read the Agent before a patch may briefly
# write the old image back.
settled() {
  local agent deployment images
  agent=$(kubectl -n "$1" get agent "$2" -o jsonpath='{.status.observedGeneration}/{.metadata.generation}')
  deployment=$(kubectl -n "$1" get deployment "$2" -o jsonpath='{.status.observedGeneration}/{.metadata.generation}')
  images=$(kubectl -n "$1" get deployment "$2" -o jsonpath='{.spec.template.spec.containers[*].image}')
  [[ ${agent%/*} == "${agent#*/}" && ${deployment%/*} == "${deployment#*/}" && " $images " == *" $3 "* ]]
}

# Brings the manager back, points every recorded Agent at its image for this
# release, lifts the fence once every Deployment has settled on that image, and
# waits for every Agent to be Ready.
start() {
  local agents ns name image
  agents=$(state agents)
  kubectl -n "$NAMESPACE" scale deployment "$MANAGER" --replicas="$(state manager)" >/dev/null
  kubectl -n "$NAMESPACE" rollout status deployment "$MANAGER" --timeout=10m >/dev/null
  # The webhook Service can lag the rollout by a few seconds; the patch is idempotent.
  while read -r ns name image; do
    for _ in {1..30}; do
      ! kubectl -n "$ns" patch agent "$name" --type merge -p "{\"spec\":{\"image\":\"${AGENT_IMAGE:-$image}\"}}" >/dev/null || continue 2
      sleep 2
    done
    die "could not point $ns/$name at ${AGENT_IMAGE:-$image}"
  done < <(rows "$agents")
  while read -r ns name image; do
    for _ in {1..300}; do
      ! settled "$ns" "$name" "${AGENT_IMAGE:-$image}" || continue 2
      sleep 2
    done
    die "$ns/$name did not settle on ${AGENT_IMAGE:-$image}"
  done < <(rows "$agents")
  kubectl delete validatingadmissionpolicybindings,validatingadmissionpolicies -l "$NAME_LABEL" >/dev/null
  while read -r ns name _; do
    kubectl -n "$ns" wait agent "$name" --for=condition=Ready --timeout=15m >/dev/null
    kubectl -n "$ns" rollout status deployment "$name" --timeout=15m >/dev/null
    log "$ns/$name Ready"
  done < <(rows "$agents")
}

phase_release() {
  helm upgrade "$RELEASE" "$CHART" -n "$NAMESPACE" --wait --timeout 15m "${HELM_ARGS[@]}"
  start
}

phase_downgrade() {
  helm rollback "$RELEASE" "$(state revision)" -n "$NAMESPACE" --wait --timeout 15m
  AGENT_IMAGE='' start
}

phase_resume() {
  local schedules ns name suspend
  schedules=$(state schedules)
  while read -r ns name suspend; do
    kubectl -n "$ns" get workflowschedule "$name" >/dev/null 2>&1 || continue
    kubectl -n "$ns" patch workflowschedule "$name" --type merge -p "{\"spec\":{\"suspend\":$suspend}}" >/dev/null
  done < <(rows "$schedules")
}

# Rewrites every stored evaluation transcript from its migrated sessions, read
# through each Agent's v2 API. A transcript whose Agent or sessions are gone is dropped.
phase_resnapshot() {
  local evaluations current='' exists='' id ns agent index sessions session code missing
  local -a ids
  evaluations=$(sql -At -F' ' -c "SELECT e.id, e.tenant_namespace, e.agent_name, x.i - 1,
      (SELECT string_agg(t->>'session_id', ' ') FROM jsonb_array_elements(x.execution->'transcript') t)
    FROM workflow_run_evaluations e, jsonb_array_elements(e.result->'executions') WITH ORDINALITY x(execution, i)
    WHERE jsonb_typeof(x.execution->'transcript') = 'array' ORDER BY 2, 3, 1, 4")
  # Rows arrive on fd 3: sql may run through kubectl exec -i, which would
  # consume the loop's stdin.
  while read -r -u 3 id ns agent index sessions; do
    if [[ $current != "$ns/$agent" ]]; then
      current=$ns/$agent
      exists=$(kubectl -n "$ns" get agent "$agent" --ignore-not-found -o name)
      [[ -z $exists ]] || connect "$ns" "$agent"
    fi
    missing=
    [[ -n $exists ]] || missing=$agent
    read -ra ids <<< "$sessions"
    for session in "${ids[@]}"; do
      [[ -z $missing ]] || break
      code=$(api "$session")
      [[ $code != 404 ]] || { missing=$session; break; }
      [[ $code == 200 ]] || die "read session $session: HTTP $code $(cat "$tmp/body")"
      transcript_session "$session" > "$tmp/session-$session"
    done
    if [[ -z $missing ]]; then
      jq -s . "${ids[@]/#/$tmp/session-}" > "$tmp/transcript"
      store_transcript "$id" "$index" < "$tmp/transcript"
      log "evaluation $id execution $index: transcript re-snapshotted"
    else
      sql -q -c "UPDATE workflow_run_evaluations SET result = jsonb_set(result, '{executions,$index}',
        (result->'executions'->$index) - 'transcript' || '{\"message\": \"Transcript unavailable.\"}'::jsonb) WHERE id = '$id'"
      log "evaluation $id execution $index: transcript unavailable"
    fi
  done 3< <(rows "$evaluations")
  disconnect
}

# Port-forwards to an Agent's OpenCode API. The password reaches curl through a
# private config file, never through a command line.
connect() {
  disconnect
  kubectl -n "$1" port-forward "service/$2" :4096 > "$tmp/forward" 2>&1 &
  forward=$!
  for _ in {1..100}; do
    port=$(sed -n 's/^Forwarding from 127.0.0.1:\([0-9]*\) .*/\1/p' "$tmp/forward")
    [[ -z $port ]] || break
    sleep 0.1
  done
  [[ -n $port ]] || die "port-forward to $1/$2 failed: $(cat "$tmp/forward")"
  (umask 077 && kubectl -n "$1" get secret "$2-opencode" -o jsonpath='{.data.password}' | base64 -d |
    jq -Rr '"user = \("opencode:\(.)" | @json)"' > "$tmp/curlrc")
}
disconnect() { [[ -z ${forward:-} ]] || kill "$forward" 2>/dev/null || true; forward=; }
api() {
  local path=$1
  shift
  curl -sS -K "$tmp/curlrc" -o "$tmp/body" -w '%{http_code}' --get "$@" "http://127.0.0.1:$port/api/session/$path"
}

# Prints one evaluation transcript entry: an existing session and all its messages.
transcript_session() {
  local code cursor
  code=$(api "$1")
  [[ $code == 200 ]] || die "read session $1: HTTP $code $(cat "$tmp/body")"
  jq .data "$tmp/body" > "$tmp/info"
  : > "$tmp/pages"
  code=$(api "$1/message" --data order=asc)
  while :; do
    [[ $code == 200 ]] || die "read session $1 messages: HTTP $code $(cat "$tmp/body")"
    jq -c .data "$tmp/body" >> "$tmp/pages"
    cursor=$(jq -r 'if (.data | length) > 0 then .cursor.next // empty else empty end' "$tmp/body")
    [[ -n $cursor ]] || break
    code=$(api "$1/message" --data-urlencode "cursor=$cursor")
  done
  jq -n --arg id "$1" --slurpfile info "$tmp/info" --slurpfile pages "$tmp/pages" \
    '{session_id: $id, session: $info[0], messages: ($pages | add // [])}'
}

store_transcript() {
  local tag
  tag=\$transcript_$(od -An -tx1 -N8 /dev/urandom | tr -d ' \n')\$
  { printf "UPDATE workflow_run_evaluations SET result = jsonb_set(result, '{executions,%d,transcript}', %s" "$2" "$tag"
    cat
    printf "%s::jsonb) WHERE id = '%s';\n" "$tag" "$1"
  } | sql -q
}

main() {
  local command=${1:-} phase phases report
  shift || true
  [[ ${1:-} != -- ]] || shift
  HELM_ARGS=("$@")
  case $command in
    migrate) phases=("${MIGRATE[@]}") report=migrate-report ;;
    rollback) phases=("${ROLLBACK[@]}") report=restore-report ;;
    *) die "usage: $0 migrate|rollback [-- HELM_UPGRADE_ARGS...]" ;;
  esac
  : "${AGENT_IMAGE:?set AGENT_IMAGE to the OpenCode v2 agent image}"
  [[ $command == rollback ]] || : "${CHART:?set CHART to the release chart}"
  for tool in kubectl helm jq curl ${PSQL%% *}; do
    command -v "$tool" >/dev/null || die "$tool is required"
  done
  kubectl -n "$NAMESPACE" get deployment "$MANAGER" >/dev/null
  tmp=$(mktemp -d)
  trap 'disconnect; rm -rf "$tmp"' EXIT
  kubectl -n "$NAMESPACE" get configmap "$STATE" >/dev/null 2>&1 || kubectl -n "$NAMESPACE" create configmap "$STATE" >/dev/null
  load
  [[ $command == migrate || -n $(state revision) ]] || die "nothing to roll back: no recorded migration state"
  for phase in "${phases[@]}"; do
    if [[ $(state "$command-$phase") == "done" ]]; then
      log "$command $phase: already done"
      continue
    fi
    log "$command $phase: started"
    "phase_$phase"
    record "$command-$phase" "done"
    log "$command $phase: done"
  done
  rows "$(state "$report")"
}

[[ ${BASH_SOURCE[0]} != "$0" ]] || main "$@"
