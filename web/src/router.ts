// Minimal hash-based router.
// Routes look like '/series/:id'; the hash may carry a query string ('#/search?q=foo').

export interface RouteContext {
  path: string;
  segments: string[];
  params: Record<string, string>;
  query: URLSearchParams;
}

export interface RouteDef {
  pattern: string;
  handler: (ctx: RouteContext) => HTMLElement | Promise<HTMLElement>;
}

export function parseHash(hash: string): { path: string; query: URLSearchParams } {
  let raw = hash.startsWith('#') ? hash.slice(1) : hash;
  if (!raw.startsWith('/')) raw = '/' + raw;
  const qIdx = raw.indexOf('?');
  const path = (qIdx >= 0 ? raw.slice(0, qIdx) : raw) || '/';
  const query = new URLSearchParams(qIdx >= 0 ? raw.slice(qIdx + 1) : '');
  return { path, query };
}

export function matchRoute(defs: RouteDef[], path: string): { def: RouteDef; segments: string[]; params: Record<string, string> } | null {
  const segments = path.split('/').filter((s) => s.length > 0);
  for (const def of defs) {
    const patSegs = def.pattern.split('/').filter((s) => s.length > 0);
    if (patSegs.length !== segments.length) continue;
    const params: Record<string, string> = {};
    let ok = true;
    for (let i = 0; i < patSegs.length; i++) {
      const p = patSegs[i];
      if (p.startsWith(':')) {
        params[p.slice(1)] = decodeURIComponent(segments[i]);
      } else if (p !== segments[i]) {
        ok = false;
        break;
      }
    }
    if (ok) return { def, segments, params };
  }
  return null;
}

export function navigate(path: string, replace = false): void {
  const target = '#' + (path.startsWith('/') ? path : '/' + path);
  if (replace) {
    const url = window.location.pathname + window.location.search + target;
    window.history.replaceState(null, '', url);
    window.dispatchEvent(new HashChangeEvent('hashchange'));
  } else if (window.location.hash !== target) {
    window.location.hash = target;
  }
}

export function buildQuery(params: Record<string, string | number | boolean | undefined | null>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === '') continue;
    q.set(k, String(v));
  }
  const s = q.toString();
  return s ? `?${s}` : '';
}

export function link(href: string, ...children: unknown[]): HTMLElement {
  const a = document.createElement('a');
  a.href = href.startsWith('#') ? href : '#' + href;
  for (const c of children) {
    if (c === null || c === undefined || c === false) continue;
    if (c instanceof Node) a.appendChild(c);
    else a.appendChild(document.createTextNode(String(c)));
  }
  return a;
}
