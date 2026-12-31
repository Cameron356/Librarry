// Holds view: lending holds list, place hold, borrow and cancel actions.

import { apiDelete, apiGet, apiPost } from '../api';
import {
  badge,
  card,
  confirmModal,
  errorBox,
  field,
  fmtDate,
  fmtRelative,
  h,
  kv,
  loadingBox,
  mount,
  numberInput,
  openModal,
  pageHeader,
  pre,
  selectInput,
  statusBadge,
  table,
  textInput,
  toast,
  toastError,
} from '../dom';
import { link } from '../router';
import { isAdmin } from '../session';
import type { Hold, Loan } from '../types';

const STATE_OPTIONS: [string, string][] = [
  ['', 'All states'],
  ['waiting', 'waiting'],
  ['ready', 'ready'],
  ['borrowed', 'borrowed'],
  ['cancelled', 'cancelled'],
];

const FORMAT_OPTIONS: [string, string][] = [
  ['', 'Default'],
  ['ebook', 'ebook'],
  ['audiobook', 'audiobook'],
];

export function holdsView(): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const admin = isAdmin();
  const state = { stateFilter: '', source: '' };
  const content = h('div');

  const load = async () => {
    mount(content, loadingBox('Loading holds…'));
    try {
      const res = await apiGet<{ items: Hold[] }>('/holds', {
        state: state.stateFilter,
        source: state.source,
      });
      mount(content, renderHolds(res.items ?? [], admin, load));
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };

  const stateSel = selectInput('state', STATE_OPTIONS, state.stateFilter);
  stateSel.addEventListener('change', () => {
    state.stateFilter = stateSel.value;
    void load();
  });
  const sourceInput = textInput('source', state.source, { placeholder: 'source (e.g. libby_card)' });
  const filterForm = h(
    'form',
    {
      class: 'filters',
      onSubmit: (e: Event) => {
        e.preventDefault();
        state.source = sourceInput.value.trim();
        void load();
      },
    },
    stateSel,
    h('div', { class: 'filter-grow' }, sourceInput),
    h('button', { class: 'btn btn-sm', type: 'submit' }, 'Filter'),
  );

  root.append(
    pageHeader(
      'Holds',
      'Lending holds placed with library providers',
      admin ? h('button', { class: 'btn btn-primary', onClick: () => openHoldForm(load) }, '+ Place hold') : null,
      h('button', { class: 'btn', onClick: load }, 'Refresh'),
    ),
    card(undefined, filterForm),
    content,
    h(
      'p',
      { class: 'muted small' },
      admin
        ? 'Borrowing and cancelling holds require the admin role.'
        : 'Holds are read-only for the user role (admin required to place, borrow or cancel).',
    ),
  );
  void load();
  return root;
}

function renderHolds(items: Hold[], admin: boolean, reload: () => void): HTMLElement {
  const rows = items.map((hold) => {
    const open = hold.state === 'waiting' || hold.state === 'ready';
    const titleCell = h(
      'div',
      null,
      hold.book_id ? link(`/book/${hold.book_id}`, hold.title || `Book #${hold.book_id}`) : h('strong', null, hold.title || hold.title_id || '(untitled)'),
      h('div', { class: 'muted small' }, hold.author || hold.title_id || ''),
    );
    const actions = h(
      'div',
      { class: 'row-actions' },
      h('button', { class: 'btn btn-sm', onClick: () => { void showHold(hold.id); } }, 'View'),
      admin && open
        ? h('button', { class: 'btn btn-sm btn-primary', onClick: () => { void borrowHold(hold, reload); } }, 'Borrow')
        : null,
      admin && open
        ? h('button', { class: 'btn btn-sm btn-danger', onClick: () => { void cancelHold(hold, reload); } }, 'Cancel')
        : null,
    );
    return [
      titleCell,
      h(
        'div',
        null,
        h('div', null, hold.source || '—'),
        h('div', { class: 'muted small' }, hold.credential_label || (hold.credential_id ? `#${hold.credential_id}` : '')),
      ),
      badge((hold.format || '—').toUpperCase(), 'accent'),
      h('div', { class: 'badges' }, statusBadge(hold.state), hold.book_id ? null : badge('no book', 'muted')),
      hold.position !== null && hold.position !== undefined ? `#${hold.position}` : '—',
      hold.wait_days !== null && hold.wait_days !== undefined ? `${hold.wait_days}d` : '—',
      hold.placed_at ? h('span', { title: fmtDate(hold.placed_at) }, fmtRelative(hold.placed_at)) : '—',
      hold.ready_at ? fmtDate(hold.ready_at) : hold.borrowed_at ? fmtDate(hold.borrowed_at) : '—',
      actions,
    ];
  });
  return h(
    'div',
    null,
    h('p', { class: 'muted small' }, `${items.length} hold${items.length === 1 ? '' : 's'}`),
    table(
      ['Title', 'Source', 'Format', 'State', 'Position', 'Wait', 'Placed', 'Ready / borrowed', ''],
      rows,
      { empty: 'No holds for this filter.' },
    ),
  );
}

async function borrowHold(hold: Hold, reload: () => void): Promise<void> {
  const yes = await confirmModal(
    'Borrow hold',
    `Borrow "${hold.title || hold.title_id}" from ${hold.source}? ` +
      (hold.state === 'waiting' ? 'The hold is still waiting — the provider may refuse.' : ''),
    'Borrow',
  );
  if (!yes) return;
  try {
    const res = await apiPost<{ loan: Loan; hold: Hold }>(`/holds/${hold.id}/borrow`, {});
    toast(`Borrowed → loan #${res.loan?.id ?? '?'}`, 'ok');
    reload();
  } catch (err) {
    toastError(err, 'Borrow failed');
  }
}

async function cancelHold(hold: Hold, reload: () => void): Promise<void> {
  const yes = await confirmModal(
    'Cancel hold',
    `Cancel hold #${hold.id} "${hold.title || hold.title_id}" at ${hold.source}?`,
    'Cancel hold',
    true,
  );
  if (!yes) return;
  try {
    await apiDelete(`/holds/${hold.id}`);
    toast('Hold cancelled', 'ok');
    reload();
  } catch (err) {
    toastError(err, 'Cancel failed');
  }
}

async function showHold(id: number): Promise<void> {
  let hold: Hold | null = null;
  try {
    const res = await apiGet<{ items: Hold[] }>('/holds');
    hold = (res.items ?? []).find((x) => x.id === id) ?? null;
  } catch (err) {
    toastError(err);
    return;
  }
  if (!hold) {
    toast('Hold no longer exists', 'error');
    return;
  }
  const body = h(
    'div',
    { class: 'stack' },
    h(
      'div',
      { class: 'kv-grid' },
      kv('ID', hold.id),
      kv('Title', hold.title || '—'),
      kv('Author', hold.author || '—'),
      kv('Source', hold.source),
      kv('Credential', hold.credential_label ? `${hold.credential_label} (#${hold.credential_id})` : hold.credential_id ?? '—'),
      kv('Library', hold.library_key || '—'),
      kv('Title ID', hold.title_id || '—'),
      kv('Hold ID', hold.hold_id || '—'),
      kv('Format', hold.format || '—'),
      kv('State', statusBadge(hold.state)),
      kv('Position', hold.position ?? '—'),
      kv('Wait days', hold.wait_days ?? '—'),
      kv('Placed', fmtDate(hold.placed_at)),
      kv('Ready', fmtDate(hold.ready_at)),
      kv('Borrowed', fmtDate(hold.borrowed_at)),
      kv('Cancelled', fmtDate(hold.cancelled_at)),
      kv('Last synced', fmtDate(hold.last_synced_at)),
      kv('Book', hold.book_id ? link(`/book/${hold.book_id}`, `#${hold.book_id}`) : '—'),
    ),
    h('h3', null, 'Data'),
    pre(hold.data ?? {}),
    h(
      'div',
      { class: 'modal-actions' },
      hold.book_id ? link(`/book/${hold.book_id}`, 'Open book') : null,
      h('button', { class: 'btn', onClick: () => handle.close() }, 'Close'),
    ),
  );
  const handle = openModal(`Hold #${hold.id} — ${hold.title || hold.source}`, body, { wide: true });
}

function openHoldForm(onCreated: () => void): void {
  const titleId = textInput('title_id', '', { placeholder: 'provider title id (or use book ID)' });
  const bookId = numberInput('book_id', '', { min: 1, step: 1, placeholder: 'Librarry book ID' });
  const credentialId = numberInput('credential_id', '', { min: 1, step: 1, placeholder: 'blank = first usable credential' });
  const format = selectInput('format', FORMAT_OPTIONS, '');
  const title = textInput('title', '', { placeholder: 'Title (optional)' });
  const author = textInput('author', '', { placeholder: 'Author (optional)' });
  const msg = h('div', { class: 'form-msg' });

  const submit = h('button', { class: 'btn btn-primary', type: 'submit' }, 'Place hold') as HTMLButtonElement;
  const form = h(
    'form',
    {
      class: 'stack',
      onSubmit: async (e: Event) => {
        e.preventDefault();
        msg.replaceChildren();
        const bookVal = bookId.value.trim();
        const credVal = credentialId.value.trim();
        if (!titleId.value.trim() && !bookVal) {
          msg.replaceChildren(h('div', { class: 'alert alert-warn' }, 'Enter a title ID or a book ID.'));
          return;
        }
        const payload: Record<string, unknown> = {};
        if (titleId.value.trim()) payload.title_id = titleId.value.trim();
        if (bookVal) payload.book_id = Number(bookVal);
        if (credVal) payload.credential_id = Number(credVal);
        if (format.value) payload.format = format.value;
        if (title.value.trim()) payload.title = title.value.trim();
        if (author.value.trim()) payload.author = author.value.trim();
        submit.disabled = true;
        try {
          const hold = await apiPost<Hold>('/holds', payload);
          toast(`Hold placed (#${hold.id})`, 'ok');
          handle.close();
          onCreated();
        } catch (err) {
          submit.disabled = false;
          toastError(err, 'Place hold failed');
          msg.replaceChildren(h('div', { class: 'alert alert-error' }, String(err instanceof Error ? err.message : err)));
        }
      },
    },
    field('Title ID', titleId, 'Provider title id; required unless a book ID is given.'),
    field('Book ID', bookId, 'Librarry book ID to link the hold to.'),
    field('Credential ID', credentialId, 'Optional; blank picks the first enabled lending credential.'),
    field('Format', format),
    field('Title', title),
    field('Author', author),
    msg,
    h(
      'div',
      { class: 'modal-actions' },
      h('button', { class: 'btn', type: 'button', onClick: () => handle.close() }, 'Cancel'),
      submit,
    ),
  );
  const handle = openModal('Place hold', form, { wide: true });
}
