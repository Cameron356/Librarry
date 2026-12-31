// Calendar view: wanted/missing volumes of monitored series.

import { apiGet, type Collection } from '../api';
import {
  badge,
  card,
  errorBox,
  fmtDate,
  h,
  loadingBox,
  mount,
  pageHeader,
  pager,
  statusBadge,
  table,
  textInput,
} from '../dom';
import { link, type RouteContext } from '../router';
import type { CalendarItem } from '../types';

export function calendarView(ctx: RouteContext): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const state = {
    series: ctx.query.get('series') ?? '',
    page: Math.max(1, Number(ctx.query.get('page') ?? '1') || 1),
    pageSize: 50,
  };
  const content = h('div');
  const seriesInput = textInput('series', state.series, { placeholder: 'Series name or id…', type: 'search' });

  const load = async () => {
    mount(content, loadingBox());
    try {
      const res = await apiGet<Collection<CalendarItem>>('/calendar', {
        series: state.series,
        page: state.page,
        page_size: state.pageSize,
      });
      mount(content, renderCalendar(res, (p) => { state.page = p; void load(); }));
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };
  const apply = () => {
    state.series = seriesInput.value.trim();
    state.page = 1;
    void load();
  };
  seriesInput.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') apply();
  });

  root.append(
    pageHeader(
      'Calendar',
      'Wanted or missing volumes in monitored series (the API reports them by added date; no release dates yet)',
      h('button', { class: 'btn', onClick: load }, 'Refresh'),
    ),
    card(undefined, h('div', { class: 'filters' }, h('div', { class: 'filter-grow' }, seriesInput), h('button', { class: 'btn btn-primary', onClick: apply }, 'Apply'))),
    content,
  );
  void load();
  return root;
}

function renderCalendar(res: Collection<CalendarItem>, onPage: (p: number) => void): HTMLElement {
  const rows = (res.items ?? []).map((it) => [
    h('span', { title: fmtDate(it.added_at) }, fmtDate(it.added_at)),
    link(`/book/${it.book_id}`, it.title),
    it.series_id ? link(`/series/${it.series_id}`, it.series || `#${it.series_id}`) : it.series || '—',
    it.series_index_raw || (it.series_index !== null && it.series_index !== undefined ? String(it.series_index) : '—'),
    it.author || '—',
    statusBadge(it.status),
    h('span', { class: 'badges' }, ...(it.sources ?? []).map((s) => badge(s, 'muted')), it.kind ? badge(it.kind, 'accent') : null),
  ]);
  return h(
    'div',
    null,
    table(['Added', 'Title', 'Series', '#', 'Author', 'Status', 'Flags'], rows, {
      empty: 'No calendar entries.',
    }),
    pager(res.page ?? 1, res.page_size ?? 50, res.total ?? 0, onPage),
  );
}
