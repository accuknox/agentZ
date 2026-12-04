# Build the agentz binary
FROM --platform=$BUILDPLATFORM golang:1.27.4@sha256:5e8afd493a7124a8586e134d9b532731161d4b9becf9dee5a5956b107426f93d AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace
# Copy the Go Modules manifests
COPY go.mod go.mod
COPY go.sum go.sum
# Cache deps before copying the source. Source changes then don't invalidate the downloaded layer,
# and we don't need to re-download as much.
RUN go mod download

# Copy the Go source (relies on .dockerignore to filter)
COPY . .

# Build
# GOARCH has no default value, so the binary is built for the platform of the host that runs the command.
# For example, make docker-build on an Apple Silicon Mac sets the docker BUILDPLATFORM arg to linux/arm64.
# On an Intel Mac it is linux/amd64. Leaving GOARCH empty keeps the container and its binary on the same
# platform.
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o agentz ./cmd/agentz

# The gateway uses native Git for authenticated repository operations.
FROM debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2
RUN apt-get update \
    && apt-get install -y --no-install-recommends git ca-certificates \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /
COPY --from=builder /workspace/agentz .
COPY --from=builder /workspace/internal/gateway/db/migrations /internal/gateway/db/migrations
COPY --from=builder /workspace/internal/observer/db/migrations /internal/observer/db/migrations
COPY --from=builder /workspace/internal/gateway/workflow/db/migrations /internal/gateway/workflow/db/migrations
COPY --from=builder /workspace/internal/gateway/dashboard/db/migrations /internal/gateway/dashboard/db/migrations
USER 65532:65532
ENTRYPOINT ["/agentz"]
