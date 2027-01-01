FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24 AS builder
WORKDIR /src/Go
COPY shared/go.mod /src/shared/
COPY Go/go.mod Go/go.sum ./
RUN go mod download
COPY shared /src/shared
COPY Go /src/Go
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go run -trimpath -mod=readonly ./web/internal/pack /tmp/gggateway-web
ARG TARGETARCH
ARG GG_RELEASE_REPOSITORY=GoldenglowMeow/GGGateway
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -mod=readonly -trimpath -overlay /tmp/gggateway-web/overlay.json \
    -ldflags="-s -w -X github.com/GoldenglowMeow/GGGateway/Go/internal/gateway.ReleaseRepository=$GG_RELEASE_REPOSITORY" \
    -o /out/ ./cmd/gggateway ./cmd/renderer

FROM alpine:3.24 AS base
RUN addgroup -S -g 10001 gateway && adduser -S -G gateway -u 10001 gateway \
    && mkdir -p /ipc && chown gateway:gateway /ipc && chmod 700 /ipc

FROM base AS renderer
RUN apk add --no-cache chromium-headless-shell font-noto
COPY --from=builder /out/renderer /usr/local/bin/renderer
USER gateway
ENTRYPOINT ["/usr/local/bin/renderer"]

FROM base AS gateway
RUN apk add --no-cache ca-certificates tzdata \
    && mkdir -p /data && chown gateway:gateway /data && chmod 700 /data
COPY --from=builder /out/gggateway /usr/local/bin/gggateway
USER gateway
ENV GG_DATA_DIR=/data GG_CONTAINER=1 GG_RENDERER_SOCKET=/ipc/renderer.sock
EXPOSE 18080 18081
ENTRYPOINT ["/usr/local/bin/gggateway"]
CMD ["serve"]
