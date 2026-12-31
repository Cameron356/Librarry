// Tiny DOM + UI helpers (no framework).

import { ApiError } from './api';

export type Child = Node | string | number | null | undefined | false;
export type Attrs = Record<string, unknown>;

export function append(el: Node, children: unknown[]): void {
  for (const c of children) {
    if (c === null || c === undefined || c === false) continue;
    if (Array.isArray(c)) {
      append(el, c);
    } else if (c instanceof Node) {
      el.appendChild(c);
    } else {
      el.appendChild(document.createTextNode(String(c)));
    }
  }
}

export function h(tag: string, attrs?: Attrs | null, ...children: unknown[]): HTMLElement {
  const el = document.createElement(tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v === null || v === undefined || v === false) continue;
      if (k === 'class' || k === 'className') {
        el.className = String(v);
      } else if (k === 'style' && typeof v === 'object') {
        Object.assign(el.style, v as object);
      } else if (k === 'dataset' && typeof v === 'object') {
        Object.assign(el.dataset, v as object);
      } else if (k.startsWith('on') && typeof v === 'function') {
        el.addEventListener(k.slice(2).toLowerCase(), v as EventListener);
      } else if (k === 'value') {
        (el as HTMLInputElement).value = v === null || v === undefined ? '' : String(v);
      } else if (k === 'checked' || k === 'disabled' || k === 'selected' || k === 'readOnly') {
        (el as unknown as Record<string, boolean>)[k] = !!v;
      } else if (v === true) {
        el.setAttribute(k, '');
      } else {
        el.setAttribute(k, String(v));
      }
    }
  }
  append(el, children);
  return el;
}

export function frag(...children: unknown[]): DocumentFragment {
  const f = document.createDocumentFragment();
  append(f, children);
  return f;
}

export function clear(el: HTMLElement): void {
  while (el.firstChild) el.removeChild(el.firstChild);
}

export function mount(el: HTMLElement, ...children: unknown[]): void {
  clear(el);
  append(el, children);
}

// ---- formatting ----

export function fmtDate(iso?: string | null): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return String(iso);
  return d.toLocaleString(undefined, {
    year: 'numeric',
    month: 'short',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

export function fmtRelative(iso?: string | null): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return String(iso);
  const diff = Date.now() - d.getTime();
  const abs = Math.abs(diff);
  const suffix = diff >= 0 ? 'ago' : 'from now';
  const units: [number, string][] = [
    [60_000, 's'],
    [3_600_000, 'm'],
    [86_400_000, 'h'],
    [2_592_000_000, 'd'],
  ];
  let out = '';
  if (abs < 60_000) return diff >= 0 ? 'just now' : 'in <1m';
  if (abs < 3_600_000) out = `${Math.floor(abs / 60_000)}m`;
  else if (abs < 86_400_000) out = `${Math.floor(abs / 3_600_000)}h`;
  else if (abs < 2_592_000_000) out = `${Math.floor(abs / 86_400_000)}d`;
  else out = `${Math.floor(abs / 2_592_000_000)}mo`;
  void units;
  return `${out} ${suffix}`;
}

export function fmtBytes(n?: number | null): string {
  if (n === null || n === undefined || n <= 0) return '—';
  if (n >= 1 << 30) return `${(n / (1 << 30)).toFixed(2)} GB`;
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1)} KB`;
  return `${n} B`;
}

export function fmtInterval(seconds: number): string {
  if (!seconds) return '—';
  if (seconds >= 86400) return `${+(seconds / 86400).toFixed(2)}d`;
  if (seconds >= 3600) return `${+(seconds / 3600).toFixed(2)}h`;
  if (seconds >= 60) return `${+(seconds / 60).toFixed(2)}m`;
  return `${seconds}s`;
}

export function fmtDuration(ms?: number | null): string {
  if (ms === null || ms === undefined) return '—';
  if (ms < 1000) return `${ms} ms`;
  const s = ms / 1000;
  if (s < 60) return `${s.toFixed(1)} s`;
  const m = Math.floor(s / 60);
  const rem = Math.round(s % 60);
  if (m < 60) return `${m}m ${rem}s`;
  const hrs = Math.floor(m / 60);
  return `${hrs}h ${m % 60}m`;
}

export function fmtUptime(ms?: number | null): string {
  if (!ms || ms < 0) return '—';
  const s = Math.floor(ms / 1000);
  const d = Math.floor(s / 86400);
  const hrs = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  const parts: string[] = [];
  if (d) parts.push(`${d}d`);
  if (hrs) parts.push(`${hrs}h`);
  parts.push(`${m}m`);
  return parts.join(' ');
}

export function pretty(value: unknown): string {
  if (value === undefined) return '';
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

export function summarizeData(data: unknown): string {
  if (!data || typeof data !== 'object') return '';
  const entries = Object.entries(data as Record<string, unknown>);
  const parts: string[] = [];
  for (const [k, v] of entries) {
    if (v === null || v === undefined || v === '') continue;
    let s: string;
    if (typeof v === 'object') s = JSON.stringify(v);
    else s = String(v);
    if (s.length > 60) s = s.slice(0, 57) + '…';
    parts.push(`${k}: ${s}`);
    if (parts.length >= 3) break;
  }
  return parts.join(' · ');
}

// ---- badges / status ----

export type BadgeTone = 'ok' | 'warn' | 'error' | 'info' | 'muted' | 'accent';

export function badge(text: string, tone: BadgeTone = 'muted'): HTMLElement {
  return h('span', { class: `badge badge-${tone}` }, text);
}

export function statusTone(status: string): BadgeTone {
  switch (status) {
    case 'ok':
    case 'succeeded':
    case 'completed':
    case 'imported':
    case 'verified':
    case 'active':
    case 'healthy':
      return 'ok';
    case 'warning':
    case 'queued':
    case 'pending':
    case 'searching':
    case 'downloading':
    case 'importing':
    case 'paused':
    case 'grabbed':
    case 'wanted':
    case 'missing':
    case 'unknown':
    case 'continuing':
      return 'warn';
    case 'error':
    case 'failed':
    case 'cancelled':
    case 'nopick':
    case 'unmonitored':
    case 'login_failed':
    case 'quota_exhausted':
    case 'ended':
      return 'error';
    case 'running':
    case 'new':
    case 'owned':
    case 'borrowed':
      return 'accent';
    case 'ready':
      return 'ok';
    case 'waiting':
    case 'returned':
      return 'muted';
    case 'expired':
      return 'error';
    default:
      return 'muted';
  }
}

export function statusBadge(status: string, label?: string): HTMLElement {
  return badge(label ?? status, statusTone(status));
}

// ---- layout ----

export function pageHeader(title: string, subtitle?: string, ...actions: unknown[]): HTMLElement {
  return h(
    'div',
    { class: 'page-head' },
    h(
      'div',
      { class: 'page-head-text' },
      h('h1', null, title),
      subtitle ? h('p', { class: 'muted' }, subtitle) : null,
    ),
    actions.length ? h('div', { class: 'page-head-actions' }, ...actions) : null,
  );
}

export function card(title?: string, ...children: unknown[]): HTMLElement {
  return h('section', { class: 'card' }, title ? h('h2', { class: 'card-title' }, title) : null, ...children);
}

export function kv(label: string, value: unknown): HTMLElement {
  return h(
    'div',
    { class: 'kv' },
    h('span', { class: 'kv-label' }, label),
    h('span', { class: 'kv-value' }, value instanceof Node ? value : value === null || value === undefined || value === '' ? '—' : String(value)),
  );
}

export function table(
  headers: string[],
  rows: (unknown[] | { cells: unknown[]; class?: string })[],
  opts: { empty?: string; class?: string } = {},
): HTMLElement {
  const thead = h('thead', null, h('tr', null, ...headers.map((t) => h('th', null, t))));
  const tbody = h('tbody');
  if (!rows.length) {
    tbody.appendChild(h('tr', null, h('td', { colspan: String(headers.length), class: 'empty' }, opts.empty ?? 'Nothing here.')));
  }
  for (const r of rows) {
    const cells = Array.isArray(r) ? r : r.cells;
    const cls = Array.isArray(r) ? '' : r.class ?? '';
    tbody.appendChild(
      h(
        'tr',
        { class: cls },
        ...cells.map((c) => h('td', null, c instanceof Node ? c : c === null || c === undefined || c === '' ? '—' : String(c))),
      ),
    );
  }
  return h('div', { class: `table-wrap ${opts.class ?? ''}` }, h('table', { class: 'tbl' }, thead, tbody));
}

export function pager(page: number, pageSize: number, total: number, onPage: (p: number) => void): HTMLElement {
  const pages = Math.max(1, Math.ceil(total / pageSize));
  const from = total === 0 ? 0 : (page - 1) * pageSize + 1;
  const to = Math.min(total, page * pageSize);
  return h(
    'div',
    { class: 'pager' },
    h('span', { class: 'muted' }, total === 0 ? '0 results' : `${from}–${to} of ${total}`),
    h(
      'div',
      { class: 'pager-btns' },
      h('button', { class: 'btn btn-sm', disabled: page <= 1, onClick: () => onPage(page - 1) }, 'Prev'),
      h('span', { class: 'muted' }, `Page ${page} / ${pages}`),
      h('button', { class: 'btn btn-sm', disabled: page >= pages, onClick: () => onPage(page + 1) }, 'Next'),
    ),
  );
}

export function tabs(
  items: { id: string; label: string }[],
  active: string,
  onChange: (id: string) => void,
): HTMLElement {
  return h(
    'div',
    { class: 'tabs', role: 'tablist' },
    ...items.map((it) =>
      h(
        'button',
        {
          class: `tab${it.id === active ? ' active' : ''}`,
          role: 'tab',
          'aria-selected': it.id === active ? 'true' : 'false',
          onClick: () => onChange(it.id),
        },
        it.label,
      ),
    ),
  );
}

// ---- forms ----

export function field(
  label: string,
  input: HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement,
  hint?: string,
): HTMLElement {
  return h('label', { class: 'field' }, h('span', { class: 'field-label' }, label), input, hint ? h('span', { class: 'hint' }, hint) : null);
}

export function textInput(name: string, value = '', attrs: Attrs = {}): HTMLInputElement {
  return h('input', { type: 'text', name, value, autocomplete: 'off', ...attrs }) as HTMLInputElement;
}

export function numberInput(name: string, value: string | number = '', attrs: Attrs = {}): HTMLInputElement {
  return h('input', { type: 'number', name, value: value === null || value === undefined ? '' : String(value), ...attrs }) as HTMLInputElement;
}

export function passwordInput(name: string, value = '', attrs: Attrs = {}): HTMLInputElement {
  return h('input', { type: 'password', name, value, autocomplete: 'new-password', ...attrs }) as HTMLInputElement;
}

export function selectInput(
  name: string,
  options: [string, string][],
  value = '',
  attrs: Attrs = {},
): HTMLSelectElement {
  const sel = h('select', { name, ...attrs }) as HTMLSelectElement;
  for (const [v, label] of options) {
    const opt = document.createElement('option');
    opt.value = v;
    opt.textContent = label;
    if (v === value) opt.selected = true;
    sel.appendChild(opt);
  }
  return sel;
}

export function textareaInput(name: string, value = '', attrs: Attrs = {}): HTMLTextAreaElement {
  const ta = h('textarea', { name, rows: '4', spellcheck: 'false', ...attrs }) as HTMLTextAreaElement;
  ta.value = value;
  return ta;
}

export function checkboxInput(name: string, checked: boolean, attrs: Attrs = {}): HTMLInputElement {
  return h('input', { type: 'checkbox', name, checked, ...attrs }) as HTMLInputElement;
}

export function checkboxField(label: string, name: string, checked: boolean, hint?: string): HTMLElement {
  return h(
    'label',
    { class: 'field field-check' },
    h('span', { class: 'check-row' }, checkboxInput(name, checked), h('span', null, label)),
    hint ? h('span', { class: 'hint' }, hint) : null,
  );
}

/** Collect named form controls: checkboxes -> boolean, numbers -> number|null, others -> string. */
export function formValues(form: HTMLFormElement): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  const els = form.querySelectorAll<HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement>('[name]');
  els.forEach((el) => {
    const name = el.getAttribute('name');
    if (!name) return;
    if (el instanceof HTMLInputElement && el.type === 'checkbox') {
      out[name] = el.checked;
    } else if (el instanceof HTMLInputElement && el.type === 'number') {
      out[name] = el.value === '' ? null : Number(el.value);
    } else {
      out[name] = el.value;
    }
  });
  return out;
}

// ---- feedback: toasts, modal, error box ----

export function toast(message: string, kind: 'info' | 'ok' | 'error' = 'info', timeoutMs = 4500): void {
  const root = document.getElementById('toasts');
  if (!root) return;
  const el = h('div', { class: `toast toast-${kind}` }, message);
  root.appendChild(el);
  window.setTimeout(() => {
    el.classList.add('toast-out');
    window.setTimeout(() => el.remove(), 250);
  }, timeoutMs);
}

export function toastError(err: unknown, prefix?: string): void {
  const msg = formatError(err);
  toast(prefix ? `${prefix}: ${msg}` : msg, 'error', 7000);
}

export function formatError(err: unknown): string {
  if (err instanceof ApiError) {
    let msg = err.message;
    if (err.details !== undefined && err.details !== null && Object.keys(err.details as object).length > 0) {
      const det = JSON.stringify(err.details);
      msg += det.length > 200 ? ` (${det.slice(0, 200)}…)` : ` (${det})`;
    }
    return `${msg} [${err.code}${err.status ? ` ${err.status}` : ''}]`;
  }
  if (err instanceof Error) return err.message;
  return String(err);
}

export function errorBox(err: unknown, retry?: () => void): HTMLElement {
  return h(
    'div',
    { class: 'card error-card' },
    h('h2', { class: 'card-title' }, 'Could not load this view'),
    h('p', null, formatError(err)),
    retry ? h('button', { class: 'btn', onClick: retry }, 'Retry') : null,
  );
}

export function loadingBox(text = 'Loading…'): HTMLElement {
  return h('div', { class: 'loading' }, h('span', { class: 'spinner' }), text);
}

// ---- modal ----

export interface ModalHandle {
  close: () => void;
  overlay: HTMLElement;
}

export function openModal(title: string, body: HTMLElement, opts: { wide?: boolean } = {}): ModalHandle {
  const root = document.getElementById('modal-root');
  const overlay = h('div', { class: 'modal-overlay' });
  const close = () => {
    overlay.remove();
    document.removeEventListener('keydown', onKey);
  };
  const onKey = (e: KeyboardEvent) => {
    if (e.key === 'Escape') close();
  };
  overlay.addEventListener('mousedown', (e) => {
    if (e.target === overlay) close();
  });
  const box = h(
    'div',
    { class: `modal${opts.wide ? ' modal-wide' : ''}`, role: 'dialog', 'aria-modal': 'true' },
    h('div', { class: 'modal-head' }, h('h2', null, title), h('button', { class: 'icon-btn', 'aria-label': 'Close', onClick: close }, '✕')),
    h('div', { class: 'modal-body' }, body),
  );
  overlay.appendChild(box);
  (root ?? document.body).appendChild(overlay);
  document.addEventListener('keydown', onKey);
  return { close, overlay };
}

export function confirmModal(title: string, message: string, confirmLabel = 'Confirm', danger = false): Promise<boolean> {
  return new Promise((resolve) => {
    let done = false;
    const finish = (v: boolean) => {
      if (done) return;
      done = true;
      handle.close();
      resolve(v);
    };
    const body = h(
      'div',
      null,
      h('p', null, message),
      h(
        'div',
        { class: 'modal-actions' },
        h('button', { class: 'btn', onClick: () => finish(false) }, 'Cancel'),
        h('button', { class: `btn ${danger ? 'btn-danger' : 'btn-primary'}`, onClick: () => finish(true) }, confirmLabel),
      ),
    );
    const handle = openModal(title, body);
    // resolve false if the modal is dismissed by backdrop/escape/close button
    const observer = new MutationObserver(() => {
      if (!document.body.contains(handle.overlay)) {
        observer.disconnect();
        if (!done) {
          done = true;
          resolve(false);
        }
      }
    });
    observer.observe(document.body, { childList: true });
  });
}

export function spinnerButton(label: string, onClick: (btn: HTMLButtonElement) => Promise<void>, cls = 'btn'): HTMLButtonElement {
  const btn = h('button', { class: cls }, label) as HTMLButtonElement;
  btn.addEventListener('click', async () => {
    if (btn.disabled) return;
    const old = btn.textContent;
    btn.disabled = true;
    btn.textContent = 'Working…';
    try {
      await onClick(btn);
    } finally {
      btn.disabled = false;
      btn.textContent = old ?? label;
    }
  });
  return btn;
}

export function pre(value: unknown): HTMLElement {
  return h('pre', { class: 'pre' }, typeof value === 'string' ? value : pretty(value));
}

export function jsonBlock(value: unknown): HTMLElement {
  return pre(value);
}
