# syntax=docker/dockerfile:1
#
# Librarry — multi-stage build.
#   Stage 1 (build)   compiles a static Go binary (CGO off, pure-Go SQLite) with
#                     the committed web/dist UI embedded via web/embed.go.
#   Stage 2 (browser) installs the Playwright driver + bundled chromium into
#                     /ms-playwright using the same binary (`librarry
#                     browser-install`). Needs glibc, so it runs on
#                     debian:bookworm-slim (not alpine).
#   Stage 3 (runtime) debian:bookworm-slim with ca-certificates, tzdata,
#                     openssh-client, wget (healthcheck) and the chromium
#                     runtime libraries; non-root uid 10001; volumes /config
#                     /books /downloads; healthcheck; `serve` CMD.
#
# Size note: the Playwright driver/node (~120 MB) + bundled chromium (~350 MB
# uncompressed) add roughly 450 MB compared with the old alpine runtime (~90 MB).
# Rebuild the browser stage with `--only-shell` if you only need headless mode
# and want a smaller image, or set lending.browser_enabled=false.
#
# Build:  docker build -t librarry:latest .
# Run:    docker run --rm -p 8787:8787 -v librarry-config:/config \
#           -v "$PWD/books:/books" -e LIBRARRY_API_KEY=... librarry:latest
# Smoke:  docker run --rm --entrypoint /usr/local/bin/librarry librarry:latest browser-check
# Compose: see docker-compose.yml

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src

# Dependencies first for layer caching. The UI build (web/dist) is committed.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-$(go env GOARCH)} \
    go build -trimpath -ldflags "-s -w" \
    -o /out/librarry ./cmd/librarry

# Playwright driver (node + playwright-core) + chromium browser, baked into a
# fixed path readable by uid 10001. PLAYWRIGHT_DRIVER_PATH/PLAYWRIGHT_BROWSERS_PATH
# are consumed by playwright-go at runtime.
FROM debian:bookworm-slim AS browser
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/librarry /usr/local/bin/librarry
ENV PLAYWRIGHT_DRIVER_PATH=/ms-playwright/driver \
    PLAYWRIGHT_BROWSERS_PATH=/ms-playwright/browsers
RUN librarry browser-install --browsers chromium \
 && chmod -R a+rX /ms-playwright

FROM debian:bookworm-slim AS runtime
# Chromium runtime libraries (Playwright's `install-deps` set for Debian) plus
# the base tools. wget is used by HEALTHCHECK; openssh-client by the ssh backend.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates tzdata openssh-client wget \
      libnss3 libnspr4 libatk1.0-0 libatk-bridge2.0-0 libatspi2.0-0 libcups2 \
      libdrm2 libdbus-1-3 libxkbcommon0 libxcomposite1 libxdamage1 libxfixes3 \
      libxrandr2 libgbm1 libasound2 libpango-1.0-0 libcairo2 libglib2.0-0 \
      libx11-6 libxcb1 libxext6 libexpat1 libfontconfig1 fonts-liberation \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd -g 10001 librarry \
 && useradd -u 10001 -g 10001 -d /config -M -s /usr/sbin/nologin librarry \
 && mkdir -p /config /books /downloads \
 && chown -R 10001:10001 /config /books /downloads

COPY --from=build /out/librarry /usr/local/bin/librarry
COPY --from=browser /ms-playwright /ms-playwright

# Defaults make the image work with no config file at all; override with
# env vars or mount a config at /config/librarry.toml and set
# BOOK_ACQUIRE_CONFIG=/config/librarry.toml.
ENV BOOK_ACQUIRE_HOME=/config \
    BOOK_ACQUIRE_API_LISTEN=0.0.0.0:8787 \
    BOOK_ACQUIRE_BACKEND=local \
    BOOK_ACQUIRE_LIBRARY_DIR=/books \
    PLAYWRIGHT_DRIVER_PATH=/ms-playwright/driver \
    PLAYWRIGHT_BROWSERS_PATH=/ms-playwright/browsers \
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
