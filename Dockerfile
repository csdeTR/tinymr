FROM golang:1.27.4-alpine AS build
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/tinymr ./cmd/tinymr

FROM alpine:3.23
RUN apk add --no-cache ffmpeg ca-certificates tzdata \
    && addgroup -S tinymr \
    && adduser -S -G tinymr tinymr
COPY --from=build /out/tinymr /usr/local/bin/tinymr
ENV TINYMR_CONFIG=/data/config.json \
    TINYMR_DATA_DIR=/data \
    TINYMR_LISTEN=0.0.0.0:6044
RUN mkdir -p /data && chown tinymr:tinymr /data
USER tinymr
VOLUME ["/data"]
EXPOSE 6044
ENTRYPOINT ["/usr/local/bin/tinymr"]
