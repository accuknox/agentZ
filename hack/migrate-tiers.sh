#!/usr/bin/env bash

set -euo pipefail

readonly free_count=2
readonly exemption='agentz-migrate-tiers'
readonly count_annotation='agentz.accuknox.com/migrate-agent-count'
readonly runtime_selector='app.kubernetes.io/name in (agentz-agent,agentz-sinjector),agentz.accuknox.com/managed=true'
crd_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/../deploy/helm/charts/manager/crds" && pwd)"
readonly crd_dir

context=''
namespace='agentz-system'
manager='agentz-manager'
assume_yes=false

usage() {
    cat <<EOF
Usage: $0 [--context NAME] [--namespace NAMESPACE] [--manager NAME] [--yes]

Moves an existing AgentZ install from Tenant.spec.agentQuota onto tiers. Run it
from the checkout of the release you are upgrading to, before helm upgrade. It
is safe to re-run after a failure. It never deletes or recreates anything and
never touches gateway data. Expect downtime until helm upgrade completes.

  --context NAME         kubeconfig context (default: current; KUBECONFIG is respected)
  --namespace NAMESPACE  namespace of the manager release (default: $namespace)
  --manager NAME         manager Deployment, the chart's manager fullname (default: $manager)
  --yes                  do not ask for confirmation after printing the plan

Steps, stopping at the first failure:
  1. Back up every Tenant, Agent and Agent volume claim to ./agentz-tiers-backup-<UTC time>/.
  2. Scale the manager to 0 and wait for its pods to go, then scale every Agent
     and sinjector Deployment to 0.
  3. Record the Agent count of every Tenant that becomes custom in its
     $count_annotation annotation.
  4. Server-side apply the CRDs in $crd_dir.
  5. Clear Agent.spec.resources on every Agent that sets it.
  6. Every Tenant whose Agent count is not $free_count becomes tier custom, with the
     Max tierSpec and its own count, and loses the annotation. Tenants with
     $free_count Agents or no recorded count become free without a write. Tenants
     that already name a tier keep it.
Then run helm upgrade; it restores the manager, which scales the Agents back up.

Why the script applies the CRDs itself: the old Tenant CRD prunes tier and
tierSpec, so Tenants can only be migrated under the new CRD, but the new CRD
hides agentQuota on every read. So step 3 copies each count into an annotation,
which no schema prunes, while the old CRD still shows it and the manager is down
so nothing can change it. Step 6 and every re-run read the annotation.

The manager serves the Agent and Tenant admission webhooks, which fail closed
while it is down. During steps 3 to 6 only, those webhooks skip requests made
by your own user (a matchCondition, Kubernetes 1.28+); every other caller is
still refused. The exemption is removed on exit.
EOF
}

die() {
    echo "error: $*" >&2
    exit 1
}

kubectl() {
    command kubectl ${context:+--context "$context"} "$@"
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --context) context="${2:?--context needs a value}"; shift 2 ;;
        --namespace) namespace="${2:?--namespace needs a value}"; shift 2 ;;
        --manager) manager="${2:?--manager needs a value}"; shift 2 ;;
        --yes) assume_yes=true; shift ;;
        -h | --help) usage; exit 0 ;;
        *) usage >&2; exit 2 ;;
    esac
done

command -v jq >/dev/null || die 'jq is required'
grep -q 'tierSpec:' "$crd_dir/agentz.accuknox.com_tenants.yaml" ||
    die "$crd_dir does not hold the tiers Tenant CRD; run the script from the release you are upgrading to"
kubectl -n "$namespace" get deployment "$manager" >/dev/null
user="$(kubectl auth whoami -o jsonpath='{.status.userInfo.username}')"
[[ -n "$user" ]] || die 'cannot determine your Kubernetes username'

readonly webhook_configs=(
    "mutatingwebhookconfiguration/$manager-mutating-webhook-configuration"
    "validatingwebhookconfiguration/$manager-validating-webhook-configuration"
)

# $1 is exempt or restore.
patch_webhooks() {
    local config ops
    for config in "${webhook_configs[@]}"; do
        ops="$(kubectl get "$config" --ignore-not-found -o json |
            jq -c --arg mode "$1" --arg cond "$exemption" --arg user "$user" '[
                .webhooks | to_entries[]
                | [.value.matchConditions[]? | select(.name != $cond)] as $rest
                | "/webhooks/\(.key)/matchConditions" as $path
                | if $mode == "exempt" then
                    select(.value.name | IN("magent-v1alpha1.kb.io", "vagent-v1alpha1.kb.io", "vtenant-v1alpha1.kb.io"))
                    | {op: "add", path: $path, value: ($rest + [{
                        name: $cond,
                        expression: "request.userInfo.username != \($user | tojson)"
                    }])}
                else
                    select(any(.value.matchConditions[]?; .name == $cond))
                    | if $rest == [] then {op: "remove", path: $path} else {op: "add", path: $path, value: $rest} end
                end
            ]')"
        if [[ -n "$ops" && "$ops" != '[]' ]]; then
            kubectl patch "$config" --type=json -p "$ops"
        fi
    done
}

trap 'patch_webhooks restore' EXIT

# Prints each Tenant's name, Agent count and result. The count is
# spec.agentQuota.count under the old CRD and the annotation under the new one.
plan_tenants() {
    jq -r --argjson free "$free_count" --arg key "$count_annotation" '
        .items[]
        | .metadata.annotations[$key] as $recorded
        | (.spec.agentQuota.count // ($recorded | tonumber?) // null) as $count
        | (.spec.tier // "free") as $tier
        | [
            .metadata.name,
            ($count // "unknown"),
            (if $tier != "free" and $recorded == null then "keep tier \($tier)"
                elif $count == null or $count == $free then "free"
                else "custom" end)
        ]
        | @tsv'
}

# Prints the Agents that set spec.resources, as namespace and name.
agents_with_resources() {
    jq -r '.items[] | select((.spec.resources // {}) != {}) | [.metadata.namespace, .metadata.name] | @tsv'
}

tenants="$(kubectl get tenants.agentz.accuknox.com -o json)"
agents="$(kubectl get agents.agentz.accuknox.com -A -o json)"
tenant_plan="$(plan_tenants <<<"$tenants")"
running="$(kubectl get deployments -A -l "$runtime_selector" -o json |
    jq '[.items[] | select(.spec.replicas != 0)] | length')"
backup_dir="$PWD/agentz-tiers-backup-$(date -u +%Y%m%dT%H%M%SZ)"

cat <<EOF
Context:  ${context:-$(command kubectl config current-context)}
Manager:  deployment/$manager in $namespace
User:     $user
Backup:   $backup_dir

1. Back up $(jq '.items | length' <<<"$tenants") Tenants, $(jq '.items | length' <<<"$agents") Agents and their volume claims.
2. Scale the manager to 0, then $running running Agent and sinjector Deployments to 0.
3. Record the Agent count of each custom Tenant in its $count_annotation annotation.
4. Server-side apply the CRDs in $crd_dir.
5. Clear spec.resources on these Agents:
$(agents_with_resources <<<"$agents" | awk -F '\t' '{ print "     " $1 "/" $2 } END { if (NR == 0) print "     none" }')
6. Tenants (name, Agent count, result):
     ${tenant_plan//$'\n'/$'\n'     }

EOF

if [[ "$assume_yes" != true ]]; then
    read -r -p 'Proceed? [y/N] ' answer || true
    [[ "${answer:-}" == y || "${answer:-}" == yes ]] || die 'aborted'
fi

echo '==> 1. Backing up'
mkdir "$backup_dir"
kubectl get tenants.agentz.accuknox.com -o yaml >"$backup_dir/tenants.yaml"
kubectl get agents.agentz.accuknox.com -A -o yaml >"$backup_dir/agents.yaml"
kubectl get persistentvolumeclaims -A -l app.kubernetes.io/name=agentz-agent -o yaml >"$backup_dir/agent-pvcs.yaml"

echo '==> 2. Scaling down'
kubectl -n "$namespace" scale deployment "$manager" --replicas=0
manager_pods="$(kubectl -n "$namespace" get deployment "$manager" -o json |
    jq -r '.spec.selector.matchLabels | to_entries | map("\(.key)=\(.value)") | join(",")')"
deadline=$((SECONDS + 300))
while :; do
    manager_left="$(kubectl -n "$namespace" get pods -l "$manager_pods" -o name)"
    [[ -n "$manager_left" ]] || break
    ((SECONDS < deadline)) || die 'manager pods are still running after 5 minutes'
    sleep 2
done
kubectl get deployments -A -l "$runtime_selector" -o json |
    jq -r '.items[] | select(.spec.replicas != 0) | [.metadata.namespace, .metadata.name] | @tsv' |
    while IFS=$'\t' read -r ns name; do
        kubectl -n "$ns" scale deployment "$name" --replicas=0
    done

# With the manager down nothing else can change a Tenant or an Agent, so the
# writes are known now. The annotations make the CRD swap leave the plan as is.
tenants="$(kubectl get tenants.agentz.accuknox.com -o json)"
records="$(jq -r --argjson free "$free_count" --arg key "$count_annotation" '
    .items[]
    | select(.spec.agentQuota.count != null)
    | (if .spec.agentQuota.count == $free then null else .spec.agentQuota.count | tostring end) as $want
    | select(.metadata.annotations[$key] != $want)
    | [.metadata.name, (if $want == null then "\($key)-" else "\($key)=\($want)" end)]
    | @tsv' <<<"$tenants")"
tenant_writes="$(plan_tenants <<<"$tenants" | awk -F '\t' '$3 == "custom" { print $1 "\t" $2 }')"
agent_writes="$(kubectl get agents.agentz.accuknox.com -A -o json | agents_with_resources)"

if [[ -n "$records" || -n "$agent_writes" || -n "$tenant_writes" ]]; then
    patch_webhooks exempt
fi

echo '==> 3. Recording Tenant Agent counts'
if [[ -n "$records" ]]; then
    while IFS=$'\t' read -r name annotation; do
        kubectl annotate --overwrite tenants.agentz.accuknox.com "$name" "$annotation"
    done <<<"$records"
fi

echo '==> 4. Applying CRDs'
kubectl apply --server-side --force-conflicts -f "$crd_dir"
kubectl wait --for condition=established --timeout=60s crd/tenants.agentz.accuknox.com
kubectl get crd tenants.agentz.accuknox.com -o json |
    jq -e '.spec.versions[] | select(.name == "v1alpha1") | .schema.openAPIV3Schema.properties.spec.properties
        | has("tierSpec") and (has("agentQuota") | not)' >/dev/null ||
    die 'the live Tenant CRD is not the tiers version'

echo '==> 5. Clearing Agent spec.resources'
if [[ -n "$agent_writes" ]]; then
    while IFS=$'\t' read -r ns name; do
        kubectl -n "$ns" patch agents.agentz.accuknox.com "$name" --type=merge -p '{"spec":{"resources":null}}'
    done <<<"$agent_writes"
fi

echo '==> 6. Moving Tenants onto tiers'
if [[ -n "$tenant_writes" ]]; then
    while IFS=$'\t' read -r name count; do
        tier_patch="$(jq -cn --argjson count "$count" '{spec: {tier: "custom", tierSpec: {agents: {
            count: $count,
            request: {cpu: "100m", memory: "1Gi"},
            limit: {memory: "4Gi"},
            priorityClassName: "agentz-agent-paid"
        }}}}')"
        # The API server can serve the old schema, which prunes tierSpec, for a
        # moment after the CRD update.
        for attempt in {1..15}; do
            kubectl patch tenants.agentz.accuknox.com "$name" --type=merge -p "$tier_patch" -o json |
                jq -e --argjson count "$count" '.spec.tierSpec.agents.count == $count' >/dev/null && break
            ((attempt < 15)) || die "Tenant $name did not keep its tierSpec"
            sleep 2
        done
        kubectl annotate tenants.agentz.accuknox.com "$name" "$count_annotation-"
        echo "tenant $name: custom, $count Agents"
    done <<<"$tenant_writes"
fi

patch_webhooks restore
trap - EXIT

cat <<EOF

Done. Backup: $backup_dir
Next: run helm upgrade for this release. The CRDs are already applied; helm does
not upgrade them. The upgrade restores the manager, which scales every Agent back up.
EOF
