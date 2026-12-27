# Self-hosting guide: Quick start

## Prerequisites

- Box with minimum 4 GiB memory, 2 vCPU, 50 GiB disk.
- Supported architecture: x86_64 and ARM64.
- Root access to the box.
- Kubernetes 1.36 or later. The chart refuses older clusters.
- Public TCP ports 80 and 443 open.
- DNS records for your domain:

| Type  | Name                    | Value                |
| ----- | ----------------------- | -------------------- |
| A     | `agentz.example.com`    | Host's public IPv4   |
| CNAME | `s3.agentz.example.com` | `agentz.example.com` |

![](deployment-arch.png)

## Set variables

Replace the example values:

```bash
AGENTZ_VERSION=v0.41.0
AGENTZ_HOST=agentz.example.com
S3_HOST=s3.agentz.example.com
ACME_EMAIL=ops@example.com
ADMIN_EMAIL=you@example.com

RUSTFS_ACCESS_KEY=$(openssl rand -hex 12)
RUSTFS_SECRET_KEY=$(openssl rand -hex 32)
ZOT_PUSH_PASSWORD=$(openssl rand -hex 32)
ZOT_PULL_PASSWORD=$(openssl rand -hex 32)
```

## Install K3s

```
curl -sfL https://get.k3s.io | INSTALL_K3S_EXEC='--flannel-backend=none --disable-network-policy' sh -
```

Read more: <https://docs.k3s.io/installation>

## Install Cilium CNI

1. Download the Cilium CLI

```
CILIUM_CLI_VERSION=$(curl -s https://raw.githubusercontent.com/cilium/cilium-cli/main/stable.txt)
CLI_ARCH=amd64
if [ "$(uname -m)" = "aarch64" ]; then CLI_ARCH=arm64; fi
curl -L --fail --remote-name-all https://github.com/cilium/cilium-cli/releases/download/${CILIUM_CLI_VERSION}/cilium-linux-${CLI_ARCH}.tar.gz{,.sha256sum}
sha256sum --check cilium-linux-${CLI_ARCH}.tar.gz.sha256sum
sudo tar xzvfC cilium-linux-${CLI_ARCH}.tar.gz /usr/local/bin
rm cilium-linux-${CLI_ARCH}.tar.gz{,.sha256sum}
```

2. Install Cilium

```
cilium install --version 1.19.5 \
  --set ipam.operator.clusterPoolIPv4PodCIDRList=10.42.0.0/16 \
  --set envoy.httpRetryCount=0 \
  --set operator.replicas=1
cilium status --wait
```

This disables automatic retries for traffic that passes through Cilium's HTTP proxy. A tool may
already have changed data or a model request may already have incurred a charge when the response
fails. Repeating that request can repeat the effect.

Read more: <https://docs.cilium.io/en/stable/gettingstarted/k8s-install-default/>

## Enable Hubble

```
cilium hubble enable
```

Read more: <https://docs.cilium.io/en/stable/observability/hubble/setup/#hubble-setup>

## Install cert-manager

```
kubectl apply -f https://github.com/cert-manager/cert-manager/releases/download/v1.21.2/cert-manager.yaml
```

Create the certificate issuers:

```bash
kubectl rollout status deployment/cert-manager-webhook -n cert-manager --timeout=180s

kubectl apply -f - <<YAML
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: selfsigned
spec:
  selfSigned: {}
---
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: letsencrypt
spec:
  acme:
    email: ${ACME_EMAIL}
    server: https://acme-v02.api.letsencrypt.org/directory
    privateKeySecretRef:
      name: letsencrypt-account
    solvers:
    - http01:
        ingress:
          ingressClassName: traefik
YAML
```

Read more: <https://cert-manager.io/docs/installation/>

## Install KubeArmor

```
# Without sudo, set -b to a directory on your PATH.
curl -sfL http://get.kubearmor.io/ | sudo sh -s -- -b /usr/local/bin

karmor install --host-viz=none --viz=none
```

## Install External Secrets Operator

```
helm repo add external-secrets https://charts.external-secrets.io

helm install external-secrets \
    external-secrets/external-secrets \
    -n external-secrets \
    --create-namespace \
    --set installCRDs=true
```

Read more: <https://external-secrets.io/latest/introduction/getting-started/>

## Install AgentGateway

`--force-conflicts` takes over the Gateway API CRDs bundled with K3s's Traefik.

```bash
kubectl apply --server-side --force-conflicts -f \
  https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.7.0/standard-install.yaml
```

```bash
helm upgrade -i --create-namespace \
  --namespace agentgateway-system \
  --version v1.8.1 agentgateway-crds oci://cr.agentgateway.dev/charts/agentgateway-crds

helm upgrade -i -n agentgateway-system agentgateway oci://cr.agentgateway.dev/charts/agentgateway \
  --version v1.8.1 \
  --set proxy.image.registry=public.ecr.aws \
  --set proxy.image.repository=k9v9d5v2/agentz/agentgateway \
  --set proxy.image.tag="${AGENTZ_VERSION}"
```

Read more: <https://agentgateway.dev/docs/kubernetes/latest/documentation/install/helm/>

## Install PostgreSQL with CNPG

1. Install the CNPG operator

```
kubectl apply --server-side -f \
  https://raw.githubusercontent.com/cloudnative-pg/cloudnative-pg/release-1.30/releases/cnpg-1.30.0.yaml
kubectl rollout status deployment/cnpg-controller-manager -n cnpg-system --timeout=180s
```

2. Create a single-node cluster

```
kubectl create -f - <<EOF
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: agentz
  namespace: cnpg-system
spec:
  instances: 1
  storage:
    size: 10Gi
EOF
```

```bash
kubectl wait cluster/agentz -n cnpg-system --for=condition=Ready --timeout=300s
```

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
kubectl exec -n openbao openbao-0 -- bao status
```

Configure KV v2, Kubernetes auth and the required roles:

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

bao policy write gateway - <<'HCL'
path "kv/data/+/*" {
  capabilities = ["create", "update", "delete"]
}

path "kv/metadata/+/*" {
  capabilities = ["delete"]
}

path "kv/data/+/guardrail-connections/*" {
  capabilities = ["create", "read", "update", "delete"]
}

path "kv/data/+/oauth-flows/*" {
  capabilities = ["create", "read", "update", "delete"]
}

path "kv/data/+/inference-subscriptions/*" {
  capabilities = ["create", "read", "update", "delete"]
}

path "kv/metadata/+/oauth-flows/*" {
  capabilities = ["create", "update", "delete"]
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

bao write auth/kubernetes/role/manager \
  bound_service_account_names=manager \
  bound_service_account_namespaces=agentz-system \
  token_policies=manager token_type=batch token_period=0 \
  token_ttl=1h token_max_ttl=1h

bao write auth/kubernetes/role/gateway \
  bound_service_account_names=gateway \
  bound_service_account_namespaces=agentz-system \
  token_policies=gateway token_type=service token_period=1h

bao write auth/kubernetes/role/agentz-inference-external-secrets \
  bound_service_account_names=inference-external-secrets \
  bound_service_account_namespaces=agentz-system \
  audience=https://kubernetes.default.svc \
  token_policies=agentz-inference-external-secrets token_type=service \
  token_ttl=1h token_max_ttl=1h token_period=0
```

Read more: <https://openbao.org/docs/auth/kubernetes/>

## Install RustFS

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

Let skill sync Jobs reach RustFS:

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

Expose the S3 API. Browsers fetch files from it through presigned URLs.

```bash
kubectl apply -f - <<YAML
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: rustfs-s3
  namespace: rustfs
  annotations:
    cert-manager.io/cluster-issuer: letsencrypt
spec:
  ingressClassName: traefik
  tls:
  - hosts: ["${S3_HOST}"]
    secretName: rustfs-s3-tls
  rules:
  - host: ${S3_HOST}
    http:
      paths:
      - path: /
        pathType: Prefix
        backend:
          service:
            name: rustfs-svc
            port:
              number: 9000
YAML

kubectl wait certificate/rustfs-s3-tls -n rustfs --for=condition=Ready --timeout=300s
```

Create the buckets with
[AWS CLI v2](https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html):

```bash
export AWS_ACCESS_KEY_ID="$RUSTFS_ACCESS_KEY"
export AWS_SECRET_ACCESS_KEY="$RUSTFS_SECRET_KEY"
export AWS_DEFAULT_REGION=us-east-1
export AWS_ENDPOINT_URL_S3="https://${S3_HOST}"
aws configure set default.s3.addressing_style path

aws s3api create-bucket --bucket agentz
aws s3api create-bucket --bucket agentz-assets

cat > assets-policy.json <<'JSON'
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Principal": "*",
    "Action": ["s3:GetObject"],
    "Resource": ["arn:aws:s3:::agentz-assets/organization-profiles/*"]
  }]
}
JSON
aws s3api put-bucket-policy --bucket agentz-assets --policy file://assets-policy.json

cat > assets-cors.json <<JSON
{
  "CORSRules": [{
    "AllowedOrigins": ["https://${AGENTZ_HOST}"],
    "AllowedMethods": ["GET", "HEAD", "PUT"],
    "AllowedHeaders": ["*"],
    "ExposeHeaders": ["ETag"],
    "MaxAgeSeconds": 3600
  }]
}
JSON
aws s3api put-bucket-cors --bucket agentz-assets --cors-configuration file://assets-cors.json

cat > files-cors.json <<JSON
{
  "CORSRules": [{
    "AllowedOrigins": ["https://${AGENTZ_HOST}"],
    "AllowedMethods": ["GET"],
    "MaxAgeSeconds": 3600
  }]
}
JSON
aws s3api put-bucket-cors --bucket agentz --cors-configuration file://files-cors.json

aws s3api put-bucket-lifecycle-configuration --bucket agentz --lifecycle-configuration \
  '{"Rules":[{"ID":"workflow-run-files","Filter":{"Prefix":"runs/"},"Status":"Enabled","Expiration":{"Days":30}}]}'
```

Read more: <https://github.com/rustfs/helm>

## Install a registry

AgentZ stores Sandbox environment images in a registry. This guide runs
[zot](https://zotregistry.dev) in the cluster.

Create the push and pull users. **Tip**: On Debian and Ubuntu, `htpasswd` is in `apache2-utils` ;)

```bash
htpasswd -nbB agentz-push "$ZOT_PUSH_PASSWORD" > htpasswd
htpasswd -nbB agentz-pull "$ZOT_PULL_PASSWORD" >> htpasswd

kubectl create namespace zot
kubectl create secret generic zot-htpasswd -n zot --from-file=htpasswd
```

Install zot:

```bash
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

containerd on the node can't resolve `zot.zot.svc.cluster.local`. On every node, map it to the
Service IP and restart K3s (`k3s-agent` on agent nodes):

```bash
sudo tee /etc/rancher/k3s/registries.yaml <<'YAML'
mirrors:
  zot.zot.svc.cluster.local:5000:
    endpoint:
    - http://10.43.0.50:5000
YAML
sudo systemctl restart k3s
```

Read more: <https://zotregistry.dev/latest/install-guides/install-guide-k8s/>

## Install Kueue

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

Read more: <https://kueue.sigs.k8s.io/docs/installation/>

## Install Argo Workflows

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
        - --gateway-url=http://gateway.agentz-system.svc.cluster.local:8090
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

Read more: <https://argo-workflows.readthedocs.io/en/latest/installation/>

## Create necessary AgentZ secrets

Create the Secret for the database, auth and S3:

```bash
kubectl create namespace agentz-system
DB_URL=$(kubectl get secret agentz-app -n cnpg-system -o jsonpath='{.data.uri}' | base64 -d)

kubectl create -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: agentz
  namespace: agentz-system
type: Opaque
stringData:
  DATABASE_URL: "${DB_URL}?uselibpqcompat=true&sslmode=require"
  AGENTZ_POSTGRES_DSN: "${DB_URL}?sslmode=require"
  BETTER_AUTH_SECRET: "$(openssl rand -hex 32)"
  AGENTZ_SKILLS_S3_ACCESS_KEY_ID: "${RUSTFS_ACCESS_KEY}"
  AGENTZ_SKILLS_S3_SECRET_ACCESS_KEY: "${RUSTFS_SECRET_KEY}"
  ORGANIZATION_ASSETS_S3_ACCESS_KEY_ID: "${RUSTFS_ACCESS_KEY}"
  ORGANIZATION_ASSETS_S3_SECRET_ACCESS_KEY: "${RUSTFS_SECRET_KEY}"
EOF
```

Create the registry's push and pull Secrets:

```bash
kubectl create secret docker-registry environment-registry-push -n agentz-system \
  --docker-server=zot.zot.svc.cluster.local:5000 \
  --docker-username=agentz-push --docker-password="$ZOT_PUSH_PASSWORD"
kubectl create secret docker-registry environment-registry-pull -n agentz-system \
  --docker-server=zot.zot.svc.cluster.local:5000 \
  --docker-username=agentz-pull --docker-password="$ZOT_PULL_PASSWORD"
```

The values below enable email and password sign-in for `ADMIN_EMAIL` only. For GitHub or Google, see
[social login](./social-login.md).

## Install AgentZ

```bash
cat > agentz-values.yaml <<YAML
manager:
  image:
    tag: ${AGENTZ_VERSION}
  resources:
    limits:
      memory: 512Mi
  config:
    agentImage: public.ecr.aws/k9v9d5v2/agentz/agent:${AGENTZ_VERSION}
    skillsS3Endpoint: http://rustfs-svc.rustfs.svc.cluster.local:9000
  environments:
    registry:
      repository: zot.zot.svc.cluster.local:5000/agentz/environments
      insecure: true
      authSecretName: environment-registry-push
      pullSecretName: environment-registry-pull
    builder:
      image:
        tag: ${AGENTZ_VERSION}
gateway:
  image:
    tag: ${AGENTZ_VERSION}
  config:
    externalJWTIssuer: https://${AGENTZ_HOST}
    allowedWebOrigins:
    - https://${AGENTZ_HOST}
    skillsS3Endpoint: http://rustfs-svc.rustfs.svc.cluster.local:9000
    skillsS3PublicEndpoint: https://${S3_HOST}
observer:
  image:
    tag: ${AGENTZ_VERSION}
  config:
    kubearmorRelayAddr: kubearmor.kubearmor.svc.cluster.local:32767
web:
  image:
    tag: ${AGENTZ_VERSION}
  env:
    betterAuthURL: https://${AGENTZ_HOST}
    gatewayBaseURL: https://${AGENTZ_HOST}
    enableEmailPasswordAuth: true
    emailPasswordAuthAllowedUser: ${ADMIN_EMAIL}
    organizationAssetsS3Endpoint: https://${S3_HOST}
    organizationAssetsS3Region: us-east-1
    organizationAssetsS3Bucket: agentz-assets
    organizationAssetsPublicBaseURL: https://${S3_HOST}/agentz-assets
    organizationAssetsS3ForcePathStyle: true
ingress:
  enabled: true
  className: traefik
  annotations:
    cert-manager.io/cluster-issuer: letsencrypt
  hosts:
  - host: ${AGENTZ_HOST}
  tls:
  - hosts: ["${AGENTZ_HOST}"]
    secretName: tls
YAML

helm upgrade --install agentz deploy/helm \
  --namespace agentz-system -f agentz-values.yaml \
  --wait --timeout 10m

kubectl wait clustersecretstore/agentz-inference --for=condition=Ready --timeout=120s
kubectl wait certificate/tls -n agentz-system --for=condition=Ready --timeout=300s
kubectl get deployments,pods,ingress -n agentz-system
```

Open `https://${AGENTZ_HOST}/signup` and register with `ADMIN_EMAIL`.

## Enable agent Compute history (optional)

```bash
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm upgrade --install kube-prometheus-stack prometheus-community/kube-prometheus-stack \
  --version 96.8.1 --namespace agentz-system \
  -f docs/self-hosting-guide/kube-prometheus-stack-values.yaml --wait --timeout 10m
```

In `agentz-values.yaml`, set `gateway.config.prometheusURL` to
`http://kube-prometheus-stack-prometheus:9090` and rerun the [AgentZ Helm command](#install-agentz).

## Let organizations connect their own clusters (optional)

This experimental feature runs General workspaces on a customer's Kubernetes cluster. Customer
clusters connect out to AgentZ and authenticate with
[SPIRE](https://spiffe.io/docs/latest/spire-about/).

1. Add DNS records that point to the host:

| Type  | Name                          | Value                |
| ----- | ----------------------------- | -------------------- |
| CNAME | `spire.agentz.example.com`    | `agentz.example.com` |
| CNAME | `clusters.agentz.example.com` | `agentz.example.com` |

2. Create a database for SPIRE in the existing PostgreSQL cluster:

```bash
SPIRE_DB_PASSWORD=$(openssl rand -hex 32)
kubectl create namespace spire
for namespace in spire cnpg-system; do
  kubectl create secret generic spire-db -n "$namespace" --type=kubernetes.io/basic-auth \
    --from-literal=username=spire --from-literal=password="$SPIRE_DB_PASSWORD"
done

kubectl patch cluster agentz -n cnpg-system --type merge -p \
  '{"spec":{"managed":{"roles":[{"name":"spire","login":true,"passwordSecret":{"name":"spire-db"}}]}}}'
kubectl apply -f - <<'YAML'
apiVersion: postgresql.cnpg.io/v1
kind: Database
metadata:
  name: spire
  namespace: cnpg-system
spec:
  name: spire
  owner: spire
  cluster:
    name: agentz
YAML
```

3. Install SPIRE. You cannot change the trust domain after a customer cluster joins.

```bash
cat > spire-values.yaml <<YAML
global:
  spire:
    clusterName: agentz
    trustDomain: ${AGENTZ_HOST}
spire-server:
  # Must not be older than the SPIRE Agent in customer clusters.
  image:
    tag: 1.17.0
  caTTL: 504h
  # A customer cluster that is offline for longer needs a new invitation.
  agentTTL: 72h
  defaultX509SvidTTL: 1h
  nodeAttestor:
    joinToken:
      enabled: true
  dataStore:
    sql:
      databaseType: postgres
      host: agentz-rw.cnpg-system.svc.cluster.local
      options:
      - sslmode: require
      externalSecret:
        enabled: true
        name: spire-db
        key: password
spire-agent:
  image:
    tag: 1.17.0
spiffe-oidc-discovery-provider:
  enabled: false
YAML

helm upgrade --install spire-crds spire-crds --namespace spire --version 0.6.1 \
  --repo https://spiffe.github.io/helm-charts-hardened/
helm upgrade --install spire spire --namespace spire --version 0.31.2 \
  --repo https://spiffe.github.io/helm-charts-hardened/ \
  -f spire-values.yaml --wait --timeout 10m
```

4. In `agentz-values.yaml`, add the following under `gateway` and rerun the
   [AgentZ Helm command](#install-agentz):

```yaml
clusters:
  enabled: true
  publicAddr: clusters.agentz.example.com:443
  service:
    type: ClusterIP
  spire:
    publicAddr: spire.agentz.example.com:443
```

5. Route both hosts through Traefik. Both ends verify each other's certificates, so nothing in
   between may terminate TLS.

```bash
kubectl apply -f - <<YAML
apiVersion: traefik.io/v1alpha1
kind: IngressRouteTCP
metadata:
  name: clusters
  namespace: agentz-system
spec:
  entryPoints: [websecure]
  routes:
  - match: HostSNI(\`clusters.${AGENTZ_HOST}\`)
    services:
    - name: gateway-clusters
      port: 443
  tls:
    passthrough: true
---
apiVersion: traefik.io/v1alpha1
kind: IngressRouteTCP
metadata:
  name: spire
  namespace: spire
spec:
  entryPoints: [websecure]
  routes:
  - match: HostSNI(\`spire.${AGENTZ_HOST}\`)
    services:
    - name: spire-server
      port: 443
  tls:
    passthrough: true
YAML
```

6. Turn the feature on for an organization:

```bash
kubectl get tenants -o custom-columns=NAME:.metadata.name,ORGANIZATION:.spec.organizationID
kubectl patch tenant TENANT_NAME --type merge -p '{"spec":{"experimental":{"byoc":true}}}'
```

A superadmin can then register a cluster in **Organization → Clusters**, and its administrator
[connects it](worker.md). Turning the feature off stops new registrations. Clusters that have
already joined stay available.
