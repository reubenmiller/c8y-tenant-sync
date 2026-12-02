# syntax=docker/dockerfile:1
#
# c8y-tenant-sync container image, for CI jobs and Kubernetes Jobs.
#
#   docker buildx build --platform linux/amd64,linux/arm64 -t c8y-tenant-sync .
#
# The entrypoint is the standalone binary, which reads the session from the
# C8Y_* variables. go-c8y-cli (c8y) is installed with the extension
# registered, so hooks and commands can call c8y, and "c8y tenant-sync" works
# too. sops decrypts encrypted manifests. All versions are pinned below.

ARG GO_IMAGE=golang:1.27-alpine3.23@sha256:f70850ef6ce341e8b6427f677049145d63c0b7ce002d4d7e3d464828b1b96dcd
ARG BASE_IMAGE=alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2

# Build the binary for the target platform on the build platform (no emulation)
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/c8y-tenant-sync .

# Download go-c8y-cli and sops, checked against their published checksums
FROM --platform=$BUILDPLATFORM ${BASE_IMAGE} AS tools
ARG TARGETARCH
ARG C8Y_VERSION=2.59.1
ARG C8Y_SHA256_AMD64=63ee8ce0a3708579afebec78b41d5ac29fda413ef44c071e7510d4a6f0aadd55
ARG C8Y_SHA256_ARM64=f308e6731850f4ef304cd0697bcdae2baa173a88cca4b7420f34d34b6efebe18
ARG SOPS_VERSION=3.13.3
ARG SOPS_SHA256_AMD64=e5bec3346a873ae91d871550f3e698c1aad962aff462a080e40f25fde17fef6b
ARG SOPS_SHA256_ARM64=53b0abacd38ef1b12a66d6c100956691b9cefce018d91f81e73ddf7438b94d77
WORKDIR /tmp/tools
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) c8y_sha="$C8Y_SHA256_AMD64"; sops_sha="$SOPS_SHA256_AMD64" ;; \
      arm64) c8y_sha="$C8Y_SHA256_ARM64"; sops_sha="$SOPS_SHA256_ARM64" ;; \
      *) echo "unsupported architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    wget -q -O c8y.tar.gz "https://github.com/reubenmiller/go-c8y-cli/releases/download/v${C8Y_VERSION}/c8y_${C8Y_VERSION}_linux_${TARGETARCH}.tar.gz"; \
    echo "$c8y_sha  c8y.tar.gz" | sha256sum -c -; \
    mkdir c8y && tar -xzf c8y.tar.gz -C c8y; \
    install -D -m 0755 "$(find c8y -type f -name c8y | head -n1)" /out/c8y; \
    wget -q -O sops "https://github.com/getsops/sops/releases/download/v${SOPS_VERSION}/sops-v${SOPS_VERSION}.linux.${TARGETARCH}"; \
    echo "$sops_sha  sops" | sha256sum -c -; \
    install -D -m 0755 sops /out/sops

FROM ${BASE_IMAGE}
ARG VERSION=dev
LABEL org.opencontainers.image.title="c8y-tenant-sync" \
      org.opencontainers.image.description="Apply a declarative manifest to Cumulocity tenants" \
      org.opencontainers.image.source="https://github.com/reubenmiller/c8y-tenant-sync" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="${VERSION}"

# ca-certificates for TLS, jq to read the JSON run report in CI scripts
RUN apk add --no-cache ca-certificates jq \
    && addgroup -S -g 10001 tenant-sync \
    && adduser -S -D -H -u 10001 -G tenant-sync -h /tmp -s /bin/sh tenant-sync

COPY --from=tools /out/c8y /out/sops /usr/local/bin/
COPY --from=build /out/c8y-tenant-sync /usr/local/bin/c8y-tenant-sync

# Register the extension in a system-wide extension folder of c8y, which c8y
# only reads, so "c8y tenant-sync" works without a writable home directory
COPY extension.yaml /usr/local/share/c8y/extensions/c8y-tenant-sync/extension.yaml
RUN mkdir -p /usr/local/share/c8y/extensions/c8y-tenant-sync/bin \
    && ln -s /usr/local/bin/c8y-tenant-sync /usr/local/share/c8y/extensions/c8y-tenant-sync/bin/c8y-tenant-sync

# The process writes only to /tmp (work files, c8y state) and to the paths
# given with --report and --secrets-file. Mount /tmp as an emptyDir when the
# root filesystem is read-only.
ENV HOME=/tmp \
    C8Y_SESSION_HOME=/tmp/.cumulocity \
    C8Y_SETTINGS_CI=true

USER 10001:10001
WORKDIR /work
ENTRYPOINT ["c8y-tenant-sync"]
CMD ["--help"]
