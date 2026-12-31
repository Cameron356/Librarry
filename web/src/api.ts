// Fetch wrapper for the Librarry /api/v1 API.
// - Resolves the API base relative to the page (works at / and under api.base_path).
// - Sends x-api-key when an API key is stored, otherwise relies on the session cookie.
// - Parses the error envelope: {"error": {"code","message","status","details","request_id"}}.

export class ApiError extends Error {
  status: number;
  code: string;
  details?: unknown;
  requestId?: string;

  constructor(status: number, code: string, message: string, details?: unknown, requestId?: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.details = details;
    this.requestId = requestId;
  }
}

const KEY_STORAGE = 'librarry.api_key';

export function getApiKey(): string | null {
  try {
    return localStorage.getItem(KEY_STORAGE);
  } catch {
    return null;
  }
}

export function setApiKey(key: string | null): void {
  try {
    if (key) localStorage.setItem(KEY_STORAGE, key);
    else localStorage.removeItem(KEY_STORAGE);
  } catch {
    /* private mode: ignore */
  }
}

function apiBase(): string {
  // document.baseURI is the page URL; resolving 'api/v1' against it keeps any
  // mount prefix (e.g. https://host/librarry/ -> /librarry/api/v1).
  const base = new URL('api/v1', document.baseURI);
  return base.pathname.replace(/\/+$/, '');
}

export type QueryValue = string | number | boolean | undefined | null;

export interface RequestOptions {
  method?: string;
  body?: unknown;
  query?: Record<string, QueryValue>;
}

export async function api<T = unknown>(path: string, opts: RequestOptions = {}): Promise<T> {
  const url = new URL(apiBase() + (path.startsWith('/') ? path : '/' + path), window.location.origin);
  if (opts.query) {
    for (const [k, v] of Object.entries(opts.query)) {
      if (v === undefined || v === null || v === '') continue;
      url.searchParams.set(k, String(v));
    }
  }
  const headers: Record<string, string> = { Accept: 'application/json' };
  const key = getApiKey();
  if (key) headers['x-api-key'] = key;

  let body: BodyInit | undefined;
  if (opts.body !== undefined) {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(opts.body);
  }

  let resp: Response;
  try {
    resp = await fetch(url.toString(), {
      method: opts.method ?? (opts.body !== undefined ? 'POST' : 'GET'),
      headers,
      body,
      credentials: 'same-origin',
      cache: 'no-store',
    });
  } catch (e) {
    throw new ApiError(0, 'network_error', 'Could not reach the Librarry server.');
  }

  if (resp.status === 204) return undefined as T;

  const text = await resp.text();
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }

  if (!resp.ok) {
    const env = (data && typeof data === 'object' ? (data as Record<string, unknown>).error : null) as
      | Record<string, unknown>
      | null;
    const err = new ApiError(
      resp.status,
      typeof env?.code === 'string' ? env.code : `http_${resp.status}`,
      typeof env?.message === 'string' && env.message ? env.message : `Request failed (HTTP ${resp.status})`,
      env?.details,
      typeof env?.request_id === 'string' ? env.request_id : undefined,
    );
    if (resp.status === 401 && path !== '/auth/login') {
      window.dispatchEvent(new CustomEvent('librarry:unauthorized'));
    }
    throw err;
  }

  return data as T;
}

export function apiGet<T = unknown>(path: string, query?: Record<string, QueryValue>): Promise<T> {
  return api<T>(path, { query });
}

export function apiPost<T = unknown>(path: string, body?: unknown, query?: Record<string, QueryValue>): Promise<T> {
  return api<T>(path, { method: 'POST', body: body ?? {}, query });
}

export function apiPut<T = unknown>(path: string, body: unknown): Promise<T> {
  return api<T>(path, { method: 'PUT', body });
}

export function apiPatch<T = unknown>(path: string, body: unknown): Promise<T> {
  return api<T>(path, { method: 'PATCH', body });
}

export function apiDelete<T = unknown>(path: string, query?: Record<string, QueryValue>): Promise<T> {
  return api<T>(path, { method: 'DELETE', query });
}

export interface Collection<T> {
  page: number;
  page_size: number;
  total: number;
  items: T[];
}

export interface Job {
  id: number;
  name: string;
  status: string;
  series_id?: number | null;
  book_id?: number | null;
  args?: Record<string, unknown>;
  priority?: number;
  attempts?: number;
  max_attempts?: number;
  scheduled_for?: string | null;
  started_at?: string | null;
  finished_at?: string | null;
  duration_ms?: number | null;
  trigger?: string;
  message?: string;
  result?: unknown;
  log?: string;
  deduplicated?: boolean;
  created_at?: string;
  updated_at?: string;
}
