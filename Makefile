SHELL := bash
.SHELLFLAGS := -euo pipefail -c

IMAGE ?= public.ecr.aws/k9v9d5v2/agentz:latest
AGENT_IMAGE ?= public.ecr.aws/k9v9d5v2/agentz/agent:latest
BROWSER_IMAGE ?= public.ecr.aws/k9v9d5v2/agentz/browser:latest
BUILDER_IMAGE ?= public.ecr.aws/k9v9d5v2/agentz/builder:latest
# Environment images are pushed by the manager and by build pods, so both must reach it.
ENVIRONMENT_REPOSITORY ?=
ENVIRONMENT_REGISTRY_INSECURE ?= true
ENVIRONMENT_REGISTRY_AUTH_SECRET ?=
ENVIRONMENT_REGISTRY_PULL_SECRET ?=
BROWSER_SECCOMP_FILES := $(wildcard deploy/helm/charts/manager/files/browser-seccomp-*.json)
BROWSER_BUNDLED_SECCOMP_PROFILE = agentz/browser-$(shell cat $(BROWSER_SECCOMP_FILES) | sha256sum | cut -d' ' -f1).json
# Matches install-browser-seccomp. Override for an externally managed node profile.
BROWSER_SECCOMP_PROFILE ?= $(BROWSER_BUNDLED_SECCOMP_PROFILE)
BETTER_AUTH_URL ?= http://localhost:3000
GATEWAY_JWT_AUDIENCE ?= agentz-gateway
CODING_GITHUB_CLIENT_ID ?=
CODING_GITHUB_CLIENT_SECRET ?=
CODING_GITHUB_ENCRYPTION_KEY ?=
POSTGRES_DSN ?= postgresql://postgres:postgres@localhost:5432/postgres
OBSERVER_APP_GRPC_ADDR ?= :4318
K8S_NAMESPACE ?= default
OPENBAO_TOKEN_PATH ?= /tmp/sa-token
OPENBAO_AUTH_SERVICE_ACCOUNT ?= default
EXTAUTH_OPENBAO_K8S_AUTH_ROLE ?= extauth
IGNORE_NOT_FOUND ?= false
SKILLS_S3_ENDPOINT ?= http://localhost:9000
SKILLS_S3_REGION ?= us-east-1
SKILLS_S3_BUCKET ?= agentz
SKILLS_S3_ACCESS_KEY_ID ?= admin
SKILLS_S3_SECRET_ACCESS_KEY ?= admin

# The kind network's gateway, where cluster workloads reach processes run on the host.
DEV_HOST_IP ?= 172.18.0.1
DEV_WEBHOOK_CERT_DIR ?= /tmp/agentz-dev-webhook

# Host development uses the same gateway for management and delegated requests.
DELEGATION_NAMESPACE ?= agentz-delegations
DELEGATION_GATEWAY_URL ?= http://localhost:8080
INFERENCE_TARGET_OVERRIDE ?= localhost:8081
DELEGATION_GATEWAY_IMAGE_TAG ?=
GATEWAY_FLAGS ?=

KUBECTL ?= kubectl
KUSTOMIZE ?= kustomize
HELM ?= helm
# Use the same locked generator packages as the Nix development shell.
NIX ?= nix
CONTROLLER_GEN := $(NIX) run .\#controller-gen --
OAPI_CODEGEN := $(NIX) run .\#oapi-codegen --
SQLC := $(NIX) run .\#sqlc --
YAMLFMT := $(NIX) run .\#yamlfmt --

# Codex 0.171.0 protocol schemas, including experimental gateway OAuth.
CODEX_SOURCE_URL := https://raw.githubusercontent.com/openai/codex/ccf9be8cc458bd6b8336fe84d68d8893f2691a5e/codex-rs
CODEX_SCHEMA_URL := $(CODEX_SOURCE_URL)/app-server-protocol/schema/json

GO_PKGS := ./cmd/... ./hack/... ./internal/... ./pkg/...

.PHONY: all
all: generate lint build

.PHONY: generate
generate:
	python3 hack/browser/seccomp.py
	cd web && bun run gen:db-schema
	$(SQLC) generate
	go run ./hack/inference/generate_providers.go
	go run ./hack/openapi/generate_opencode_gateway.go
	$(YAMLFMT) openapi/gateway.yaml
	$(MAKE) generate-codex
	$(OAPI_CODEGEN) -config oapi-codegen.gateway.yaml openapi/gateway.yaml
	$(OAPI_CODEGEN) -config oapi-codegen.gateway-server.yaml openapi/gateway.yaml
	$(OAPI_CODEGEN) -config oapi-codegen.gateway-client.yaml openapi/gateway.yaml
	$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt" paths="./pkg/apis/..."
	$(CONTROLLER_GEN) rbac:roleName=manager-role crd:allowDangerousTypes=false webhook \
		paths="./pkg/apis/...;./internal/controller/...;./internal/webhook/..." \
		output:rbac:artifacts:config=deploy/kustomize/rbac \
		output:webhook:artifacts:config=deploy/kustomize/webhook \
		output:crd:artifacts:config=deploy/kustomize/crd/bases
	$(YAMLFMT) deploy/kustomize
	cp deploy/kustomize/crd/bases/*.yaml deploy/helm/charts/manager/crds/
	cd web && bun run gen:openapi-client
	cd opencode/config && bun run gen:openapi-client

MARKDOWN_PRETTIER := bun opencode/config/node_modules/prettier/bin/prettier.cjs \
	--config opencode/config/prettier.config.mjs

.PHONY: generate-codex
generate-codex:
	curl --fail --silent --show-error --location \
		$(CODEX_SOURCE_URL)/models-manager/prompt.md \
		-o internal/launcher/codex_prompt.gen.md
	$(MARKDOWN_PRETTIER) --write internal/launcher/codex_prompt.gen.md
	go run github.com/atombender/go-jsonschema@981317255fca \
		--only-models --struct-name-from-title --tags json \
		-p launcher -o internal/launcher/codex_protocol.gen.go \
		$(CODEX_SCHEMA_URL)/v1/InitializeParams.json \
		$(CODEX_SCHEMA_URL)/v2/GatewayOAuthReadResponse.json \
		$(CODEX_SCHEMA_URL)/v2/GatewayOAuthChangedNotification.json

.PHONY: fmt
fmt:
	go fmt $(GO_PKGS)
	goimports -w cmd hack internal pkg
	$(YAMLFMT) .
	cd web && bun run format
	cd opencode/config && bun run format
	cd opencode/config && bunx prettier --config prettier.config.mjs ../browser/*.ts --write
	$(MAKE) fmt-markdown

.PHONY: fmt-markdown lint-markdown
fmt-markdown lint-markdown:
	git ls-files -z --cached --others --exclude-standard -- \
		':(icase)*.md' ':(icase)*.markdown' ':(icase)*.mdx' ':!:CLAUDE.md' | \
		xargs -0 $(MARKDOWN_PRETTIER) $(if $(filter fmt-markdown,$@),--write,--check)

.PHONY: test
test:
	go test -race -shuffle=on $(GO_PKGS) -coverprofile cover.out
	cd web && bun run test
	cd opencode/config && bun run test
	cd opencode/browser && bun run test

.PHONY: lint
lint:
	go vet $(GO_PKGS)
	golangci-lint run $(GO_PKGS)
	yamllint .
	cd web && bun run lint && bun run typecheck
	cd opencode/config && bun run lint && bun run typecheck
	cd opencode/browser && bun run typecheck
	$(MAKE) lint-markdown

.PHONY: build
build:
	go build $(GO_PKGS)
	cd opencode/browser && bun run build

.PHONY: run-gateway
run-gateway:
	umask 077; \
		$(KUBECTL) -n $(K8S_NAMESPACE) create token default --duration=24h > "$(OPENBAO_TOKEN_PATH)"
	@AGENTZ_SKILLS_S3_ACCESS_KEY_ID=$(SKILLS_S3_ACCESS_KEY_ID) \
	AGENTZ_SKILLS_S3_SECRET_ACCESS_KEY=$(SKILLS_S3_SECRET_ACCESS_KEY) \
		go run ./cmd/agentz gateway serve \
		--gateway-service-account-name=default \
		--gateway-service-account-namespace=$(K8S_NAMESPACE) \
		--coding-github-client-id=$(CODING_GITHUB_CLIENT_ID) \
		--coding-github-client-secret=$(CODING_GITHUB_CLIENT_SECRET) \
		--coding-github-encryption-key=$(CODING_GITHUB_ENCRYPTION_KEY) \
		--log-level=info \
		--addr=0.0.0.0:8090 \
		--target-override=localhost:4096 \
		--filesystem-target-override=localhost:4097 \
		--browser-target-override=localhost:4098 \
		--delegation-namespace="$(DELEGATION_NAMESPACE)" \
		--delegation-gateway-url="$(DELEGATION_GATEWAY_URL)" \
		--inference-target-override="$(INFERENCE_TARGET_OVERRIDE)" \
		--postgres-dsn="$(POSTGRES_DSN)" \
		--external-jwt-jwks-url=$(BETTER_AUTH_URL)/api/auth/.well-known/jwks.json \
		--external-jwt-issuer=$(BETTER_AUTH_URL) \
		--external-jwt-audience=$(GATEWAY_JWT_AUDIENCE) \
		--internal-k8s-token-audience=$(GATEWAY_JWT_AUDIENCE) \
		--allowed-web-origin=$(BETTER_AUTH_URL) \
		--agent-trace-endpoint=$(DEV_HOST_IP):4317 \
		--openbao-addr=http://localhost:8200 \
		--openbao-secret-mount-path=kv \
		--openbao-k8s-auth-role=gateway \
		--openbao-k8s-auth-token-path=$(OPENBAO_TOKEN_PATH) \
		--skills-s3-endpoint=$(SKILLS_S3_ENDPOINT) \
		--skills-s3-region=$(SKILLS_S3_REGION) \
		--skills-s3-bucket=$(SKILLS_S3_BUCKET) \
		--guardrail-stub-url=http://$(DEV_HOST_IP):8090/internal/guardrails/completion \
		$(GATEWAY_FLAGS)

.PHONY: run-manager
run-manager: install-dev-webhooks
	umask 077; \
		$(KUBECTL) -n $(K8S_NAMESPACE) create token default --duration=24h > "$(OPENBAO_TOKEN_PATH)"; \
		$(KUBECTL) -n $(K8S_NAMESPACE) create token default --audience=$(GATEWAY_JWT_AUDIENCE) --duration=24h > /tmp/gateway-sa-token; \
		mkdir -p "$(DEV_WEBHOOK_CERT_DIR)"; \
		for file in tls.crt tls.key; do \
			$(KUBECTL) -n $(K8S_NAMESPACE) get secret agentz-dev-webhook \
				-o "go-template={{index .data \"$$file\" | base64decode}}" > "$(DEV_WEBHOOK_CERT_DIR)/$$file"; \
		done
	@AGENTZ_SKILLS_S3_ACCESS_KEY_ID=$(SKILLS_S3_ACCESS_KEY_ID) \
	AGENTZ_SKILLS_S3_SECRET_ACCESS_KEY=$(SKILLS_S3_SECRET_ACCESS_KEY) \
		go run ./cmd/agentz manager \
		--health-probe-bind-address=:8888 \
		--webhook-cert-path="$(DEV_WEBHOOK_CERT_DIR)" \
		--workflowrun-orphan-retention=168h \
		--delegation-namespace="$(DELEGATION_NAMESPACE)" \
		--controller-image=$(IMAGE) \
		--resources-file=deploy/kustomize/manager/resources.yaml \
		--agent-image=$(AGENT_IMAGE) \
		--browser-image="$(BROWSER_IMAGE)" \
		--browser-seccomp-profile="$(BROWSER_SECCOMP_PROFILE)" \
		--openbao-addr=http://openbao.openbao.svc.cluster.local:8200 \
		--openbao-secret-mount-path=kv \
		--manager-openbao-addr=http://localhost:8200 \
		--manager-openbao-k8s-auth-role=manager \
		--manager-openbao-k8s-auth-token-path=$(OPENBAO_TOKEN_PATH) \
		--manager-gateway-token-path=/tmp/gateway-sa-token \
		--manager-service-account-name=default \
		--manager-service-account-namespace=$(K8S_NAMESPACE) \
		--gateway-service-account-name=default \
		--gateway-service-account-namespace=$(K8S_NAMESPACE) \
		--sinjector-ca-secret-name=sinjector \
		--nix-cache-endpoint=https://cache.nixos.org \
		--environment-repository=$(ENVIRONMENT_REPOSITORY) \
		--environment-registry-insecure=$(ENVIRONMENT_REGISTRY_INSECURE) \
		--environment-registry-auth-secret="$(ENVIRONMENT_REGISTRY_AUTH_SECRET)" \
		--environment-registry-pull-secret="$(ENVIRONMENT_REGISTRY_PULL_SECRET)" \
		--environment-builder-image=$(BUILDER_IMAGE) \
		--skills-s3-endpoint=$(SKILLS_S3_ENDPOINT) \
		--skills-s3-region=$(SKILLS_S3_REGION) \
		--skills-s3-bucket=$(SKILLS_S3_BUCKET) \
		--tenant-sinjector-clusterissuer-name=selfsigned \
		--agentgateway-trace-mode=static \
		--agentgateway-trace-host=$(DEV_HOST_IP) \
		--agentgateway-trace-port=4317 \
		--delegation-trace-port=4318 \
		--gateway-url=http://$(DEV_HOST_IP):8090

# Points the cluster's admission webhooks at run-manager on the host, so agentz
# resources cannot change while it is stopped. The host firewall must accept
# DEV_HOST_IP:9443 from the kind network.
DEV_WEBHOOK_CERTIFICATE = .apiVersion = "cert-manager.io/v1" | .kind = "Certificate" | \
	.metadata.name = "agentz-dev-webhook" | .spec.secretName = "agentz-dev-webhook" | \
	.spec.ipAddresses = ["$(DEV_HOST_IP)"] | .spec.issuerRef = {"kind": "ClusterIssuer", "name": "selfsigned"}
DEV_WEBHOOK_CONFIGURATIONS = .metadata.name = "agentz-dev-" + .metadata.name | \
	.metadata.annotations["cert-manager.io/inject-ca-from"] = "$(K8S_NAMESPACE)/agentz-dev-webhook" | \
	.webhooks[].clientConfig |= {"url": "https://$(DEV_HOST_IP):9443" + .service.path}

.PHONY: install-dev-webhooks
install-dev-webhooks:
	yq -n '$(DEV_WEBHOOK_CERTIFICATE)' | $(KUBECTL) -n "$(K8S_NAMESPACE)" apply -f -
	$(KUBECTL) -n "$(K8S_NAMESPACE)" wait certificate/agentz-dev-webhook --for=condition=Ready --timeout=60s
	yq '$(DEV_WEBHOOK_CONFIGURATIONS)' deploy/kustomize/webhook/manifests.yaml | $(KUBECTL) apply -f -

.PHONY: install-delegations-gateway
install-delegations-gateway:
	xds_service_ip="$$($(KUBECTL) -n agentgateway-system get service agentgateway -o jsonpath='{.spec.clusterIP}')"; \
	$(HELM) template agentz-dev deploy/helm/charts/gateway \
		--namespace "$(K8S_NAMESPACE)" \
		--set enabled=false,serviceAccount.create=false \
		--set-string delegationOnly.namespace="$(DELEGATION_NAMESPACE)" \
		--set-string delegationOnly.imageTag="$(DELEGATION_GATEWAY_IMAGE_TAG)" \
		--set-string delegationOnly.xdsServiceIP="$$xds_service_ip" \
		--show-only templates/delegation.yaml | $(KUBECTL) apply -f -
	$(KUBECTL) -n "$(DELEGATION_NAMESPACE)" wait gateway/delegations --for=condition=Programmed --timeout=120s
	$(KUBECTL) -n "$(DELEGATION_NAMESPACE)" rollout status deployment/delegations --timeout=120s

# Run once per development cluster before enabling browser use, unless Helm installed it.
.PHONY: install-browser-seccomp
install-browser-seccomp:
	$(HELM) template agentz-dev deploy/helm/charts/manager \
		--namespace "$(K8S_NAMESPACE)" \
		--set-string fullnameOverride=agentz-dev-manager \
		--set-string browser.image.reference="$(BROWSER_IMAGE)" \
		--set enabled=false,browser.seccomp.standalone=true \
		--show-only templates/browser.yaml | $(KUBECTL) -n "$(K8S_NAMESPACE)" apply -f -
	$(KUBECTL) -n "$(K8S_NAMESPACE)" rollout status daemonset/agentz-dev-manager-browser-seccomp --timeout=120s

# Set K8S_NAMESPACE to the Kustomize manager namespace. Restart an existing
# manager Deployment after updating the ConfigMap.
.PHONY: configure-kustomize-browser
configure-kustomize-browser: install-browser-seccomp
	$(KUBECTL) -n "$(K8S_NAMESPACE)" create configmap agentz-browser \
		--from-literal=AGENTZ_BROWSER_IMAGE="$(BROWSER_IMAGE)" \
		--from-literal=AGENTZ_BROWSER_SECCOMP_PROFILE="$(BROWSER_BUNDLED_SECCOMP_PROFILE)" \
		--dry-run=client -o yaml | $(KUBECTL) -n "$(K8S_NAMESPACE)" apply -f -

.PHONY: run-observer
run-observer:
	go run ./cmd/agentz observer serve --postgres-dsn "$(POSTGRES_DSN)" \
		--otlp-app-grpc-addr="$(OBSERVER_APP_GRPC_ADDR)"

.PHONY: run-extauth
run-extauth:
	umask 077; \
		$(KUBECTL) -n $(K8S_NAMESPACE) create token $(OPENBAO_AUTH_SERVICE_ACCOUNT) --duration=24h > "$(OPENBAO_TOKEN_PATH)"
	go run ./cmd/agentz extauth serve \
		--addr 0.0.0.0:18081 \
		--namespace=$(K8S_NAMESPACE) \
		--openbao-addr=http://localhost:8200 \
		--openbao-secret-mount-path=kv \
		--openbao-k8s-auth-role=$(EXTAUTH_OPENBAO_K8S_AUTH_ROLE) \
		--openbao-k8s-auth-token-path=$(OPENBAO_TOKEN_PATH)

.PHONY: build-installer
build-installer: generate
	mkdir -p dist
	tmp="$$(mktemp -d)"; \
	trap 'rm -rf "$$tmp"' EXIT; \
	cp -R deploy "$$tmp/deploy"; \
	cd "$$tmp/deploy/kustomize/manager"; \
	$(KUSTOMIZE) edit set image controller=$(IMAGE); \
	$(KUSTOMIZE) build "$$tmp/deploy/kustomize/default" > "$(CURDIR)/dist/install.yaml"

.PHONY: install
install: generate
	$(KUSTOMIZE) build deploy/kustomize/crd | $(KUBECTL) apply -f -

.PHONY: uninstall
uninstall:
	$(KUSTOMIZE) build deploy/kustomize/crd | $(KUBECTL) delete --ignore-not-found=$(IGNORE_NOT_FOUND) -f -

.PHONY: deploy
deploy: generate
	tmp="$$(mktemp -d)"; \
	trap 'rm -rf "$$tmp"' EXIT; \
	cp -R deploy "$$tmp/deploy"; \
	cd "$$tmp/deploy/kustomize/manager"; \
	$(KUSTOMIZE) edit set image controller=$(IMAGE); \
	$(KUSTOMIZE) build "$$tmp/deploy/kustomize/default" | $(KUBECTL) apply -f -

.PHONY: undeploy
undeploy:
	$(KUSTOMIZE) build deploy/kustomize/default | $(KUBECTL) delete --ignore-not-found=$(IGNORE_NOT_FOUND) -f -
