# syntax=docker/dockerfile:1
#
# Librarry — multi-stage build.
#   Stage 1 compiles a static Go binary (CGO off, pure-Go SQLite) with the
#   committed web/dist UI embedded via web/embed.go. No Node needed.
#   Stage 2 is a small Alpine runtime: ca-certificates + tzdata + busybox wget,
#   non-root user 10001, volumes /config /books /downloads, healthcheck.
#
# Build:  docker build -t librarry:latest .
# Run:    docker run --rm -p 8787:8787 -v librarry-config:/config \
#           -v "$PWD/books:/books" -e LIBRARRY_API_KEY=... librarry:latest
# Compose: see docker-compose.yml

FROM golang:1.27-alpine AS build
WORKDIR /src

# Dependencies first for layer caching. The UI build (web/dist) is committed.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" \
    -o /out/librarry ./cmd/librarry

FROM alpine:3.22 AS runtime
RUN apk add --no-cache ca-certificates tzdata openssh-client \
 && addgroup -g 10001 -S librarry \
 && adduser -u 10001 -S -G librarry -h /config -s /sbin/nologin librarry \
 && mkdir -p /config /books /downloads \
 && chown -R 10001:10001 /config /books /downloads

COPY --from=build /out/librarry /usr/local/bin/librarry

# Defaults make the image work with no config file at all; override with
# env vars or mount a config at /config/librarry.toml and set
# BOOK_ACQUIRE_CONFIG=/config/librarry.toml.
ENV BOOK_ACQUIRE_HOME=/config \
    BOOK_ACQUIRE_API_LISTEN=0.0.0.0:8787 \
    BOOK_ACQUIRE_BACKEND=local \
    BOOK_ACQUIRE_LIBRARY_DIR=/books \
    HOME=/config \
    TZ=UTC

USER 10001:10001
WORKDIR /config
VOLUME ["/config", "/books", "/downloads"]
EXPOSE 8787

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -q -O - http://127.0.0.1:8787/api/v1/system/health >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/usr/local/bin/librarry"]
CMD ["serve"]
