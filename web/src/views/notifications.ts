// Notifications view: webhook settings + event log.

import { apiGet, type Collection } from '../api';
import {
  card,
  errorBox,
  fmtDate,
  fmtRelative,
  h,
  loadingBox,
  mount,
  openModal,
  pageHeader,
  pager,
  pre,
  statusBadge,
  table,
  textInput,
} from '../dom';
import { link, type RouteContext } from '../router';
import type { NotificationEvent } from '../types';
import { notificationSettingsCard } from './notificationsForm';

export function notificationsView(ctx: RouteContext): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const state = {
    event: ctx.query.get('event') ?? '',
    page: Math.max(1, Number(ctx.query.get('page') ?? '1') || 1),
    pageSize: 50,
  };
  const content = h('div');
  const eventInput = textInput('event', state.event, { placeholder: 'e.g. grab, import, health…', type: 'search' });

  const load = async () => {
    mount(content, loadingBox());
    try {
      const res = await apiGet<Collection<NotificationEvent>>('/notifications', {
        event: state.event,
        page: state.page,
        page_size: state.pageSize,
      });
      mount(content, renderEvents(res, (p) => { state.page = p; void load(); }));
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };
  const apply = () => {
    state.event = eventInput.value.trim();
    state.page = 1;
    void load();
  };
  eventInput.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') apply();
  });

  root.append(
    pageHeader('Notifications', 'Webhook delivery settings and the notification event log', h('button', { class: 'btn', onClick: load }, 'Refresh')),
    notificationSettingsCard(),
    card(
      'Event log',
      h('div', { class: 'filters' }, h('div', { class: 'filter-grow' }, eventInput), h('button', { class: 'btn btn-primary', onClick: apply }, 'Filter')),
      content,
      h('p', { class: 'muted small' }, link('/settings/notifications', 'Notification settings are also on the Settings page.')),
    ),
  );
  void load();
  return root;
}

function renderEvents(res: Collection<NotificationEvent>, onPage: (p: number) => void): HTMLElement {
  const rows = (res.items ?? []).map((e) => [
    h('span', { title: fmtDate(e.created_at) }, fmtRelative(e.created_at)),
    statusBadge(e.event, e.event),
    h('span', { class: 'truncate', title: e.title }, e.title || '—'),
    h('span', { class: 'truncate', title: e.message }, e.message || '—'),
    e.channel || '—',
    e.status ? statusBadge(e.status) : '—',
    h(
      'div',
      { class: 'row-actions' },
      h('button', { class: 'btn btn-sm', onClick: () => showEvent(e) }, 'View'),
    ),
  ]);
  return h(
    'div',
    null,
    table(['When', 'Event', 'Title', 'Message', 'Channel', 'Status', ''], rows, {
      empty: 'No notification events.',
    }),
    pager(res.page ?? 1, res.page_size ?? 50, res.total ?? 0, onPage),
  );
}

function showEvent(e: NotificationEvent): void {
  const body = h(
    'div',
    { class: 'stack' },
    h('p', null, h('strong', null, e.title || '(no title)')),
    h('p', { class: 'muted' }, e.message || ''),
    h('h3', null, 'Data'),
    pre(e.data ?? {}),
    h('div', { class: 'modal-actions' }, h('button', { class: 'btn', onClick: () => handle.close() }, 'Close')),
  );
  const handle = openModal(`Notification #${e.id} — ${e.event}`, body, { wide: true });
}
