# Librarry — Phase 3b Implementation Spec (library accounts, borrowing, credentials)

Status: 2026-12-31 · source of truth: `book-acquire-maturing-plan.md` §3.1 and §4 row `3b`
Audience: coding agent implementing phase 3b in Go on top of phases 1–4 (head `d279b75`).
Conventions from `docs/PHASE1-2-SPEC.md` §0 apply unchanged (timestamps, booleans, JSON columns,
normalisers, secret masking `••••1234`, error envelope, collection shapes `{page,page_size,total,items}`).
Not stated here = decided; do not re-open. Do not edit `internal/` files another agent is touching;
this document is the contract. Python `book-acquire` is not involved (the manual Libby/IA proof lives
in the homelab book-library skill reference `internet-archive-lending-lcp.md`).

## 0. Scope and ground truth

Phase 3b makes every "way to get a book" a first-class, credential-backed source: a **Lending**
plugin interface, three real providers (Libby/OverDrive, Internet Archive, Z-Library; Hoopla is
manual), a loan/hold lifecycle with jobs, per-source quota counters, and a priority chain that the
wanted/SearchMissing engine consults **before** indexers/libgen. One acceptance run must end with:
add a Libby card + an IA account via API → borrow a Libby book → `.acsm` → fTower books-dedrm stack
→ epub in Kavita → loan returned → quota counted.

Reused as-is: `credentials` (0001; kinds `libby_card, hoopla_card, ia_account, zlib_account,
zlib_phone, libgen, hardcover_token, kavita_api, owned`; `internal/crypto.Box` AES-256-GCM; CRUD +
`POST /credential/{id}/test`; `GET /api/v1/sources` in `internal/api/downloadclient.go`), `loans` +
`quota_usage` tables (0001, unused until now), jobs manager/scheduler, `history`, `ingest`
(scp → watcher → series-map → sweep → Kavita), `grab`/queue, `search` engine, and the existing
`zlibphone` indexer/source packages.

**Verified live 2026-12-31** (probes from mini; use these exact hosts/shapes, do not re-derive):

| Fact | Evidence |
|---|---|
| `GET https://thunder.api.overdrive.com/v2/libraries/dod` → 200; `{id:"dod", preferredKey:"dod", fulfillmentId:"dod", websiteId:340536, name:"Department of Defense", isConsortium:true}` | curl |
| `…/v2/libraries/pplc` and `…/v2/libraries/pinellas` → 200; `{id:"pplc", preferredKey:"pplc", fulfillmentId:"pinellas", websiteId:235, name:"Pinellas Public Library Cooperative"}`; `clearwater` → **404** | curl |
| `GET …/v2/libraries/{key}/media?query=harry+potter&mediaType=ebook&limit=1` → `totalItems`, `items[]` with `id,title,subtitle,creators[{name,role}],series,seriesNumber,formats[{id,name}],isAvailable,availableCopies,ownedCopies,holdsCount,estimatedWaitDays,isHoldable,isOwned,reserveId,type{id,name},publishDate` | curl |
| `POST https://sentry.libbyapp.com/chip?client=dewey` (Accept: application/json) → `{"chip":"<uuid>","identity":"<JWT ~610 chars>"}`; send `Authorization: Bearer <identity>` afterwards | curl |
| `GET https://sentry.libbyapp.com/chip/sync` (Bearer) → `{"result":"synchronized","cards":[],"loans":[],"holds":[],"stashes":{},"summary":{}}` | curl |
| `GET https://sentry.libbyapp.com/auth/forms/{websiteId}` → `forms[]` `{type:"Local"|"External", ilsName, displayName, local:{username:{enabled},password:{enabled}}, alwaysRequireCaptcha}` + `captcha:{key,enabled}`. pplc(235): local form `ilsName:"pinellas"` "Pinellas Public Library Cooperative" (captcha enabled); dod(340536): type `External`, `ilsName:"dod"`, "DOD MWR Libraries" | curl |
| Legacy host `sentry-read.svc.overdrive.com` now fails TLS (certificate hostname mismatch) — **use `sentry.libbyapp.com`**; make it a setting | curl |
| libbyapp.com browser flow (manual, verified): borrow → shelf → Read With… → Other Options… → EPUB → XHR `POST /card/<cardId>/loan/<id>/fulfill/ebook-epub-adobe` → `{"fulfill":{"href":"https://fulfill.contentreserve.com/<Name>_<isbn>_<id>.acsm?RetailerID=…&Expires=…&Token=…&Signature=…"}}`; href is signed/expiring/single-use → fetch immediately with plain HTTP | book-library skill §9 |
| IA: login via `POST https://archive.org/services/xauthn/?op=login` (email/password) → cookies `logged-in-user`+`logged-in-sig`; borrow `POST /services/loans/loan/?action=borrow_book&identifier=<id>`; license `GET /services/loans/loan/?action=borrow_book&identifier=<id>&format=lcp_epub&opds=1&redirect=1` → LCPL JSON (~2.7 KB); book `GET https://archive.org/download/<id>/<id>_lcp.epub`; decrypt `unlock_epub.py <lcp.epub> -p <account email lowercased> -l <license.lcpl> -o <out.epub>` | book-library skill `internet-archive-lending-lcp.md` |
| fTower ACSM stack: any `*.acsm` dropped in `/mnt/nvme1/media/books-drm-inbox/` root is fulfilled by the watcher (`/opt/docker/books-dedrm/acsm/fulfill.py`, anonymous activation) → calibre+DeDRM → `books-ingest` → sweep → Kavita | book-library skill §4 |
| Hoopla: consumer download is streaming/Widevine-only, no patron file API; community downloaders DMCA'd; partner API is library-facing | research 2026-12-31 |

## 1. Credential kinds, field schemas, validation, masking

### 1.1 Kinds and schemas

`credentials.settings` = non-secret JSON; `credentials.secret_enc` = AES-GCM JSON object of the
declared secret fields (`secret_fields` sorted). `GET /api/v1/sources` `fields[]` is the single
schema source of truth; the API validates writes against it and the UI wizard renders from it.
Field names below are final. `username` for `libby_card`/`hoopla_card` is **secret** (card number /
account login — the plan's "never chat the card" rule).

| kind | settings (non-secret) | secret fields | required |
|---|---|---|---|
| `libby_card` | `library_key` (text, e.g. `pplc`, `pinellas`, `dod`, `queens`), `website_id` (number, auto-filled), `ils` (text, auto-filled e.g. `pinellas`), `card_name` (text), `loan_days` (7/14/21, default 21), `max_loans` (number, default `loans.quota.libby`=10), `hold_ready_days` (default 3) | `username` (card number or library username), `pin` | library_key, username, pin |
| `hoopla_card` | `library_key` (text, optional), `patron_id` (text, optional) | `username` (Hoopla email), `password` | username, password |
| `ia_account` | `username` (archive.org email — non-secret, as in phase 2), `loan_days` (14) | `password` | username, password |
| `zlib_account` | `email` (text), `daily_limit` (default `zlib.daily_limit`=10) | `password` | email, password |
| `zlib_phone` | `serial` (unchanged) | — | — |
| `libgen` | `base_url` (unchanged) | — | — |
| `hardcover_token` | — | `token` | token |
| `kavita_api` | `url` (unchanged) | `api_key` | api_key |
| `owned` | — | — | — |

`torznab`, `sabnzbd`, `qbittorrent` remain separate `indexers`/`download_clients` rows — **not**
credentials. **Multiple cards per user** = multiple `libby_card` rows (one per library card, each
with its own `library_key`, session and priority), e.g. `pplc` (Pinellas/Clearwater — Clearwater's
card is a PPLC card, the key is `pplc` or `pinellas`, never `clearwater`) and `dod` (DoD MWR
Libraries, `libbyapp.com/library/dod`). `credentials.priority` (lower first) orders them in the chain.

### 1.2 How each kind maps to adapters and jobs

| kind | adapter | jobs / paths |
|---|---|---|
| `libby_card` | `internal/lending/libby` | `LoanSync`, `ReturnDueLoans`, `HoldSync`, `SearchMissing` chain, `HoldReady` auto-borrow, `POST /credential/{id}/test` |
| `ia_account` | `internal/lending/ia` | same as above (lifetime loan, `loan_days`=14) |
| `zlib_account` | `internal/lending/zlib` | `SearchMissing` chain + `quota_usage`; no holds/renew; `zlib_phone` indexer remains the preferred path |
| `hoopla_card` | none (registered, unsupported) | test returns `unsupported` |
| `zlib_phone`, `libgen` | existing `indexers` adapters | unchanged (3b test for `zlib_phone` delegates to the adapter's `Gate`) |
| `hardcover_token`, `kavita_api`, `owned` | unchanged | metadata / verify / import only |

### 1.3 Validation on write

`internal/lending/schema.go`: `KindSchema(kind)` returns ordered fields `{name, scope:"settings"|"secret",
type:"text"|"password"|"number"|"bool", required, help, mask_from?, default}`. `ValidateCredential(kind,
settings, secrets) []FieldError` runs at `POST /credential` and `PATCH/PUT /credential/{id}`:
- unknown key in `settings` or `secret` → field error (422 `validation_failed`, `details.fields[]`);
- missing required field → 422 (`secret` missing after merge; PATCH keeps stored secrets when `secret`
  is omitted/empty and clears on `null` as today);
- `library_key` trimmed + lowercased; `loan_days` ∈ {7,14,21}; `website_id`/`max_loans`/`daily_limit`
  positive ints; `ia_account.username` contains `@`;
- `libby_card` accepts legacy `settings.username` as an alias for secret `username` at write time
  (moved into the encrypted blob, removed from settings) so the phase-2 example payload keeps working;
- canonical secret field order is sorted by name; a new/updated secret resets `status` to `unknown`
  (forces re-test) — never auto-retries a failed login.

### 1.4 Masking and encryption

Unchanged crypto: `crypto.Box.EncryptJSON(secrets)` → `secret_enc`, `secret_fields` sorted list,
and the mask is `••••` + last 4 of the kind's **mask field**: `libby_card`/`hoopla_card` → secret
`username` (card/login), `ia_account` → settings `username` (email), `zlib_account` → settings `email`,
`hardcover_token`/`kavita_api` → first secret key. `secret_mask` never reveals a PIN/password.
Secrets never appear in logs, errors, job `log`/`result`, history `data`, `loans.data`, or responses.
Bearer tokens cached after a Libby link (the chip `identity` JWT) live in `lending_sessions.identity_enc`
(encrypted with the same Box, one row per credential, `ON DELETE CASCADE`), never in `settings`.

### 1.5 `POST /credential/{id}/test` per kind

Response stays `{ok,status,message,quota:{limit,used,day}|null,elapsed_ms}` plus optional
`details{}` (non-secret facts only). Always HTTP 200; stores `status/status_message/last_test_at/last_test_ok`.

- **`libby_card`**: (1) `GET {thunder}/v2/libraries/{library_key}` → 200 gives `websiteId/name/fulfillmentId`;
  404 → apply `libby.library_aliases` (default `{"pinellas":"pplc","clearwater":"pplc"}`), then
  `status:"error"`, `message:"unknown library key"`. Persist `settings.website_id` if empty.
  (2) `POST {sentry}/chip?client=dewey`. (3) Reuse `lending_sessions` if `chip/sync` still lists its
  `card_id`; else `GET {sentry}/auth/forms/{websiteId}`, pick the form (`settings.ils` → `ilsName ==
  library_key` → `ilsName == fulfillmentId` → the only `Local` form), `POST {sentry}/auth/link/{websiteId}`
  `{"ils": form.ilsName, "username": <username>, "password": <pin>}` with `Bearer <identity>`;
  200 → save `lending_sessions` (card matching `websiteId`). 401/403 → `login_failed` ("library
  rejected the card or PIN"); `type:"External"` or a captcha/challenge → browser fallback (§2.8), and
  if that cannot complete `login_failed` + `details:{user_action_required:true}`.
  (4) `GET {sentry}/chip/sync` → counts. Success: `{ok:true,status:"ok",message:"linked <library name>
  — card ••••1234",details:{library:{key,name,website_id},ils,cards,loans,holds,renewable}}`,
  `quota = {limit: settings.max_loans, used: quota_usage today, day: YYYY-MM-DD}`.
- **`ia_account`**: `POST {ia}/services/xauthn/?op=login` (form `email`,`password`) → 200 JSON
  `success`+`values.cookies`; `bad_login` → `login_failed` ("wrong email or password"); network →
  `error`. Never borrows during a test. `details:{screenname}`; quota `{limit: loans.quota.ia, used: today, day}`
  (limit 0 = no local cap).
- **`zlib_account`**: web login against the first working domain in `zlib.domains`; ok →
  `message:"logged in"`, quota `{limit: daily_limit, used, day}`; bad credentials → `login_failed`.
- **`hoopla_card`**: `{ok:false,status:"unsupported",message:"Hoopla is streaming-only; there is no downloadable file — nothing to test"}`.
- **`zlib_phone`**: delegate to `indexers.Build(row).(indexers.Gater).Gate(ctx)` → `ok`/`error` with
  the adb/gate reason. **`libgen`/`hardcover_token`/`kavita_api`/`owned`**: unchanged from phase 2.
- A failed login in a job (not just test) calls `SetCredentialTest(..., "login_failed", msg, false)`,
  logs once, adds a health warning (`GET /system/health` `checks[lending]`) and fires the notification
  hook; the credential is skipped by the chain until a re-test/PATCH succeeds. No silent retries.

## 2. Lending plugin interface and providers

### 2.1 Package layout and Go interface

New packages: `internal/lending` (types, `Provider`, schema, registry, chain, quota),
`internal/lending/libby`, `internal/lending/ia`, `internal/lending/zlib`,
`internal/lending/hoopla` (capability stub), `internal/lending/acsm` (fulfilment contract),
`internal/lending/browser` (rod wrapper; only used by libby). New dep: `github.com/go-rod/rod`
(pure Go, real mouse-event clicks via CDP — JS `.click()` is unreliable on libbyapp's SPA).

```go
package lending

type Capabilities struct{ Search, Borrow, Download, Return, Renew, Holds, Quota bool }
type Query struct { Title, Author, Series, ISBN string; Limit int }
type Holding struct { // one search result
    Source, CredentialID int64 // CredentialID set by the chain
    LibraryKey, TitleID, Title, Author, Series, SeriesIndex, Year, ISBN string
    Format  string   // preferred: "ebook-epub-adobe" | "lcp_epub" | "epub"
    Formats []string // every offered format ("ebook-epub-open", "ebook-epub-adobe", ...)
    Available, Holdable, Owned bool
    WaitDays, Holds int
    Raw string // provider JSON subset, non-secret
}
type BorrowRequest struct { TitleID, Format string; Days int }
type Loan struct {
    ExternalID, TitleID, CardID, LibraryKey, Format, Title, Author string
    BorrowedAt time.Time; ExpiresAt *time.Time; Raw string
}
type Artifact struct {
    Kind string // "acsm" | "epub" | "lcp_epub"
    File string // local temp path
    License []byte // LCPL JSON for ia
    Filename, DecryptHint string // hint e.g. "ia_email", never a secret value
}
type Hold struct { HoldID, TitleID, Title, Author, CardID, Format, State string; Position, WaitDays int; ReadyAt *time.Time }
type AccountState struct { Cards []Card; Loans []Loan; Holds []Hold }
type QuotaInfo struct { Limit, Used int; Day string }

type Provider interface {
    Kind() string
    Capabilities() Capabilities
    Test(ctx context.Context, c *Cred) TestResult            // §1.5
    Search(ctx context.Context, q Query) ([]Holding, error)  // catalog; may work without a session
    Borrow(ctx context.Context, r BorrowRequest) (*Loan, error)
    Download(ctx context.Context, l *Loan, opts DownloadOptions) (*Artifact, error)
    Return(ctx context.Context, l *Loan) error
    Renew(ctx context.Context, l *Loan, days int) (*Loan, error)
    Sync(ctx context.Context) (*AccountState, error)         // loans+holds+cards (LoanSync/HoldSync)
    Holds(ctx context.Context) ([]Hold, error)
    PlaceHold(ctx context.Context, titleID, format string) (*Hold, error)
    CancelHold(ctx context.Context, hold *Hold) error
    Quota(ctx context.Context) (*QuotaInfo, error)
}
var ErrUnsupported = errors.New("lending: unsupported by this source")
```

`Cred` carries the decrypted row: `ID, Kind, Label string/int, Settings map[string]any,
Secrets map[string]any, Priority int, Session *Session`. The HTTP layer never hands `Secrets` to the
API; only `lending.Build` does. `Env` (passed to every provider) holds `HTTP *http.Client` (30 s,
cookie jar per credential, UA `Librarry/1.0 (librarry)`), `DB *store.DB`, `Cfg *config.Settings`,
`Box *crypto.Box`, `Browser Browser` (nil disables browser fallback; interface for tests),
`ACSM ACSMFulfiller`, `LCP LCPUnlocker`, `Now func() time.Time`, `WorkDir string`, per-credential mutex.

### 2.2 Session cache and `Sync`

`lending_sessions` holds the Libby chip identity + linked `card_id` (`identity_enc`, `chip`,
`card_id`, `website_id`, `ils`, `extra`). `libby.Sync` = `GET {sentry}/chip/sync` → map `cards[]`,
`loans[]` (`id`, `cardId`, `type.id`, `formats[]`, `expires`), `holds[]`. IA/Z-lib `Sync` return only
their state (IA: no server-side list endpoint used → empty; Z-lib: no-op). A `Provider` whose
session is missing calls the link flow (§1.5) first; failure surfaces `login_failed`.

### 2.3 Libby / OverDrive (`internal/lending/libby`)

**Route decision.** Use the same HTTP API the libbyapp.com web app uses — Thunder (public catalog)
plus the `sentry.libbyapp.com` "chip" identity API — as the primary path, with an **embedded
headless browser (rod) fallback** for card sign-in when the API link is refused/challenged and for
ACSM fulfilment if the API fulfil endpoint is chip-bound. Justification: OverDrive's documented
circulation API (`oauth.overdrive.com` client key/secret) is partner-only and unavailable to us;
the chip API is what `odmpy`, `libbydl` and the web app itself speak and is verifiable today
(hosts/shapes above); the ACSM gate is a per-device chip check that can answer
`403 {"result":"missing_chip"}` (observed upstream) — the browser fallback reproduces the exact
manual flow that is proven to produce a `.acsm`, so it is the safety net rather than a guess.

Settings/consts: `libby.thunder_base=https://thunder.api.overdrive.com`, `libby.sentry_base=https://sentry.libbyapp.com`,
`libby.library_aliases={"pinellas":"pplc","clearwater":"pplc"}`.

- **Search / holdings**: `GET {thunder}/v2/libraries/{key}/media?query=<title author>&mediaType=ebook&limit=20`
  (public, CORS-open; paginate `page=` up to 2 pages for `limit` > 20). Map item → `Holding`:
  `TitleID=id`, `Title/Subtitle`, `Author=creators[role=Author][0].name`, `Series`, `SeriesIndex=seriesNumber`,
  `Available=isAvailable`, `Holdable=isHoldable`, `Owned=isOwned`, `WaitDays=estimatedWaitDays`,
  `Holds=holdsCount`, `Formats` from `formats[].id`. Preferred format: `ebook-epub-open` if offered
  (DRM-free, downloadable via the chip) else `ebook-epub-adobe` (needs the `.acsm` path). Skip
  titles offering only `ebook-kindle`/`ebook-overdrive`/`ebook-kobo` (no file).
- **Card link**: §1.5 steps. Pick `Local` forms with `local.username.enabled && local.password.enabled`;
  `External` (DoD) tries the same `auth/link` call first, then browser.
- **Borrow**: `POST {sentry}/card/{cardId}/loan/{titleId}` JSON
  `{"period":<loan_days>,"units":"days","lucky_day":null,"title_format":"ebook-epub-adobe"}`
  (`title_format` = chosen format). Response loan `id, cardId, type.id, formats[], expires, isLockedIn`
  → `Loan{ExternalID:id, CardID, TitleID, Format, ExpiresAt: parse(expires)}`. Refusals
  (`not_available`, `loan_limit`, `already_borrowed`) → `BorrowError{Code, Message}` → chain falls
  through; quota-refusal also sets `status:"quota_exhausted"`.
- **Renew**: `PUT` same URL/body. **Return**: `DELETE {sentry}/card/{cardId}/loan/{titleId}` (204/200).
- **Holds**: `POST {sentry}/card/{cardId}/hold/{titleId}` JSON `{"days_to_suspend":0,"email_address":""}`
  → `{id, cardId, titleId, format/type.id, available?, estimatedWaitDays, expires}`. Cancel:
  `DELETE {sentry}/card/{cardId}/hold/{holdId}` (confirm on first live run; browser path: libbyapp.com
  `/shelf/holds` → Manage Hold → Cancel Hold). `Holds()` reads `chip/sync` `holds[]`; `available`/
  `ready` flag (or appearance in `loans[]`) = `ready`.
- **Download**:
  - `ebook-epub-open`: chip loan's open-book endpoints (`prepare_loan` → `meta.urls.openbook` /
    `rosters`, the `odmpy process_ebook` flow) → assemble a plain `.epub` artifact.
  - `ebook-epub-adobe` (A, API): `POST {sentry}/card/{cardId}/loan/{titleId}/fulfill/ebook-epub-adobe`
    with `Bearer <identity>` → `{"fulfill":{"href":"https://fulfill.contentreserve.com/…acsm?…"}}`;
    **immediately** `GET href` with the plain client (signed, expiring, single-use; a second fetch
    returns `500 missing_chip`) → write `.acsm` to `WorkDir/<loanID>/<safe title>.acsm`.
  - (B, browser fallback; also the only path when API card link fails): rod profile
    `lending.browser_profile_dir/libby-<credID>` (0700) → `https://libbyapp.com/library/{key}` → if
    not signed in (`Library Card:` absent / `ADD CARD` present): "Sign In With My Card" → member form
    → `input[placeholder="card number"]` + `input[placeholder="PIN"]` → Next → Sign In → Skip Kindle.
    Then shelf → loan tile → "Read With…" → "Other Options…" → click "EPUB" after injecting the XHR
    hook (wrap `XMLHttpRequest.open/send`, stash `window.__dl[]` with `u,resp,status`), poll
    `window.__dl.filter(x=>/fulfill/.test(x.u))` → `.resp` JSON → `fulfill.href` → close browser,
    fetch href with plain HTTP. All SPA clicks via rod's real mouse events; text selectors (role+text
    → CSS placeholder → visible text). Abort on captcha frame (`hcaptcha`/`g-recaptcha`/`cf-challenge`)
    or off-host redirect: `login_failed`, `details.user_action_required=true` (never solve captcha).
    On failure save `diagnostics/libby-<credID>-<ts>.png` (no DOM dump; scrub card/PIN digits).
  - Capabilities: `Search, Borrow, Download, Return, Renew, Holds, Quota` all true.

### 2.4 Internet Archive (`internal/lending/ia`)

- **Login**: `POST {ia}/services/xauthn/?op=login` (form `email`,`password`; `Accept: application/json`,
  `Referer: {ia}/account/login`) → `{success, values:{cookies:{"logged-in-user","logged-in-sig"}, screenname}}`;
  set both cookies on the credential jar. Fallback: `GET {ia}/services/csrf-token` → `value.token`, then
  `POST {ia}/services/account/login/` JSON `{username,password,t}` with `X-Csrf-Token`; `bad_login` → `login_failed`.
- **Eligibility/search**: Open Library `search.json?q=<title author>&fields=title,author_name,first_publish_year,ebook_access,ia,isbn`
  → `ebook_access == "borrowable"` → identifiers in `ia[]`; confirm each with `GET {ia}/metadata/{id}`,
  `metadata.collection` must contain `inlibrary` (only `printdisabled` → skip, not borrowable).
  Holdings: `TitleID=id`, `Format="lcp_epub"`, `Available` true when `inlibrary` (availability errors
  surface on borrow), `Formats:["lcp_epub","lcp_pdf"]`; IA epubs are auto-OCR scans (note in history `data`).
- **Borrow**: `POST {ia}/services/loans/loan/?action=borrow_book&identifier=<id>` → JSON success
  (or `This book is not available to borrow at this time` → `BorrowError{Code:"not_available"}`).
  Then **license**: `GET {ia}/services/loans/loan/?action=borrow_book&identifier=<id>&format=lcp_epub&opds=1&redirect=1`
  → ~2.7 KB LCPL JSON (`encryption.user_key.text_hint` says the passphrase is the account email).
  Keep the license bytes with the loan (`Download` re-fetches if needed). `ExpiresAt = borrowed + 14d`
  (or the license `rights.end` if present). 1-hour loans cannot download → only `lcp_epub` is offered.
- **Download**: license GET as above (`Artifact.License`), encrypted book
  `GET {ia}/download/<id>/<id>_lcp.epub` (plain HTTP, follow redirects, no auth) → local
  `lcp.epub`. Then decrypt via the LCP helper (§2.7) with passphrase
  `strings.ToLower(strings.TrimSpace(settings.username))` → clean `.epub` `Artifact{Kind:"epub"}`.
- **Return**: `POST {ia}/services/loans/loan/` form `action=return_loan&identifier=<id>` → `{"success":true}`.
- **Renew**: `ErrUnsupported` (IA loans auto-renew server-side unless a hold exists; no public renew).
- **Holds**: `ErrUnsupported` in 3b (IA waitlists exist on the site but no verified API; chain just
  falls through to Z-lib/indexers).
- **Quota**: `Quota()` reads `quota_usage` (day counter incremented on each borrow); provider limit
  is the `loans.quota.ia` setting (default 0 = no local cap; a provider "limit reached" error maps to
  `quota_exhausted`).

### 2.5 Hoopla (`internal/lending/hoopla`)

Not a file source: Hoopla consumer consumption is streaming/Widevine-only; no downloadable ebook API
exists for patrons, the partner API (`developer.hoopladigital.com`) is library-facing bearer-token
only, and community downloaders are DMCA'd. Decision: `hoopla_card` is **stored but unsupported** —
provider returns `ErrUnsupported` for Borrow/Download/Holds/Renew, `Test` returns
`{ok:false,status:"unsupported"}`, registry `implemented:false`, `capabilities:["search"]` only.
Optional (not required, mark clearly in code): unauthenticated catalog lookup through
`POST https://patron-api-gateway.hoopladigital.com/graphql` (`FilterSearch`) so interactive search
can show "Hoopla has it (streaming only)" — no credential needed, no borrow.

### 2.6 Z-Library (`internal/lending/zlib`)

`zlib_account` is a download source, not a loan: `Borrow` reserves quota and returns a pseudo-loan
(`ExpiresAt: nil`), `Download` fetches the file, `Return` is a no-op, `Renew/Holds/PlaceHold/CancelHold`
are `ErrUnsupported`. Protocol: pick the first reachable domain from `zlib.domains`
(default `["z-lib.sk","z-library.sk"]`, setting; never hard-code a single host), `GET /` to obtain
session cookie/CSRF, `POST` login with `email`/`password`, `GET /s/<query>` search → match on
`store.TitleNorm` + author surname (reuse the zlibphone picker rules), `GET /dl/<id>` with the
session. Increment `quota_usage` (`source:"zlib"`, limit `settings.daily_limit` or `zlib.daily_limit`=10);
`429`/quota page → `quota_exhausted` + cooldown `zlib.quota_exhausted_until` (the phone adapter's
existing `zlib_phone.quota_exhausted_until` is unchanged). The **existing phone CDP path**
(`internal/indexers/zlibphone.go`, `internal/sources/zlibphone`) is unchanged and preferred when
`zlib_phone` is enabled; chain order `zlib_account` → `zlib_phone` (via indexer fallback) or
`zlib_phone` first if `lending.zlib_phone_first=true`. `zlib_account` is gated off automatic
use unless `lending.allow_zlib_web_automatic=true` (default false) — interactive search still shows it.

### 2.7 ACSM fulfilment and LCP decrypt helpers

`internal/lending/acsm` defines the contract and two implementations selected by `loans.acsm_mode`:

- `"inbox"` (default): write the `.acsm` to `WorkDir`, then push it through the **existing ingest
  pipeline** with `ext:"acsm"` (scp into `[ssh] inbox` root via `ingest.IngestItem(item, file, ...)`
  → `ssh.watcher_cmd` → the fTower watcher's `fulfill_acsm()` runs `acsm/fulfill.py` with the
  anonymous activation → calibre+DeDRM → new `.epub`/`.pdf` in `[ingest]` → series-map → sweep →
  Kavita). The item map carries `title, author, series, num, ext:"acsm"` and a filename
  `<Title> - <Author>.acsm`. Watcher wait needs the longer timeout (`loans.ingest_wait_seconds`,
  default 240; `ingest.IngestItem` wait must be parameterised). The fTower stack itself is **not**
  modified by this phase — the watcher already accepts `.acsm`.
- `"dir"`: local-only/tests — copy the `.acsm` into `loans.acsm_local_dir` and return `pending`
  (no watcher). `"disabled"`: keep the artifact path in `loans.data`, no fulfil.
- `"helper"`: `POST {loans.acsm_helper_url}/fulfill` multipart `acsm` → `application/epub+zip` body.
  Client + contract only; the helper server is out of scope.

`internal/lending/lcp` runs the IA unlock with a command template (`lending.lcp_cmd`, default
`python3 /opt/docker/books-dedrm/lcp/unlock_epub.py {epub} -p "$LCP_PASSPHRASE" -l {license} -o {out}`)
via `remote.SSHShell` on the ssh backend or `exec.Command` locally, files in a per-loan temp
directory (`/tmp/librarry-lcp-<loanID>`) on the remote and fetched back with `remote.ScpTo` (or
local paths). Passphrase is passed **only** as env `LCP_PASSPHRASE` on the remote command
(`env LCP_PASSPHRASE=… python3 …`, escaped with `remote.ShellQuote`), never argv/logs/DB. Prereq
(ops, documented in settings help): deploy `unlock_epub.py`+`lcp_crypto.py` from
`Allan690/lcp-epub-unlock` plus pycryptodome into `/opt/docker/books-dedrm/lcp/` on fTower. Timeout
120 s; failure → `download_failed` history with reason, loan stays `active` with `last_error`, retry
via `POST /loans/{id}/download`. (The older `lcpdedrm.py` inside `DeDRM_plugin.zip` is a fallback
template if that tool is preferred; same contract.)

### 2.8 Browser fallback requirements (`internal/lending/browser`)

`Browser` interface: `AcquireLibby(ctx, key string, cred Cred, profileDir string) (Session, error)` and
`DownloadLibbyACSM(ctx, session, titleID string) ([]byte, error)`; real impl = rod + headless
Chromium. Settings: `lending.browser_enabled=true`, `lending.browser_binary=""` (system
`chromium`/`chromium-browser`/`google-chrome`, else rod's launcher cache under `<config>/browser/bin`),
`lending.browser_profile_dir=""` (default `<config>/browser/libby-<credID>` 0700),
`lending.browser_headless=true`, `lending.browser_timeout_seconds=90`. Tests inject a fake.
Never type/print secrets: values come from `cred.Secrets` into `fill`, inputs are `type=password` as
needed, and any error string is scrubbed of the card/PIN before being stored.

## 3. Loan lifecycle, schema and automation

### 3.1 Migration `0004_phase3b.sql` (v4)

Numbering: v3 is phase 5's `0003_phase5.sql`, landed concurrently — if that file exists, 3b ships
as the **next free version** (`0004_phase3b.sql`; if phase 5 is absent, `0003`); `db-info`
`user_version` after both = 4. Embedded, checksummed, one tx (phase-1 rules). It must:
1. **Rebuild `jobs`** to add `LoanSync`, `ReturnDueLoans`, `HoldSync` to the `name` CHECK (copy the
   exact 0002 rebuild pattern; recreate `uq_jobs_active`, `idx_jobs_status`, `idx_jobs_name`).
2. **Rebuild `history`** to extend `event_type` CHECK with `borrowed`, `borrow_failed`,
   `loan_downloaded`, `loan_imported`, `loan_returned`, `loan_expired`, `loan_renewed`, `loan_failed`,
   `hold_placed`, `hold_ready`, `hold_cancelled`, `purchase_hint` (keep columns + `idx_history_book`,
   `idx_history_type`, `idx_history_release`).
3. **`ALTER TABLE loans ADD COLUMN`**: `author`, `series`, `library_key`, `card_id`, `title_id`,
   `format_requested` (all `TEXT NOT NULL DEFAULT ''`), `auto_return INTEGER NOT NULL DEFAULT 1`,
   `renewed_count INTEGER NOT NULL DEFAULT 0`, `imported_at TEXT`, `last_error TEXT NOT NULL DEFAULT ''`,
   `attempts INTEGER NOT NULL DEFAULT 0` (no CHECK on ADD COLUMN — validate in Go);
   `CREATE UNIQUE INDEX uq_loans_active ON loans(credential_id, source, title_id) WHERE state='active' AND title_id<>''`;
   `CREATE INDEX idx_loans_book ON loans(book_id, state)`.
4. **New `holds`**: `id, credential_id REFERENCES credentials ON DELETE CASCADE, book_id REFERENCES
   books ON DELETE SET NULL, source, library_key, card_id, title_id, hold_id, title, author, format,
   state CHECK IN ('waiting','ready','borrowed','cancelled','expired'), position INTEGER, wait_days
   INTEGER, placed_at NOT NULL, ready_at, borrowed_at, cancelled_at, last_synced_at, data '{}',
   created_at, updated_at`; `idx_holds_state(state, credential_id)`; partial unique
   `uq_holds_open ON holds(credential_id, source, title_id) WHERE state IN ('waiting','ready')`.
5. **New `lending_sessions`**: `credential_id INTEGER PRIMARY KEY REFERENCES credentials(id) ON
   DELETE CASCADE, source TEXT, identity_enc BLOB, chip TEXT DEFAULT '', card_id TEXT DEFAULT '',
   website_id INTEGER, ils TEXT DEFAULT '', extra TEXT DEFAULT '{}', expires_at TEXT, created_at,
   updated_at`. `credentials.kind` CHECK unchanged (no new kinds).

### 3.2 Store API

New files `internal/store/loans.go`, `holds.go`, `quota.go`, `sessions.go` (credential helpers stay
in `indexers.go` or move to `credentials.go`, no behaviour change):
- `LoanFilter{State, Source string; CredentialID, BookID *int64; DueBefore string; Limit, Offset int}`;
  `ListLoans(ctx,f) ([]Loan,int,error)`, `GetLoan`, `CreateLoan`, `UpdateLoan`, `DeleteLoan`,
  `ActiveLoans`, `LoansDueBefore(ctx,ts)`, `ActiveLoanByTitle(ctx, credID, source, titleID)`.
- `HoldFilter`; `ListHolds`, `GetHold`, `UpsertHold(ctx,*Hold) (*Hold,error)` (match on
  credential+source+title_id among open states), `UpdateHold`, `HoldsReady`.
- `AddQuotaUsage(ctx, credID int64, source, day string, delta, limit int64) (used int64, err error)`
  (`ON CONFLICT(credential_id,source,day) DO UPDATE SET used = used + excluded.used,
  limit_value = excluded.limit_value, last_used_at = ?`), `QuotaForCredentialDay(ctx, credID, source, day)`,
  `ResetQuotaStatus(ctx)` (quota_exhausted credentials whose latest `quota_usage.day` < today → `ok`),
  `SetCredentialStatus(ctx,id,status,msg)`.
- `GetSession(ctx,credID)`, `PutSession(ctx,*Session)` (encrypt `identity` with Box), `DeleteSession`.
- `store.Loan` JSON tags: `id, credential_id, book_id, source, library_key, card_id, title_id,
  external_id, title, author, series, format, state, borrowed_at, expires_at, returned_at,
  imported_at, auto_return, renewed_count, hold_id, last_error, data`.

### 3.3 Borrow → download → ingest → return flow

`internal/jobs/lending.go` (orchestration, provider-agnostic):
1. **Borrow**: `provider.Borrow` → `CreateLoan` (`state:"active"`, `book_id` when known,
   `auto_return` from `loans.auto_return`), `AddQuotaUsage(..., +1, limit)`, history `borrowed`
   (`source`, `data:{credential_id, title_id, format, expires_at}`).
2. **Download + import**: `provider.Download` → artifact. `.acsm` → §2.7 `inbox` path (the watcher
   fulfils; **do not** run the `.acsm` through DeDRM/calibre in Go). `.epub` (open Libby / decrypted
   IA / Z-lib) → existing `ingest.IngestItem` (scp → watcher → series-map → sweep) exactly like a
   downloaded queue item; on success upsert the `files` row, set book `status='imported'`, history
   `loan_downloaded` then `loan_imported` (data: `path`, `kavita_verified`), `loans.imported_at=now`,
   `loans.book_id` filled. Failures: history `download_failed`/`import_failed` with scrubbed reason,
   `loans.last_error`, `loans.attempts++` (no automatic re-borrow of a spent loan; re-download only via API).
3. **Return**: after import (or before expiry), `provider.Return` → `state:"returned"`,
   `returned_at`, history `loan_returned`; if `provider.Return` says the loan is already gone →
   still mark returned. Provider error → keep active, `last_error`, `attempts++`; 5 failed attempts
   → `state:"failed"` + history `loan_failed` reason `"return_failed"`.
4. **Expiry**: `ReturnDueLoans` marks `state:"expired"` (history `loan_expired`) for active loans
   past `expires_at` when the provider confirms gone or the loan is older than `expires_at` + 7 d.
5. **Renew** (API only, not automatic): `provider.Renew` → update `expires_at`, `renewed_count++`,
   history `loan_renewed`. Provider refusal (`not_renewable`/hold exists) → 409 `not_renewable`.

`history.data` for lending rows never includes secrets or full remote payloads: `{loan_id,
credential_id, source, title_id, card_id, format, path, reason, expires_at}`.

### 3.4 Jobs

Add to `jobs.Manager.handlers`, `jobs.JobDefs`, `api.commandNames` and the migration `jobs` CHECK:

| job | default interval | first delay | args | behaviour / result |
|---|---|---|---|---|
| `LoanSync` | `scheduler.LoanSync.interval_seconds` 3600 | 3 m | `{credentialId?, dryRun?}` | for each enabled lending credential (libby/ia/zlib) with a session or saved creds: `provider.Sync`; upsert remote loans into `loans` (state active, discover loans made in the Libby app/manually, `external_id`,`card_id`,`expires_at`,`library_key`), mark locally-active loans missing from the remote set as `returned`/`expired`; upsert holds; `ResetQuotaStatus`; update credential status (`login_failed` sets warning+notify once). Result `{credentials, loans_synced, loans_created, loans_returned, holds_synced, holds_ready, errors}` |
| `ReturnDueLoans` | `scheduler.ReturnDueLoans.interval_seconds` 900 | 5 m | `{loanId?, dryRun?}` | active loans with `auto_return=1` and (`expires_at <= now + loans.return_grace_hours` (24) or (`imported_at IS NOT NULL` and `loans.return_after_import=true`)); call Return; mark returned/expired/failed. Result `{checked, returned, failed, expired, skipped}` |
| `HoldSync` | `scheduler.HoldSync.interval_seconds` 1800 | 4 m | `{credentialId?, dryRun?}` | for each credential with holds: `provider.Holds`/`Sync`; new holds → `holds` (`waiting`) + history `hold_placed`; waiting→ready → `state:'ready'`, `ready_at`, history `hold_ready` (this is the **HoldReady** event), notification hook; then `loans.auto_borrow_holds=true` → borrow+download+import via §3.3, else notify only (hold left ready; `hold_ready_days` later → `expired`); holds gone remotely → `cancelled`. Result `{holds_checked, ready, auto_borrowed, notified, expired, errors}` |

Scheduler `JobDefs` gains the three entries; `SearchMissing` chain hooks are in §3.6. Job concurrency:
`uq_jobs_active` already prevents two active `LoanSync`s; the chain and jobs share a per-credential
mutex (`lending.Env.credMu`) so a borrow and a sync never race on the same chip session.

### 3.5 Quota accounting

`quota_usage(credential_id, source, day)` (day = UTC `YYYY-MM-DD`) is incremented on every borrow
(`source` libby/ia/zlib) and on every Z-lib download; `limit_value` = `loans.quota.<source>` setting
(or per-credential `max_loans`/`daily_limit` override; `0`/null = no local cap). Before a borrow
the chain checks `QuotaForCredentialDay`: `used >= limit` → skip credential (and `SetCredentialStatus
quota_exhausted`); `LoanSync` resets quota_exhausted credentials on a new UTC day. `GET
/credential` already returns `quota:{limit,used,day}` from the latest row; `POST /credential/{id}/test`
returns it too. No reset job; the day key does it. Never increment on a failed borrow (increment after
`Borrow` returns a loan; Z-lib: after a successful download).

### 3.6 Priority chain in wanted/SearchMissing

New `internal/lending/chain.go`: `BuildChain(ctx, env) ([]Provider, error)` — reads `loans.chain`
(JSON kinds, default `["libby_card","ia_account","zlib_account","libgen","torznab","purchase"]`).
Lending kinds expand to enabled credentials ordered `priority ASC, id ASC` (e.g. `pplc` 10, `dod` 20);
skip disabled, `login_failed`, `quota_exhausted`, or lacking capability. `libgen`/`torznab`/`purchase`
are terminals: "fall back to the existing indexer grab" / "record a purchase hint".

`Chain.TryBorrow(ctx, book) (*Attempt, error)`:
1. For each lending provider in order: `Search(Query{Title, Author, Series, ISBN, Limit:5})`.
2. Filter hits with the existing gates (`store.TitleNorm` equality-or-recall ≥
   `search.recall_gate`, author surname match, reject bundle/box-set titles) — reuse
   `search.Score`/`watch` token helpers; never title-only across series.
3. `Available` and a downloadable format → `Borrow` → §3.3 download+import; success ends the chain.
   `Available` but no downloadable format (Kindle/OverDrive Read only) → record reason, continue.
   `Holdable` and `loans.auto_place_holds=true` → `PlaceHold`, record hold, continue.
   Borrow refusal `not_available`/`loan_limit` → continue. `login_failed` → continue (status already
   recorded). Provider error → log, continue.
4. Chain exhausted → return nil so the existing indexer grab (`scanSeriesWithEngine`) runs as today.
   If nothing anywhere grabs a wanted book (optional, `loans.purchase_hint=true`): history
   `purchase_hint` with `{book_id, title, author, isbn, tried:[...]}` and the notification hook; no
   automated purchase.

Wiring: `internal/jobs/lending_scan.go` `lendingPass(ctx, d, l, series, opts)` called at the top of
`handleSearchMissing`/`handleSearchSeries`/`handleRSSSync` (RSS: only for new volumes) when a
lending kind is in `loans.chain` and the job is grabbing. It works per wanted book (books in scope
without an imported file; for series with no books, the next expected volume from `series.last_num`):
try the chain, import on success (which writes `files`, so the existing engine's owned-set check then
skips that title), count `lending_borrowed/imported/holds/skipped`, then run the existing indexer
scan. Result adds `lending:{attempted,borrowed,imported,holds,errors}` to the job result (existing
keys unchanged). Interactive search (`POST /search/interactive`) gains `"lending":{"items":[Holding]
,"errors":[]}` from `Chain.Search` (no borrow); `GET /search` is unchanged.

## 4. API, jobs, settings

### 4.1 Endpoints

| Method & path | Role | Request | Response |
|---|---|---|---|
| `GET /credential`, `POST/PUT/PATCH/DELETE /credential[/{id}]` | admin | existing shapes; per-kind validation §1.3; response adds `kind_fields`? no — `sources` carries schema | 200/201/204; 422 `validation_failed` `details.fields[]` |
| `POST /credential/{id}/test` | admin | — | §1.5 result (always 200) |
| `GET /sources` | any | — | registry updated §4.3 |
| `GET /loans` | any | `?state=&source=&credential_id=&book_id=&due_before=&page=&page_size=` | 200 `{page,page_size,total,items:[Loan]}` |
| `GET /loans/{id}` | any | — | 200 Loan |
| `POST /loans/{id}/return` | admin | `{force?:bool}` | 200 Loan (state returned); 409 `not_active`; 502 `provider_error` + `details.retryable` |
| `POST /loans/{id}/renew` | admin | `{days?:int}` | 200 Loan; 409 `not_renewable` |
| `POST /loans/{id}/download` | admin | `{force?:bool}` | 200 `{loan, imported:bool, artifact:{kind,format}, error?}` (re-fetch/import an active loan) |
| `DELETE /loans/{id}` | admin | — | 204 (only non-active; active → 409 `loan_active`) |
| `GET /holds` | any | `?state=&credential_id=` | 200 `{items:[Hold]}` |
| `POST /holds` | admin | `{book_id?|title_id, credential_id?, format?}` | 201 Hold (places via provider; 409 `hold_exists`) |
| `DELETE /holds/{id}` | admin | — | 204 (provider cancel + state cancelled; 502 on provider error) |
| `POST /holds/{id}/borrow` | admin | — | 200 `{loan, hold}` (borrow a ready hold now, even if auto-borrow is off) |
| `GET /loans/quota` | any | — | 200 `{items:[{credential_id,source,day,used,limit,remaining}]}` |
| `GET /lending/libraries` | admin | `?q=<name or key>` | 200 `{items:[{key,name,website_id,fulfillment_id,type}]}` — Thunder lookup for the UI wizard (paginate `GET {thunder}/v2/libraries?page=N&perPage=100`, filter client-side; `?key=` also resolves aliases) |
| `POST /command` | any | add `LoanSync`, `ReturnDueLoans`, `HoldSync` to `commandNames` (admin-only? plan: user may run SearchMissing; make these admin-only in `handlePostCommand` like Backup) | existing job envelope |

Routes live in `internal/api/loans.go` (`s.mountAPI` additions beside credentials).

### 4.2 JSON shapes

```json
// Loan
{"id":7,"source":"libby","credential_id":2,"credential_label":"DoD MWR — Cameron","book_id":55,
 "library_key":"dod","card_id":"87367291","title_id":"10042808","external_id":"10042808",
 "title":"The Book","author":"A. Author","series":"Levon Cade","format":"epub",
 "format_requested":"ebook-epub-adobe","state":"active","borrowed_at":"2026-12-31T20:00:00.000Z",
 "expires_at":"2027-01-21T20:00:00.000Z","returned_at":null,"imported_at":"2026-12-31T20:03:11.000Z",
 "auto_return":true,"renewed_count":0,"hold_id":"","last_error":"","data":{}}

// Hold
{"id":3,"source":"libby","credential_id":2,"book_id":55,"library_key":"pplc","title_id":"123",
 "hold_id":"123","title":"The Book","author":"A. Author","format":"ebook-epub-adobe",
 "state":"waiting","position":4,"wait_days":56,"placed_at":"…","ready_at":null,"borrowed_at":null}
```

`GET /loans` is a collection (`page/page_size/total/items`) consistent with phase 2 §2.5; `GET
/holds` is `{items}` like `/credential`.

### 4.3 Sources registry update (`GET /api/v1/sources`)

- `implemented`: true for `libby_card`, `ia_account`, `zlib_account`, `zlib_phone` (existing adapter;
  gate decides), and unchanged true for `libgen`/`hardcover_token`/`kavita_api`/`owned`; false for
  `hoopla_card` (reason `"streaming-only; no downloadable file"`).
- `fields[]`: §1.1 schemas (`secret:true` on `libby_card.username`, `hoopla_card.username/password`,
  `ia_account.password`, `zlib_account.password`), `default`, `help`.
- `capabilities`: libby `["search","borrow","download","return","renew","holds"]`, ia
  `["search","borrow","download","return"]`, zlib `["search","download"]`, hoopla `["search"]`.
- `usable` = implemented && an enabled credential with status not in (`login_failed`,
  `quota_exhausted`, `disabled`); `credential_id` = first such by priority; `reason` = `""` or the
  status message. Add `credentials:[{id,label,status,priority,quota}]` (all enabled rows of the kind,
  ordered) for multiple cards + per-card quota. `reason` for unimplemented stays as today.

### 4.4 Settings and config additions

No new TOML section required (`[ssh] inbox`, `watcher_cmd`, `sweep_cmd` already exist). Add seeded
settings (`store/seed.go`) and the `api/system.go` `knownSettings` whitelist:

| key | default | used by |
|---|---|---|
| `scheduler.LoanSync.interval_seconds` / `scheduler.ReturnDueLoans.interval_seconds` / `scheduler.HoldSync.interval_seconds` | `3600` / `900` / `1800` | scheduler |
| `loans.enabled` | `true` | lending pass / jobs |
| `loans.chain` | `["libby_card","ia_account","zlib_account","libgen","torznab","purchase"]` | chain §3.6 |
| `loans.auto_return` | `true` | new loans' `auto_return` |
| `loans.return_after_import` | `true` | `ReturnDueLoans` |
| `loans.return_grace_hours` | `24` | `ReturnDueLoans` |
| `loans.auto_place_holds` | `false` | chain §3.6 |
| `loans.auto_borrow_holds` | `false` | `HoldSync` HoldReady → notify vs auto-borrow |
| `loans.purchase_hint` | `true` | history `purchase_hint` |
| `loans.quota.libby` / `loans.quota.ia` / `loans.quota.zlib` | `10` / `0` / `10` | quota §3.5 |
| `loans.acsm_mode` | `"inbox"` | §2.7 (`inbox` \| `dir` \| `helper` \| `disabled`) |
| `loans.acsm_local_dir` / `loans.acsm_helper_url` | `""` | §2.7 |
| `loans.ingest_wait_seconds` | `240` | acsm/epub watcher wait |
| `lending.lcp_cmd` | see §2.7 template | IA decrypt |
| `lending.http_timeout_seconds` | `30` | HTTP client |
| `lending.browser_enabled` / `lending.browser_binary` / `lending.browser_profile_dir` / `lending.browser_headless` / `lending.browser_timeout_seconds` | `true` / `""` / `""` / `true` / `90` | rod fallback |
| `libby.thunder_base` / `libby.sentry_base` / `libby.library_aliases` | §2.3 hosts / `{"pinellas":"pplc","clearwater":"pplc"}` | libby |
| `zlib.domains` / `zlib.daily_limit` / `lending.allow_zlib_web_automatic` | `["z-lib.sk","z-library.sk"]` / `10` / `false` | zlib |

`search.allowed_formats` untouched; lending hits are `.epub` by definition. Config `[ssh]` unchanged;
`loans.acsm_mode="inbox"` uses `cfg.Inbox` + `cfg.WatcherCmd` + `cfg.Ingest` via `internal/ingest`.

## 5. Tests and acceptance

### 5.1 Unit / httptest (no network)

`internal/lending/schema_test.go`: per-kind field validation table (missing pin → `pin` field error;
unknown secret key → error; `library_key` normalisation; `clearwater` alias; `loan_days` 7/14/21 only;
legacy `settings.username` → secret migration; secret mask = last4 of card, never pin).
`internal/lending/libby/libby_test.go` (httptest fixtures from the verified payloads: `libraries/pplc`,
`media` item, `chip`, `chip/sync`, `auth/forms/235`, `auth/link/235` success + 401, borrow/renew/return/
hold, `fulfill` href then `.acsm` fetch): link happy path stores session; 401 → `login_failed`; form
selection picks `ilsName:"pinellas"` among two Local forms; External form → browser path called (fake
browser); fulfil 403 `missing_chip` → fake browser fallback returns a href once; re-fetch href never
happens twice; `Download` returns `.acsm` bytes named `<Title> - <Author>.acsm`; `Sync` maps loans/holds.
`internal/lending/ia/ia_test.go`: xauthn login ok/bad_login; csrf fallback; metadata `inlibrary` vs
`printdisabled`; borrow → license JSON → `_lcp.epub` fetch; fake LCP unlocker invoked with passphrase
from email lowercased and license bytes; return; quota increment. `internal/lending/hoopla` test
returns `unsupported`. `internal/lending/zlib` test: login, search, /dl download, 429 → quota_exhausted.
`internal/lending/chain_test.go` with a `Fake` provider: order follows credentials priority; disabled
/ login_failed / quota-exhausted skipped; available→borrow stops chain; holdable+auto_place_holds
places hold and continues; libgen terminal not a provider; empty chain falls through.

### 5.2 Store, jobs, API tests

- `store`: migrate a v2 DB → v4 preserves jobs/history; new tables/columns; Loan CRUD +
  `uq_loans_active` duplicate → conflict; UpsertHold transitions; `AddQuotaUsage` twice same day = 2,
  next day = 1; `ResetQuotaStatus`; session round trip; secret never in `ListLoans`.
- `jobs`: `LoanSync` with fake provider creates remote loans, marks vanished ones returned, sets
  login_failed once; `ReturnDueLoans` returns imported loans (`return_after_import`), skips
  `auto_return=0`, expires stale; `HoldSync` emits history `hold_ready` + notify once, then
  auto-borrows when `auto_borrow_holds=true`; `SearchMissing` runs the lending pass before indexers
  and skips imported titles; quota exhausted → chain falls to next credential.
- `api`: per-kind validation 422 shape; libby secret_fields `["pin","username"]`, mask
  `••••<last4 of card>`; test stubs per status via injected fake (`Server.Lending lending.Tester`);
  `GET/POST /loans` filters, return/renew, `/holds` CRUD, `/loans/quota`, `/sources` flags,
  `/command` accepts the three new names and rejects `user` role for them.

### 5.3 Acceptance checks (live, opt-in credentials; never print secrets)

```bash
librarry db-migrate && librarry db-info --json | jq .user_version            # 4 (with 0003_phase5)
# add a Libby card (Pinellas) + a second DoD card; secrets stay masked
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/credential -d '{"kind":"libby_card","label":"PPLC — Cameron",
  "settings":{"library_key":"pplc","loan_days":21},"secret":{"username":"<card>","pin":"<pin>"},"priority":10}' \
  | jq '{id,kind,secret_mask,secret_fields}'          # mask "••••<last4>"; no card/pin in GET /credential either
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/credential/$LIBBY/test | jq '{ok,status,message,quota,details}'
# -> ok:true, details.library.name "Pinellas Public Library Cooperative", website_id 235
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/credential -d '{"kind":"ia_account","label":"IA — Cameron",
  "settings":{"username":"<email>"},"secret":{"password":"<pw>"}}' | jq .id
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/credential/$IA/test | jq '{ok,status,details}'
curl -sS -H "x-api-key: $KEY" $LR/api/v1/sources | jq '.items[]|select(.kind|test("libby|ia_account|hoopla"))|{kind,implemented,usable}'
# -> libby/ia implemented+usable true; hoopla implemented false
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/command -d '{"name":"SearchMissing","seriesId":<id>,"args":{"grab":true}}' | jq .id
# poll job -> result.lending.borrowed/imported >= 1; GET /loans?state=active shows expires_at/imported_at
# .acsm path: ssh [ssh] watcher log `OK <file> -> books-ingest/<Title>.epub`; Kavita volume Pages > 0;
#   ReturnDueLoans then returns it (return_after_import) -> GET /loans item state "returned", Libby shelf empty
curl -sS -H "x-api-key: $KEY" $LR/api/v1/loans/quota | jq .items          # libby day today used 1 limit 10
# hold path: all-copies-out title -> POST /holds -> waiting; HoldSync after ready -> hold_ready
# IA path: borrow -> lcp.epub + license -> decrypted epub in Kavita; POST /loans/{id}/return -> returned
```
Pass: every step returns the stated shapes; the imported book is in Kavita and the loan is returned;
`book-acquire-tests/acceptance.py` (Python oracle) still PASS with FAIL=0; no secret appears in
`GET /credential`, `/sources`, `/loans`, job `result`/`log`, or the DB outside `secret_enc`/`identity_enc`.
DoD check: a `libby_card` with `library_key:"dod"` resolves website 340536; if the External form
answers `login_failed`/captcha the test result carries `details.user_action_required:true` and the
credential is skipped (not retried). Second-card check: `pplc` priority 10, `dod` priority 20 → the
chain tries `pplc` first and falls through when quota-spent/unavailable.

## 6. Out of scope

Web UI (6), OIDC and Docker (7), notifications delivery implementation (hook only; existing no-op
sender), purchase automation/store checkout (hint only), Hoopla downloads, audiobooks/magazines and
Libby "Send to Kindle", named Adobe/ByteBooks accounts (anonymous ACSM activation only; the
`acsm_mode:"helper"` server is future), captcha solving or interactive SSO (surface
`user_action_required`), Hermes-vault credential import CLI (follow-on; enter credentials via API),
per-user loan ownership (loans are global), Readarr shim / Torznab provider (7), fTower stack
changes (watcher/ACSM scripts used as-is), IA renewals/holds (no verified API), audiobook support.

## 7. File checklist

```
docs/PHASE3B-SPEC.md                                   (this file)
internal/store/migrations/0004_phase3b.sql
internal/store/{loans,holds,quota,sessions}.go(new) + seed.go(+3b settings) + indexers.go(+SetCredentialStatus)
internal/lending/{lending,schema,chain,registry,quota,fake}.go
internal/lending/{libby/ (libby.go,http.go,testdata/), ia/ (ia.go,openlibrary.go), zlib/zlib.go,
                  hoopla/hoopla.go, acsm/ (acsm.go,inbox.go), lcp/lcp.go, browser/ (rod.go,fake.go)}
internal/jobs/{handlers_lending.go,lending_scan.go,lending.go}(new) + manager.go(+handlers) + scheduler.go(+JobDefs)
internal/api/loans.go(new) + downloadclient.go(validation/test/sources) + command.go(+names)
            + server.go(+routes) + system.go(+knownSettings)
internal/ingest/ingest.go  (wait timeout parameter for acsm/epub loans)      go.mod (+ github.com/go-rod/rod)
```
