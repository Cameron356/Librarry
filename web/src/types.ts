// Shared response shapes for the Librarry API (subset used by the UI).

export interface Me {
  auth_kind: 'session' | 'apikey' | string;
  user: {
    id: number;
    username: string;
    email?: string;
    role: string;
    auth_source?: string;
  };
  oidc?: { enabled: boolean; issuer_url?: string };
}

export interface Series {
  id: number;
  name: string;
  author: string;
  author_id?: number;
  monitored: boolean;
  last_num: number | null;
  match: string[];
  query: string;
  status: string;
  meta_ref: string;
  library_relpath: string;
  kavita_series_id?: number;
  kavita_library_id?: number;
  kavita_volume_count: number;
  sources: string[];
  last_refreshed_at?: string | null;
  hardcover_id?: number;
  is_completed?: boolean;
  added_at: string;
  updated_at: string;
  book_count: number;
  owned_count: number;
  missing_count: number;
  books?: Book[];
}

export interface Book {
  id: number;
  series_id: number | null;
  series?: string;
  series_index: number | null;
  series_index_raw: string;
  title: string;
  title_norm?: string;
  author: string;
  year: number | null;
  isbn: string;
  language: string;
  monitored: boolean;
  status: string;
  meta_ref?: string;
  cover_url?: string;
  description?: string;
  sources?: string[];
  added_at: string;
  updated_at: string;
  files?: BookFile[];
  editions?: Edition[];
  queue?: { id: number; status: string; stage: string; verified: boolean; reason: string } | null;
  history?: HistoryItem[];
}

export interface BookFile {
  id: number;
  path: string;
  relpath: string;
  format: string;
  size: number | null;
  page_count: number | null;
  verified: boolean;
  exists: boolean;
  kavita_mediafile_id?: number;
  kavita_pages?: number;
}

export interface Edition {
  id: number;
  format: string;
  title: string;
  isbn13: string;
  isbn10: string;
  publisher: string;
  published_year: number | null;
  pages: number | null;
  language: string;
  source: string;
  source_id?: string;
  cover_url?: string;
}

export interface QueueItem {
  id: number;
  book_id: number | null;
  book?: { id: number; series?: string; series_index?: number | null; title: string; author: string };
  series: string;
  num: string;
  title: string;
  author: string;
  status: string;
  stage: string;
  verified: boolean;
  progress: number | null;
  size: number | null;
  size_left: number | null;
  source: string;
  download_client?: string;
  download_id: string;
  candidate_md5: string;
  attempts: number;
  reason: string;
  retry_after?: string | null;
  added_at: string;
  updated_at: string;
  // detail-only fields
  failed_stage?: string;
  query?: string;
  file?: string;
  ext?: string;
  local_path?: string;
  library_path?: string;
  pages?: number | null;
  mediaerrors?: number | null;
  pick?: unknown;
  queries?: unknown;
  candidates?: unknown;
  metadata_enrichment?: unknown;
  deduplicated?: boolean;
}

export interface HistoryItem {
  id: number;
  book_id: number | null;
  series_id: number | null;
  series: string;
  title: string;
  num: string;
  event_type: string;
  source: string;
  download_id: string;
  data: Record<string, unknown>;
  occurred_at: string;
}

export interface BookRequest {
  id: number;
  user_id: number;
  username?: string;
  title: string;
  author: string;
  isbn: string;
  year: number | null;
  note: string;
  status: string;
  book_id: number | null;
  series_id: number | null;
  decided_by: number | null;
  decided_at: string | null;
  created_at: string;
  updated_at: string;
  book_status?: string;
  has_file?: boolean;
}

export interface LookupResult {
  title: string;
  author: string;
  year: number | string | null;
  isbn: string;
  language?: string;
  publisher?: string;
  pages?: number | null;
  cover_url?: string;
  description?: string;
  source?: string;
  source_id?: string;
  edition_count?: number | null;
}

export interface LookupResponse {
  query: string;
  results: LookupResult[];
  note?: string;
}

export interface WantedMissingItem {
  book_id: number;
  series_id: number | null;
  series: string;
  series_index: number | null;
  title: string;
  author: string;
  status: string;
  reason: string;
  added_at: string;
}

export interface WantedCutoffItem {
  book_id: number;
  series: string;
  series_index: number | null;
  title: string;
  current: { format: string; pages: number | null; mediaerrors: number | null };
  reason: string;
}

export interface CalendarItem {
  book_id: number;
  series_id: number;
  series: string;
  series_index: number | null;
  series_index_raw: string;
  title: string;
  author: string;
  status: string;
  sources: string[];
  added_at: string;
  kind?: string;
}

export interface SearchHit {
  id: string;
  indexer_id: number;
  indexer: string;
  kind?: string;
  protocol: string;
  title: string;
  author: string;
  year: number;
  format: string;
  ext: string;
  lang?: string;
  size: string;
  size_bytes: number;
  source: string;
  md5?: string;
  infohash?: string;
  info_hash?: string;
  categories?: number[];
  publish_date?: string | null;
  info_url?: string;
  guid: string;
  score: number;
  recall: number;
  precision: number;
  blocklisted: boolean;
  owned: boolean;
  canGrab: boolean;
  reject_reasons: string[];
  also_on?: string[];
  magnet_url?: string;
  download_id?: string;
}

export interface SearchResponse {
  query: string;
  results: SearchHit[];
  sources_used: string[];
  errors: { indexer?: string; indexer_id?: number; message: string }[];
  elapsed_ms?: number;
}

export interface InteractiveSearchResponse {
  query: string;
  book_id?: number;
  results: Record<string, SearchHit[]>;
  lending?: { items: unknown[]; errors?: unknown[] };
  errors?: { indexer?: string; indexer_id?: number; message: string }[];
  elapsed_ms?: number;
}

export interface Loan {
  id: number;
  source: string;
  credential_id: number | null;
  credential_label: string;
  book_id: number | null;
  library_key: string;
  card_id: string;
  title_id: string;
  external_id: string;
  title: string;
  author: string;
  series: string;
  format: string;
  format_requested: string;
  state: string;
  borrowed_at: string;
  expires_at: string | null;
  returned_at: string | null;
  imported_at: string | null;
  auto_return: boolean;
  renewed_count: number;
  hold_id: string;
  last_error: string;
  data: Record<string, unknown>;
}

export interface Hold {
  id: number;
  source: string;
  credential_id: number | null;
  credential_label: string;
  book_id: number | null;
  library_key: string;
  card_id: string;
  title_id: string;
  hold_id: string;
  title: string;
  author: string;
  format: string;
  state: string;
  position: number | null;
  wait_days: number | null;
  placed_at: string;
  ready_at: string | null;
  borrowed_at: string | null;
  cancelled_at: string | null;
  last_synced_at: string | null;
  data: Record<string, unknown>;
}

export interface QuotaRow {
  credential_id: number | null;
  source: string;
  day: string;
  used: number;
  limit: number;
  remaining: number;
}

export interface Indexer {
  id: number;
  name: string;
  kind: string;
  url: string;
  api_key: string;
  api_path: string;
  categories: number[];
  priority: number;
  enabled: boolean;
  enable_automatic_search: boolean;
  enable_interactive_search: boolean;
  extra: Record<string, unknown>;
  last_test_at: string | null;
  last_test_ok: boolean | null;
  last_test_message: string;
}

export interface DownloadClient {
  id: number;
  name: string;
  kind: string;
  protocol: string;
  host: string;
  port: number | null;
  use_ssl: boolean;
  url_base: string;
  username: string;
  password: string;
  api_key: string;
  category: string;
  priority: number;
  enabled: boolean;
  extra: Record<string, unknown>;
  last_test_at: string | null;
  last_test_ok: boolean | null;
  last_test_message: string;
}

export interface Credential {
  id: number;
  kind: string;
  label: string;
  settings: Record<string, unknown>;
  secret_fields: string[];
  secret_mask: string;
  secret_set: boolean;
  status: string;
  status_message: string;
  quota: { limit?: number; used?: number; day?: string } | null;
  priority: number;
  enabled: boolean;
  last_test_at: string | null;
  last_test_ok: boolean | null;
}

export interface SourceField {
  name: string;
  type: string;
  required?: boolean;
  secret?: boolean;
  help?: string;
  default?: unknown;
}

export interface SourceDef {
  kind: string;
  label: string;
  description: string;
  fields: SourceField[];
  capabilities: string[];
  implemented: boolean;
  usable: boolean;
  credential_id: number | null;
  reason: string;
}

export interface NotificationSettings {
  enabled: boolean;
  webhook_url: string;
  webhook_set: boolean;
  on_grab: boolean;
  on_import: boolean;
  on_failure: boolean;
  on_health: boolean;
}

export interface NotificationEvent {
  id: number;
  event: string;
  title: string;
  message: string;
  data: unknown;
  status: string;
  channel: string;
  created_at: string;
}

export interface SystemStatus {
  version: string;
  commit: string;
  build_date: string;
  started_at: string;
  uptime_ms: number;
  os: string;
  arch: string;
  database: { path: string; schema_version: number; ok: boolean; size_bytes: number; wal: boolean };
  counts: Record<string, number>;
  config_file: string;
  backend: string;
  scheduler: {
    enabled: boolean;
    jobs: { name: string; interval_seconds: number; last_run_at: string | null; next_run_at: string }[];
  };
  auth: { mode: string; users: number; api_keys: number };
  health: { status: string; errors: string[]; warnings: string[] };
}

export interface HealthCheck {
  name: string;
  status: string;
  message: string;
  elapsed_ms: number;
  required: boolean;
}

export interface HealthResponse {
  status: string;
  version: string;
  checked_at?: string;
  checks?: HealthCheck[];
}

export interface TestResult {
  ok: boolean;
  message: string;
  elapsed_ms?: number;
  details?: Record<string, unknown>;
}
