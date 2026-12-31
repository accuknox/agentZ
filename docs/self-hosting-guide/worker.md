# Self-hosting guide: Connect your own cluster

This guide connects a Kubernetes cluster you run to AgentZ, so General workspaces can run on it.

## Before you start

1. In AgentZ, go to **Organization** > **Clusters** and register the cluster. The **Prepare** step
   lists the two AgentZ addresses your cluster has to reach.
2. Install the [prerequisites](prerequisites.md) with the worker's `ARTIFACT_GATEWAY_URL`. Keep that
   shell open, because the commands below reuse its variables.
3. Make sure your cluster can reach both addresses. If traffic goes through an HTTP proxy, the proxy
   must allow `CONNECT` and must NOT intercept TLS.
4. Back in AgentZ, select **Prerequisites installed** and create an invitation. The invitation token
   is for one-time use only and expires after an hour.

## Create necessary OpenBao policies and roles

```bash
BAO_TOKEN=$(kubectl get secret root-token -n openbao -o jsonpath='{.data.root_token}' | base64 -d)

bao() {
  kubectl exec -i -n openbao openbao-0 -- env BAO_TOKEN="$BAO_TOKEN" bao "$@"
}

bao policy write agentz-runtime - < deploy/worker/openbao/runtime.hcl
bao policy write agentz-worker-manager - < deploy/worker/openbao/manager.hcl

bao write auth/kubernetes/role/agentz-runtime \
  bound_service_account_names=runtime \
  bound_service_account_namespaces=agentz-system \
  token_policies=agentz-runtime token_type=service token_period=1h

bao write auth/kubernetes/role/manager \
  bound_service_account_names=manager \
  bound_service_account_namespaces=agentz-system \
  token_policies=manager,agentz-worker-manager token_type=batch token_period=0 \
  token_ttl=1h token_max_ttl=1h
```

## Create secrets

Save the invitation token to a file named `invitation`, then create the secrets.

```bash
kubectl create secret generic invitation -n agentz-system --from-file=invitation
kubectl create secret generic credentials -n agentz-system \
  --from-literal=AGENTZ_SKILLS_S3_ACCESS_KEY_ID="$RUSTFS_ACCESS_KEY" \
  --from-literal=AGENTZ_SKILLS_S3_SECRET_ACCESS_KEY="$RUSTFS_SECRET_KEY"

kubectl create secret docker-registry environment-registry-push -n agentz-system \
  --docker-server=zot.zot.svc.cluster.local:5000 \
  --docker-username=agentz-push --docker-password="$ZOT_PUSH_PASSWORD"
kubectl create secret docker-registry environment-registry-pull -n agentz-system \
  --docker-server=zot.zot.svc.cluster.local:5000 \
  --docker-username=agentz-pull --docker-password="$ZOT_PULL_PASSWORD"
```

## Prepare the helm values

You are encouraged to spend time reviewing and editing
[worker's helm values](deploy/worker/values.yaml).

```bash
cp deploy/worker/values.yaml worker-values.yaml
```

**Few important things**:

Every cluster needs two changes. First, point `manager.environments.registry` at the registry from
the prerequisites. Then pin the images to your `AGENTZ_VERSION`. `agentImage` and `browser` come
from the manager chart, so add them under `manager` yourself.

```yaml
manager:
  image:
    tag: v0.44.2
  config:
    agentImage: public.ecr.aws/k9v9d5v2/agentz/agent:v0.44.2
  browser:
    image:
      tag: v0.44.2
  environments:
    registry:
      repository: zot.zot.svc.cluster.local:5000/agentz/environments
      insecure: true
      authSecretName: environment-registry-push
      pullSecretName: environment-registry-pull
    builder:
      image:
        tag: v0.44.2
```

After that, adjust the cluster to your needs. Most people change some of these:

- `tier.agents` sets how many agents the cluster runs and how much CPU and memory each one gets.
- `tier.agents.idleTimeout` sets how long an agent waits before it goes to sleep.
- `tier.steps.quota` sets how much CPU and memory all running workflow steps share.
- `tier.placement` picks the nodes for agents and steps. `global.controlPlane` does the same for the
  AgentZ components.
- `controlPlane.proxyURL` sends traffic to AgentZ through your HTTP proxy.
- `observer.volume.size` and `observer.retention` set how much agent activity the cluster keeps, and
  for how long.
- `preflight.monitoring.prometheus` turns on agent compute history. If you installed Prometheus, set
  it to `kube-prometheus-stack-prometheus:9090`.
- `preflight.privateDestinations` lists the private `host:port` addresses that sandboxes can reach.

For example, these values let the cluster run 20 larger agents, only on nodes labeled for them:

```yaml
tier:
  agents:
    count: 20
    request: { cpu: "1", memory: 2Gi }
    limit: { memory: 8Gi }
  placement:
    nodeSelector:
      example.com/pool: agents
```

## Allow compute history (optional)

If you installed Prometheus from the prerequisites, run this on the worker cluster. It allows the
preflight check and the worker to query prometheus.

```bash
kubectl apply -n agentz-system -f - <<'EOF'
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: prometheus-worker
spec:
  podSelector:
    matchLabels:
      operator.prometheus.io/name: kube-prometheus-stack-prometheus
  policyTypes: [Ingress]
  ingress:
    - from:
        - podSelector:
            matchLabels:
              app.kubernetes.io/instance: agentz
            matchExpressions:
              - key: app.kubernetes.io/name
                operator: In
                values: [preflight, worker]
      ports:
        - protocol: TCP
          port: 9090
EOF
```

## Check the cluster

Before you install the worker, install and run the preflight checks.

```bash
helm dependency build deploy/worker
helm upgrade --install agentz deploy/worker \
  --namespace agentz-system -f worker-values.yaml --set manager.enabled=false

helm test agentz --namespace agentz-system --logs --timeout 20m
```

Fix every `FAIL` before you continue. A `WARN` means an optional feature won't be available.

## Install the worker

Helm doesn't upgrade CRDs, so apply them yourself before every install and upgrade. Then install the
worker.

```bash
helm show crds deploy/worker | kubectl apply --server-side --force-conflicts -f -

helm upgrade --install agentz deploy/worker \
  --namespace agentz-system -f worker-values.yaml

kubectl rollout status deployment/manager -n agentz-system --timeout=300s
```

## Approve the cluster

Credentials/secrets your create in AgentZ for self-hosted workspaces are E2E encrypted (one end
being the browser and the second end being your cluster). The private key is held by your cluster
and is never shared with the AgentZ CP.

1. In AgentZ, go to **Organization** > **Clusters** and open the cluster.
2. Wait until the cluster shows **Ready**.
3. Under **Encryption key**, select **Review key**.
4. On the cluster, print the fingerprint.

   ```bash
   kubectl get installation agentz -o jsonpath='{.status.encryptionKey}{"\n"}'
   ```

5. If the fingerprint matches the one shown in AgentZ, select **The fingerprints match**. If it
   doesn't, select **Cancel**.
6. Turn on **Allow new workspaces** so new General workspaces can run on the cluster.

## Remove the cluster

1. Delete the workspaces on the cluster.
2. In AgentZ, open the cluster, select **Settings**, and then select **Delete cluster**.
3. Wait until the cluster shows **Deleted**.
4. Uninstall the worker and delete the cluster identity.

   ```bash
   helm uninstall agentz -n agentz-system
   kubectl delete installations.agentz.accuknox.com agentz
   ```

`helm uninstall` leaves a few things behind:

- Persistent volumes with the `Retain` reclaim policy
- Data in OpenBao
- Data in object storage

Delete them if you don't need them anymore.
