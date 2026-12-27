# Self-hosting guide: Connect your own cluster

Run General workspaces on a cluster you operate. AgentZ never installs or upgrades the components
listed under prerequisites. Commands use the variables from the
[quick start](README.md#set-variables).

Microsoft Copilot Studio external agents require a Hosted workspace. GitHub Copilot CLI and desktop
clients work on both placements.

Read [how AgentZ runs a workspace on your cluster](../byoc.md) for the connection and storage model.
Use the [review checklist](../byoc-review.md) to test a deployment.

## Prerequisites

- Kubernetes 1.36 or later. The chart refuses older clusters.
- `cluster-admin` on the cluster, Helm and `kubectl`.
- An invitation from **Organization → Clusters**.
- Outbound TCP port 443 to both AgentZ addresses in the invitation. An HTTP proxy must accept
  `CONNECT` and must not intercept TLS.
- A StorageClass that supports `ReadWriteOncePod`.

Reuse compatible components you already run, or install them from the [quick start](README.md). It
pins the versions AgentZ is tested with.

| Component                                                                   | Requirement                                                                                                                                            |
| --------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------ |
| [Cilium](README.md#install-cilium-cni)                                      | The cluster CNI, with its DNS proxy enabled.                                                                                                           |
| [cert-manager](README.md#install-cert-manager)                              | A `selfsigned` ClusterIssuer. You don't need `letsencrypt`.                                                                                            |
| [External Secrets](README.md#install-external-secrets-operator)             |                                                                                                                                                        |
| [AgentGateway](README.md#install-agentgateway)                              | Dedicated to AgentZ, in `agentgateway-system`, with the AgentZ proxy image. Don't share it with your Gateways.                                         |
| [OpenBao](README.md#install-openbao)                                        | KV v2, Kubernetes auth and the listed roles, except `gateway`.                                                                                         |
| [S3-compatible storage](README.md#install-rustfs)                           | One bucket. The store must honor `If-None-Match`. You don't need a public address.                                                                     |
| [OCI registry](README.md#install-a-registry)                                | Reachable from build pods and from every node.                                                                                                         |
| [Kueue](README.md#install-kueue)                                            | Pod integration for namespaces labeled `agentz.accuknox.com/workspace`, with `admissionFairSharing`.                                                   |
| [Argo Workflows](README.md#install-argo-workflows)                          | Instance ID `agentz`. Set the artifact plugin’s `--gateway-url` to `http://agentz-runtime.agentz-system.svc.cluster.local:8091` for the release below. |
| [Hubble](README.md#enable-hubble), [KubeArmor](README.md#install-kubearmor) | Optional. Without them, AgentZ shows no network or process activity.                                                                                   |

Restart the Argo workflow controller after changing the plugin image or its entrypoint. Argo builds
its image command index at startup.

You don't need PostgreSQL.

### Check HTTP retries

You can keep your existing Cilium settings. Check the HTTP proxy's retry count before connecting the
cluster. The [quick start](README.md#install-cilium-cni) sets it to zero for new installations.

```bash
retries=$(kubectl -n kube-system get configmap cilium-config -o jsonpath='{.data.http-retry-count}') || retries=
case "$retries" in
  0)  echo "Cilium HTTP retries are off." ;;
  '') echo "Warning: could not confirm whether Cilium retries HTTP requests. Check with your cluster administrator." ;;
  *)  echo "Warning: Cilium may retry a request up to $retries times. Tool calls and model charges can repeat." ;;
esac
```

If a service finishes a request but the response is lost or returns a server error, a retry can
repeat the action or incur another charge. AgentZ leaves this setting unchanged. Setting
`envoy.httpRetryCount=0` affects every workload using Cilium's HTTP proxy, so review the impact on
other applications first.

## Create secrets

Save the invitation as `invitation`, then:

```bash
kubectl create namespace agentz-system

kubectl create secret generic agentz-invitation -n agentz-system --from-file=invitation
kubectl create secret generic agentz -n agentz-system \
  --from-literal=AGENTZ_SKILLS_S3_ACCESS_KEY_ID="$RUSTFS_ACCESS_KEY" \
  --from-literal=AGENTZ_SKILLS_S3_SECRET_ACCESS_KEY="$RUSTFS_SECRET_KEY"

kubectl create secret docker-registry environment-registry-push -n agentz-system \
  --docker-server=zot.zot.svc.cluster.local:5000 \
  --docker-username=agentz-push --docker-password="$ZOT_PUSH_PASSWORD"
kubectl create secret docker-registry environment-registry-pull -n agentz-system \
  --docker-server=zot.zot.svc.cluster.local:5000 \
  --docker-username=agentz-pull --docker-password="$ZOT_PULL_PASSWORD"
```

## Grant access to OpenBao

Use the `openbao` release in the `openbao` namespace, with the Service and pods both on port 8200.
AgentZ reserves that port on private addresses. Use the Service name for an allowed in-cluster
destination on the same port.

With the `bao` function from the [quick start](README.md#install-openbao):

```bash
bao policy write agentz-runtime - < deploy/worker/openbao/runtime.hcl
bao policy write agentz-worker-manager - < deploy/worker/openbao/manager.hcl

bao write auth/kubernetes/role/agentz-runtime \
  bound_service_account_names=agentz-runtime \
  bound_service_account_namespaces=agentz-system \
  token_policies=agentz-runtime token_type=service token_period=1h

bao write auth/kubernetes/role/manager \
  bound_service_account_names=manager \
  bound_service_account_namespaces=agentz-system \
  token_policies=manager,agentz-worker-manager token_type=batch token_period=0 \
  token_ttl=1h token_max_ttl=1h
```

## Set values

```bash
cat > worker-values.yaml <<YAML
manager:
  image:
    tag: ${AGENTZ_VERSION}
  config:
    agentImage: public.ecr.aws/k9v9d5v2/agentz/agent:${AGENTZ_VERSION}
  browser:
    image:
      tag: ${AGENTZ_VERSION}
  environments:
    registry:
      repository: zot.zot.svc.cluster.local:5000/agentz/environments
      insecure: true
      authSecretName: environment-registry-push
      pullSecretName: environment-registry-pull
    builder:
      image:
        tag: ${AGENTZ_VERSION}
YAML
```

Common additions:

- `controlPlane.proxyURL` for an outbound proxy.
- `preflight.monitoring.prometheus` with the host and port of a Prometheus set up
  [as in the main guide](README.md#enable-agent-compute-history-optional), such as
  `kube-prometheus-stack-prometheus:9090`. It turns on compute history for agents.
- `global.controlPlane` to place AgentZ components, and `tier.placement` to place agents and steps.
- `tier` for agent and step limits. The agent count can only be increased.
- `observer.volume.size` and `observer.retention` for the prompts and results kept on your cluster.
- `preflight.privateDestinations` to check private `host:port` addresses your sandboxes will use.

See [values.yaml](../../deploy/worker/values.yaml) for the rest.

## Check the cluster

Install only the checks, then run them:

```bash
helm dependency build deploy/worker
helm upgrade --install agentz deploy/worker \
  --namespace agentz-system -f worker-values.yaml --set manager.enabled=false

helm test agentz --namespace agentz-system --logs --timeout 20m
```

Fix every `FAIL`. A `WARN` marks an optional feature that will be unavailable. Repeat the checks as
often as you like. They remove what they create.

## Install AgentZ

Helm doesn't upgrade CRDs, so apply them before every install and upgrade:

```bash
helm show crds deploy/worker | kubectl apply --server-side --force-conflicts -f -

helm upgrade --install agentz deploy/worker \
  --namespace agentz-system -f worker-values.yaml

kubectl rollout status deployment/manager -n agentz-system --timeout=300s
helm test agentz --namespace agentz-system --logs --timeout 20m
```

Don't add `--wait`. The connector becomes ready only while it is connected to AgentZ, and local work
doesn't depend on it.

## Approve the cluster

In **Organization → Clusters**, open the cluster. Wait until its status shows **Connected** and its
readiness shows **Ready**. Readiness lists anything that blocks local work.

Browsers encrypt this cluster's credentials with a key only the cluster holds, so no credential can
be saved until you approve it. Under **Encryption key**, select **Review key**, and approve only if
the fingerprint matches:

```bash
kubectl get installation agentz -o jsonpath='{.status.encryptionKey}{"\n"}'
```

Then turn on **Allow new workspaces**.

## Run a canary

The canary runs in a workspace of its own and doesn't change the release, so you can repeat it
whenever you like. You need a model the cluster can use and an HTTP service on your private network.

1. Run `echo "canary-$(openssl rand -hex 6)"`. Use the printed name for a new General workspace and
   its agent. Choose this cluster as the workspace's **Placement**. In it, create a sandbox named
   `canary` that has any model and lists the service's host under **Allowed hosts**. Then create the
   agent using that sandbox.
2. On the agent's **Connect** page, add a connection that expires after 7 days. Copy its server URL
   and password.
3. Run the canary:

```bash
CANARY_URL=https://agentz.example.com/api/opencode/canary-0123456789ab  # use your server URL
read -rsp 'Connection password: ' CANARY_PASSWORD
echo
PRIVATE_URL=http://service.internal:8080/  # its host is in Allowed hosts
DENIED_URL=https://example.com/  # the cluster can reach it, but it isn't in Allowed hosts

token=$(openssl rand -hex 8)
canary() { curl -fsS -u "opencode:$CANARY_PASSWORD" -H 'Content-Type: application/json' "$@"; }
session=$(canary -d '{"title":"Canary"}' "$CANARY_URL/api/session" | jq -er .data.id)
canary -d "$(jq -n --arg command "{
  curl -so /dev/null --max-time 10 -- $(printf %q "$PRIVATE_URL") && echo 'private reached' || echo 'private FAILED'
  curl -so /dev/null --max-time 10 -- $(printf %q "$DENIED_URL") && echo 'denied REACHED' || echo 'denied blocked'
  echo $token
} > canary.txt" '{$command}')" "$CANARY_URL/api/session/$session/shell"
canary "$CANARY_URL/api/fs/read/canary.txt"
printf 'expected token: %s\n' "$token"
```

The agent wrote `canary.txt` on your cluster, and AgentZ returned it. Expect `private reached`,
`denied blocked` and then the same value as the `expected token` line. The agent's **Canary** chat
shows the command.

4. Check that exactly one namespace matches. If this fails, check the server URL and your Kubernetes
   context before continuing.

```bash
CANARY_NAMESPACE=$(kubectl get agents.agentz.accuknox.com -A \
  --field-selector "metadata.name=${CANARY_URL##*/}" -o json |
  jq -er '.items | select(length == 1) | .[0].metadata.namespace') && echo "$CANARY_NAMESPACE"
```

5. In **Organization → Workspaces**, delete the workspace you created in step 1. After AgentZ
   confirms deletion, check that the namespace is gone and the password is rejected with `401`.

```bash
kubectl get namespace "$CANARY_NAMESPACE"
canary "$CANARY_URL/api/session"
unset CANARY_PASSWORD
```

## Rejoin AgentZ

An invitation works once and expires after one hour. You need a new one if a superadmin disconnected
the cluster, if the cluster was offline for more than three days, or if the connector's volume was
lost. If the cluster still shows as joined, a superadmin must disconnect it first.

Save the new invitation as `invitation`, then:

```bash
kubectl create secret generic agentz-invitation -n agentz-system --from-file=invitation \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl rollout restart deployment/agentz-connector -n agentz-system
```

The cluster keeps its installation and workspaces. A cluster can never move to another installation.

## Recover an agent's storage

AgentZ never replaces an agent's original volume with an empty one. If the volume is missing,
replaced or restored to an older state, that agent stops and the agent list says what to do. Other
agents keep running.

Deleting a claim also deletes its volume, unless the volume's reclaim policy is `Retain`. If the
claim of a provisioned agent is being deleted, AgentZ holds it until you retain the volume:

```bash
kubectl patch pv VOLUME -p '{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}'
```

To reattach the original volume, find its name, release it from the old claim and create the claim
`AGENT-nix` again with `volumeName: VOLUME` and the volume's storage class, size and access mode.
AgentZ checks the volume within a minute.

```bash
kubectl get agent AGENT -n NAMESPACE -o jsonpath='{.status.home.volumeName}'
kubectl patch pv VOLUME --type=json -p '[{"op":"remove","path":"/spec/claimRef"}]'
```

If the volume holds older state, restore newer data to the same volume, then wake the agent. AgentZ
compares the agent's last confirmed start, so it can't detect a restore of data saved after that
start. Work the agent sent to other systems may have completed even if its history no longer shows
it.

## Opt into updates

Updates are off by default. When you turn them on, a nightly job installs the one release you
authorized, once every agent is asleep. Agents kept awake with `tier.agents.idleTimeout: null` block
it. The job's service account is a cluster administrator. AgentZ can't start an update or choose a
release.

Updates leave your dependencies alone. That includes the AgentGateway proxy and the Argo artifact
plugin, which run AgentZ images. Upgrade those yourself.

1. Package the release you run now. The chart picks the matching images:

```bash
git fetch --tags
hack/package-worker.sh "$AGENTZ_VERSION"
```

2. In `worker-values.yaml`, remove `manager.image.tag`, `manager.browser.image.tag`,
   `manager.environments.builder.image.tag` and `manager.config.agentImage`, along with any block
   that leaves empty. The chart refuses updates while an image is pinned. Then add the registry that
   will hold the chart, such as the one from the [quick start](README.md#install-a-registry):

```yaml
updates:
  enabled: true
  chart: oci://zot.zot.svc.cluster.local:5000/charts/agentz-worker
  insecure: true # plain HTTP
  pullSecretName: environment-registry-pull
```

3. Install the package:

```bash
CHART=agentz-worker-${AGENTZ_VERSION#v}.tgz
helm show crds "$CHART" | kubectl apply --server-side --force-conflicts -f -
helm upgrade --install agentz "$CHART" --namespace agentz-system -f worker-values.yaml
```

For each new release, set `AGENTZ_VERSION`, repeat step 1 and check which installed versions it can
replace unattended:

```bash
CHART=agentz-worker-${AGENTZ_VERSION#v}.tgz
helm show chart "$CHART" | grep unattended-update-from
```

If the range is empty or excludes your version, repeat step 3 during a maintenance window instead.
Otherwise, run `kubectl port-forward -n zot service/zot 5000` in another terminal, push the chart
and authorize the digest that `helm push` prints:

```bash
helm registry login localhost:5000 --plain-http -u agentz-push -p "$ZOT_PUSH_PASSWORD"
helm push "$CHART" oci://localhost:5000/charts --plain-http

DIGEST=sha256:...  # from helm push
kubectl create configmap agentz-update -n agentz-system \
  --from-literal=release="${AGENTZ_VERSION#v}@$DIGEST" --dry-run=client -o yaml | kubectl apply -f -
```

To see the result of the last check:

```bash
kubectl get installation agentz \
  -o jsonpath='{.status.conditions[?(@.type=="UpToDate")].message}{"\n"}'
```

A failed update isn't rolled back. Fix the cause and repeat step 3, or authorize a newer release. To
withdraw an authorization, delete the `agentz-update` ConfigMap.

## Remove a cluster

In **Organization → Clusters**, open the cluster:

- **Allow new workspaces** off drains it. Existing workspaces keep running and stay manageable.
- **Disconnect** ends AgentZ's access. Nothing is deleted and local work can continue. You can
  [rejoin](#rejoin-agentz) later.
- **Delete cluster** needs its workspaces deleted first. AgentZ removes the organization's resources
  and shows **Deleted** once the cluster confirms. If the cluster is disconnected, rejoin it to
  finish.
- **Abandon** is for a cluster that can't come back. It can't be undone. AgentZ can't check what
  remains, so work may keep running and data may stay there.

AgentZ never uninstalls itself or your own dependencies. After the cluster shows **Deleted**, or if
you abandoned it and still have access, uninstall the release:

```bash
helm uninstall agentz -n agentz-system
```

Uninstalling keeps the cluster's identity, persistent volumes whose reclaim policy is `Retain`, and
data in OpenBao and object storage. Delete the data yourself if you no longer need it. To register
the same cluster again after AgentZ shows it as **Deleted**, first remove its old identity:

```bash
kubectl delete installations.agentz.accuknox.com agentz
```

An abandoned cluster can't register again.

## Troubleshooting

If preflight never starts, check the pod events with `kubectl describe pods -n agentz-system`. If
`FailedMount` says `agentz-invitation` is missing, [create the invitation Secret](#create-secrets).

If the Kubernetes API server's endpoint IPs change, restart the worker runtime and let the manager
reconcile the affected `extauth` deployments. The runtime reads the addresses at startup. An
endpoint change alone doesn't trigger an `extauth` update.

| Check                    | Likely cause                                                                                                                                                                                      |
| ------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `Network policy`         | If DNS lookups time out, run `sysctl net.ipv4.conf.all.src_valid_mark` on the node. Cilium's DNS proxy needs `0`. If a denied address was reached, look for a cluster-wide policy that allows it. |
| `AgentZ components`      | Run `kubectl logs` on the named Deployment. The runtime exits if its OpenBao role is missing.                                                                                                     |
| `Workflow steps`         | Argo runs with another instance ID, or Kueue doesn't manage pods in Workspace namespaces or has no `admissionFairSharing`.                                                                        |
| `Environment builds`     | Build pods can't reach the registry or `nixCacheEndpoint`, or nodes can't pull from the registry.                                                                                                 |
| `Observer volume`        | The StorageClass is missing or doesn't support `ReadWriteOncePod`. Set `observer.volume.storageClassName`.                                                                                        |
| `Enrollment connection`  | The firewall or proxy blocks the enrollment address, or `controlPlane.proxyURL` is wrong. A working `Application connection` doesn't cover it.                                                    |
| `Application connection` | The firewall or proxy blocks the gateway address or intercepts TLS.                                                                                                                               |
| `Network visibility`     | Optional. Hubble Relay isn't at `preflight.monitoring.hubbleRelay`. Agents run, but AgentZ shows no network activity.                                                                             |
| `Process visibility`     | Optional. KubeArmor isn't at `preflight.monitoring.kubeArmorRelay`. Agents run, but AgentZ shows no process activity.                                                                             |
| `Compute history`        | Optional. `preflight.monitoring.prometheus` is unset or unreachable. Agents run without compute history.                                                                                          |

After installation:

- If the cluster stays **Not connected**, run
  `kubectl logs deployment/agentz-connector -n agentz-system --all-containers`. If the logs say the
  invitation was used but **Clusters** still shows a pending join, select **Replace invitation**.
  [Apply the new invitation](#rejoin-agentz) to the same installation. You can also do this if the
  invitation expired.
- If the canary prints `private FAILED`, check **Allowed hosts**. To test the route from the
  cluster, add the service to `preflight.privateDestinations` and rerun the checks.
- If it prints `denied REACHED`, don't place workspaces on the cluster. Look for a cluster-wide
  policy that allows the address.
- A `503` means the agent is still starting. Retry shortly.
