// Book detail: metadata, files, editions, queue, history, actions.

import { apiDelete, apiGet, apiPatch, apiPost, type Job } from '../api';
import {
  badge,
  card,
  checkboxField,
  confirmModal,
  errorBox,
  field,
  fmtBytes,
  fmtDate,
  fmtRelative,
  h,
  kv,
  loadingBox,
  mount,
  numberInput,
  openModal,
  pageHeader,
  selectInput,
  statusBadge,
  summarizeData,
  table,
  textInput,
  toast,
  toastError,
} from '../dom';
import { buildQuery, link, navigate, type RouteContext } from '../router';
import { isAdmin } from '../session';
import type { Book } from '../types';

export function bookDetailView(ctx: RouteContext): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const id = Number(ctx.params.id);

  const load = async () => {
    mount(root, loadingBox());
    try {
      const book = await apiGet<Book>(`/book/${id}`);
      mount(root, renderBook(book, load));
    } catch (err) {
      mount(root, errorBox(err, load));
    }
  };

  void load();
  return root;
}

const BOOK_STATUSES: [string, string][] = [
  ['wanted', 'wanted'],
  ['searching', 'searching'],
  ['grabbed', 'grabbed'],
  ['imported', 'imported'],
  ['missing', 'missing'],
  ['failed', 'failed'],
  ['unmonitored', 'unmonitored'],
];

function renderBook(book: Book, reload: () => void): HTMLElement {
  const admin = isAdmin();

  const monCb = h('input', {
    type: 'checkbox',
    checked: book.monitored,
    disabled: !admin,
    title: admin ? 'Toggle monitored' : 'Admin only',
    onChange: async (e: Event) => {
      const t = e.target as HTMLInputElement;
      try {
        await apiPatch(`/book/${book.id}`, { monitored: t.checked });
        toast(`Monitored: ${t.checked ? 'yes' : 'no'}`, 'ok');
        reload();
      } catch (err) {
        t.checked = !t.checked;
        toastError(err);
      }
    },
  });

  const searchBtn = h('button', { class: 'btn' }, 'Search now') as HTMLButtonElement;
  searchBtn.addEventListener('click', async () => {
    searchBtn.disabled = true;
    try {
      const job = await apiPost<Job>('/command', { name: 'SearchMissing', bookId: book.id, args: {} });
      toast(job.deduplicated ? `SearchMissing already queued (#${job.id})` : `Queued SearchMissing (#${job.id})`, 'ok');
    } catch (err) {
      toastError(err);
    } finally {
      searchBtn.disabled = false;
    }
  });

  const editBtn = admin
    ? h('button', { class: 'btn', onClick: () => { const m = openBookEdit(book, () => { m.close(); reload(); }); } }, 'Edit')
    : null;

  const deleteBtn = admin
    ? h(
        'button',
        {
          class: 'btn btn-danger',
          onClick: async () => {
            let yes = await confirmModal('Delete book', `Delete "${book.title}" and its files?`, 'Delete', true);
            if (!yes) return;
            let force = false;
            try {
              await apiDelete(`/book/${book.id}`, { force: false });
            } catch (err) {
              if ((err as { status?: number }).status === 409) {
                yes = await confirmModal(
                  'Force delete?',
                  'This book has tracked queue/history rows. Force delete cascades files, queue and history rows. Continue?',
                  'Force delete',
                  true,
                );
                if (!yes) return;
                force = true;
              } else {
                toastError(err, 'Delete failed');
                return;
              }
            }
            try {
              if (force) await apiDelete(`/book/${book.id}`, { force: true });
              toast('Book deleted', 'ok');
              if (book.series_id) navigate(`/series/${book.series_id}`);
              else navigate('/series');
            } catch (err) {
              toastError(err, 'Delete failed');
            }
          },
        },
        'Delete',
      )
    : null;

  const header = pageHeader(
    book.title,
    [book.series, book.series_index_raw || book.series_index].filter((x) => x !== null && x !== undefined && x !== '').join(' #') +
      (book.author ? ` · ${book.author}` : ''),
    book.series_id ? link(`/series/${book.series_id}`, `← ${book.series || 'Series'}`) : link('/series', '← All series'),
    editBtn,
    link(`/search${buildQuery({ book_id: book.id })}`, 'Interactive search'),
    searchBtn,
    deleteBtn,
  );

  const meta = card(
    'Metadata',
    h(
      'div',
      { class: 'kv-grid' },
      kv('Status', statusBadge(book.status)),
      kv('Monitored', h('span', { class: 'inline-check' }, monCb, h('span', null, book.monitored ? 'yes' : 'no'))),
      kv('Series', book.series_id ? link(`/series/${book.series_id}`, book.series || `#${book.series_id}`) : '—'),
      kv('Series index', `${book.series_index_raw || '—'}${book.series_index !== null && book.series_index !== undefined ? ` (${book.series_index})` : ''}`),
      kv('Author', book.author || '—'),
      kv('Year', book.year ?? '—'),
      kv('ISBN', book.isbn || '—'),
      kv('Language', book.language || '—'),
      kv('Meta ref', book.meta_ref || '—'),
      kv('Sources', h('span', { class: 'badges' }, ...((book.sources ?? []).map((s) => badge(s, 'muted'))) )),
      kv('Added', fmtDate(book.added_at)),
      kv('Updated', fmtDate(book.updated_at)),
    ),
    book.description ? h('p', { class: 'description' }, book.description) : null,
  );

  const files = book.files ?? [];
  const filesCard = card(
    `Files (${files.length})`,
    table(
      ['Format', 'Path', 'Size', 'Pages', 'Verified', 'Exists', 'Kavita'],
      files.map((f) => [
        badge(f.format || '—', 'muted'),
        h('span', { class: 'path', title: f.path }, f.relpath || f.path),
        fmtBytes(f.size),
        f.page_count ?? '—',
        f.verified ? badge('verified', 'ok') : badge('unverified', 'warn'),
        f.exists ? 'yes' : 'no',
        f.kavita_mediafile_id ? `mf ${f.kavita_mediafile_id}${f.kavita_pages ? ` · ${f.kavita_pages}p` : ''}` : '—',
      ]),
      { empty: 'No files attached to this book.' },
    ),
  );

  const editions = book.editions ?? [];
  const editionsCard = card(
    `Editions (${editions.length})`,
    editions.length
      ? table(
          ['Format', 'Title', 'ISBN13', 'Publisher', 'Year', 'Pages', 'Lang', 'Source'],
          editions.map((ed) => [
            ed.format || '—',
            ed.title || '—',
            ed.isbn13 || '—',
            ed.publisher || '—',
            ed.published_year ?? '—',
            ed.pages ?? '—',
            ed.language || '—',
            ed.source || '—',
          ]),
        )
      : h('p', { class: 'muted' }, 'No editions recorded.'),
  );

  const queue = book.queue;
  const queueCard = card(
    'Queue',
    queue
      ? h(
          'div',
          { class: 'kv-grid' },
          kv('Queue ID', link('/queue', `#${queue.id}`)),
          kv('Status', statusBadge(queue.status)),
          kv('Stage', queue.stage || '—'),
          kv('Verified', queue.verified ? 'yes' : 'no'),
          kv('Reason', queue.reason || '—'),
          kv('', link(`/queue`, 'Open queue →')),
        )
      : h('p', { class: 'muted' }, 'Not in the queue.'),
  );

  const history = book.history ?? [];
  const historyCard = card(
    `History (${history.length})`,
    table(
      ['When', 'Event', 'Source', 'Details'],
      history.map((it) => [
        h('span', { title: fmtDate(it.occurred_at) }, fmtRelative(it.occurred_at)),
        statusBadge(it.event_type),
        it.source || '—',
        h('span', { class: 'truncate', title: JSON.stringify(it.data ?? {}) }, summarizeData(it.data) || '—'),
      ]),
      { empty: 'No history for this book.' },
    ),
  );

  return h(
    'div',
    null,
    header,
    meta,
    filesCard,
    h('div', { class: 'grid grid-2' }, queueCard, editionsCard),
    historyCard,
  );
}

export function openBookEdit(book: Book, onSaved: (b: Book) => void): ReturnType<typeof openModal> {
  const title = textInput('title', book.title, { required: true });
  const idx = numberInput('series_index', book.series_index ?? '', { step: 'any' });
  const idxRaw = textInput('series_index_raw', book.series_index_raw ?? '', { placeholder: 'e.g. 03' });
  const year = numberInput('year', book.year ?? '');
  const isbn = textInput('isbn', book.isbn ?? '');
  const monitoredCb = checkboxField('Monitored', 'monitored', book.monitored, 'Unmonitoring sets status to "unmonitored".');
  const status = selectInput('status', BOOK_STATUSES, book.status === 'unmonitored' ? 'wanted' : book.status);
  const msg = h('div', { class: 'form-msg' });
  const saveBtn = h('button', { class: 'btn btn-primary', type: 'submit' }, 'Save changes') as HTMLButtonElement;

  const form = h(
    'form',
    {
      class: 'stack',
      onSubmit: async (e: Event) => {
        e.preventDefault();
        msg.replaceChildren();
        const mon = (monitoredCb.querySelector('input[type=checkbox]') as HTMLInputElement).checked;
        const body: Record<string, unknown> = {
          title: title.value.trim(),
          series_index_raw: idxRaw.value,
          isbn: isbn.value.trim(),
          monitored: mon,
        };
        if (idx.value !== '') body.series_index = Number(idx.value);
        if (year.value !== '') body.year = Number(year.value);
        if (mon) body.status = status.value;
        saveBtn.disabled = true;
        try {
          const saved = await apiPatch<Book>(`/book/${book.id}`, body);
          toast('Book updated', 'ok');
          onSaved(saved);
        } catch (err) {
          msg.replaceChildren(h('div', { class: 'alert alert-error' }, err instanceof Error ? err.message : String(err)));
          saveBtn.disabled = false;
        }
      },
    },
    field('Title', title),
    h('div', { class: 'form-grid' }, field('Series index', idx), field('Series index (raw)', idxRaw), field('Year', year)),
    h('div', { class: 'form-grid' }, field('ISBN', isbn), monitoredCb, field('Status', status)),
    msg,
    h(
      'div',
      { class: 'modal-actions' },
      h('button', { class: 'btn', type: 'button', onClick: () => modal.close() }, 'Cancel'),
      saveBtn,
    ),
  );
  const modal = openModal(`Edit book`, form);
  return modal;
}
