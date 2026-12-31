// Queue view: active/all rows, retry, delete (with blocklist / client removal), detail.

import { apiDelete, apiGet, apiPost, type Collection, type Job } from '../api';
import {
  badge,
  card,
  checkboxField,
  errorBox,
  fmtBytes,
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
  table,
  toast,
  toastError,
} from '../dom';
import { link, type RouteContext } from '../router';
import { isAdmin } from '../session';
import type { QueueItem } from '../types';

const STATUS_OPTIONS: [string, string][] = [
  ['active', 'Active (pending → importing)'],
  ['all', 'All'],
  ['pending', 'pending'],
  ['queued', 'queued'],
  ['searching', 'searching'],
  ['downloading', 'downloading'],
  ['importing', 'importing'],
  ['completed', 'completed'],
  ['failed', 'failed'],
  ['paused', 'paused'],
  ['missing', 'missing'],
  ['nopick', 'nopick'],
  ['cancelled', 'cancelled'],
];

export function queueView(ctx: RouteContext): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const admin = isAdmin();
  const state = {
    status: ctx.query.get('status') ?? 'active',
    page: Math.max(1, Number(ctx.query.get('page') ?? '1') || 1),
    pageSize: 50,
  };
  const content = h('div');
  const statusSel = selectInput('status', STATUS_OPTIONS, state.status);
  statusSel.addEventListener('change', () => {
    state.status = statusSel.value;
    state.page = 1;
    void load();
  });

  const syncBtn = h('button', { class: 'btn' }, 'Sync now') as HTMLButtonElement;
  syncBtn.addEventListener('click', async () => {
    syncBtn.disabled = true;
    try {
      const job = await apiPost<Job>('/queue/sync', {});
      toast(job.deduplicated ? `QueueSync already queued (#${job.id})` : `Queued QueueSync (#${job.id})`, 'ok');
    } catch (err) {
      toastError(err);
    } finally {
      syncBtn.disabled = false;
    }
  });

  const load = async () => {
    mount(content, loadingBox());
    try {
      const res = await apiGet<Collection<QueueItem>>('/queue', {
        status: state.status,
        page: state.page,
        page_size: state.pageSize,
      });
      mount(content, renderQueue(res, admin, load, (p) => {
        state.page = p;
        void load();
      }));
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };

  root.append(
    pageHeader(
      'Queue',
      'Active and historical acquisition attempts',
      h('a', { class: 'btn', href: '#/search' }, 'Search to grab something'),
      syncBtn,
      h('button', { class: 'btn', onClick: load }, 'Refresh'),
    ),
    card(undefined, h('div', { class: 'filters' }, statusSel, h('span', { class: 'muted' }, 'Filter by status'))),
    content,
  );
  void load();
  return root;
}

function renderQueue(
  res: Collection<QueueItem>,
  admin: boolean,
  reload: () => void,
  onPage: (p: number) => void,
): HTMLElement {
  const rows = (res.items ?? []).map((q) => {
    const progressPct = q.progress === null || q.progress === undefined ? null : Math.max(0, Math.min(100, q.progress));
    const statusCell = h(
      'div',
      { class: 'queue-status' },
      h(
        'div',
        { class: 'badges' },
        statusBadge(q.status),
        q.stage ? badge(q.stage, 'muted') : null,
        q.verified ? badge('verified', 'ok') : null,
        q.failed_stage ? badge(`failed: ${q.failed_stage}`, 'error') : null,
      ),
      progressPct !== null
        ? h(
            'div',
            { class: 'progress', title: `${progressPct}%` },
            h('div', { class: 'progress-bar', style: { width: `${progressPct}%` } }),
          )
        : null,
      progressPct !== null ? h('span', { class: 'muted small' }, `${progressPct}%`) : null,
    );

    const actions = h('div', { class: 'row-actions' },
      h('button', { class: 'btn btn-sm', onClick: () => showQueueDetail(q.id) }, 'Details'),
      admin && (q.status === 'failed' || q.status === 'paused')
        ? h(
            'button',
            {
              class: 'btn btn-sm',
              onClick: async () => {
                try {
                  await apiPost(`/queue/${q.id}/retry`, {});
                  toast(`Queue #${q.id} queued for retry`, 'ok');
                  reload();
                } catch (err) {
                  toastError(err, 'Retry failed');
                }
              },
            },
            'Retry',
          )
        : null,
      admin && q.status !== 'cancelled'
        ? h('button', { class: 'btn btn-sm btn-danger', onClick: () => showDeleteQueue(q, reload) }, 'Delete')
        : null,
    );

    return [
      String(q.id),
      h(
        'div',
        { class: 'queue-title' },
        h('div', null, h('strong', null, q.title || '(untitled)'), q.num ? h('span', { class: 'muted' }, ` #${q.num}`) : null),
        h('div', { class: 'muted small' }, [q.series, q.author].filter(Boolean).join(' · ')),
      ),
      statusCell,
      h('div', null, q.source || '—', q.download_client ? h('div', { class: 'muted small' }, `client: ${q.download_client}`) : null),
      String(q.attempts ?? 0),
      h('span', { class: 'truncate', title: q.reason ?? '' }, q.reason || '—'),
      h('span', { title: fmtDate(q.updated_at) }, fmtRelative(q.updated_at)),
      actions,
    ];
  });

  return h(
    'div',
    null,
    table(
      ['#', 'Title', 'Status', 'Source', 'Attempts', 'Reason', 'Updated', ''],
      rows,
      { empty: 'No queue rows for this filter.' },
    ),
    pager(res.page ?? 1, res.page_size ?? 50, res.total ?? 0, onPage),
  );
}

async function showQueueDetail(id: number): Promise<void> {
  let q: QueueItem;
  try {
    q = await apiGet<QueueItem>(`/queue/${id}`);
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
      kv('ID', q.id),
      kv('Status', statusBadge(q.status)),
      kv('Stage', q.stage || '—'),
      kv('Verified', q.verified ? 'yes' : 'no'),
      kv('Failed stage', q.failed_stage || '—'),
      kv('Series', q.series || '—'),
      kv('Num', q.num || '—'),
      kv('Title', q.title),
      kv('Author', q.author || '—'),
      kv('Book', q.book_id ? link(`/book/${q.book_id}`, `#${q.book_id}`) : '—'),
      kv('Source', q.source || '—'),
      kv('Download client', q.download_client || '—'),
      kv('Download ID', q.download_id || '—'),
      kv('Candidate MD5', q.candidate_md5 || '—'),
      kv('Progress', q.progress === null || q.progress === undefined ? '—' : `${q.progress}%`),
      kv('Size', fmtBytes(q.size)),
      kv('Size left', fmtBytes(q.size_left)),
      kv('Attempts', q.attempts),
      kv('Reason', q.reason || '—'),
      kv('Retry after', q.retry_after ? fmtDate(q.retry_after) : '—'),
      kv('Query', q.query || '—'),
      kv('Ext', q.ext || '—'),
      kv('File', q.file || '—'),
      kv('Local path', q.local_path || '—'),
      kv('Library path', q.library_path || '—'),
      kv('Pages', q.pages ?? '—'),
      kv('Media errors', q.mediaerrors ?? '—'),
      kv('Added', fmtDate(q.added_at)),
      kv('Updated', fmtDate(q.updated_at)),
    ),
    h('h3', null, 'Query(ies)'),
    pre(q.queries ?? []),
    h('h3', null, 'Pick'),
    pre(q.pick ?? {}),
    h('h3', null, 'Candidates'),
    pre(q.candidates ?? []),
    h('h3', null, 'Metadata enrichment'),
    pre(q.metadata_enrichment ?? {}),
    h(
      'div',
      { class: 'modal-actions' },
      q.book_id ? link(`/book/${q.book_id}`, 'Open book') : null,
      h('button', { class: 'btn', onClick: () => handle.close() }, 'Close'),
    ),
  );
  const handle = openModal(`Queue #${id} — ${q.title}`, body, { wide: true });
}

function showDeleteQueue(q: QueueItem, reload: () => void): void {
  const removeCb = checkboxField('Remove from download client', 'remove_from_client', false, 'Only applies when the row has a download client + download ID.');
  const filesCb = checkboxField('Delete local work files', 'delete_files', true, 'Removes the queue work file if it lives under the work dir; never touches the library.');
  const blockCb = checkboxField('Blocklist this release', 'blocklist', false, 'Adds the candidate hash to the blocklist so it is not grabbed again.');
  const msg = h('div', { class: 'form-msg' });
  const doDelete = h('button', { class: 'btn btn-danger' }, 'Delete queue row') as HTMLButtonElement;
  doDelete.addEventListener('click', async () => {
    msg.replaceChildren();
    const params = {
      remove_from_client: (removeCb.querySelector('input') as HTMLInputElement).checked,
      delete_files: (filesCb.querySelector('input') as HTMLInputElement).checked,
      blocklist: (blockCb.querySelector('input') as HTMLInputElement).checked,
    };
    doDelete.disabled = true;
    doDelete.textContent = 'Deleting…';
    try {
      await apiDelete(`/queue/${q.id}`, params);
      toast(`Queue #${q.id} cancelled${params.blocklist ? ' and blocklisted' : ''}`, 'ok');
      handle.close();
      reload();
    } catch (err) {
      msg.replaceChildren(h('div', { class: 'alert alert-error' }, err instanceof Error ? err.message : String(err)));
      doDelete.disabled = false;
      doDelete.textContent = 'Delete queue row';
    }
  });
  const body = h(
    'div',
    { class: 'stack' },
    h('p', null, `Cancel queue row #${q.id} — "${q.title}" (${q.status})? The row is kept as "cancelled" for history.`),
    removeCb,
    filesCb,
    blockCb,
    msg,
    h(
      'div',
      { class: 'modal-actions' },
      h('button', { class: 'btn', onClick: () => handle.close() }, 'Keep it'),
      doDelete,
    ),
  );
  const handle = openModal(`Delete queue #${q.id}`, body);
}
