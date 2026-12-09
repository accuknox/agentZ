#!/usr/bin/env bash
# Usage: hack/migrate-tiers.sh [manager namespace] [manager deployment]
#
# Moves an AgentZ install from Tenant.spec.agentQuota onto tiers. Run it from
# the checkout of the release you upgrade to, then run helm upgrade, which
# restores the manager and the Agents. It is safe to re-run.
#
# 1. Back up Tenants, Agents and Agent volume claims to ./agentz-tiers-backup-*.
# 2. Stop the manager, then every Agent and sinjector.
# 3. Copy each Tenant's Agent count into an annotation: the new CRD hides
#    spec.agentQuota, and the old one prunes tier and tierSpec.
# 4. Apply the new CRDs, which helm does not upgrade.
# 5. Clear Agent spec.resources, so Agents follow their tier.
# 6. Make each Tenant whose count is not the free tier's custom: the max tier
#    with its own count. The rest default to free.
#
# The manager serves the Agent and Tenant webhooks, which fail closed. While it
# is down, they skip requests from your user only (Kubernetes 1.28+).

set -euo pipefail

namespace="${1:-agentz-system}"
manager="${2:-agentz-manager}"
readonly free_count=2
readonly count_key='agentz.accuknox.com/migrate-agent-count'
readonly tenants='tenants.agentz.accuknox.com'
readonly agents='agents.agentz.accuknox.com'
crds="$(dirname "$0")/../deploy/helm/charts/manager/crds"

die() {
    echo "error: $*" >&2
    exit 1
}

command -v jq >/dev/null || die 'jq is required'
grep -q 'tierSpec:' "$crds/agentz.accuknox.com_tenants.yaml" || die 'run this from the release you upgrade to'
user="$(kubectl auth whoami -o jsonpath='{.status.userInfo.username}')"
read -r -p "Migrate $(kubectl config current-context) as $user, manager $namespace/$manager? [y/N] " answer
[[ "$answer" == y ]] || die 'aborted'

# Sets the matchConditions of the Agent and Tenant webhooks to $1.
match_webhooks() {
    local config ops
    for config in mutatingwebhookconfiguration/"$manager"-mutating-webhook-configuration \
        validatingwebhookconfiguration/"$manager"-validating-webhook-configuration; do
        ops="$(kubectl get "$config" --ignore-not-found -o json | jq -c --argjson conditions "$1" '[
            .webhooks | to_entries[]
            | select(.value.name | IN("magent-v1alpha1.kb.io", "vagent-v1alpha1.kb.io", "vtenant-v1alpha1.kb.io"))
            | {op: "add", path: "/webhooks/\(.key)/matchConditions", value: $conditions}
        ]')"
        [[ -z "$ops" ]] || kubectl patch "$config" --type=json -p "$ops"
    done
}

echo '==> 1. Backing up'
backup="agentz-tiers-backup-$(date -u +%Y%m%dT%H%M%SZ)"
mkdir "$backup"
kubectl get "$tenants" -o yaml >"$backup/tenants.yaml"
kubectl get "$agents" -A -o yaml >"$backup/agents.yaml"
kubectl get persistentvolumeclaims -A -l app.kubernetes.io/name=agentz-agent -o yaml >"$backup/agent-pvcs.yaml"

echo '==> 2. Stopping the manager, Agents and sinjectors'
kubectl -n "$namespace" scale deployment "$manager" --replicas=0
selector="$(kubectl -n "$namespace" get deployment "$manager" -o json |
    jq -r '.spec.selector.matchLabels | to_entries | map("\(.key)=\(.value)") | join(",")')"
while [[ -n "$(kubectl -n "$namespace" get pods -l "$selector" -o name)" ]]; do
    sleep 2
done
kubectl get deployments -A -l 'app.kubernetes.io/name in (agentz-agent,agentz-sinjector)' -o json |
    jq -r '.items[] | "\(.metadata.namespace) \(.metadata.name)"' |
    while read -r ns name; do
        kubectl -n "$ns" scale deployment "$name" --replicas=0
    done

exemption="$(jq -cn --arg user "$user" '[{name: "migrate-tiers", expression: "request.userInfo.username != \($user | tojson)"}]')"
trap "match_webhooks '[]'" EXIT
match_webhooks "$exemption"

echo '==> 3. Recording Tenant Agent counts'
kubectl get "$tenants" -o json |
    jq -r '.items[] | select(.spec.agentQuota) | "\(.metadata.name) \(.spec.agentQuota.count)"' |
    while read -r name count; do
        kubectl annotate --overwrite "$tenants" "$name" "$count_key=$count"
    done

echo '==> 4. Applying CRDs'
kubectl apply --server-side --force-conflicts -f "$crds"
kubectl wait --for condition=established "crd/$tenants"

echo '==> 5. Clearing Agent spec.resources'
kubectl get "$agents" -A -o json |
    jq -r '.items[] | select(.spec.resources // {} | length > 0) | "\(.metadata.namespace) \(.metadata.name)"' |
    while read -r ns name; do
        kubectl -n "$ns" patch "$agents" "$name" --type=merge -p '{"spec":{"resources":null}}'
    done

echo '==> 6. Moving Tenants onto tiers'
kubectl get "$tenants" -o json |
    jq -r --arg key "$count_key" '.items[] | select(.metadata.annotations[$key]) | "\(.metadata.name) \(.metadata.annotations[$key])"' |
    while read -r name count; do
        if [[ "$count" != "$free_count" ]]; then
            patch="$(jq -cn --argjson count "$count" '{spec: {tier: "custom", tierSpec: {agents: {
                count: $count,
                request: {cpu: "100m", memory: "1Gi"},
                limit: {memory: "4Gi"},
                priorityClassName: "agentz-agent-paid"
            }}}}')"
            # An API server can still serve the old schema, which prunes tierSpec.
            for attempt in {1..15}; do
                kubectl patch "$tenants" "$name" --type=merge -p "$patch" -o json | jq -e '.spec.tierSpec' >/dev/null && break
                ((attempt < 15)) || die "Tenant $name did not keep its tierSpec"
                sleep 2
            done
        fi
        kubectl annotate "$tenants" "$name" "$count_key-"
    done

echo "Done. Backup: $backup. Now run helm upgrade."
