// History view: event list with filters, detail modal, delete.

import { apiDelete, apiGet, type Collection } from '../api';
import {
  card,
  confirmModal,
  errorBox,
  fmtDate,
  fmtRelative,
  h,
  kv,
  loadingBox,
  mount,
  openModal,
  pageHeader,
  pager,
  pre,
  selectInput,
  statusBadge,
  summarizeData,
  table,
  toast,
  toastError,
} from '../dom';
import { link, type RouteContext } from '../router';
import { isAdmin } from '../session';
import type { HistoryItem } from '../types';

const EVENT_TYPES: [string, string][] = [
  ['', 'All events'],
  ['grabbed', 'grabbed'],
  ['imported', 'imported'],
  ['search', 'search'],
  ['download_failed', 'download_failed'],
  ['import_failed', 'import_failed'],
  ['verify_failed', 'verify_failed'],
  ['deleted', 'deleted'],
  ['renamed', 'renamed'],
  ['blocked', 'blocked'],
];

export function historyView(ctx: RouteContext): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const admin = isAdmin();
  const state = {
    eventType: ctx.query.get('event_type') ?? '',
    page: Math.max(1, Number(ctx.query.get('page') ?? '1') || 1),
    pageSize: 50,
  };
  const content = h('div');
  const typeSel = selectInput('event_type', EVENT_TYPES, state.eventType);
  typeSel.addEventListener('change', () => {
    state.eventType = typeSel.value;
    state.page = 1;
    void load();
  });

  const load = async () => {
    mount(content, loadingBox());
    try {
      const res = await apiGet<Collection<HistoryItem>>('/history', {
        event_type: state.eventType,
        page: state.page,
        page_size: state.pageSize,
      });
      mount(content, renderHistory(res, admin, load, (p) => {
        state.page = p;
        void load();
      }));
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };

  root.append(
    pageHeader('History', 'Acquisition events across queue, grabs and imports', h('button', { class: 'btn', onClick: load }, 'Refresh')),
    card(undefined, h('div', { class: 'filters' }, typeSel, h('span', { class: 'muted' }, 'Filter by event type'))),
    content,
  );
  void load();
  return root;
}

function renderHistory(
  res: Collection<HistoryItem>,
  admin: boolean,
  reload: () => void,
  onPage: (p: number) => void,
): HTMLElement {
  const rows = (res.items ?? []).map((it) => [
    h('span', { title: fmtDate(it.occurred_at) }, fmtRelative(it.occurred_at)),
    statusBadge(it.event_type),
    h(
      'div',
      null,
      h('div', null, it.title || '(untitled)', it.num ? h('span', { class: 'muted' }, ` #${it.num}`) : null),
      h('div', { class: 'muted small' }, it.series || ''),
    ),
    it.source || '—',
    h('span', { class: 'truncate', title: JSON.stringify(it.data ?? {}) }, summarizeData(it.data) || '—'),
    h(
      'div',
      { class: 'row-actions' },
      h('button', { class: 'btn btn-sm', onClick: () => showHistoryDetail(it.id) }, 'View'),
      admin
        ? h(
            'button',
            {
              class: 'btn btn-sm btn-danger',
              onClick: async () => {
                const yes = await confirmModal('Delete history row', `Delete history row #${it.id} (${it.event_type} — ${it.title})?`, 'Delete', true);
                if (!yes) return;
                try {
                  await apiDelete(`/history/${it.id}`);
                  toast('History row deleted', 'ok');
                  reload();
                } catch (err) {
                  toastError(err, 'Delete failed');
                }
              },
            },
            'Delete',
          )
        : null,
    ),
  ]);
  return h(
    'div',
    null,
    table(
      ['When', 'Event', 'Item', 'Source', 'Details', ''],
      rows,
      { empty: 'No history events for this filter.' },
    ),
    pager(res.page ?? 1, res.page_size ?? 50, res.total ?? 0, onPage),
  );
}

async function showHistoryDetail(id: number): Promise<void> {
  let it: HistoryItem;
  try {
    it = await apiGet<HistoryItem>(`/history/${id}`);
  } catch (err) {
    toastError(err);
    return;
  }
  const body = h(
    'div',
    { class: 'stack' },
    h(
      'div',
      { class: 'kv-grid' },
      kv('ID', it.id),
      kv('When', fmtDate(it.occurred_at)),
      kv('Event', statusBadge(it.event_type)),
      kv('Series', it.series || '—'),
      kv('Num', it.num || '—'),
      kv('Title', it.title || '—'),
      kv('Source', it.source || '—'),
      kv('Download ID', it.download_id || '—'),
      kv('Book', it.book_id ? link(`/book/${it.book_id}`, `#${it.book_id}`) : '—'),
      kv('Series ID', it.series_id ?? '—'),
    ),
    h('h3', null, 'Data'),
    pre(it.data ?? {}),
    h(
      'div',
      { class: 'modal-actions' },
      it.book_id ? link(`/book/${it.book_id}`, 'Open book') : null,
      h('button', { class: 'btn', onClick: () => handle.close() }, 'Close'),
    ),
  );
  const handle = openModal(`History #${id} — ${it.event_type}`, body, { wide: true });
}
