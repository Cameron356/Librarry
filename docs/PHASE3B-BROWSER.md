# Libby headless browser driver (Playwright)

Implementation notes for the real `lending.Browser` driver in
`internal/lending/browser` (spec: `docs/PHASE3B-SPEC.md` §2.3 and §2.8).

## Dependency

`github.com/mxschmitt/playwright-go v0.6401.0` — the current release of the
`playwright-community/playwright-go` project (v1.64.1 Playwright driver). Newer
tags on that repository declare `module github.com/mxschmitt/playwright-go`, so
Go imports must use the `mxschmitt` module path; this release also replaces the
retired Playwright CDN driver zip with the npm `playwright-core` package +
Node.js binary download, so `browser-install` works.

## Files and behaviour

- `internal/lending/browser/rod.go` — `Stub` (disabled / injected fake),
  `New()` dispatch, sentinel `ErrBrowserUnavailable`.
- `internal/lending/browser/playwright.go` — `Driver` (implements
  `lending.Browser` and `lending.LibbyCredBrowser`), `Check` (`browser-check`),
  `Install` (`browser-install`), `DriverInfo` (`doctor`).
- `internal/lending/browser/helpers.go` — pure helpers: text/selector label
  matching, sign-in state detection, secret scrubbing, XHR hook script and
  `window.__dl` parse (`fulfill.href`), captcha/off-host classification, profile
  dir `0700` creation, diagnostics path computation.
- Wired in `internal/jobs/lending.go` via `browser.New(browserEnabled,
  browserBinary, browserProfile, browserHeadless, browserTimeout)`: enabled →
  Playwright driver, disabled → stub. `libby.Download` passes the credential
  through `LibbyCredBrowser` so a download fallback can sign in on the
  persistent profile if needed.

### Sign-in flow

`browser_profile_dir/libby-<credID>` (or `<home>/browser/libby-<credID>`,
created 0700) → `https://libbyapp.com/library/{key}` → if signed out
(`Sign In With My Card` / `ADD CARD`):
`input[placeholder="card number"]` + `input[placeholder="PIN"]` → **Next** →
**Sign In** → **Skip Kindle**. Signed-in state is detected by `Library Card:`.
Any hCaptcha / reCAPTCHA / Cloudflare marker or redirect off `libbyapp.com`
aborts with `*LoginFailedError` (unwraps to `lending.ErrLoginFailed`, with
`ErrCaptcha` / `ErrOffHostRedirect` causes) and `user_action_required=true` in
the credential test result. Messages are scrubbed of card/PIN values, and a
screenshot is written on failure to
`<profile base>/diagnostics/libby-<label>-<YYYYMMDD-HHMMSS>.png` (0600).

### ACSM flow

Context init script wraps `XMLHttpRequest.open/send`, stashing
`{u, m, status, resp}` into `window.__dl`. After sign-in (or reusing the
persisted profile):

1. shelf → loan tile for `titleID`
2. **Read With…** → **Other Options…** → **EPUB**
3. poll `window.__dl` for a `/fulfill` entry with a 2xx status and
   `{"fulfill":{"href":"…"}}`
4. close the browser, then `GET` the signed single-use href with plain HTTP and
   return the `.acsm` bytes (HTML error pages are rejected).

## Settings (`lending.browser_*`)

| key | default | meaning |
|---|---|---|
| `lending.browser_enabled` | `true` | enable the Playwright fallback (false → stub / clean error) |
| `lending.browser_binary` | `""` | explicit chromium `executablePath`; empty uses Playwright's bundled chromium |
| `lending.browser_profile_dir` | `""` | profile base dir (default `<home>/browser`); profile is `<base>/libby-<credID>` 0700 |
| `lending.browser_headless` | `true` | headless launch |
| `lending.browser_timeout_seconds` | `90` | per-operation navigation/flow timeout |

When the driver or chromium is missing, `New()` still returns the driver but
`AcquireLibby`/`DownloadLibbyACSM` fail fast with `ErrBrowserUnavailable` wrapped
into a clean login failure (no panic, no crash).

## CLI

```bash
librarry browser-install [--browsers chromium] [--driver-dir DIR] [--only-shell] [--with-deps]
librarry browser-check   [--binary PATH] [--driver-dir DIR] [--timeout 30] [--json]
librarry doctor          # adds a "browser" PASS/WARN check for driver/browser presence
```

`browser-check` launches headless chromium, opens a `data:` URL and prints
`OK chromium <version>` (exit 0), or `FAIL browser: …` (exit 1).

## Docker image

The runtime base switched from `alpine:3.22` to `debian:bookworm-slim` because
Playwright's Chromium needs glibc.

Stages (`Dockerfile`):

1. `build` (`golang:1.27-alpine`): static binary, `CGO_ENABLED=0`.
2. `browser` (`debian:bookworm-slim` + `ca-certificates`): copies the binary and
   runs `librarry browser-install --browsers chromium` with
   `PLAYWRIGHT_DRIVER_PATH=/ms-playwright/driver` and
   `PLAYWRIGHT_BROWSERS_PATH=/ms-playwright/browsers`, then `chmod -R a+rX`.
3. `runtime` (`debian:bookworm-slim`): installs `ca-certificates`, `tzdata`,
   `openssh-client`, `wget` and the Chromium runtime libraries (`libnss3`,
   `libnspr4`, `libatk*`, `libatspi2.0-0`, `libcups2`, `libdrm2`, `libdbus-1-3`,
   `libxkbcommon0`, `libxcomposite1`, `libxdamage1`, `libxfixes3`, `libxrandr2`,
   `libgbm1`, `libasound2`, `libpango-1.0-0`, `libcairo2`, `libglib2.0-0`,
   `libx11-6`, `libxcb1`, `libxext6`, `libexpat1`, `libfontconfig1`,
   `fonts-liberation`), copies the binary and `/ms-playwright`, keeps uid/gid
   `10001:10001`, `/config` `/books` `/downloads` volumes, the `wget`
   healthcheck and `CMD ["serve"]`.

Env in the runtime image: `PLAYWRIGHT_DRIVER_PATH=/ms-playwright/driver`,
`PLAYWRIGHT_BROWSERS_PATH=/ms-playwright/browsers`, `HOME=/config` (writable for
`<home>/browser/libby-<credID>` profiles and `diagnostics/`).

Image size: **~1.02 GB** uncompressed (`docker image ls`: `1.02GB`), up from
~90 MB for the alpine runtime. `/ms-playwright` accounts for the bulk (chromium
191 MB download / ~350 MB on disk, Playwright driver + Node ~120 MB, ffmpeg).
To trim, build the browser stage with `--only-shell` (headless-only) or set
`lending.browser_enabled=false`, or mount a host Chromium and set
`lending.browser_binary` (still needs the Playwright driver).

Build and smoke test:

```bash
docker build -t librarry:latest .
docker run --rm --entrypoint /usr/local/bin/librarry librarry:latest browser-check
# OK chromium 156.0.8078.4
```

Build time on mini: ~1–2 minutes (Go build + ~200 MB downloads). The browser
stage needs outbound HTTPS to `registry.npmjs.org`, `nodejs.org` and
`cdn.playwright.dev`.

## Tests

- `internal/lending/browser/helpers_test.go` — pure unit tests (label matching,
  sign-in detection, scrubbing, `window.__dl` JSON parse, captcha/off-host
  classification, profile dir permissions, diagnostics path, dispatch).
- `internal/lending/browser/playwright_integration_test.go` — launches real
  chromium and exercises `browser-check`, the XHR hook capture, diagnostics
  screenshot and plain-HTTP href fetch against local `httptest` servers. They
  skip automatically when the Playwright driver/browser is not installed
  (`ErrBrowserUnavailable`), or with `LIBRARRY_SKIP_BROWSER_TESTS=1`. No test
  contacts libbyapp.com.
