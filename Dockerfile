ARG GOLANG_IMAGE=golang:1.27.4-alpine
ARG ALPINE_IMAGE=alpine:3.23

FROM --platform=$BUILDPLATFORM ${GOLANG_IMAGE} AS build
ARG GOPROXY=https://goproxy.cn,direct
ARG VERSION=""
ARG TARGETOS
ARG TARGETARCH
ENV GOPROXY=${GOPROXY}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN set -eux; \
    version_flag=""; \
    if [ -n "${VERSION}" ]; then version_flag="-X main.version=${VERSION}"; fi; \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
      go build -trimpath -ldflags="-s -w ${version_flag}" -o /out/tinymr ./cmd/tinymr

FROM ${ALPINE_IMAGE}
RUN apk add --no-cache ffmpeg ca-certificates tzdata \
    && addgroup -S -g 10001 tinymr \
    && adduser -S -u 10001 -G tinymr -H tinymr \
    && mkdir -p /data \
    && chown -R tinymr:tinymr /data
COPY --from=build /out/tinymr /usr/local/bin/tinymr
ENV TINYMR_CONFIG=/data/config.json \
    TINYMR_DATA_DIR=/data \
    TINYMR_LISTEN=0.0.0.0:6044 \
    TZ=UTC
WORKDIR /data
USER tinymr
VOLUME ["/data"]
EXPOSE 6044
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD ["/usr/local/bin/tinymr", "-healthcheck"]
ENTRYPOINT ["/usr/local/bin/tinymr"]
