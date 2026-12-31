# Librarry — Phase 3–4 Implementation Spec (Indexers/Search/RSS + Download Clients/Grab)

Status: 2026-12-31 · source of truth: `book-acquire-maturing-plan.md` §3, §3.1, §4 (phases 3, 4), §5, §8
Audience: coding agent implementing phases 3–4 in Go on top of the phase 1–2 code. Conventions from
`docs/PHASE1-2-SPEC.md` §0 apply unchanged (timestamps, booleans, JSON columns, normalisers, secret
masking, error envelope, collection shapes). Not stated here = decided; do not re-open. The Python
repo `/home/manicca/book-acquire` stays the oracle for libgen/watch filters
(`sources/libgen.py`, `sources/zlib_phone.py`, `watch.py`). Do not edit `internal/` files another
agent is modifying; this document is the contract for them.

## 0. Scope

- **Phase 3**: Go `Indexer` interface; Torznab/Newznab XML client over Prowlarr's per-indexer proxy;
  libgen adapter in the same interface; gated z-lib phone adapter; release scoring, decision filters
  and blocklist (title/author/year/format/limit); multi-indexer search endpoints; RSS sync with
  dedupe; richer indexer test responses.
- **Phase 4**: SABnzbd + qBittorrent clients; grab flow (decision → queue row → client add → poll →
  import); `QueueSync` job; failure/retry/blocklist; manual delete with `remove_from_client`
  (fixes the phase-2 gap); ssh/local ingest wiring; phase-2 endpoints that become real.
- **Not here**: Prowlarr→Librarry app sync / Readarr shim / Torznab provider (7), library-card
  borrowing (3b), Hardcover new releases (5), UI (6), notification delivery, Docker.

## 1. PHASE 3 — Indexers, search, RSS sync, blocklist

### 1.1 Schema — migration `0002_phase34.sql`

0001 already has every table needed. Three changes ship as migration **v2**
(`internal/store/migrations/0002_phase34.sql`, phase-1 rules: embedded, checksummed, one tx,
`pre-2` backup on upgrade): (1) `jobs.name` gains `QueueSync` — SQLite cannot alter a CHECK, so the
table is rebuilt and its three indexes recreated; (2) indexes for history release dedupe, queue
client polling and blocklist-by-book; (3) no column changes on `indexers`/`download_clients` —
kind options live in `extra` JSON (§3.3).

```sql
-- 0002_phase34.sql — Phase 3–4 (see docs/PHASE3-4-SPEC.md §1.1)
CREATE TABLE jobs_new (
  id            INTEGER PRIMARY KEY,
  name          TEXT NOT NULL CHECK (name IN ('RefreshSeries','SearchMissing','SearchSeries','RSSSync','ImportScan','Backup','HealthCheck','QueueSync')),
  series_id     INTEGER REFERENCES series(id) ON DELETE CASCADE,
  book_id       INTEGER REFERENCES books(id) ON DELETE CASCADE,
  args          TEXT NOT NULL DEFAULT '{}',
  status        TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed','cancelled')),
  priority      INTEGER NOT NULL DEFAULT 0,
  attempts      INTEGER NOT NULL DEFAULT 0,
  max_attempts  INTEGER NOT NULL DEFAULT 3,
  scheduled_for TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  started_at    TEXT,
  finished_at   TEXT,
  duration_ms   INTEGER,
  trigger_src   TEXT NOT NULL DEFAULT 'manual' CHECK (trigger_src IN ('manual','api','scheduler','retry','cli')),
  message       TEXT NOT NULL DEFAULT '',
  result        TEXT NOT NULL DEFAULT '{}',
  log           TEXT NOT NULL DEFAULT '',
  created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
INSERT INTO jobs_new SELECT id,name,series_id,book_id,args,status,priority,attempts,max_attempts,
  scheduled_for,started_at,finished_at,duration_ms,trigger_src,message,result,log,created_at,updated_at FROM jobs;
DROP TABLE jobs;
ALTER TABLE jobs_new RENAME TO jobs;
CREATE UNIQUE INDEX uq_jobs_active ON jobs(name) WHERE status IN ('queued','running');
CREATE INDEX idx_jobs_status ON jobs(status, scheduled_for);
CREATE INDEX idx_jobs_name   ON jobs(name, started_at);
CREATE INDEX idx_history_release ON history(indexer_id, download_id, occurred_at);
CREATE INDEX idx_queue_client    ON queue(download_client_id, status);
CREATE INDEX idx_blocklist_book  ON blocklist(book_id, title_norm);
```

Store additions (no DDL): `BlocklistList(ctx, BlocklistFilter{BookID,Hash,TitleNorm,Limit,Offset})`,
`BlocklistDelete(ctx,id)`, `BlocklistMatch(ctx, bookID *int64, hash, titleNorm string) (hit,err)` (hash
case-insensitive; title_norm scoped to book when non-nil else global), `HistoryReleaseSeen(ctx,
indexerID, downloadID, since) (bool,error)`, `ListQueueByClients(ctx, statuses)`.
`BlocklistAdd` must store `title_norm = store.TitleNorm(title)` (phase 2 leaves it empty) and
lowercased `hash`; duplicate hash is a no-op (`INSERT OR IGNORE` on `uq_blocklist_hash`).
`QueueSync` handler (max_attempts 3), scheduler interval 30 s, first-run delay 30 s; `seed()` gains §3.2.

### 1.2 Package layout and Go indexer interface

New packages: `internal/indexers` (+ `internal/indexers/torznab`), `internal/search`,
`internal/downloadclients`, `internal/grab`.

```
internal/indexers/{indexers.go,parse.go,libgen.go,zlibphone.go}
internal/indexers/torznab/{client.go,caps.go,parse.go,testdata/}
internal/search/{score.go,filter.go,engine.go}
internal/downloadclients/{clients.go,sabnzbd.go,qbittorrent.go}
internal/grab/{grab.go,transitions.go,import_wiring.go}
```

```go
package indexers

type Category struct{ ID int `json:"id"`; Name string `json:"name"`; SubCategories []Category `json:"subcategories,omitempty"` }

type Capabilities struct {
    Search, BookSearch, TVSearch bool       // per-capability availability
    Categories                   []Category // top-level category list from caps
    DefaultLimit, MaxLimit       int
    Protocol                     string     // "http" | "nzb" | "torrent"
}

type Query struct {
    Query, Title, Author string
    Categories           []int // empty = indexer defaults
    Limit, Offset        int
    Interactive          bool  // lower gates, non-epub fallbacks allowed
}

type Release struct {
    ID, Indexer, Kind, GUID, Title, Author, Format, Language string // ID = "<indexer-name>:<guid|md5>"
    IndexerID                                                int64
    Year                                                     int
    SizeBytes                                                int64
    Categories                                               []int
    PublishDate                                              *time.Time
    Protocol, InfoURL, InfoHash, MD5, MagnetURL              string // Protocol: http|nzb|torrent
    Seeders, Leechers, Grabs                                 *int
    Attrs                                                    map[string]string // raw torznab attrs
}

type TestResult struct {
    OK        bool           `json:"ok"`
    Message   string         `json:"message"`
    ElapsedMS int64          `json:"elapsed_ms"`
    Details   map[string]any `json:"details"`
}

type Indexer interface {
    Kind() string
    Name() string
    Capabilities(ctx context.Context) (Capabilities, error)
    Search(ctx context.Context, q Query) ([]Release, error)
    Test(ctx context.Context) TestResult
}

func Build(stored *store.Indexer, cfg *config.Settings) (Indexer, error)
// Enabled returns enabled rows whose kind adapter exists, priority ASC, id ASC;
// predicate selects automatic vs interactive flag.
func Enabled(ctx context.Context, db *store.DB, cfg *config.Settings, use func(*store.Indexer) bool) ([]Indexer, error)
```
Rules: `Search` never mutates the DB or panics; per-indexer errors go to the fan-out `errors[]`
(timeout `indexer.request_timeout_seconds`=20). Errors pass through `ScrubSecret(msg,key)` replacing
the key and `apikey=[^&\s]+` with `••••`. `Capabilities` cached in memory per
`indexer.id + updated_at` for `indexer.caps_cache_seconds` (86400; failures not cached).

### 1.3 Torznab / Newznab client (`internal/indexers/torznab`)

Plain `net/http` + `encoding/xml`, one client for both dialects (Newznab ⊂ Torznab) and Prowlarr's
Torznab proxy. Base = `TrimRight(indexer.URL,"/")`; append `api_path` only when `url` has no path
beyond `/` (schema example `http://prowlarr:9696/1/api` then works as-is).

| Call | Query params | Notes |
|---|---|---|
| caps | `t=caps` | `apikey` also sent as `X-Api-Key` header |
| search | `t=search&q=<Query.Query>&cat=<CSV>&limit=<n>&offset=<o>` | default call |
| booksearch | `t=booksearch&title=&author=&cat=…` | only if `extra.use_booksearch=true` and caps `searching.booksearch=true`; fall back to `search` on 4xx/empty |
| get | `t=get&id=<QueryEscape(guid)>` | download resolution |

Always `apikey=<key>` query param (what Sonarr/Readarr send to Prowlarr `/{id}/api`) **and**
`X-Api-Key` header. `extended=1` always. Categories = `indexer.Categories` (JSON int[], default
`[7000]`) ∪ `extra.category_extra`. `limit` = `q.Limit` else `extra.limit` else 100, clamped to
caps max. URLs never logged.

**caps parsing**: `<caps><server title version/><limits max default/><searching><search available
supported supportedParams/><booksearch …/><tvsearch …/></searching><categories><category id name>
<subcat …/></category></categories></caps>` → `Capabilities`; `Protocol` = `"nzb"` for kind
`newznab`, `"torrent"` for `torznab` (override `extra.protocol`). JSON caps body (starts with `{`:
`{categories:[{id,name,subCategories}],searching:{…}}`) accepted for Prowlarr.

**search parsing** (`<rss><channel><item>`):
- `title`; `guid` (fallback `link`/`comments`); `link`; `pubDate` (RFC1123Z, RFC1123, RFC3339);
  `enclosure url type length` (fallback link; `application/x-nzb`→nzb, `application/x-bittorrent`→torrent);
  `description` (ignored for fields).
- `<newznab:attr name value>` (namespaced or not): `category` (repeatable), `size`, `seeders`,
  `leechers`, `grabs`, `year`, `author`, `booktitle`, `publisher`, `language`/`lang`, `infohash`,
  `magneturl`, `coverurl`.
- Map: `Title`=<title>; `Author`=attr/`ParseBookTitle(title)`; `Year`=attr or `(YYYY)`; `Format`=
  lowercased attr/extension/`[EPUB]` tag (`ParseBookTitle` in `internal/indexers/parse.go` handles
  `Author - Title (Series #N) [EPUB] (YYYY)`); `Language`=attr else `"en"`; `SizeBytes`=attr else
  enclosure length; `Categories`=all category attrs; `InfoHash`=attr else 40/32-hex guid or
  `urn:btih:`; `MD5`=guid when 32-hex; `InfoURL`=`<comments>` else http `<guid>`.
- **Links**: torrent `MagnetURL` = attr `magneturl` verbatim, else built
  `magnet:?xt=urn:btih:<InfoHash>&dn=<urlenc title>`, else `<link>` (Prowlarr `.torrent` proxy URL);
  nzb = `<link>` verbatim (Prowlarr links already carry `apikey`/`i=`), else enclosure; if a link
  lacks `apikey=` and a key was used, append `apikey=<key>` when handing to SAB.
- Lenient: items with no title skipped+counted; duplicate guid in one response collapsed;
  `CharsetReader` for ISO-8859-1/windows-1252; non-2xx → `Error{Status,Indexer,20-char body after
  scrubbing}`; HTML body → `"unexpected HTML response (indexer rejected key or is down)"`.

**Prowlarr decision — per-indexer Torznab proxy, not `/api/v1/search`.** One `indexers` row per
Prowlarr indexer (`kind` torznab/newznab, `url = http://prowlarr:9696/{indexerId}/api`,
`api_key` = Prowlarr API key), because: (1) the 0001 schema/phase-2 handlers already model this
exact shape; (2) per-indexer `enabled`, `priority`, auto vs interactive flags, `categories`,
per-indexer test/caps and `history.indexer_id`/`blocklist.indexer_id` attribution all work —
aggregate search loses them; (3) failure isolation per row; (4) standard Torznab/Newznab works with
any server (Jackett, external), whereas `/api/v1/search` is Prowlarr-only JSON; (5) grab uses
standard `t=get&id=<guid>`, which Prowlarr's proxy implements for Readarr/Sonarr.

Optional convenience `POST /api/v1/indexer/import/prowlarr` (admin) body
`{"url","api_key","protocols":["torrent","usenet"],"categories":[7000]}`: calls Prowlarr
`GET /api/v1/indexer` (X-Api-Key) and upserts rows — `name="prowlarr-"+slug(definition.name)`,
`kind` torznab|newznab from protocol, `url="<url>/<id>/api"`, `extra.prowlarr_indexer_id`,
`priority=50+id`, categories from body → `{"created":N,"updated":N,"skipped":N,"items":[Indexer]}`.
Prowlarr→Librarry app sync (Readarr shim) is phase 7.

### 1.4 Built-in libgen adapter

`internal/indexers/libgen.go` wraps `internal/sources/libgen` (no new scraping):
- `Kind()="libgen"`, `Name()`=row name. `Capabilities`: Search/BookSearch true, Protocol `http`,
  Categories `[7000 Books, 7020 EBook]`, 25/100, static (no network).
- `Search`: base = `extra.base_url` else cfg `libgen.base_url`; `libgen.SearchWithBase(op, base,
  q.Query, 20)` → `Release{ID: name+":"+md5, GUID/MD5: md5, Title, Author, Year, Format: ext,
  Language: lang, SizeBytes: parseSizeBytes(size), Protocol:"http", InfoURL:
  base+"/ads.php?md5="+md5, Categories:[7020]}`. All queries failing → return last error.
- `Test`: `GET base_url` (UA `librarry-indexer-test`, 8 s), ok when `< 400`; `details
  {"status","base_url"}`, `fallback_status` when `extra.fallback_url` was probed after failure.
- `libgen.ScoreCandidates` stays for the direct-fetch picker (Python parity). Phase-2 libgen-specific
  code in `api/search.go` and `jobs/handlers.go` is replaced by the engine (§1.6).

### 1.5 z-lib phone adapter and gating

`internal/indexers/zlibphone.go` wraps `internal/sources/zlibphone` (`PickCard`, `FetchItem`).
Usable only when **all** hold (else excluded from fan-out, skip logged): row `kind="zlib_phone"`
and `enabled=1`; `cfg.ZlibEnabled` (`[zlib_phone] enabled=true`) or `extra.force_enabled=true`
(tests); `adb` (`extra.adb` else `cfg.ZlibADB` else `"adb"`) present and `adb [-s serial]
get-state` prints `device`; `settings zlib_phone.quota_exhausted_until` empty/past —
`ZlibQuotaExceeded` sets it to `now+24h` and `last_test_ok=0, last_test_message="daily quota reached"`.
Rules: automatic searches never use z-lib unless `search.allow_zlib_phone_automatic=true` (default
false); interactive includes it when enabled and marks results `canGrab=false` reason `phone_gated`
if the gate fails; a package-level `sync.Mutex` serialises phone operations; `Capabilities.Search=false`
in this phase (Go package has no standalone Search — grab-only via direct-fetch fallback when
libgen is nopick and the automatic flag is on, Python `--use-zlib` parity); `Test` details
`{"adb_state","serial","zlib_enabled","quota_exhausted_until"}`, messages `device online` /
`adb not installed` / `device offline` / `quota exhausted until …`.

### 1.6 Scoring, decision filters, blocklist

`internal/search` replaces the duplicated scoring in `api/search.go` and `jobs`/`watch`.

**Score** (`score.go`): `Want{Title, Author, Series, Num string; Year int; PreferredFormat string}`;
`want = queue.Tokens(Title)`, `ct = queue.Tokens(rel.Title)` (strip bracket tags); `recall=|want∩ct|/|want|`,
`precision=|want∩ct|/|ct|`, `f1=2rp/(r+p)`; same bonuses/gates as `libgen.ScoreCandidates`
(word-sequence exact `+0.75`, clean prefix + non-numeric non-`2` next token `+0.5`, surname must
appear in `author+" "+title` unless candidate author empty → `-0.5`, `f1<0.1` reject). Additions:
`+0.25` preferred format, `+0.15` allowed non-preferred format, `+0.05` `|rel.Year-Want.Year|<=1`,
`+0.10` seeders ≥ 5. Sort score desc, recall desc, GUID asc. Round to 3 dp.

**Decide** (`filter.go`): `Decision{CanGrab bool; RejectReasons []string; Score, Recall, Precision float64; Owned, Blocklisted bool}`.
Checks in order, every failing reason recorded (automatic requires empty list):
`blocklisted` (md5/infohash/guid lowercase in `blocklist.hash`), `blocklisted_title`
(`TitleNorm(cleanTitle)` matches blocklist row for this book or global `book_id IS NULL`), `owned`
(token subset/superset of series queue titles + verified-file/books titles), `junk` (`watch.JUNK`),
`bundle` (`libgen.BAD`), `wrong_format` (not in `search.allowed_formats`, default
`epub,pdf,mobi,azw3,azw`), `non_english`, `low_score` (automatic only: `Recall < search.recall_gate`
0.75 or `Score < search.min_score` 0.1), `phone_gated`, `no_download_link` (no magnet/infohash/guid).
Interactive returns decisions without hiding results.

**Engine** (`engine.go`): `Search(ctx, Request{Query, Author, SeriesID, BookID, IndexerIDs, Limit,
Mode automatic|interactive, Categories})` → builds indexer list (explicit ids for interactive, else
`Enabled(auto|interactive)`, priority order, libgen first), fans out concurrently (20 s each),
dedupes across indexers by lowercased `InfoHash|MD5|GUID` + `(indexer_id, guid)` preferring higher
priority (`Attrs["also_on"]` lists the rest), scores, decides, sorts, trims to `limit` (interactive
default 25; automatic `search.automatic_max_per_series`=3 per series after `_distinct_volumes`
Jaccard ≥ 0.5 collapse, Python parity). Returns `Result{Releases, SourcesUsed, Errors[]{indexer,
indexer_id,message}, ElapsedMS}`. Automatic mode keeps only `CanGrab`; first acceptable per new
volume is the pick. Blocklist is re-checked in `grab.Grab` (§2.4) so stale results cannot bypass it.

### 1.7 Search endpoints (phase-2 routes, now real)

`GET /search` (any) `?q=&author=&series_id=&book_id=&limit=25&indexers=1,2&mode=automatic|interactive`
(no `q` and no series/book → 422 `{field:"q"}`; `limit` 1..250 else 400). Response additive:
```json
{"query":"Levon Cade Run","results":[{
  "id":"prowlarr-1337:a1b2…","indexer_id":4,"indexer":"prowlarr-1337","kind":"torznab",
  "protocol":"torrent","title":"Chuck Dixon - Run (Levon Cade #3) [EPUB]","author":"Chuck Dixon",
  "year":2019,"format":"epub","ext":"epub","lang":"en","size":"1.2 MB","size_bytes":1258291,
  "source":"prowlarr-1337","md5":"","infohash":"a1b2…","categories":[7000,7020],
  "publish_date":"…","info_url":"…","guid":"a1b2…","score":1.42,"recall":1.0,"precision":0.8,
  "blocklisted":false,"owned":false,"canGrab":true,"reject_reasons":[],"also_on":[]}],
 "sources_used":["libgen","prowlarr-1337"],
 "errors":[{"indexer":"prowlarr-99","indexer_id":9,"message":"HTTP 503"}],"elapsed_ms":412}
```
No `download_url`/`magnet_url` on `/search` (could carry the indexer key); grab resolves server-side
by `indexer_id`+`guid`.

`POST /search/interactive` (any) body as phase 2 + optional `indexer_ids`; `results` keyed by
**indexer name** (as phase 2 keyed `"libgen"`), item = above plus `canGrab`, `reject_reasons`,
`magnet_url` only when it is a `magnet:` URI, `info_hash`, `guid`, `indexer_id`, `categories`;
`book_id` echoed. Never mutates the DB.

New: `GET /indexer/{id}/caps` (admin) → `Capabilities`; `GET/POST /blocklist`,
`DELETE /blocklist/{id}` (admin) — list fields `{id, book_id, series_id, title, title_norm, hash,
source, indexer_id, reason, message, created_at}`; POST body `{book_id?, hash, title?, source?,
reason?}` → 201.

### 1.8 RSS sync job (`RSSSync`)

Extends phase 2; result keys additive. Scope = monitored series (`seriesId`/`bookId` narrow).
1. Sources: all `Enabled(automatic)` indexers (libgen included; z-lib only per §1.5). Queries per
   series as `watch._search_rows`: `series.Query`, `"<series> <surname>"`, `"<series> <author>"`,
   `"<series>"`, deduped; each indexer searched with each. Errors logged and counted
   (`indexer_errors`), never fatal.
2. Candidates: `search.Engine` automatic rules (match_tokens intersect, JUNK/BAD, ext, English,
   surname, owned sets, distinct volumes) plus new-volume-only: `series.last_num IS NOT NULL` and
   index assigned `last_num+1` per `nextVolumeNumber`.
3. Dedupe — seen if any: `history` row `event_type IN ('search','grabbed')` with same `indexer_id`
   and `download_id` within `search.dedupe_window_days` (60, via `idx_history_release`); `history`
   `search` with same `TitleNorm(title)`+series in window (Go scan); active/`failed` queue row for
   `item_key=series|title`; blocklist match. Counts `skipped_seen`, `blocklisted`.
4. Queue: upsert row `pending` (pick/candidates/queries, `source=indexer.Name`), history `search`
   with `indexer_id`, `download_id=guid`, `data {"origin":"job","job_id","indexer_id","indexer",
   "guid","title","title_norm","md5","infohash","queries","candidates"}` (dedupe key).
5. `grab` arg defaults false; when true rows go through `grab.Grab`; `series.last_num` bumps only on
   grab success. Result: `{"series_scanned","new_volumes","queued","indexers_used","rss_items",
   "skipped_seen","blocklisted","indexer_errors","grabbed"}`.
6. Cadence unchanged (`scheduler.RSSSync.interval_seconds`=1209600); `SearchMissing` uses the same
   multi-indexer engine and keeps its result keys plus `indexers_used`, `blocklisted`.

### 1.9 Indexer test endpoint shapes

Both routes stay **always HTTP 200** `{"ok","message","elapsed_ms","details"}`; saved tests persist
`last_test_at/ok/message`. Details:
- `torznab`/`newznab`: `{"status":200,"url_host":"prowlarr:9696","protocol":"torrent","server":
  {"title","version"},"limits":{"default","max"},"searching":{"search","booksearch","tvsearch"},
  "categories":[top-level…],"category_count":N}`; `message="caps ok"`; failures `url is empty` /
  `HTTP N` / `unexpected HTML response` / `invalid caps XML: …`.
- `libgen`: `{"status":200,"base_url","fallback_status"?}`.
- `zlib_phone`: §1.5 shape. Unknown kind → 422.

### 1.10 Phase 3 tests

- `torznab` (httptest mock): caps XML+JSON; search fixtures (magnet attr; infohash-only → magnet
  built; nzb enclosure; `<link>` without apikey → appended; ISO-8859-1 title; HTML error; HTTP 500;
  malformed XML; duplicate guid); assert query params (`t,q,cat,limit,offset,extended=1`, apikey
  query+header), field mapping, `t=get` URL, caps cache + refresh, zero key leakage in errors.
- `indexers`: libgen adapter parity with `libgen.SearchWithBase`; zlib gate matrix with fake `adb`
  script; registry order/disabled filtering; `ParseBookTitle` table.
- `search`: scoring tables (reuse libgen/Python expectations), every reject reason in order, hash vs
  title blocklist, owned subsets, format/year/seeders nudges, cross-indexer dedupe, Jaccard collapse,
  limit trim.
- `api`: `/search` merges libgen+mock torznab (`sources_used`, `errors[]` when one is dead, no key
  substring); interactive keyed by indexer name/canGrab/reasons; caps endpoint; test details; blocklist CRUD.
- `jobs`: RSSSync over two mock indexers — run 1 queues N, run 2 `queued=0 skipped_seen=N` (guid and
  title dedupe); blocklisted skipped; new-volume rule; last_num bumps only on grab.
- Migration: v1 fixture → v2, jobs rows preserved, new indexes, `pre-2` backup; fresh DB v2.

## 2. PHASE 4 — Download clients, grab flow, queue lifecycle

### 2.1 Client interface and selection

```go
package downloadclients

type AddRequest struct{ Name, URL, Category, SavePath, Title, Protocol string }
type Status struct {
    ID, State, Name, SavePath, Message, Category string // State: queued|downloading|completed|failed|paused|unknown
    Progress, SizeBytes, SizeLeftBytes           float64 // Progress 0..100; bytes elsewhere
}
type Client interface {
    Kind() string      // sabnzbd | qbittorrent | builtin
    Name() string
    Protocol() string  // nzb | torrent | http
    Test(ctx context.Context) TestResult
    Add(ctx context.Context, req AddRequest) (downloadID string, err error)
    Status(ctx context.Context, ids []string) (map[string]Status, error)
    Remove(ctx context.Context, id string, deleteFiles bool) error
}
func Build(ctx context.Context, dc *store.DownloadClient, box *crypto.Box) (Client, error)
func For(ctx context.Context, db *store.DB, box *crypto.Box, protocol string) (Client, *store.DownloadClient, error)
```
`For` picks the enabled client whose `protocol` column matches (`nzb`→sabnzbd, `torrent`→qbittorrent),
`priority ASC, id ASC`; none → `ErrNoClient{Protocol}`. Secrets decrypted at `Build` only, never logged.

### 2.2 SABnzbd client (`sabnzbd`)

Base `scheme://host:port` + `url_base` + `/api` (scheme from `use_ssl`, port default 8080). All calls
POST form-encoded with `output=json`; trim JSONP prefix to first `{`; 15 s timeout. Auth: `apikey`
from `api_key_enc`; if empty, `ma_username`/`ma_password` (decrypted `password_enc`).
- `Test`: `mode=version` (→ `details.version`, `details.status`), best-effort `mode=get_cats` →
  `details.categories`; message `"sabnzbd 4.3.4"`.
- `Add`: once per client instance check `mode=get_cats`; if category missing →
  `mode=add_cat&name=<cat>` (+`dir=<extra.category_dir>`). Then `mode=addurl&name=<URL>&cat=<cat>
  &nzbname=<Title>` (+`priority=<extra.priority>`) → `{"status":true,"nzo_ids":[…]}` → last id;
  `status:false` `error` → error.
- `Status(ids)`: `mode=queue&output=json` slots `{nzo_id,filename,status,percentage,mb,mbleft,cat}`
  + `mode=history&output=json&limit=100` slots `{nzo_id,name,status,fail_message,storage,category,
  bytes}`. Map percentage→Progress; `mb`/`mbleft` (decimal MB) ×1e6 → Size/SizeLeft; status
  `Downloading`→downloading, `Paused*`→paused, `Queued`→queued, `Fetching|Grabbing|Propagating|
  Checking|QuickCheck`→downloading, `Completed`→completed, other `*Fail*`→failed; history
  `Completed`→completed, `Failed`→failed with `fail_message`→Message, `storage`→SavePath. Absent id
  → `unknown`. Both calls failing → error (QueueSync skips client that tick).
- `Remove(id, deleteFiles)`: queue `mode=queue&name=delete&value=<id>&del_files=1|0`, then history
  `mode=history&name=delete&value=<id>&del_files=1|0`; missing item = success.

### 2.3 qBittorrent client (`qbittorrent`)

Base `scheme://host:port` + `url_base` (port default 8080). Login `POST /api/v2/auth/login` form
`username`,`password` (decrypted `password_enc`) → `Ok.` sets cookie `SID`; keep a `cookiejar` in
the client struct; on 403 re-login once and retry; `Fails.`/banned → `"qBittorrent login failed (IP
possibly banned)"`. `Test`: login → `GET /api/v2/app/version` (`details.version`,
`details.login_status`) + best-effort `GET /api/v2/torrents/categories` (`details.categories`).
- `Add`: `POST /api/v2/torrents/createCategory` form `category`,`savePath` (409/Conflict = exists);
  `POST /api/v2/torrents/add` **multipart/form-data** `urls=<magnet or URL>`, `category=<cat>`,
  `savepath=<extra.save_path>` only when set (`autoTMM=false`), `paused=false`. Response 200 empty =
  ok; body `Fails.` = error. `downloadID` = lowercase infohash (sup-plied or parsed from magnet
  `xt=urn:btih:`); if unknown, diff `GET /api/v2/torrents/info?category=<cat>&limit=50` before/after
  add; still ambiguous → `"could not resolve qbittorrent hash after add"`.
- `Status(ids)`: `GET /api/v2/torrents/info?hashes=<id1>|<id2>` (or `?category=`) fields `{hash,
  name,state,progress,size,amount_left,save_path,content_path,category,eta}`. State map:
  `downloading|stalledDL|forcedDL|metaDL|queuedDL|checkingDL|allocating|checkingResumeData`→downloading;
  `uploading|stalledUP|forcedUP|queuedUP|pausedUP|stoppedUP|completed`→completed;
  `pausedDL|stoppedDL`→paused; `error|missingFiles`→failed. Progress×100; SavePath=`content_path`
  else `save_path`; absent hash → `unknown`.
- `Remove(id, deleteFiles)`: `POST /api/v2/torrents/delete` form `hashes=<id>&deleteFiles=true|false`.

### 2.4 Grab flow and queue state machine

`internal/grab.Grab(ctx, GrabRequest) (*store.QueueItem, bool /*dedup*/, error)` is the only entry
point (automatic search, RSS, `POST /search/grab`).

```go
type GrabRequest struct {
    IndexerID int64; GUID, Title, Author, Format, Protocol, InfoHash, MagnetURL, Series, Num, Query string
    SizeBytes int64; SeriesID, BookID *int64
    Force  bool   // api only: override blocklist/owned
    Origin string // "job:SearchMissing" | "job:RSSSync" | "api"
}
```
1. Load indexer (unknown/disabled → `ErrIndexer`). Re-check blocklist via `BlocklistMatch` unless
   `Force` → `ErrBlocklisted`; owned check for API grabs → `ErrOwned`.
2. Resolve book/series (BookID → load; else `BookBySeriesTitle(seriesID, TitleNorm(title))`; else
   match/create series by `NormName(Series)` and create the book like `scanAndQueue`); `item_key =
   series+"|"+title`.
3. Dedupe: active/completed row with same item and same release → return it, `dedup=true`. Active row
   for a *different* release of the item → cancel it (and `client.Remove` if it has one) then proceed.
4. Upsert row `status='queued'`, `source=indexer.Name`, `candidate_md5=lower(infohash|md5|guid)`,
   `pick` JSON = release snapshot (`indexer_id, indexer, kind, guid, title, author, format, size_bytes,
   protocol, infohash, magnet_url, info_url, attrs`, cap 8 KiB), `attempts=0`, `reason=""`;
   `books.status='grabbed'` when linked.
5. Route by protocol:
   - **http/libgen/zlib_phone** (direct): `libgen.FetchItem` (or zlib `FetchItem`) into
     `<work>/queue-<id>/`, picker bounded by `grab.max_candidates` (3), then ingest (§2.7). Statuses
     `downloading` → `importing` (`stage=downloaded`) → `completed` (`stage=verified, verified=1`).
     Picker exhausted → `failed`, `failed_stage=fetch`, Python-shaped reason, history
     `download_failed`. Candidate rejected by epub verify → blocklist that md5
     (`reason="verify_failed"`, if `blocklist.auto_on_verify_failure`=true) and try next. Success:
     history `grabbed` + `imported`, verified `files` row (source `queue`), book `imported`.
   - **nzb/torrent** (client): `downloadclients.For(protocol)`; none → `failed`,
     `reason="no download client for <protocol>"` (no retries). `Add` URL = magnet URI when
     `InfoHash != ""` (torrent), else server-built `t=get&id=<guid>` NZB link (from `<link>`,
     `apikey` appended if absent — never taken from the request body except a `magnet:` URI). Success:
     set `download_client_id`, `download_id`, `status='downloading'`, `progress=0`,
     `size_left=SizeBytes`; history `grabbed` with `indexer_id`, `download_client_id`, `download_id`,
     `data {origin, job_id?, indexer, guid, protocol, title, size}`. Error → §2.5 policy.
6. Every transition sets `updated_at`; transitions enforced in `transitions.go` (`mustTransition`):
   `pending → queued → downloading → importing → completed`; any non-terminal → `cancelled` (manual)
   or `failed`; `paused` reserved. `queued` = accepted, add/retry pending; `downloading` = client
   holds it or direct fetch running; `importing` = bytes complete, ingest running; `completed`
   requires a verified `files` row. `failed_stage` gains `download` (column unconstrained; `fetch|
   ingest|verify` unchanged). Every transition writes `updated_at`; history rows as noted.

### 2.5 QueueSync job (30 s), failures, retries, blocklist

`handleQueueSync` (max_attempts 3, interval `scheduler.QueueSync.interval_seconds`=30, first-run 30 s;
`POST /command {"name":"QueueSync"}` any role; also enqueued after a successful grab, deduped). Tick:
1. `ListQueueByClients(["queued","downloading"])`, group by `download_client_id`. Missing/disabled
   client: `attempts++`, fail at `queue.max_retries` (3) with `"download client removed"`.
2. Per client one `Status(ids)` call; error → log and skip this client (rows untouched).
3. Per row:
   - `queued` and `retry_after` in future → skip; else re-attempt `Add` when no `download_id` or when
     id has been `unknown` past `queue.client_grace_seconds` (120 since `updated_at`).
   - `downloading`: update `progress`, `size`, `size_left`; `paused` stays downloading; `completed` →
     `status='importing'`, `stage='downloaded'`, `file`/`local_path = Status.SavePath`,
     `progress=100`, `size_left=0`, then run import inline (§2.7): success → `completed`,
     `stage='verified'`, `verified=1`, files row, history `imported`, book `imported`; ingest error →
     `attempts++`, `failed_stage='ingest'`; retry while attempts < max else `failed` +
     `import_failed`. Empty/unusable SavePath → `attempts++`, `"client reported completion without a
     usable save path"`. `unknown` past grace → treat as failed. Leftover `importing` rows re-import
     (idempotent; `ImportScan` also reconciles).
   - `failed` → policy below.
4. Policy (`queue.max_retries`=3, `queue.retry_backoff`="30s,2m,10m"): **transient** (network, 5xx,
   timeout, `unknown` past grace): `attempts++`; `<max` → `queued`, `retry_after=now+backoff[i]`,
   history `download_failed {retryable:true, attempt, reason}`; `>=max` → `failed`, history
   `download_failed {retryable:false}` **and blocklist** (`reason="retries_exhausted"`).
   **permanent** (client says failed: SAB `fail_message`, qB `error|missingFiles`; `Add` 4xx/
   `Fails.`/invalid payload): immediate `failed`, history `download_failed`, blocklist
   `(bookID, seriesID, title, hash=lower(infoHash|download_id|candidate_md5), source=indexer.Name,
   indexer_id, reason="download_failed", message)` + history `blocked {hash, reason, had_blocklist:true}`,
   best-effort `client.Remove(download_id, deleteFiles=true)`. Failed rows are not auto-retried;
   `POST /queue/{id}/retry` resets `status='queued', attempts=0, reason='', retry_after=NULL`.
Result: `{"clients_polled","rows_polled","progressed","completed","failed","blocklisted","errors"}`.

### 2.6 Manual delete + new queue endpoints (phase-2 gap fix)

`DELETE /queue/{id}` (admin) `?remove_from_client=false&blocklist=false&delete_files=true`:
1. 404 if absent; already `cancelled` → 204 (idempotent).
2. `remove_from_client=true` and row has `download_client_id` + `download_id`: build client and call
   `Remove(download_id, delete_files)` **before** cancelling. Build/remove failure → **500 `internal`**
   with scrubbed `details {client, id}`, **row unchanged** (retryable). This is the phase-2 gap:
   the flag was accepted and ignored. Client "not found" counts as success.
3. `delete_files=true`: remove `queue.file` only if it exists locally and is under `<work>` (never
   touch `library_path`/library tree; library deletion stays with `DELETE /book/{id}`).
4. `status='cancelled'`, history `deleted` `data {queue_id, remove_from_client, delete_files,
   blocklist, reason:"manual"}`; `blocklist=true` → `BlocklistAdd(hash=lower(candidate_md5|
   download_id), title_norm, reason="manual")` (INSERT OR IGNORE). 204 empty.

New endpoints: `POST /queue/{id}/retry` (admin) → 202 Queue item; 409 `{code:"not_failed"}` unless
`failed|paused`; 404 missing. `POST /search/grab` (admin) body `{indexer_id, guid, title, author?,
format?, info_hash?, magnet_url?, size_bytes?, protocol?, series?, num?, series_id?, book_id?,
query?, force?}` → 202 Queue item (`queued` or `downloading` if client add was immediate); 200 +
`"deduplicated":true` if the same release is active; 404 unknown indexer; 409 `{code:"blocklisted"}`
/`{code:"owned"}` unless `force=true`; 422 for missing `indexer_id`/`guid` or protocol/kind
mismatch. `POST /queue/sync` (any) → 202 `QueueSync` job (alias of `/command`). `GET /system/status`
counts gain `blocklist`; scheduler list gains `QueueSync`. Command args unchanged (`SearchMissing/
RSSSync`: `grab,limit,query`; `QueueSync`: none, unknown keys 422).

### 2.7 Ingest wiring for downloaded/grabbed files

Local backend: copy/move completed file to `<library_dir>/<dst>/<filename><ext>` via
`seriesmap.BuildEntry` (existing `runner.localSave`); client `SavePath` must be readable on the
Librarry host, else row fails `failed_stage='ingest'` `"completed path not readable locally: <path>"`.

ssh backend: `internal/ingest` gains one exported func (existing `IngestItem` unchanged):
```go
// IngestOnInbox registers an already-present remote inbox file: watcher -> patch -> series-map -> sweep -> library wait. No scp upload.
func IngestOnInbox(item map[string]any, state map[string]any, log func(string)) (map[string]any, error)
```
Same sequence as `IngestItem` minus `uploadIfNeeded`: `LibraryFileExists` short-circuit (`stage:
"ingested", library_path`), `ingestBeforeList`, `runWatcher`, `waitForIngestFile`,
`seriesmap.EnsureEntry`, `runSweep`, `waitForLibraryFile`; returns `{stage:"ingested", library_path,
library_size, map_action, map_backup}`. Routing for a completed client download (path may be a
directory → append the item file / use `content_path`):
- under `[ssh] inbox` → `ingest.IngestOnInbox`.
- else if new config `[ssh] downloads=""` set and path under it → scp the file to
  `<work>/queue-<id>/<basename>`, set `queue.file`/`local_path`, then normal `ingest.IngestItem`
  (uploads to inbox and runs the full flow).
- else `failed_stage='ingest'`, `"completed path <p> is outside [ssh] inbox/downloads"`.
After `library_path` returns: verified `files` row (path, relpath `dst/filename.ext`, format, size,
md5/infohash, source `queue`), book `imported`, history `imported` (`{origin, job_id?, path,
md5|infohash, pages?}`). If `kavita_api_key` set, best-effort `kavita.ScanAndRefresh` + DB verify
(runner baseline mediaerrors semantics) storing `queue.mediaerrors`/`pages`; never blocks completion
when Kavita is unconfigured. `ImportScan` stays the reconciler for leftover `importing` rows.

Config: `[ssh] downloads = ""` (env `BOOK_ACQUIRE_SSH_DOWNLOADS`), exposed redacted in `GET /config`.
Recommended deployment: point SAB `books` category dir and qB `books` save path at `[ssh] inbox` so
the first route applies; `downloads` covers setups with a separate downloads dir.

### 2.8 Phase-2 endpoints that become real

`GET /search`, `POST /search/interactive` (engine, §1.7); `POST /indexer[/{id}]/test` (caps parse,
§1.9); `GET /indexer/{id}/caps` (new); `POST /downloadclient[/{id}]/test` (SAB version+categories,
qB login+version+categories, builtin library dir; saved test persists, shapes §2.2/2.3);
`DELETE /queue/{id}` (`remove_from_client`, `delete_files`, history, §2.6); `POST /command
{QueueSync}`; `GET /system/status` additions; `/blocklist*` (new).

### 2.9 Phase 4 tests

- `sabnzbd_test.go` (httptest `/api` switch on `mode`: version, get_cats, add_cat, addurl, queue,
  history, deletes): addurl params (`name,cat,nzbname`), category auto-create once, queue
  percentage/mb/mbleft/status mapping, history Completed/Failed/fail_message/storage, `Remove`
  queue+history with `del_files`, JSONP trim, key absent from errors.
- `qbittorrent_test.go` (httptest login with SID cookie, app/version, torrents/categories,
  createCategory, multipart add, info, delete): cookie reuse, one re-login on 403, `Fails.` error,
  post-add hash resolution, state/progress/content_path mapping, deleteFiles param.
- `internal/grab` (temp DB, fake `Client`, httptest torznab, injectable import hook so no ssh):
  auto release → `downloading` row + `grabbed` history; QueueSync progress → `importing` →
  `completed` + files + `imported` + book `imported`; transient retries to max with `retry_after`
  then `failed`+blocklist+`blocked`; permanent failure blocks immediately; blocklisted grab without
  `force` → `ErrBlocklisted`; same-release dedupe; different-release supersede cancels old row and
  removes it from the fake client.
- `internal/jobs`: QueueSync batching (one `Status` per client per tick), crash-left `importing`
  re-import, counters; RSSSync/SearchMissing via engine (mock indexers) unchanged contracts.
- `internal/api`: `POST /search/grab` 202/200-dedupe/409-blocklisted/409-owned/404/422; `DELETE
  /queue/{id}?remove_from_client=true&delete_files=false` calls `Remove(id,false)` → 204, client
  error → 500 with row still `downloading`; `?blocklist=true` stores `title_norm`; retry endpoint;
  downloadclient test shapes; `/system/status`; zero secret substrings in every response/log.
- `internal/ingest`: `IngestOnInbox` with existing fake-remote fixtures (no upload; watcher/sweep
  order); path routing inbox/downloads/outside with fake remote.
- `go test ./...`, `go vet ./...`, `go build -o librarry ./cmd/librarry`; phase 1–2 tests unchanged.

## 3. Settings and config additions

**Config**: `[ssh] downloads = ""` only (Prowlarr lives in `indexers` rows / import body).

**Seeded settings** (insert when absent):

| Key | Default | Used by |
|---|---|---|
| `scheduler.QueueSync.interval_seconds` | `30` | scheduler |
| `indexer.request_timeout_seconds` | `20` | indexer Search |
| `indexer.caps_cache_seconds` | `86400` | caps cache |
| `search.recall_gate` / `search.min_score` | `0.75` / `0.1` | decision filter |
| `search.allowed_formats` | `["epub","pdf","mobi","azw3","azw"]` | filter |
| `search.automatic_max_per_series` / `search.interactive_default_limit` | `3` / `25` | engine |
| `search.dedupe_window_days` | `60` | RSS dedupe |
| `search.allow_zlib_phone_automatic` | `false` | z-lib gate |
| `zlib_phone.quota_exhausted_until` | `""` | z-lib cooldown (runtime-written) |
| `grab.max_candidates` | `3` | direct grab picker |
| `queue.max_retries` / `queue.retry_backoff` | `3` / `"30s,2m,10m"` | grab/QueueSync |
| `queue.client_grace_seconds` / `queue.stall_timeout_minutes` | `120` / `0` | QueueSync |
| `blocklist.auto_on_verify_failure` | `true` | direct grab |

**`extra` JSON**: torznab/newznab `{"prowlarr_indexer_id":1,"protocol":"torrent|usenet",
"use_booksearch":false,"category_extra":[7010],"limit":100}`; libgen `{"base_url","fallback_url"}`;
zlib_phone `{"serial":"","adb":"adb","force_enabled":false}`; download_clients `{"save_path":"",
"category_dir":"","priority":0}`.

## 4. Acceptance checks (mini; real Prowlarr LAN, keys never printed; no fTower writes)

```bash
librarry db-migrate && librarry db-info --json | jq .user_version            # 2, jobs preserved
# Torznab test through Prowlarr per-indexer proxy -> ok:true, message:"caps ok", categories non-empty
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/indexer/test -H 'Content-Type: application/json' \
  -d '{"name":"prowlarr-1","kind":"torznab","url":"http://prowlarr:9696/1/api","api_key":"'$PROWLARR_KEY'"}' | jq '{ok,message,details}'
ID=$(curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/indexer -d '{…same…}' | jq -r .id)
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/indexer/$ID/test | jq .ok         # true + persisted
curl -sS -H "x-api-key: $KEY" $LR/api/v1/indexer/$ID/caps | jq '.protocol,.searching'
# multi-indexer search: libgen + prowlarr in sources_used, descending scores, errors[]
curl -sS -H "x-api-key: $KEY" "$LR/api/v1/search?q=Levon%20Cade%20Run&limit=10" | jq '{sources_used,errors,n:(.results|length),top:.results[0]}'
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/search/interactive -d '{"book_id":55}' | jq '.results|to_entries[0].value[0]'  # canGrab/reject_reasons
# blocklist round trip: delete with blocklist=true -> search shows blocklisted & canGrab=false
curl -sS -o /dev/null -w '%{http_code}\n' -H "x-api-key: $KEY" -X DELETE "$LR/api/v1/queue/$QID?blocklist=true"   # 204
curl -sS -H "x-api-key: $KEY" "$LR/api/v1/blocklist" | jq '.total,.items[0].title_norm'
# RSSSync twice: second run queued 0, skipped_seen>0 (mock feed or live)
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/command -d '{"name":"RSSSync"}' | jq .id
# client tests (real SAB/qB or mocks): ok true with version+categories
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/downloadclient/test -d '{"name":"sab","kind":"sabnzbd","protocol":"nzb","host":"ftower.lan","port":8080,"api_key":"…","category":"books"}' | jq '{ok,message,details}'
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/downloadclient/test -d '{"name":"qb","kind":"qbittorrent","protocol":"torrent","host":"ftower.lan","port":8080,"username":"…","password":"…","category":"books"}' | jq '{ok,message,details}'
# grab -> queue downloading -> QueueSync -> progress/completed
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/search/grab -d '{"indexer_id":'$ID',"guid":"…","title":"…","book_id":55}' | jq '{status,download_id,download_client}'
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/queue/sync | jq .id ; curl -sS -H "x-api-key: $KEY" "$LR/api/v1/queue/$QID" | jq '{status,stage,progress,size,size_left}'
# failure path (mock Failed): failed + blocklist + download_failed history; manual delete removes from client
curl -sS -H "x-api-key: $KEY" "$LR/api/v1/history?event_type=download_failed&page_size=5" | jq .total
curl -sS -H "x-api-key: $KEY" "$LR/api/v1/blocklist" | jq '.items[]|{hash,reason}'
curl -sS -o /dev/null -w '%{http_code}\n' -H "x-api-key: $KEY" -X DELETE "$LR/api/v1/queue/$QID?remove_from_client=true&delete_files=true"  # 204
# zlib gate: adb absent/offline -> ok:false; automatic search has no zlib results
curl -sS -H "x-api-key: $KEY" -X POST $LR/api/v1/indexer/test -d '{"name":"zl","kind":"zlib_phone"}' | jq '{ok,message,details}'
# no key leakage in any list/detail response
grep -R "$PROWLARR_KEY\|$SAB_KEY\|$QB_PASS" <(curl -sS -H "x-api-key: $KEY" "$LR/api/v1/indexer"; curl -sS -H "x-api-key: $KEY" "$LR/api/v1/downloadclient") || echo clean
```
Pass: steps 1–12 return the stated shapes against real Prowlarr 3.2.1 (read-only) + real SAB/qB or the
mock suite; RSS second pass `queued=0`; `book-acquire-tests/acceptance.py` still PASS/FAIL=0.

## 5. File checklist

```
internal/store/migrations/0002_phase34.sql
internal/store/{blocklist.go(new),queue.go(+BlocklistList/Delete/Match/HistoryReleaseSeen/ListQueueByClients, TitleNorm in BlocklistAdd),seed.go}
internal/indexers/{indexers.go,parse.go,libgen.go,zlibphone.go}
internal/indexers/torznab/{client.go,caps.go,parse.go,testdata/}
internal/search/{score.go,filter.go,engine.go}
internal/downloadclients/{clients.go,sabnzbd.go,qbittorrent.go}
internal/grab/{grab.go,transitions.go,import_wiring.go}
internal/ingest/ingest.go(+IngestOnInbox)
internal/jobs/{handlers.go(engine for SearchMissing/RSSSync),handlers_queue.go,manager.go(+QueueSync),scheduler.go}
internal/api/{search.go,indexer.go(+caps,+import/prowlarr,test details),downloadclient.go(test via package),queue.go(delete/retry,+grab route),blocklist.go(new),command.go(+QueueSync),server.go}
internal/config/config.go(+[ssh] downloads, /config field)
```
Out of scope: Prowlarr app-sync / Readarr shim / Torznab provider (7), library-card borrowing (3b),
Hardcover releases (5), UI (6), notification delivery, Docker.
