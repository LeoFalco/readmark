# syntax=docker/dockerfile:1

# Build stage: Go version matches the go directive in go.mod.
FROM golang:1.27-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOOS=linux GOFLAGS=-trimpath
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -ldflags="-s -w" -o /out/hub ./cmd/hub

# Runtime stage: alpine rather than distroless because the container healthcheck needs an HTTP
# client and the app has no healthcheck subcommand. busybox wget is already in the base image, so
# nothing extra is installed beyond CA certificates (whatsmeow and OAuth talk TLS) and tzdata.
FROM alpine:3.25
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 65532 hub \
    && adduser -S -D -H -u 65532 -G hub hub
COPY --from=build /out/hub /usr/local/bin/hub
USER 65532:65532
# The commit the image was built from, which Sentry shows as the release.
ARG HUB_RELEASE=
ENV HUB_ADDR=:8080 HUB_RELEASE=$HUB_RELEASE
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/livez || exit 1
ENTRYPOINT ["/usr/local/bin/hub"]
