// Series list + series detail (books, releases, actions).

import { apiDelete, apiGet, apiPatch, apiPost, type Collection, type Job } from '../api';
import {
  badge,
  card,
  checkboxField,
  confirmModal,
  errorBox,
  fmtDate,
  fmtRelative,
  field,
  h,
  kv,
  loadingBox,
  mount,
  numberInput,
  openModal,
  pageHeader,
  pager,
  selectInput,
  statusBadge,
  table,
  textInput,
  toast,
  toastError,
} from '../dom';
import { buildQuery, link, navigate, type RouteContext } from '../router';
import { isAdmin } from '../session';
import type { Book, Series } from '../types';

// ---------------------------------------------------------------------------
// Series list
// ---------------------------------------------------------------------------

export function seriesListView(ctx: RouteContext): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const state = {
    q: ctx.query.get('q') ?? '',
    monitored: ctx.query.get('monitored') ?? '',
    sort: ctx.query.get('sort') ?? 'name',
    order: ctx.query.get('order') ?? 'asc',
    page: Math.max(1, Number(ctx.query.get('page') ?? '1') || 1),
    pageSize: 50,
  };
  const content = h('div');

  const qInput = textInput('q', state.q, { placeholder: 'Filter by series or author…', type: 'search' });
  const monSel = selectInput('monitored', [['', 'All'], ['true', 'Monitored'], ['false', 'Unmonitored']], state.monitored);
  const sortSel = selectInput(
    'sort',
    [['name', 'Name'], ['added_at', 'Added'], ['last_num', 'Last #']],
    state.sort,
  );
  const orderBtn = h('button', { class: 'btn btn-sm', title: 'Toggle sort order' }, state.order === 'asc' ? '↑ Asc' : '↓ Desc');

  const load = async () => {
    mount(content, loadingBox());
    try {
      const res = await apiGet<Collection<Series>>('/series', {
        q: state.q,
        monitored: state.monitored,
        sort: state.sort,
        order: state.order,
        page: state.page,
        page_size: state.pageSize,
      });
      mount(content, renderList(res));
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };

  const apply = () => {
    state.q = qInput.value.trim();
    state.monitored = monSel.value;
    state.sort = sortSel.value;
    state.page = 1;
    load();
  };
  qInput.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') apply();
  });
  monSel.addEventListener('change', apply);
  sortSel.addEventListener('change', apply);
  orderBtn.addEventListener('click', () => {
    state.order = state.order === 'asc' ? 'desc' : 'asc';
    orderBtn.textContent = state.order === 'asc' ? '↑ Asc' : '↓ Desc';
    apply();
  });

  const renderList = (res: Collection<Series>): HTMLElement => {
    const rows = (res.items ?? []).map((s) => {
      const cb = h('input', {
        type: 'checkbox',
        checked: s.monitored,
        disabled: !isAdmin(),
        title: isAdmin() ? 'Toggle monitored' : 'Admin only',
        onChange: async (e: Event) => {
          const target = e.target as HTMLInputElement;
          try {
            await apiPatch(`/series/${s.id}`, { monitored: target.checked });
            toast(`${s.name}: ${target.checked ? 'monitored' : 'unmonitored'}`, 'ok');
            s.monitored = target.checked;
          } catch (err) {
            target.checked = !target.checked;
            toastError(err, 'Update failed');
          }
        },
      });
      return [
        link(`/series/${s.id}`, s.name),
        s.author || '—',
        cb,
        s.last_num === null || s.last_num === undefined ? '—' : String(s.last_num),
        h(
          'span',
          { title: `${s.owned_count} owned / ${s.missing_count} missing` },
          `${s.book_count ?? 0} (${s.owned_count ?? 0}/${s.missing_count ?? 0})`,
        ),
        statusBadge(s.status),
        h('span', { class: 'badges' }, ...(s.sources ?? []).map((src) => badge(src, 'muted'))),
        h('span', { title: fmtDate(s.updated_at) }, fmtRelative(s.updated_at)),
      ];
    });

    return h(
      'div',
      null,
      table(
        ['Name', 'Author', 'Monitored', 'Last #', 'Books (own/miss)', 'Status', 'Sources', 'Updated'],
        rows,
        { empty: 'No series match this filter.' },
      ),
      pager(res.page ?? state.page, res.page_size ?? state.pageSize, res.total ?? 0, (p) => {
        state.page = p;
        load();
      }),
    );
  };

  root.append(
    pageHeader(
      'Series',
      'Tracked book series and their volume counts',
      h(
        'button',
        {
          class: 'btn',
          onClick: () => {
            const modal = openSeriesForm(null, () => {
              modal.close();
              load();
            });
          },
        },
        '+ Add series',
      ),
      h('button', { class: 'btn', onClick: load }, 'Refresh'),
    ),
    card(
      undefined,
      h(
        'div',
        { class: 'filters' },
        h('div', { class: 'filter-grow' }, qInput),
        monSel,
        sortSel,
        orderBtn,
        h('button', { class: 'btn btn-primary', onClick: apply }, 'Apply'),
      ),
    ),
    content,
  );

  // Only admins can create series.
  if (!isAdmin()) {
    const addBtn = root.querySelector<HTMLButtonElement>('.page-head-actions .btn');
    if (addBtn) addBtn.style.display = 'none';
  }
  void load();
  return root;
}

export function openSeriesForm(existing: Series | null, onSaved: (s: Series) => void): ReturnType<typeof openModal> {
  const isEdit = !!existing;
  const name = textInput('name', existing?.name ?? '', { required: true });
  const author = textInput('author', existing?.author ?? '');
  const monitored = checkboxField('Monitored', 'monitored', existing ? existing.monitored : true);
  const lastNum = numberInput('last_num', existing?.last_num ?? '', { min: 0, step: 1, placeholder: 'highest known volume' });
  const query = textInput('query', existing?.query ?? '', { placeholder: 'search query override' });
  const match = textInput('match', (existing?.match ?? []).join(', '), { placeholder: 'token1, token2' });
  const status = selectInput(
    'status',
    [['continuing', 'continuing'], ['ended', 'ended'], ['unknown', 'unknown']],
    existing?.status ?? 'continuing',
  );
  const relpath = textInput('library_relpath', existing?.library_relpath ?? '', { placeholder: 'Author/Series' });
  const msg = h('div', { class: 'form-msg' });
  const saveBtn = h('button', { class: 'btn btn-primary', type: 'submit' }, isEdit ? 'Save changes' : 'Create series') as HTMLButtonElement;

  const form = h(
    'form',
    {
      class: 'stack',
      onSubmit: async (e: Event) => {
        e.preventDefault();
        msg.replaceChildren();
        if (!name.value.trim()) {
          msg.replaceChildren(h('div', { class: 'alert alert-error' }, 'Name is required.'));
          return;
        }
        const body: Record<string, unknown> = {
          name: name.value.trim(),
          author: author.value.trim(),
          monitored: (monitored.querySelector('input[type=checkbox]') as HTMLInputElement).checked,
          query: query.value,
          match: match.value
            .split(',')
            .map((t) => t.trim())
            .filter(Boolean),
          status: status.value,
          library_relpath: relpath.value.trim(),
        };
        if (lastNum.value !== '') body.last_num = Number(lastNum.value);
        saveBtn.disabled = true;
        saveBtn.textContent = 'Saving…';
        try {
          const saved = isEdit
            ? await apiPatch<Series>(`/series/${existing!.id}`, body)
            : await apiPost<Series>('/series', body);
          toast(isEdit ? 'Series updated' : 'Series created', 'ok');
          onSaved(saved);
        } catch (err) {
          msg.replaceChildren(h('div', { class: 'alert alert-error' }, err instanceof Error ? err.message : String(err)));
          saveBtn.disabled = false;
          saveBtn.textContent = isEdit ? 'Save changes' : 'Create series';
        }
      },
    },
    field('Name', name),
    field('Author', author),
    h('div', { class: 'form-grid' }, monitored, field('Status', status), field('Last #', lastNum)),
    field('Query override', query, 'Used instead of the default "<series> <surname>" queries for automatic searches.'),
    field('Match tokens', match, 'Comma-separated. New-volume detection tokens.'),
    field('Library relpath', relpath, 'Folder layout under the library root: <Author>/<Series>'),
    msg,
    h(
      'div',
      { class: 'modal-actions' },
      h('button', { class: 'btn', type: 'button', onClick: () => modal.close() }, 'Cancel'),
      saveBtn,
    ),
  );
  const modal = openModal(isEdit ? `Edit series — ${existing!.name}` : 'Add series', form);
  return modal;
}

// ---------------------------------------------------------------------------
// Series detail
// ---------------------------------------------------------------------------

export function seriesDetailView(ctx: RouteContext): HTMLElement {
  const root = h('div', { class: 'view-body' });
  const id = Number(ctx.params.id);

  const load = async () => {
    mount(root, loadingBox());
    try {
      const series = await apiGet<Series>(`/series/${id}`);
      mount(root, renderDetail(series, load));
    } catch (err) {
      mount(root, errorBox(err, load));
    }
  };

  void load();
  return root;
}

function renderDetail(series: Series, reload: () => void): HTMLElement {
  const admin = isAdmin();
  const books = series.books ?? [];

  const monCb = h('input', {
    type: 'checkbox',
    checked: series.monitored,
    disabled: !admin,
    title: admin ? 'Toggle monitored' : 'Admin only',
    onChange: async (e: Event) => {
      const t = e.target as HTMLInputElement;
      try {
        await apiPatch(`/series/${series.id}`, { monitored: t.checked });
        toast(`Series ${t.checked ? 'monitored' : 'unmonitored'}`, 'ok');
        reload();
      } catch (err) {
        t.checked = !t.checked;
        toastError(err);
      }
    },
  });

  const runJob = async (name: string, btn: HTMLButtonElement) => {
    const old = btn.textContent;
    btn.disabled = true;
    btn.textContent = 'Queuing…';
    try {
      const job = await apiPost<Job>('/command', { name, seriesId: series.id, args: {} });
      toast(job.deduplicated ? `${name} already queued (#${job.id})` : `Queued ${name} (#${job.id})`, 'ok');
    } catch (err) {
      toastError(err, `${name} failed`);
    } finally {
      btn.disabled = false;
      btn.textContent = old;
    }
  };

  const searchBtn = h('button', { class: 'btn' }, 'Search missing') as HTMLButtonElement;
  searchBtn.addEventListener('click', () => runJob('SearchMissing', searchBtn));
  const refreshBtn = h('button', { class: 'btn' }, 'Refresh') as HTMLButtonElement;
  refreshBtn.addEventListener('click', () => runJob('RefreshSeries', refreshBtn));

  const releasesBox = h('div');
  const releasesBtn = h('button', { class: 'btn' }, 'Hardcover releases');
  releasesBtn.addEventListener('click', async () => {
    if (releasesBox.childElementCount) {
      releasesBox.replaceChildren();
      return;
    }
    mount(releasesBox, loadingBox('Fetching releases…'));
    try {
      const res = await apiGet<{
        provider: string;
        note?: string;
        total: number;
        items: { position: number | string; title: string; bundle: boolean; owned: boolean; new: boolean; status: string }[];
      }>(`/series/${series.id}/releases`);
      mount(
        releasesBox,
        card(
          `Releases (${res.provider}${res.provider !== 'none' ? `, ${res.total ?? res.items?.length ?? 0} volumes` : ''})`,
          res.note ? h('p', { class: 'muted' }, res.note) : null,
          res.items?.length
            ? table(
                ['#', 'Title', 'Status', 'Flags'],
                res.items.map((it) => [
                  String(it.position ?? '—'),
                  it.title,
                  statusBadge(it.status),
                  h(
                    'span',
                    { class: 'badges' },
                    it.new ? badge('new', 'accent') : null,
                    it.owned ? badge('owned', 'ok') : null,
                    it.bundle ? badge('bundle', 'warn') : null,
                  ),
                ]),
              )
            : null,
        ),
      );
    } catch (err) {
      mount(releasesBox, errorBox(err));
    }
  });

  const deleteBtn = h('button', { class: 'btn btn-danger' }, 'Delete');
  deleteBtn.addEventListener('click', async () => {
    let force = false;
    let yes = await confirmModal(
      'Delete series',
      `Delete series "${series.name}" and its books? Tracked queue/history rows may block this.`,
      'Delete',
      true,
    );
    if (!yes) return;
    try {
      await apiDelete(`/series/${series.id}`, { force: false });
    } catch (err) {
      const details = (err as { details?: Record<string, unknown> }).details;
      if (details && details.code === 'series_has_tracked_items') {
        const q = Number(details.queue ?? 0);
        const hcount = Number(details.history ?? 0);
        yes = await confirmModal(
          'Force delete?',
          `This series has ${q} queue and ${hcount} history rows. Force delete cascades books, files, queue and history rows. Continue?`,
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
      if (force) await apiDelete(`/series/${series.id}`, { force: true });
      toast('Series deleted', 'ok');
      navigate('/series');
    } catch (err) {
      toastError(err, 'Delete failed');
    }
  });

  const addBookBtn = h('button', { class: 'btn' }, '+ Add book');
  addBookBtn.addEventListener('click', () => {
    const modal = openBookForm(series, () => {
      modal.close();
      reload();
    });
  });

  const header = pageHeader(
    series.name,
    series.author || 'Unknown author',
    link('/series', '← All series'),
    admin ? h('button', { class: 'btn', onClick: () => { const m = openSeriesForm(series, () => { m.close(); reload(); }); } }, 'Edit') : null,
    searchBtn,
    refreshBtn,
    link(`/search${buildQuery({ series_id: series.id })}`, 'Interactive search'),
    releasesBtn,
    admin ? addBookBtn : null,
    admin ? deleteBtn : null,
  );

  const summary = card(
    'Overview',
    h(
      'div',
      { class: 'kv-grid' },
      kv('Monitored', h('span', { class: 'inline-check' }, monCb, h('span', null, series.monitored ? 'yes' : 'no'))),
      kv('Status', statusBadge(series.status)),
      kv('Last #', series.last_num ?? '—'),
      kv('Books', `${series.book_count ?? books.length} (owned ${series.owned_count ?? 0}, missing ${series.missing_count ?? 0})`),
      kv('Library relpath', series.library_relpath || '—'),
      kv('Kavita series', series.kavita_series_id ?? '—'),
      kv('Kavita volumes', series.kavita_volume_count ?? 0),
      kv('Hardcover ID', series.hardcover_id ?? '—'),
      kv('Meta ref', series.meta_ref || '—'),
      kv('Sources', h('span', { class: 'badges' }, ...(series.sources ?? []).map((s) => badge(s, 'muted')))),
      kv('Match tokens', (series.match ?? []).join(', ') || '—'),
      kv('Query override', series.query || '—'),
      kv('Last refreshed', fmtDate(series.last_refreshed_at)),
      kv('Added', fmtDate(series.added_at)),
      kv('Updated', fmtDate(series.updated_at)),
    ),
  );

  const bookRows = books.map((b) => {
    const cb = h('input', {
      type: 'checkbox',
      checked: b.monitored,
      disabled: !admin,
      title: admin ? 'Toggle monitored' : 'Admin only',
      onChange: async (e: Event) => {
        const t = e.target as HTMLInputElement;
        try {
          await apiPatch(`/book/${b.id}`, { monitored: t.checked });
          toast(`"${b.title}" ${t.checked ? 'monitored' : 'unmonitored'}`, 'ok');
          reload();
        } catch (err) {
          t.checked = !t.checked;
          toastError(err);
        }
      },
    });
    return [
      b.series_index_raw || (b.series_index !== null && b.series_index !== undefined ? String(b.series_index) : '—'),
      link(`/book/${b.id}`, b.title),
      b.author || '—',
      statusBadge(b.status),
      cb,
      h(
        'div',
        { class: 'row-actions' },
        link(`/search${buildQuery({ book_id: b.id })}`, 'Search'),
        admin
          ? h(
              'button',
              {
                class: 'btn btn-sm',
                title: 'Queue an automatic search for this book',
                onClick: async (ev: Event) => {
                  const btn = ev.target as HTMLButtonElement;
                  btn.disabled = true;
                  try {
                    const job = await apiPost<Job>('/command', { name: 'SearchMissing', bookId: b.id, args: {} });
                    toast(job.deduplicated ? `SearchMissing already queued (#${job.id})` : `Queued SearchMissing for "${b.title}" (#${job.id})`, 'ok');
                  } catch (err) {
                    toastError(err);
                  } finally {
                    btn.disabled = false;
                  }
                },
              },
              'Auto',
            )
          : null,
      ),
    ];
  });

  const booksCard = card(
    `Books (${books.length})`,
    table(
      ['#', 'Title', 'Author', 'Status', 'Monitored', ''],
      bookRows,
      { empty: 'No books recorded for this series yet.' },
    ),
  );

  return h('div', null, header, summary, h('div', { class: 'grid grid-2' }, booksCard, releasesBox));
}

function openBookForm(series: Series, onSaved: (b: Book) => void): ReturnType<typeof openModal> {
  const title = textInput('title', '', { required: true });
  const index = numberInput('series_index', '', { step: 'any', placeholder: 'e.g. 3 or 2.5' });
  const author = textInput('author', series.author ?? '');
  const year = numberInput('year', '');
  const isbn = textInput('isbn', '');
  const monitored = checkboxField('Monitored', 'monitored', true);
  const msg = h('div', { class: 'form-msg' });
  const saveBtn = h('button', { class: 'btn btn-primary', type: 'submit' }, 'Add book') as HTMLButtonElement;

  const form = h(
    'form',
    {
      class: 'stack',
      onSubmit: async (e: Event) => {
        e.preventDefault();
        msg.replaceChildren();
        const body: Record<string, unknown> = {
          series_id: series.id,
          title: title.value.trim(),
          author: author.value.trim(),
          isbn: isbn.value.trim(),
          monitored: (monitored.querySelector('input[type=checkbox]') as HTMLInputElement).checked,
        };
        if (index.value !== '') body.series_index = Number(index.value);
        if (year.value !== '') body.year = Number(year.value);
        saveBtn.disabled = true;
        try {
          const created = await apiPost<Book>('/book', body);
          toast(`Added "${created.title}"`, 'ok');
          onSaved(created);
        } catch (err) {
          msg.replaceChildren(h('div', { class: 'alert alert-error' }, err instanceof Error ? err.message : String(err)));
          saveBtn.disabled = false;
        }
      },
    },
    field('Title', title),
    field('Series index', index),
    field('Author', author),
    h('div', { class: 'form-grid' }, field('Year', year), field('ISBN', isbn), monitored),
    msg,
    h(
      'div',
      { class: 'modal-actions' },
      h('button', { class: 'btn', type: 'button', onClick: () => modal.close() }, 'Cancel'),
      saveBtn,
    ),
  );
  const modal = openModal(`Add book — ${series.name}`, form);
  return modal;
}
