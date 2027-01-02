# Self-hosting guide: Install the control plane

## Prerequisites

You need:

- A machine with at least 4 GiB of memory, 2 vCPUs, and 50 GiB of disk.
- Supported architecture: x86_64 and ARM64.
- Root access to the machine.
- Public TCP ports 80 and 443 open.
- These DNS records for your domain:

| Type  | Name                    | Value                |
| ----- | ----------------------- | -------------------- |
| A     | `agentz.example.com`    | Host's public IPv4   |
| CNAME | `s3.agentz.example.com` | `agentz.example.com` |

![](deployment-arch.png)

## Install the prerequisites

Install the [prerequisites](prerequisites.md) with the control plane `ARTIFACT_GATEWAY_URL`. Then
set these variables in the same shell.

```bash
AGENTZ_HOST=agentz.example.com
S3_HOST=s3.agentz.example.com
ACME_EMAIL=ops@example.com
ADMIN_EMAIL=you@example.com
```

## Issue public certificates

```bash
kubectl apply -f - <<YAML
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

## Install PostgreSQL with CNPG

1. Install the CNPG operator.

```
kubectl apply --server-side -f \
  https://raw.githubusercontent.com/cloudnative-pg/cloudnative-pg/release-1.30/releases/cnpg-1.30.0.yaml
kubectl rollout status deployment/cnpg-controller-manager -n cnpg-system --timeout=180s
```

2. Create a single-node PostgreSQL cluster.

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

## Grant access to OpenBao

```bash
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

bao write auth/kubernetes/role/manager \
  bound_service_account_names=manager \
  bound_service_account_namespaces=agentz-system \
  token_policies=manager token_type=batch token_period=0 \
  token_ttl=1h token_max_ttl=1h

bao write auth/kubernetes/role/gateway \
  bound_service_account_names=gateway \
  bound_service_account_namespaces=agentz-system \
  token_policies=gateway token_type=service token_period=1h
```

## Expose object storage

Browsers download files straight from object storage through presigned URLs, so the S3 API needs a
public address.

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

The prerequisites created the `agentz` bucket, which holds skills and workflow files. Now create the
`agentz-assets` bucket. Then set CORS on both buckets so the AgentZ web app can upload to
`agentz-assets` and download workflow files from `agentz`.

```bash
export AWS_ENDPOINT_URL_S3="https://${S3_HOST}"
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
```

## Create necessary AgentZ secrets

```bash
DB_URL=$(kubectl get secret agentz-app -n cnpg-system -o jsonpath='{.data.uri}' | base64 -d)

kubectl create -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: credentials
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

Then create the push and pull Secrets for the registry.

```bash
kubectl create secret docker-registry environment-registry-push -n agentz-system \
  --docker-server=zot.zot.svc.cluster.local:5000 \
  --docker-username=agentz-push --docker-password="$ZOT_PUSH_PASSWORD"
kubectl create secret docker-registry environment-registry-pull -n agentz-system \
  --docker-server=zot.zot.svc.cluster.local:5000 \
  --docker-username=agentz-pull --docker-password="$ZOT_PULL_PASSWORD"
```

The values below turn on email and password sign-in for `ADMIN_EMAIL` only. To sign in with GitHub
or Google, see [social login](./social-login.md).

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

Once everything is running, open `https://${AGENTZ_HOST}/signup` and register with `ADMIN_EMAIL`.

## Enable agent Compute history (optional)

Install Prometheus from the [optional components](prerequisites.md#install-optional-components).
Then set `gateway.config.prometheusURL` to `http://kube-prometheus-stack-prometheus:9090` in
`agentz-values.yaml` and rerun the [AgentZ Helm command](#install-agentz).

## Let organizations connect their own clusters (optional)

This experimental feature lets an organization run General workspaces on its own Kubernetes cluster.
The customer's cluster opens the connection to AgentZ and proves its identity with
[SPIRE](https://spiffe.io/docs/latest/spire-about/).

1. Add two DNS records that point to the host.

| Type  | Name                          | Value                |
| ----- | ----------------------------- | -------------------- |
| CNAME | `spire.agentz.example.com`    | `agentz.example.com` |
| CNAME | `clusters.agentz.example.com` | `agentz.example.com` |

2. Create a database for SPIRE in the PostgreSQL cluster you already have.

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

3. Install SPIRE. Pick the trust domain carefully, because you can't change it once a customer
   cluster joins.

The [SPIRE Helm values](../../deploy/helm/spire-values.yaml) create a root CA just for SPIRE in the
`spire` namespace. The root certificate lasts ten years, and cert-manager renews it with the same
key. SPIRE signs gateway and worker identities with a 21-day intermediate CA that it gets from
cert-manager. Because the root stays the same, workers keep trusting SPIRE when it rotates the
intermediate.

```bash
helm upgrade --install spire-crds spire-crds --namespace spire --version 0.6.1 \
  --repo https://spiffe.github.io/helm-charts-hardened/
helm upgrade --install spire spire --namespace spire --version 0.31.2 \
  --repo https://spiffe.github.io/helm-charts-hardened/ \
  -f deploy/helm/spire-values.yaml --set-string global.spire.trustDomain="$AGENTZ_HOST" \
  --wait --timeout 10m
kubectl wait -n spire --for=condition=Ready certificate/spire-server issuer/spire-server-ca --timeout=180s
```

Back up the `spire-server-ca-keys` Secret along with the SPIRE database, and keep both somewhere
safe. If you lose the root key, you may have to re-enroll every customer cluster.

4. Add these values under `gateway` in `agentz-values.yaml`, then rerun the
   [AgentZ Helm command](#install-agentz).

```yaml
gateway:
  clusters:
    enabled: true
    publicAddr: clusters.${AGENTZ_HOST}:443 # fill me
    service:
      type: ClusterIP
    spire:
      publicAddr: spire.${AGENTZ_HOST}:443 # fill me
```

5. Route both hosts through Traefik. Each side checks the other's certificate, so nothing in between
   can terminate TLS.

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

6. Turn the feature on for an organization.

```bash
kubectl get tenants -o custom-columns=NAME:.metadata.name,ORGANIZATION:.spec.organizationID
kubectl patch tenant TENANT_NAME --type merge -p '{"spec":{"experimental":{"byoc":true}}}'
```

A superadmin can now register a cluster in **Organization** > **Clusters**. The cluster's
administrator then [connects it](worker.md). If you turn the feature off later, nobody can register
new clusters, but clusters that already joined keep working.
