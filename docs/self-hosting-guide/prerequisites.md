# Self-hosting guide: Install the prerequisites

Every AgentZ cluster needs these components, whether it runs the control plane or a worker.

## Set variables

Keep one shell open for this guide and the installation guide that follows, since both use these
variables. The default `ARTIFACT_GATEWAY_URL` is for the control plane. On a worker cluster, switch
to the commented worker URL.

```bash
AGENTZ_VERSION=v0.44.2

RUSTFS_ACCESS_KEY=$(openssl rand -hex 12)
RUSTFS_SECRET_KEY=$(openssl rand -hex 32)
ZOT_PUSH_PASSWORD=$(openssl rand -hex 32)
ZOT_PULL_PASSWORD=$(openssl rand -hex 32)

# Control plane
ARTIFACT_GATEWAY_URL=http://gateway.agentz-system.svc.cluster.local:8090
# Worker cluster
# ARTIFACT_GATEWAY_URL=http://agentz-runtime.agentz-system.svc.cluster.local:8091
```

## Install Kubernetes

You need Kubernetes 1.36 or later, `cluster-admin` access, helm, and kubectl. The cluster also needs
a StorageClass that supports `ReadWriteOncePod`.

If you're starting from a single machine, use K3s. Its `local-path` StorageClass supports
`ReadWriteOncePod`. Install K3s with flannel disabled. We will be installing Cilium in the next
section.

```bash
curl -sfL https://get.k3s.io | INSTALL_K3S_EXEC='--flannel-backend=none --disable-network-policy' sh -
```

See the [K3s installation documentation](https://docs.k3s.io/installation).

Then create the `agentz-system` namespace.

```bash
kubectl create namespace agentz-system
```

## Install Cilium

Install the Cilium CLI.

```bash
CILIUM_CLI_VERSION=$(curl -s https://raw.githubusercontent.com/cilium/cilium-cli/main/stable.txt)
CLI_ARCH=amd64
if [ "$(uname -m)" = "aarch64" ]; then CLI_ARCH=arm64; fi
curl -L --fail --remote-name-all https://github.com/cilium/cilium-cli/releases/download/${CILIUM_CLI_VERSION}/cilium-linux-${CLI_ARCH}.tar.gz{,.sha256sum}
sha256sum --check cilium-linux-${CLI_ARCH}.tar.gz.sha256sum
sudo tar xzvfC cilium-linux-${CLI_ARCH}.tar.gz /usr/local/bin
rm cilium-linux-${CLI_ARCH}.tar.gz{,.sha256sum}
```

Then install Cilium itself.

```bash
cilium install --version 1.19.5 \
  --set ipam.operator.clusterPoolIPv4PodCIDRList=10.42.0.0/16 \
  --set envoy.httpRetryCount=0 \
  --set operator.replicas=1
cilium status --wait
```

`envoy.httpRetryCount=0` turns off retries in the Cilium HTTP proxy. A tool call or model request
may already have run by the time its response fails, so a retry would run it twice.

Already running Cilium? Check the retry count. It should print `0`.

```bash
kubectl -n kube-system get configmap cilium-config -o jsonpath='{.data.http-retry-count}'
```

The retry count is cluster-wide, so it affects every workload behind the Cilium HTTP proxy. Make
sure your other workloads don't depend on retries before you change it.

See the
[Cilium installation documentation](https://docs.cilium.io/en/stable/gettingstarted/k8s-install-default/).

## Install cert-manager

Install cert-manager and create a `selfsigned` ClusterIssuer.

```bash
kubectl apply -f https://github.com/cert-manager/cert-manager/releases/download/v1.21.2/cert-manager.yaml
kubectl rollout status deployment/cert-manager-webhook -n cert-manager --timeout=180s

kubectl apply -f - <<YAML
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: selfsigned
spec:
  selfSigned: {}
YAML
```

See the [cert-manager installation documentation](https://cert-manager.io/docs/installation/).

## Install External Secrets Operator

```bash
helm repo add external-secrets https://charts.external-secrets.io
helm install external-secrets external-secrets/external-secrets \
  -n external-secrets --create-namespace --set installCRDs=true
```

See the
[External Secrets Operator documentation](https://external-secrets.io/latest/introduction/getting-started/).

## Install AgentGateway

AgentZ needs its own build of AgentGateway. The upstream image won't work.

```bash
kubectl apply --server-side --force-conflicts -f \
  https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.7.0/standard-install.yaml

helm upgrade -i --create-namespace \
  --namespace agentgateway-system \
  --version v1.8.1 agentgateway-crds oci://cr.agentgateway.dev/charts/agentgateway-crds

helm upgrade -i -n agentgateway-system agentgateway oci://cr.agentgateway.dev/charts/agentgateway \
  --version v1.8.1 \
  --set proxy.image.registry=public.ecr.aws \
  --set proxy.image.repository=k9v9d5v2/agentz/agentgateway \
  --set proxy.image.tag="${AGENTZ_VERSION}"
```

See the
[AgentGateway Helm documentation](https://agentgateway.dev/docs/kubernetes/latest/documentation/install/helm/).

## Install OpenBao

```bash
cat > openbao-values.yaml <<'YAML'
injector:
  enabled: false
server:
  dataStorage:
    size: 10Gi
  standalone:
    enabled: true
ui:
  enabled: true
YAML

helm repo add openbao https://openbao.github.io/openbao-helm
helm upgrade --install openbao openbao/openbao \
  --namespace openbao --create-namespace --version 0.29.1 \
  -f openbao-values.yaml

helm repo add vault-autounseal https://pytoshka.github.io/vault-autounseal
helm upgrade --install autounseal vault-autounseal/vault-autounseal \
  --namespace openbao --version 0.5.3 \
  --set settings.vault_url=http://openbao.openbao.svc.cluster.local:8200 \
  --set settings.vault_label_selector='app.kubernetes.io/instance=openbao\,component=server' \
  --set settings.vault_root_token_secret=root-token \
  --set settings.vault_keys_secret=shards \
  --wait --timeout 5m

kubectl wait pod/openbao-0 -n openbao --for=condition=Ready --timeout=180s
```

Now configure OpenBao. The commands below:

- Enables the KV v2 secrets engine.
- Enables Kubernetes auth.
- Creates the policies and role that AgentZ uses.

```bash
BAO_TOKEN=$(kubectl get secret root-token -n openbao -o jsonpath='{.data.root_token}' | base64 -d)

bao() {
  kubectl exec -i -n openbao openbao-0 -- env BAO_TOKEN="$BAO_TOKEN" bao "$@"
}

bao secrets enable -path=kv kv-v2
bao auth enable kubernetes
bao write auth/kubernetes/config kubernetes_host=https://kubernetes.default.svc:443

bao policy write manager - <<'HCL'
path "sys/policies/acl/sinjector-*" {
  capabilities = ["create", "read", "update", "delete"]
}

path "sys/policies/acl/extauth-*" {
  capabilities = ["create", "read", "update", "delete"]
}

path "auth/kubernetes/role/sinjector-*" {
  capabilities = ["create", "read", "update", "delete"]
}

path "auth/kubernetes/role/extauth-*" {
  capabilities = ["create", "read", "update", "delete"]
}

path "kv/metadata/+/*" {
  capabilities = ["delete"]
}

path "kv/metadata/+/guardrail-connections/*" {
  capabilities = ["list", "delete"]
}
HCL

bao policy write agentz-inference-external-secrets - <<'HCL'
path "kv/data/+/guardrail-connections/*" {
  capabilities = ["read"]
}

path "kv/metadata/+/guardrail-connections/*" {
  capabilities = ["read"]
}

path "kv/data/+/inference-providers/*" {
  capabilities = ["read"]
}

path "kv/metadata/+/inference-providers/*" {
  capabilities = ["read"]
}
HCL

bao write auth/kubernetes/role/agentz-inference-external-secrets \
  bound_service_account_names=inference-external-secrets \
  bound_service_account_namespaces=agentz-system \
  audience=https://kubernetes.default.svc \
  token_policies=agentz-inference-external-secrets token_type=service \
  token_ttl=1h token_max_ttl=1h token_period=0
```

See the [OpenBao Kubernetes auth documentation](https://openbao.org/docs/auth/kubernetes/).

## Install RustFS

This guide uses RustFS for object storage. Any S3-compatible store works, as long as it supports
`If-None-Match`.

```bash
kubectl create namespace rustfs
kubectl create secret generic rustfs -n rustfs \
  --from-literal=RUSTFS_ACCESS_KEY="$RUSTFS_ACCESS_KEY" \
  --from-literal=RUSTFS_SECRET_KEY="$RUSTFS_SECRET_KEY"

cat > rustfs-values.yaml <<'YAML'
replicaCount: 1
mode:
  standalone:
    enabled: true
  distributed:
    enabled: false
secret:
  existingSecret: rustfs
storageclass:
  name: local-path
  dataStorageSize: 10Gi
  logStorageSize: 1Gi
ingress:
  enabled: false
YAML

helm repo add rustfs https://charts.rustfs.com
helm upgrade --install rustfs rustfs/rustfs --namespace rustfs --version 0.12.0 -f rustfs-values.yaml --wait --timeout 5m
```

Let the Jobs that sync agent skills reach RustFS.

```bash
kubectl apply -f - <<'YAML'
apiVersion: cilium.io/v2
kind: CiliumClusterwideNetworkPolicy
metadata:
  name: agentz-skills-jobs-rustfs
spec:
  endpointSelector:
    matchExpressions:
    - key: k8s:agentz.accuknox.com/agent-skills-job
      operator: Exists
  egress:
  - toServices:
    - k8sService:
        serviceName: rustfs-svc
        namespace: rustfs
    toPorts:
    - ports:
      - port: "9000"
        protocol: TCP
YAML
```

Open a second terminal and forward the RustFS port.

```bash
kubectl port-forward -n rustfs service/rustfs-svc 9000
```

Back in the first terminal, create the `agentz` bucket with the
[AWS CLI v2](https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html). The
lifecycle rule deletes files under `runs/` after 30 days.

```bash
export AWS_ACCESS_KEY_ID="$RUSTFS_ACCESS_KEY"
export AWS_SECRET_ACCESS_KEY="$RUSTFS_SECRET_KEY"
export AWS_DEFAULT_REGION=us-east-1
export AWS_ENDPOINT_URL_S3=http://localhost:9000
aws configure set default.s3.addressing_style path

aws s3api create-bucket --bucket agentz
aws s3api put-bucket-lifecycle-configuration --bucket agentz --lifecycle-configuration \
  '{"Rules":[{"ID":"workflow-run-files","Filter":{"Prefix":"runs/"},"Status":"Enabled","Expiration":{"Days":30}}]}'
```

See the [RustFS Helm chart](https://github.com/rustfs/helm).

## Install a registry

AgentZ keeps sandbox images in an OCI registry, so every node and every build pod has to reach the
registry. This guide runs [zot](https://zotregistry.dev) inside the cluster.

Create the push and pull credentials, then install zot.

_Tip_: On Debian and Ubuntu, `htpasswd` comes with the `apache2-utils` package.

```bash
htpasswd -nbB agentz-push "$ZOT_PUSH_PASSWORD" > htpasswd
htpasswd -nbB agentz-pull "$ZOT_PULL_PASSWORD" >> htpasswd

kubectl create namespace zot
kubectl create secret generic zot-htpasswd -n zot --from-file=htpasswd

cat > zot-values.yaml <<'YAML'
service:
  type: ClusterIP
  clusterIP: 10.43.0.50
persistence: true
pvc:
  storage: 20Gi
externalSecrets:
- secretName: zot-htpasswd
  mountPath: /etc/zot-auth
mountConfig: true
configFiles:
  config.json: |-
    {
      "storage": {
        "rootDirectory": "/var/lib/registry",
        "gc": true,
        "gcDelay": "1h",
        "gcInterval": "24h"
      },
      "http": {
        "address": "0.0.0.0",
        "port": "5000",
        "auth": {"htpasswd": {"path": "/etc/zot-auth/htpasswd"}},
        "accessControl": {
          "repositories": {
            "**": {
              "policies": [
                {"users": ["agentz-push"], "actions": ["read", "create", "update", "delete"]},
                {"users": ["agentz-pull"], "actions": ["read"]}
              ],
              "defaultPolicy": []
            }
          }
        }
      },
      "log": {"level": "info"}
    }
test:
  enabled: false
YAML

helm repo add project-zot https://zotregistry.dev/helm-charts
helm upgrade --install zot project-zot/zot --namespace zot --version 0.1.136 -f zot-values.yaml --wait --timeout 5m
```

`containerd` on the nodes can't resolve `zot.zot.svc.cluster.local`, so map that name to the Service
IP on every node. Then restart `k3s`, or `k3s-agent` on agent nodes.

```bash
sudo tee /etc/rancher/k3s/registries.yaml <<'YAML'
mirrors:
  zot.zot.svc.cluster.local:5000:
    endpoint:
    - http://10.43.0.50:5000
YAML
sudo systemctl restart k3s
```

See the
[zot Kubernetes install guide](https://zotregistry.dev/latest/install-guides/install-guide-k8s/).

## Install Kueue

When you create a workspace in AgentZ, the manager creates a corresponding namespace with label
`agentz.accuknox.com/workspace`. We configure Kueue to manage Jobs running in namespaces that has
this label.

```bash
cat > kueue-values.yaml <<'YAML'
managerConfig:
  controllerManagerConfigYaml: |-
    apiVersion: config.kueue.x-k8s.io/v1beta2
    kind: Configuration
    health:
      healthProbeBindAddress: :8081
    metrics:
      bindAddress: :8443
    webhook:
      port: 9443
    leaderElection:
      leaderElect: true
      resourceName: c1f6bfd2.kueue.x-k8s.io
    managedJobsNamespaceSelector:
      matchExpressions:
      - key: agentz.accuknox.com/workspace
        operator: Exists
    integrations:
      frameworks:
      - pod
    admissionFairSharing:
      usageHalfLifeTime: 1h
      usageSamplingInterval: 1m
YAML

helm upgrade --install kueue oci://registry.k8s.io/kueue/charts/kueue \
  --namespace kueue-system --create-namespace --version 0.20.9 \
  -f kueue-values.yaml --wait
```

See the [Kueue installation documentation](https://kueue.sigs.k8s.io/docs/installation/).

## Install Argo Workflows

The AgentZ artifact plugin talks to the `ARTIFACT_GATEWAY_URL`. Argo reads image entrypoints only
when the workflow controller starts, so restart the controller whenever you change the plugin image
or its entrypoint.

```bash
kubectl create namespace argo
kubectl apply -f - <<YAML
apiVersion: v1
kind: ConfigMap
metadata:
  name: argo-workflows-workflow-controller-configmap
  namespace: argo
data:
  config: |
    instanceID: agentz
    images:
      public.ecr.aws/k9v9d5v2/agentz:${AGENTZ_VERSION}:
        entrypoint:
        - /agentz
        - artifact-plugin
        - --gateway-url=${ARTIFACT_GATEWAY_URL}
    artifactDrivers:
    - name: agentz
      image: public.ecr.aws/k9v9d5v2/agentz:${AGENTZ_VERSION}
    artifactRepository:
      archiveLogs: true
      plugin:
        name: agentz
        configuration: "{}"
YAML

helm repo add argo https://argoproj.github.io/argo-helm
helm upgrade --install argo-workflows argo/argo-workflows \
  --namespace argo --version 2.0.19 \
  --set server.enabled=false \
  --set controller.configMap.create=false \
  --set controller.instanceID.enabled=true \
  --set controller.instanceID.explicitID=agentz \
  --set 'controller.workflowNamespaces={}' \
  --set workflow.rbac.create=false \
  --wait
```

See the
[Argo Workflows installation documentation](https://argo-workflows.readthedocs.io/en/latest/installation/).

## Install optional components

You can skip these. Install them if you want more data about agents' activity:

- Hubble records network activity.
- KubeArmor records process activity.
- Prometheus records how much CPU and memory agents use.

```bash
cilium hubble enable

# Without sudo, set -b to a directory on your PATH.
curl -sfL http://get.kubearmor.io/ | sudo sh -s -- -b /usr/local/bin
karmor install --host-viz=none --viz=none

helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm upgrade --install kube-prometheus-stack prometheus-community/kube-prometheus-stack \
  --version 96.8.1 --namespace agentz-system \
  -f docs/self-hosting-guide/kube-prometheus-stack-values.yaml --wait --timeout 10m
```

See the
[Hubble setup documentation](https://docs.cilium.io/en/stable/observability/hubble/setup/#hubble-setup)
and the [KubeArmor documentation](https://docs.kubearmor.io).
