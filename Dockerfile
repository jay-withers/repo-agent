# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183

# Build with --platform linux/amd64: a native arm64 image crash-loops with an exec format error.
# Exactly mise.toml's go, patch included; Renovate moves both in one PR.
FROM golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28 AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY cmd ./cmd
COPY internal ./internal
# CGO off: a static binary, so the runtime image needs no libc.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOTOOLCHAIN=local \
    go build -trimpath -ldflags="-s -w" -o /out/repoagent ./cmd/repoagent


# Not dev-containers' python-app: a deliberate exception (docs/design.md).
FROM gcr.io/distroless/static-debian13@sha256:4c2cd1dee442c9a99924a378c7c126fac8fef14771579ef567c3f2bdd7a5122a

# Without it cd-publish fails with `denied: permission_denied: write_package`.
LABEL org.opencontainers.image.source="https://github.com/jay-withers/repo-agent"

COPY --from=builder /out/repoagent /usr/local/bin/repoagent

# Numeric: runAsNonRoot has to resolve the user without reading /etc/passwd.
USER 10001

# A job, not a server: a healthcheck with no listener would only report unhealthy.
HEALTHCHECK NONE

# Terraform sets `args` only, so renaming the binary is one change here.
ENTRYPOINT ["repoagent"]
CMD ["scan"]
