# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS builder

ARG TARGETARCH
ARG VERSION=dev

RUN --mount=type=cache,target=/var/cache/apk,sharing=locked \
  apk add git ca-certificates

ENV CGO_ENABLED=0
ENV GOOS=linux

WORKDIR /app

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
  go mod download

COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
  --mount=type=cache,target=/root/.cache/go-build \
  GOARCH=${TARGETARCH} go build -a -ldflags "-X renpho2mqtt/pkg/version.Version=${VERSION}" -o renpho2mqtt ./cmd/renpho2mqtt

# Production stage: distroless static (the binary is CGO-free) running as a
# non-root user. The BLE stack talks to BlueZ over D-Bus, so the host system
# bus socket must be mounted at run time.
FROM gcr.io/distroless/static-debian13:nonroot

ENV HEALTHCHECK_FILE=/tmp/healthcheck

COPY --from=builder --chmod=755 /app/renpho2mqtt /usr/bin/renpho2mqtt

STOPSIGNAL SIGTERM

HEALTHCHECK --interval=60s --timeout=10s --start-period=30s --retries=3 \
  CMD ["/usr/bin/renpho2mqtt", "-healthcheck"]

ENTRYPOINT ["/usr/bin/renpho2mqtt"]
