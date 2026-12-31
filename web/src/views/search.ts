// Search view: interactive search (POST /search/interactive), quick search (GET /search),
// and grab (POST /search/grab).

import { apiGet, apiPost, ApiError, type QueryValue } from '../api';
import {
  badge,
  card,
  checkboxInput,
  confirmModal,
  errorBox,
  fmtBytes,
  h,
  loadingBox,
  mount,
  numberInput,
  pageHeader,
  pre,
  selectInput,
  table,
  textInput,
  toast,
  toastError,
} from '../dom';
import { type RouteContext } from '../router';
import { isAdmin } from '../session';
import type { InteractiveSearchResponse, QueueItem, SearchHit, SearchResponse } from '../types';

type Mode = 'interactive' | 'quick';

export function searchView(ctx: RouteContext): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const admin = isAdmin();

  const state = {
    q: ctx.query.get('q') ?? '',
    author: ctx.query.get('author') ?? '',
    seriesId: ctx.query.get('series_id') ? Number(ctx.query.get('series_id')) : null,
    bookId: ctx.query.get('book_id') ? Number(ctx.query.get('book_id')) : null,
    limit: Number(ctx.query.get('limit') ?? '25') || 25,
    mode: (ctx.query.get('mode') === 'quick' ? 'quick' : 'interactive') as Mode,
    force: false,
    lastGrab: null as QueueItem | null,
  };

  const qInput = textInput('q', state.q, { placeholder: 'Title, author, series…', type: 'search' });
  const authorInput = textInput('author', state.author, { placeholder: 'Author (optional)' });
  const limitInput = numberInput('limit', state.limit, { min: 1, max: 250, step: 1 });
  const modeSel = selectInput(
    'mode',
    [
      ['interactive', 'Interactive (POST /search/interactive)'],
      ['quick', 'Quick (GET /search)'],
    ],
    state.mode,
  );
  const forceCb = checkboxInput('force', state.force);
  forceCb.disabled = !admin;
  let lastRender: (() => void) | null = null;
  forceCb.addEventListener('change', () => {
    state.force = forceCb.checked;
    if (lastRender) lastRender();
  });

  const scopeBox = h('div', { class: 'scope-row' });
  const renderScope = () => {
    scopeBox.replaceChildren();
    if (state.seriesId !== null) {
      scopeBox.appendChild(
        h(
          'span',
          { class: 'chip' },
          `series #${state.seriesId}`,
          h('button', { class: 'chip-x', title: 'Remove scope', onClick: () => { state.seriesId = null; renderScope(); } }, '✕'),
        ),
      );
    }
    if (state.bookId !== null) {
      scopeBox.appendChild(
        h(
          'span',
          { class: 'chip' },
          `book #${state.bookId}`,
          h('button', { class: 'chip-x', title: 'Remove scope', onClick: () => { state.bookId = null; renderScope(); } }, '✕'),
        ),
      );
    }
  };

  const resultsBox = h('div');
  const formMsg = h('div', { class: 'form-msg' });

  const canSearch = () => qInput.value.trim() !== '' || authorInput.value.trim() !== '' || state.seriesId !== null || state.bookId !== null;

  const runSearch = async () => {
    formMsg.replaceChildren();
    if (!canSearch()) {
      formMsg.replaceChildren(h('div', { class: 'alert alert-warn' }, 'Enter a query, or scope the search to a series/book.'));
      return;
    }
    state.q = qInput.value.trim();
    state.author = authorInput.value.trim();
    state.limit = Math.min(250, Math.max(1, Number(limitInput.value) || 25));
    state.mode = modeSel.value as Mode;

    mount(resultsBox, loadingBox('Searching indexers — this can take a few seconds…'));
    try {
      if (state.mode === 'interactive') {
        const body: Record<string, unknown> = { query: state.q, limit: state.limit };
        if (state.author) body.author = state.author;
        if (state.seriesId !== null) body.series_id = state.seriesId;
        if (state.bookId !== null) body.book_id = state.bookId;
        const res = await apiPost<InteractiveSearchResponse>('/search/interactive', body);
        lastRender = () => mount(resultsBox, renderInteractive(res, grabHandler, () => state.force));
        lastRender();
      } else {
        const query: Record<string, QueryValue> = { q: state.q, limit: state.limit };
        if (state.author) query.author = state.author;
        if (state.seriesId !== null) query.series_id = state.seriesId;
        if (state.bookId !== null) query.book_id = state.bookId;
        const res = await apiGet<SearchResponse>('/search', query);
        lastRender = () => mount(resultsBox, renderQuick(res, grabHandler, () => state.force));
        lastRender();
      }
    } catch (err) {
      mount(resultsBox, errorBox(err, runSearch));
    }
  };

  const grabHandler = async (hit: SearchHit) => {
    const flags: string[] = [];
    if (hit.owned) flags.push('owned');
    if (hit.blocklisted) flags.push('blocklisted');
    if (hit.reject_reasons?.length) flags.push(`rejected: ${hit.reject_reasons.join(', ')}`);
    const yes = await confirmModal(
      'Grab release',
      `Grab "${hit.title}" from ${hit.indexer || hit.source || 'indexer'}${hit.format ? ` (${hit.format}${hit.size ? `, ${hit.size}` : ''})` : ''}?` +
        (flags.length ? ` Flags: ${flags.join('; ')}.` : '') +
        (state.force ? ' Force grab is enabled.' : ''),
      'Grab',
    );
    if (!yes) return;
    const payload: Record<string, unknown> = {
      indexer_id: hit.indexer_id,
      guid: hit.guid,
      title: hit.title,
      author: hit.author || '',
      format: hit.format || hit.ext || '',
      protocol: hit.protocol || '',
      info_hash: hit.info_hash || hit.infohash || '',
      magnet_url: hit.magnet_url || '',
      size_bytes: hit.size_bytes || 0,
      force: state.force,
    };
    if (state.q) payload.query = state.q;
    if (state.bookId !== null) payload.book_id = state.bookId;
    if (state.seriesId !== null) payload.series_id = state.seriesId;
    try {
      const queueItem = await apiPost<QueueItem>('/search/grab', payload);
      state.lastGrab = queueItem;
      toast(
        queueItem.deduplicated
          ? `Already tracked in queue #${queueItem.id}`
          : `Grabbed → queue #${queueItem.id} (${queueItem.status})`,
        'ok',
      );
      const banner = resultsBox.querySelector('.grab-banner');
      const newBanner = grabBanner();
      if (banner) banner.replaceWith(newBanner);
      else resultsBox.prepend(newBanner);
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        const code = (err.details as Record<string, unknown> | undefined)?.code;
        if (code === 'blocklisted' || code === 'owned') {
          toast(`Grab refused: ${err.message}. Tick "Force grab" to override.`, 'error', 8000);
          return;
        }
      }
      toastError(err, 'Grab failed');
    }
  };

  const grabBanner = (): HTMLElement => {
    const g = state.lastGrab;
    if (!g) return h('div');
    return h(
      'div',
      { class: 'alert alert-ok grab-banner' },
      `Last grab: queue #${g.id} — "${g.title}" (${g.status}${g.stage ? `/${g.stage}` : ''}) `,
      h('a', { href: '#/queue' }, 'Open queue →'),
    );
  };

  const searchBtn = h('button', { class: 'btn btn-primary', type: 'submit' }, 'Search');
  const form = h(
    'form',
    {
      class: 'stack',
      onSubmit: (e: Event) => {
        e.preventDefault();
        void runSearch();
      },
    },
    h('div', { class: 'filters' }, h('div', { class: 'filter-grow' }, qInput), h('div', { class: 'filter-author' }, authorInput)),
    h(
      'div',
      { class: 'filters' },
      h('label', { class: 'field field-inline' }, h('span', { class: 'field-label' }, 'Limit'), limitInput),
      h('label', { class: 'field field-inline' }, h('span', { class: 'field-label' }, 'Mode'), modeSel),
      h('label', { class: 'field field-inline-inline' }, forceCb, h('span', null, 'Force grab (override blocklist / owned)')),
      h('div', { class: 'filter-grow' }),
      searchBtn,
    ),
    scopeBox,
    formMsg,
  );

  root.append(
    pageHeader('Search', 'Find releases across indexers and grab one into the queue'),
    card('Query', form),
    resultsBox,
    h('p', { class: 'muted small' }, admin ? 'Grabbing requires the admin role.' : 'You can search but not grab (admin role required).'),
  );
  renderScope();
  if (state.q || state.author || state.seriesId !== null || state.bookId !== null) {
    void runSearch();
  } else {
    mount(resultsBox, h('p', { class: 'muted' }, 'Enter a query to search. Tip: open a series or book and use "Interactive search" to scope results.'));
  }
  return root;
}

function hitRow(hit: SearchHit, admin: boolean, force: boolean, onGrab: (h: SearchHit) => void): unknown[] {
  const subBits: string[] = [];
  if (hit.author) subBits.push(hit.author);
  if (hit.year) subBits.push(String(hit.year));
  if (hit.lang) subBits.push(hit.lang);
  const titleCell = h(
    'div',
    { class: 'hit-title' },
    h('strong', null, hit.title || '(untitled)'),
    h('div', { class: 'muted small' }, subBits.join(' · ')),
    hit.info_url && /^https?:\/\//i.test(hit.info_url)
      ? h('a', { href: hit.info_url, target: '_blank', rel: 'noopener noreferrer', class: 'small' }, 'info ↗')
      : null,
  );
  const flags = h(
    'div',
    { class: 'badges' },
    hit.canGrab ? badge('can grab', 'ok') : badge('no grab', 'warn'),
    hit.owned ? badge('owned', 'muted') : null,
    hit.blocklisted ? badge('blocklisted', 'error') : null,
    ...(hit.reject_reasons ?? []).map((r) => badge(r, 'warn')),
    ...(hit.also_on ?? []).map((a) => badge(`also on ${a}`, 'muted')),
  );
  const grabDisabled = !admin || !(hit.canGrab || force);
  const grabBtn = h(
    'button',
    {
      class: 'btn btn-sm btn-primary',
      disabled: grabDisabled,
      title: !admin ? 'Admin role required' : !hit.canGrab && !force ? 'Rejected by filters — enable Force grab to override' : 'Grab this release',
      onClick: () => onGrab(hit),
    },
    'Grab',
  );
  return [
    titleCell,
    h(
      'div',
      null,
      h('div', null, hit.indexer || hit.source || '—'),
      h('div', { class: 'badges' }, hit.protocol ? badge(hit.protocol, 'muted') : null, hit.kind ? badge(hit.kind, 'muted') : null),
    ),
    badge((hit.format || hit.ext || '—').toUpperCase(), 'accent'),
    h('span', { title: `${hit.size_bytes ?? 0} bytes` }, hit.size || fmtBytes(hit.size_bytes)),
    h(
      'span',
      { title: `recall ${hit.recall ?? 0} · precision ${hit.precision ?? 0}` },
      `${(hit.score ?? 0).toFixed(2)}`,
    ),
    flags,
    grabBtn,
  ];
}

const HIT_HEADERS = ['Release', 'Source', 'Format', 'Size', 'Score', 'Flags', ''];

function renderInteractive(res: InteractiveSearchResponse, onGrab: (h: SearchHit) => void, forceNow: () => boolean): HTMLElement {
  const admin = isAdmin();
  const groups = Object.entries(res.results ?? {});
  const errors = res.errors ?? [];
  const total = groups.reduce((n, [, arr]) => n + (arr?.length ?? 0), 0);
  const out = h(
    'div',
    null,
    h(
      'div',
      { class: 'result-summary' },
      h('span', { class: 'muted' }, `Query: "${res.query ?? ''}" · ${total} result${total === 1 ? '' : 's'} across ${groups.length} source${groups.length === 1 ? '' : 's'}`),
      res.elapsed_ms ? h('span', { class: 'muted' }, ` · ${res.elapsed_ms} ms`) : null,
    ),
  );
  for (const e of errors) {
    out.appendChild(h('div', { class: 'alert alert-warn' }, `${e.indexer ?? 'indexer'}: ${e.message}`));
  }
  if (!groups.length) {
    out.appendChild(h('div', { class: 'card' }, h('p', { class: 'muted' }, 'No results. Check that indexers are enabled in Settings → Indexers.')));
  }
  for (const [source, hits] of groups) {
    const rows = (hits ?? []).map((hit) => hitRow(hit, admin, forceNow(), onGrab));
    out.appendChild(
      card(
        `${source} — ${hits?.length ?? 0} result${hits?.length === 1 ? '' : 's'}`,
        table(HIT_HEADERS, rows, { empty: 'No results from this source.' }),
      ),
    );
  }
  if (res.lending && Array.isArray(res.lending.items) && res.lending.items.length) {
    out.appendChild(card('Lending', pre(res.lending.items)));
  }
  return out;
}

function renderQuick(res: SearchResponse, onGrab: (h: SearchHit) => void, forceNow: () => boolean): HTMLElement {
  const admin = isAdmin();
  const results = res.results ?? [];
  const out = h(
    'div',
    null,
    h(
      'div',
      { class: 'result-summary' },
      h('span', { class: 'muted' }, `Query: "${res.query ?? ''}" · ${results.length} result${results.length === 1 ? '' : 's'}`),
      res.elapsed_ms ? h('span', { class: 'muted' }, ` · ${res.elapsed_ms} ms`) : null,
      h(
        'span',
        { class: 'badges' },
        ...(res.sources_used ?? []).map((s) => badge(s, 'info')),
      ),
    ),
  );
  for (const e of res.errors ?? []) {
    out.appendChild(h('div', { class: 'alert alert-warn' }, `${e.indexer ?? 'indexer'}: ${e.message}`));
  }
  const rows = results
    .slice()
    .sort((a, b) => (b.score ?? 0) - (a.score ?? 0))
    .map((hit) => hitRow(hit, admin, forceNow(), onGrab));
  out.appendChild(
    card(
      'Results (GET /search)',
      table(HIT_HEADERS, rows, { empty: 'No results.' }),
    ),
  );
  return out;
}
