// Wanted: missing and cutoff tabs.

import { apiGet, type Collection } from '../api';
import {
  badge,
  card,
  checkboxField,
  errorBox,
  h,
  loadingBox,
  mount,
  pageHeader,
  pager,
  statusBadge,
  table,
  tabs,
  textInput,
  } from '../dom';
import { buildQuery, link, type RouteContext } from '../router';
import type { WantedCutoffItem, WantedMissingItem } from '../types';

export function wantedView(ctx: RouteContext): HTMLElement {
  const root = h('div', { class: 'view-body' });
  let tab: 'missing' | 'cutoff' = ctx.params.tab === 'cutoff' ? 'cutoff' : 'missing';
  const state = {
    series: ctx.query.get('series') ?? '',
    monitored: ctx.query.get('monitored') !== 'false',
    page: Math.max(1, Number(ctx.query.get('page') ?? '1') || 1),
    pageSize: 50,
  };
  const content = h('div');
  const tabsBox = h('div');
  const filtersBox = h('div');

  const renderTabs = () => {
    tabsBox.replaceChildren(
      tabs(
        [
          { id: 'missing', label: 'Missing' },
          { id: 'cutoff', label: 'Cutoff unmet' },
        ],
        tab,
        (id) => {
          tab = id === 'cutoff' ? 'cutoff' : 'missing';
          state.page = 1;
          renderTabs();
          renderFilters();
          void load();
        },
      ),
    );
  };

  const seriesInput = textInput('series', state.series, { placeholder: 'Series name or id…', type: 'search' });
  let monCb: HTMLInputElement | null = null;

  const renderFilters = () => {
    monCb = null;
    const parts: HTMLElement[] = [seriesInput];
    if (tab === 'missing') {
      const wrap = checkboxField('Only monitored series', 'monitored', state.monitored);
      monCb = wrap.querySelector('input[type=checkbox]');
      parts.push(wrap);
    }
    parts.push(
      h(
        'button',
        {
          class: 'btn btn-primary',
          onClick: () => {
            state.series = seriesInput.value.trim();
            state.page = 1;
            if (monCb) state.monitored = monCb.checked;
            void load();
          },
        },
        'Apply',
      ),
    );
    filtersBox.replaceChildren(h('div', { class: 'filters' }, ...parts));
  };
  seriesInput.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      state.series = seriesInput.value.trim();
      state.page = 1;
      void load();
    }
  });

  const load = async () => {
    mount(content, loadingBox());
    try {
      if (tab === 'missing') {
        const res = await apiGet<Collection<WantedMissingItem>>('/wanted/missing', {
          series: state.series,
          monitored: state.monitored ? 'true' : 'false',
          page: state.page,
          page_size: state.pageSize,
        });
        mount(content, renderMissing(res, (p) => { state.page = p; void load(); }));
      } else {
        const res = await apiGet<Collection<WantedCutoffItem>>('/wanted/cutoff', {
          series: state.series,
          page: state.page,
          page_size: state.pageSize,
        });
        mount(content, renderCutoff(res, (p) => { state.page = p; void load(); }));
      }
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };

  root.append(
    pageHeader('Wanted', 'Books that are missing or fail the quality cutoff', h('button', { class: 'btn', onClick: load }, 'Refresh')),
    tabsBox,
    card(undefined, filtersBox),
    content,
  );
  renderTabs();
  renderFilters();
  void load();
  return root;
}

function renderMissing(res: Collection<WantedMissingItem>, onPage: (p: number) => void): HTMLElement {
  const rows = (res.items ?? []).map((it) => [
    link(`/book/${it.book_id}`, it.title),
    it.series || '—',
    it.series_index !== null && it.series_index !== undefined ? String(it.series_index) : '—',
    it.author || '—',
    statusBadge(it.status),
    h('span', { class: 'truncate', title: it.reason ?? '' }, it.reason || '—'),
    link(`/search${buildQuery({ book_id: it.book_id })}`, 'Search'),
  ]);
  return h(
    'div',
    null,
    table(['Title', 'Series', '#', 'Author', 'Status', 'Reason', ''], rows, {
      empty: 'Nothing missing for this filter.',
    }),
    pager(res.page ?? 1, res.page_size ?? 50, res.total ?? 0, onPage),
  );
}

function renderCutoff(res: Collection<WantedCutoffItem>, onPage: (p: number) => void): HTMLElement {
  const rows = (res.items ?? []).map((it) => [
    link(`/book/${it.book_id}`, it.title),
    it.series || '—',
    it.series_index !== null && it.series_index !== undefined ? String(it.series_index) : '—',
    badge(it.current?.format || '—', 'muted'),
    it.current?.pages ?? '—',
    it.current?.mediaerrors ?? '—',
    statusBadge(it.reason, it.reason),
    link(`/search${buildQuery({ book_id: it.book_id })}`, 'Search'),
  ]);
  return h(
    'div',
    null,
    table(['Title', 'Series', '#', 'Format', 'Pages', 'Media errors', 'Reason', ''], rows, {
      empty: 'No books fail the quality cutoff.',
    }),
    pager(res.page ?? 1, res.page_size ?? 50, res.total ?? 0, onPage),
  );
}
