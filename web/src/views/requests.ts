// Request portal: search a book via /book/lookup, request it, and track
// My requests (role user) / All requests (admin) with approve/deny controls.

import { apiDelete, apiGet, apiPost, ApiError, type Collection } from '../api';
import {
  badge,
  card,
  confirmModal,
  errorBox,
  fmtDate,
  fmtRelative,
  h,
  loadingBox,
  mount,
  pageHeader,
  toast,
  toastError,
  type BadgeTone,
} from '../dom';
import { isAdmin } from '../session';
import type { BookRequest, LookupResponse, LookupResult } from '../types';

const STATUS_LABELS: Record<string, string> = {
  pending: 'Pending',
  approved: 'Approved',
  searching: 'Searching',
  available: 'Available',
  failed: 'Failed',
  denied: 'Denied',
};

const STATUS_TONES: Record<string, BadgeTone> = {
  pending: 'warn',
  approved: 'info',
  searching: 'accent',
  available: 'ok',
  failed: 'error',
  denied: 'muted',
};

function statusLabel(status: string): string {
  return STATUS_LABELS[status] ?? status;
}

function titleKey(s: string): string {
  return s.trim().toLowerCase().replace(/\s+/g, ' ');
}

export function requestsView(): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const admin = isAdmin();

  let requests: BookRequest[] = [];
  let results: LookupResult[] = [];
  let lastQuery = '';
  let searching = false;

  const resultsBox = h('div', { class: 'req-results' });
  const listBox = h('div');
  const searchMsg = h('div', { class: 'form-msg' });

  const isAlreadyRequested = (title: string): boolean => {
    const key = titleKey(title);
    return requests.some(
      (r) => titleKey(r.title) === key && ['pending', 'approved', 'searching', 'available'].includes(r.status),
    );
  };

  const canCancel = (r: BookRequest): boolean => {
    if (admin) return true;
    return r.status === 'pending' || r.status === 'approved';
  };

  const loadRequests = async (): Promise<void> => {
    mount(listBox, loadingBox('Loading requests…'));
    try {
      const res = await apiGet<Collection<BookRequest>>('/request', { page_size: 100 });
      requests = res.items ?? [];
      renderRequests();
      renderResults();
    } catch (err) {
      mount(listBox, errorBox(err, () => { void loadRequests(); }));
    }
  };

  const doAction = async (r: BookRequest, action: 'approve' | 'deny' | 'cancel'): Promise<void> => {
    if (action === 'cancel') {
      const ok = await confirmModal(
        admin ? 'Delete request' : 'Cancel request',
        `${admin ? 'Delete' : 'Cancel'} the request for “${r.title}”?`,
        admin ? 'Delete' : 'Cancel',
        true,
      );
      if (!ok) return;
      try {
        await apiDelete(`/request/${r.id}`);
        toast(admin ? 'Request deleted' : 'Request cancelled', 'ok');
        await loadRequests();
      } catch (err) {
        toastError(err, 'Cancel failed');
      }
      return;
    }
    try {
      if (action === 'approve') {
        await apiPost(`/request/${r.id}/approve`, {});
        toast(`Approved “${r.title}”`, 'ok');
      } else {
        await apiPost(`/request/${r.id}/deny`, {});
        toast(`Denied “${r.title}”`, 'info');
      }
      await loadRequests();
    } catch (err) {
      toastError(err, 'Request action failed');
    }
  };

  const requestBook = async (item: LookupResult): Promise<void> => {
    const yr = typeof item.year === 'number' && Number.isFinite(item.year) ? item.year : undefined;
    try {
      await apiPost('/request', {
        title: item.title,
        author: item.author || '',
        isbn: item.isbn || '',
        ...(yr !== undefined ? { year: yr } : {}),
      });
      toast(`Requested “${item.title}”`, 'ok');
      await loadRequests();
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        const code = (err.details as Record<string, unknown> | undefined)?.code;
        if (code === 'already_requested') {
          toast('Already requested', 'info');
          // Force a refresh so the button flips to "Already requested".
          await loadRequests();
          return;
        }
      }
      toastError(err, 'Request failed');
    }
  };

  const renderResults = (): void => {
    if (!results.length) {
      resultsBox.replaceChildren();
      return;
    }
    const cards = results.map((item) => {
      const already = isAlreadyRequested(item.title);
      const btn = h(
        'button',
        {
          class: `btn btn-sm ${already ? '' : 'btn-primary'} req-request-btn`,
          disabled: already,
          'data-title': item.title,
          onClick: () => {
            if (!already) void requestBook(item);
          },
        },
        already ? 'Already requested' : 'Request',
      );
      const meta: string[] = [];
      if (item.author) meta.push(item.author);
      if (item.year !== null && item.year !== undefined && item.year !== '') meta.push(String(item.year));
      if (item.source) meta.push(item.source);
      return h(
        'div',
        { class: 'req-result' },
        item.cover_url
          ? h('img', { class: 'req-cover', src: item.cover_url, alt: '', loading: 'lazy' })
          : h('div', { class: 'req-cover req-cover-empty' }, '▤'),
        h(
          'div',
          { class: 'req-result-body' },
          h('div', { class: 'req-result-title' }, item.title),
          meta.length ? h('div', { class: 'req-result-meta muted small' }, meta.join(' · ')) : null,
          item.description ? h('div', { class: 'req-result-desc muted small' }, item.description) : null,
          h('div', { class: 'req-result-actions' }, btn),
        ),
      );
    });
    resultsBox.replaceChildren(h('div', { class: 'req-result-list' }, ...cards));
  };

  const renderRequests = (): void => {
    if (!requests.length) {
      mount(
        listBox,
        h(
          'div',
          { class: 'req-empty muted' },
          admin ? 'No requests yet.' : 'No requests yet — search for a book above and tap Request.',
        ),
      );
      return;
    }
    const rows = requests.map((r) => {
      const actions: HTMLElement[] = [];
      if (admin && r.status === 'pending') {
        actions.push(
          h(
            'button',
            { class: 'btn btn-sm btn-primary req-approve', 'data-id': String(r.id), onClick: () => void doAction(r, 'approve') },
            'Approve',
          ),
          h(
            'button',
            { class: 'btn btn-sm req-deny', 'data-id': String(r.id), onClick: () => void doAction(r, 'deny') },
            'Deny',
          ),
        );
      }
      if (canCancel(r)) {
        actions.push(
          h(
            'button',
            { class: 'btn btn-sm req-cancel', 'data-id': String(r.id), onClick: () => void doAction(r, 'cancel') },
            admin ? 'Delete' : 'Cancel',
          ),
        );
      }
      const details: string[] = [];
      details.push(`Requested ${fmtDate(r.created_at)}`);
      if (admin && r.username) details.unshift(r.username);
      if (r.book_id) {
        details.push(`Book: ${r.book_status || 'linked'}${r.has_file ? ' · file available' : ''}`);
      } else if (r.status === 'pending') {
        details.push('Awaiting approval');
      }
      if (r.note) details.push(`Note: ${r.note}`);
      return h(
        'div',
        { class: 'req-item', 'data-status': r.status, 'data-id': String(r.id) },
        h(
          'div',
          { class: 'req-item-main' },
          h('div', { class: 'req-item-title' }, r.title),
          r.author ? h('div', { class: 'req-item-author muted small' }, `by ${r.author}`) : null,
          h('div', { class: 'req-item-detail muted small' }, details.join(' · ')),
        ),
        h(
          'div',
          { class: 'req-item-side' },
          h('span', { class: `badge badge-${STATUS_TONES[r.status] ?? 'muted'} req-status` }, statusLabel(r.status)),
          r.created_at
            ? h('span', { class: 'muted small req-when', title: fmtDate(r.created_at) }, fmtRelative(r.created_at))
            : null,
          actions.length ? h('div', { class: 'row-actions req-actions' }, ...actions) : null,
        ),
      );
    });
    mount(
      listBox,
      h('div', { class: 'req-list' }, ...rows),
    );
  };

  const qInput = h('input', {
    type: 'search',
    name: 'q',
    class: 'req-search-input',
    placeholder: 'Search for a book by title or author',
    'aria-label': 'Search for a book by title or author',
    autocomplete: 'off',
  }) as HTMLInputElement;
  const searchBtn = h('button', { class: 'btn btn-primary req-search-btn', type: 'submit' }, 'Search') as HTMLButtonElement;

  const runSearch = async (): Promise<void> => {
    const q = qInput.value.trim();
    searchMsg.replaceChildren();
    if (!q) {
      searchMsg.replaceChildren(h('div', { class: 'alert alert-warn' }, 'Type a book title or author to search.'));
      return;
    }
    if (searching) return;
    searching = true;
    lastQuery = q;
    searchBtn.disabled = true;
    searchBtn.textContent = 'Searching…';
    mount(resultsBox, loadingBox(`Searching for “${q}”…`));
    try {
      const res = await apiGet<LookupResponse>('/book/lookup', { q });
      results = res.results ?? [];
      if (!results.length) {
        mount(
          resultsBox,
          h('div', { class: 'muted req-no-results' }, res.note ? `No matches (${res.note}).` : 'No matches found. Try a different title or author.'),
        );
      } else {
        renderResults();
      }
    } catch (err) {
      results = [];
      mount(resultsBox, errorBox(err, () => { void runSearch(); }));
    } finally {
      searching = false;
      searchBtn.disabled = false;
      searchBtn.textContent = 'Search';
      void lastQuery;
    }
  };

  const form = h(
    'form',
    {
      class: 'req-search',
      onSubmit: (e: Event) => {
        e.preventDefault();
        void runSearch();
      },
    },
    h('div', { class: 'req-search-row' }, qInput, searchBtn),
    searchMsg,
  );

  root.append(
    pageHeader(
      'Requests',
      admin
        ? 'Search for a book to request, or approve requests from the family'
        : 'Search for a book and request it — we will add it to the library',
      h('button', { class: 'btn', onClick: () => { void loadRequests(); } }, 'Refresh'),
    ),
    card(undefined, form, resultsBox),
    card(admin ? 'All requests' : 'My requests', listBox),
  );

  void loadRequests();
  return root;
}
