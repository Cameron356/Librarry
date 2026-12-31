// Loans view: lending loans list, quota, return / renew / delete actions.

import { apiDelete, apiGet, apiPost, type Collection } from '../api';
import {
  badge,
  card,
  confirmModal,
  errorBox,
  fmtDate,
  fmtRelative,
  formatError,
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
  textInput,
  toast,
  toastError,
} from '../dom';
import { link } from '../router';
import { isAdmin } from '../session';
import type { Loan, QuotaRow } from '../types';

const STATE_OPTIONS: [string, string][] = [
  ['', 'All states'],
  ['active', 'active'],
  ['returned', 'returned'],
  ['expired', 'expired'],
  ['failed', 'failed'],
];

export function loansView(): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const admin = isAdmin();
  const state = {
    stateFilter: '',
    source: '',
    page: 1,
    pageSize: 25,
  };
  const content = h('div');
  const quotaBox = h('div');

  const loadQuota = async () => {
    try {
      const res = await apiGet<{ items: QuotaRow[] }>('/loans/quota');
      const rows = (res.items ?? []).map((q) => [
        q.source || '—',
        q.credential_id !== null && q.credential_id !== undefined ? `#${q.credential_id}` : '—',
        q.day || '—',
        String(q.used ?? 0),
        q.limit ? String(q.limit) : '—',
        h(
          'span',
          { class: q.limit > 0 && q.remaining <= 0 ? 'badge badge-warn' : '' },
          q.limit > 0 ? `${q.remaining} left` : 'unlimited',
        ),
      ]);
      mount(
        quotaBox,
        card(
          'Quota today',
          table(['Source', 'Credential', 'Day', 'Used', 'Limit', 'Remaining'], rows, {
            empty: 'No lending quota recorded for today yet.',
          }),
        ),
      );
    } catch (err) {
      mount(quotaBox, errorBox(err, loadQuota));
    }
  };

  const load = async () => {
    mount(content, loadingBox('Loading loans…'));
    try {
      const res = await apiGet<Collection<Loan>>('/loans', {
        state: state.stateFilter,
        source: state.source,
        page: state.page,
        page_size: state.pageSize,
      });
      mount(
        content,
        renderLoans(res, admin, load, (p) => {
          state.page = p;
          void load();
        }),
      );
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };

  const refreshAll = () => {
    void loadQuota();
    void load();
  };

  const stateSel = selectInput('state', STATE_OPTIONS, state.stateFilter);
  stateSel.addEventListener('change', () => {
    state.stateFilter = stateSel.value;
    state.page = 1;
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
        state.page = 1;
        void load();
      },
    },
    stateSel,
    h('div', { class: 'filter-grow' }, sourceInput),
    h('button', { class: 'btn btn-sm', type: 'submit' }, 'Filter'),
  );

  root.append(
    pageHeader(
      'Loans',
      'Active and past loans from lending providers',
      link('/holds', 'Holds →'),
      h('button', { class: 'btn', onClick: refreshAll }, 'Refresh'),
    ),
    quotaBox,
    card(undefined, filterForm),
    content,
    h(
      'p',
      { class: 'muted small' },
      admin
        ? 'Return, renew and delete require the admin role and act on the provider for the credential.'
        : 'Loans are read-only for the user role (admin required to return, renew or delete).',
    ),
  );
  void loadQuota();
  void load();
  return root;
}

function renderLoans(res: Collection<Loan>, admin: boolean, reload: () => void, onPage: (p: number) => void): HTMLElement {
  const rows = (res.items ?? []).map((l) => {
    const titleCell = h(
      'div',
      null,
      l.book_id ? link(`/book/${l.book_id}`, l.title || `Book #${l.book_id}`) : h('strong', null, l.title || l.title_id || '(untitled)'),
      h(
        'div',
        { class: 'muted small' },
        [l.author, l.series].filter((x) => !!x).join(' · ') || l.title_id || '',
      ),
    );
    const expiresCell = l.expires_at
      ? h(
          'span',
          { title: fmtDate(l.expires_at) },
          h('div', null, fmtDate(l.expires_at)),
          h('div', { class: 'muted small' }, fmtRelative(l.expires_at)),
        )
      : h('span', { class: 'muted' }, '—');

    const actions = h(
      'div',
      { class: 'row-actions' },
      h('button', { class: 'btn btn-sm', onClick: () => { void showLoan(l.id); } }, 'View'),
      admin && l.state === 'active'
        ? h('button', { class: 'btn btn-sm', onClick: () => { void returnLoan(l, reload); } }, 'Return')
        : null,
      admin && l.state === 'active'
        ? h('button', { class: 'btn btn-sm', onClick: () => { void renewLoan(l, reload); } }, 'Renew')
        : null,
      admin && l.state !== 'active'
        ? h('button', { class: 'btn btn-sm btn-danger', onClick: () => { void deleteLoan(l, reload); } }, 'Delete')
        : null,
    );

    return [
      titleCell,
      h(
        'div',
        null,
        h('div', null, l.source || '—'),
        h('div', { class: 'muted small' }, l.credential_label ? `${l.credential_label}${l.credential_id ? ` (#${l.credential_id})` : ''}` : l.credential_id ? `#${l.credential_id}` : ''),
      ),
      badge((l.format || l.format_requested || '—').toUpperCase(), 'accent'),
      l.borrowed_at ? h('span', { title: fmtDate(l.borrowed_at) }, fmtRelative(l.borrowed_at)) : '—',
      expiresCell,
      h(
        'div',
        { class: 'badges' },
        statusBadge(l.state),
        l.imported_at ? badge('imported', 'ok') : null,
        l.last_error ? badge('error', 'error') : null,
      ),
      String(l.renewed_count ?? 0),
      actions,
    ];
  });

  return h(
    'div',
    null,
    table(
      ['Title', 'Source', 'Format', 'Borrowed', 'Expires', 'State', 'Renewals', ''],
      rows,
      { empty: 'No loans for this filter.' },
    ),
    pager(res.page ?? 1, res.page_size ?? 25, res.total ?? 0, onPage),
  );
}

async function returnLoan(l: Loan, reload: () => void): Promise<void> {
  const yes = await confirmModal('Return loan', `Return "${l.title || l.title_id}" to ${l.source}?`, 'Return');
  if (!yes) return;
  try {
    await apiPost<Loan>(`/loans/${l.id}/return`, { force: false });
    toast('Loan returned', 'ok');
    reload();
  } catch (err) {
    const force = await confirmModal(
      'Force return',
      `Return failed: ${formatError(err)}. Mark the loan returned locally without contacting the provider?`,
      'Force return',
      true,
    );
    if (!force) return;
    try {
      await apiPost<Loan>(`/loans/${l.id}/return`, { force: true });
      toast('Loan force-returned', 'ok');
      reload();
    } catch (err2) {
      toastError(err2, 'Force return failed');
    }
  }
}

async function renewLoan(l: Loan, reload: () => void): Promise<void> {
  const yes = await confirmModal('Renew loan', `Renew "${l.title || l.title_id}" (${l.source})?`, 'Renew');
  if (!yes) return;
  try {
    await apiPost<Loan>(`/loans/${l.id}/renew`, {});
    toast('Loan renewed', 'ok');
    reload();
  } catch (err) {
    toastError(err, 'Renew failed');
  }
}

async function deleteLoan(l: Loan, reload: () => void): Promise<void> {
  const yes = await confirmModal(
    'Delete loan',
    `Delete loan #${l.id} "${l.title || l.title_id}"? Only non-active loans can be deleted.`,
    'Delete',
    true,
  );
  if (!yes) return;
  try {
    await apiDelete(`/loans/${l.id}`);
    toast('Loan deleted', 'ok');
    reload();
  } catch (err) {
    toastError(err, 'Delete failed');
  }
}

async function showLoan(id: number): Promise<void> {
  let l: Loan;
  try {
    l = await apiGet<Loan>(`/loans/${id}`);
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
      kv('ID', l.id),
      kv('Title', l.title || '—'),
      kv('Author', l.author || '—'),
      kv('Series', l.series || '—'),
      kv('Source', l.source),
      kv('Credential', l.credential_label ? `${l.credential_label} (#${l.credential_id})` : l.credential_id ?? '—'),
      kv('Library', l.library_key || '—'),
      kv('Title ID', l.title_id || '—'),
      kv('External ID', l.external_id || '—'),
      kv('Format', `${l.format || '—'}${l.format_requested && l.format_requested !== l.format ? ` (requested ${l.format_requested})` : ''}`),
      kv('State', statusBadge(l.state)),
      kv('Borrowed', fmtDate(l.borrowed_at)),
      kv('Expires', fmtDate(l.expires_at)),
      kv('Returned', fmtDate(l.returned_at)),
      kv('Imported', fmtDate(l.imported_at)),
      kv('Renewals', l.renewed_count),
      kv('Auto return', l.auto_return ? 'yes' : 'no'),
      kv('Hold ID', l.hold_id || '—'),
      kv('Last error', l.last_error || '—'),
      kv('Book', l.book_id ? link(`/book/${l.book_id}`, `#${l.book_id}`) : '—'),
    ),
    h('h3', null, 'Data'),
    pre(l.data ?? {}),
    h(
      'div',
      { class: 'modal-actions' },
      l.book_id ? link(`/book/${l.book_id}`, 'Open book') : null,
      h('button', { class: 'btn', onClick: () => handle.close() }, 'Close'),
    ),
  );
  const handle = openModal(`Loan #${l.id} — ${l.title || l.source}`, body, { wide: true });
}
