// Settings → Indexers panel: list, create/edit, test, caps, Prowlarr import.

import { apiDelete, apiGet, apiPatch, apiPost, apiPut } from '../api';
import {
  badge,
  card,
  checkboxField,
  confirmModal,
  errorBox,
  field,
  fmtDate,
  fmtRelative,
  h,
  loadingBox,
  mount,
  numberInput,
  openModal,
  pre,
  selectInput,
  textareaInput,
  textInput,
  toast,
  toastError,
} from '../dom';
import type { Indexer, TestResult } from '../types';

const KIND_OPTIONS: [string, string][] = [
  ['torznab', 'torznab (Prowlarr / torrent indexer)'],
  ['newznab', 'newznab (Prowlarr / usenet indexer)'],
  ['libgen', 'libgen (built-in direct download)'],
  ['zlib_phone', 'zlib_phone (Android phone gate)'],
];

const EXTRA_HINTS: Record<string, string> = {
  torznab: '{"prowlarr_indexer_id":1,"protocol":"torrent","use_booksearch":false,"category_extra":[7010],"limit":100}',
  newznab: '{"prowlarr_indexer_id":2,"protocol":"usenet","use_booksearch":false,"limit":100}',
  libgen: '{"base_url":"https://libgen.gl","fallback_url":"https://libgen.bz"}',
  zlib_phone: '{"serial":"","adb":"adb","force_enabled":false}',
};

export function indexersPanel(): HTMLElement {
  const root = h('div');
  const content = h('div');

  const load = async () => {
    mount(content, loadingBox('Loading indexers…'));
    try {
      const res = await apiGet<{ items: Indexer[] }>('/indexer');
      mount(content, renderTable(res.items ?? [], load));
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };

  const addBtn = h('button', { class: 'btn btn-primary', onClick: () => openIndexerForm(null, load) }, '+ Add indexer');
  const importBtn = h('button', { class: 'btn', onClick: () => openProwlarrImport(load) }, 'Import from Prowlarr');
  const refreshBtn = h('button', { class: 'btn', onClick: load }, 'Refresh');

  root.append(
    card(
      'Indexers',
      h('div', { class: 'toolbar' }, addBtn, importBtn, h('span', { class: 'filter-grow' }), refreshBtn),
      h('p', { class: 'muted small' }, 'Prowlarr is used per-indexer through its Torznab proxy: url = http://prowlarr:9696/<indexerId>/api and api_key = Prowlarr API key.'),
      content,
    ),
  );
  void load();
  return root;
}

function renderTable(items: Indexer[], reload: () => void): HTMLElement {
  const rows = items.map((x) => {
    const enableCb = h('input', {
      type: 'checkbox',
      checked: x.enabled,
      onChange: async (e: Event) => {
        const t = e.target as HTMLInputElement;
        try {
          await apiPatch(`/indexer/${x.id}`, { enabled: t.checked });
          toast(`${x.name}: ${t.checked ? 'enabled' : 'disabled'}`, 'ok');
          x.enabled = t.checked;
        } catch (err) {
          t.checked = !t.checked;
          toastError(err);
        }
      },
    });
    const testCell = x.last_test_at
      ? h(
          'div',
          { title: `${fmtDate(x.last_test_at)} — ${x.last_test_message || ''}` },
          h('span', { class: 'badges' }, x.last_test_ok ? badge('ok', 'ok') : badge('failed', 'error'), h('span', { class: 'muted small' }, fmtRelative(x.last_test_at))),
          h('div', { class: 'muted small truncate' }, x.last_test_message || ''),
        )
      : h('span', { class: 'muted' }, 'never tested');

    const extraSummary = Object.keys(x.extra ?? {}).length ? JSON.stringify(x.extra) : '—';

    const body = h(
      'div',
      null,
      h(
        'div',
        { class: 'kv-grid' },
        h('span', { class: 'muted small' }, `url: ${x.url || '—'}`),
        h('span', { class: 'muted small' }, `api_path: ${x.api_path || '—'}`),
        h('span', { class: 'muted small' }, `categories: ${(x.categories ?? []).join(', ')}`),
        h('span', { class: 'muted small' }, `api_key: ${x.api_key || '—'}`),
        h('span', { class: 'muted small truncate' }, `extra: ${extraSummary}`),
      ),
    );

    return [
      h('div', null, h('strong', null, x.name), body),
      badge(x.kind, 'accent'),
      h('span', null, `P${x.priority}`),
      h('span', { class: 'badges' }, enableCb, cardFlags(x)),
      testCell,
      h(
        'div',
        { class: 'row-actions' },
        h(
          'button',
          {
            class: 'btn btn-sm',
            onClick: async () => {
              try {
                const res = await apiPost<TestResult>(`/indexer/${x.id}/test`, {});
                showTestResult(`Indexer test — ${x.name}`, res);
                reload();
              } catch (err) {
                toastError(err, 'Test failed');
              }
            },
          },
          'Test',
        ),
        h(
          'button',
          {
            class: 'btn btn-sm',
            onClick: async () => {
              try {
                const caps = await apiGet<unknown>(`/indexer/${x.id}/caps`);
                let m: ReturnType<typeof openModal>;
                m = openModal(`Caps — ${x.name}`, h('div', { class: 'stack' }, pre(caps), h('div', { class: 'modal-actions' }, h('button', { class: 'btn', onClick: () => m.close() }, 'Close'))), { wide: true });
              } catch (err) {
                toastError(err, 'Caps failed');
              }
            },
          },
          'Caps',
        ),
        h('button', { class: 'btn btn-sm', onClick: () => openIndexerForm(x, reload) }, 'Edit'),
        h(
          'button',
          {
            class: 'btn btn-sm btn-danger',
            onClick: async () => {
              const yes = await confirmModal('Delete indexer', `Delete indexer "${x.name}" (${x.kind})?`, 'Delete', true);
              if (!yes) return;
              try {
                await apiDelete(`/indexer/${x.id}`);
                toast('Indexer deleted', 'ok');
                reload();
              } catch (err) {
                toastError(err, 'Delete failed');
              }
            },
          },
          'Delete',
        ),
      ),
    ];
  });

  // Combine into rows: first cell is name+details, then kind, priority, enable+flags, test, actions.
  const tableRows = rows.map((r) => [r[0], r[1], r[2], r[3], r[4], r[5]]);
  return h(
    'div',
    { class: 'table-wrap' },
    h(
      'table',
      { class: 'tbl' },
      h('thead', null, h('tr', null, ...['Indexer', 'Kind', 'Prio', 'On / flags', 'Last test', ''].map((t) => h('th', null, t)))),
      h(
        'tbody',
        null,
        tableRows.length
          ? tableRows.map((cells) => h('tr', null, ...cells.map((c) => h('td', null, c as unknown as Node))))
          : h('tr', null, h('td', { colspan: '6', class: 'empty' }, 'No indexers configured.')),
      ),
    ),
  );
}

function cardFlags(x: Indexer): unknown[] {
  return [
    x.enable_automatic_search ? badge('auto', 'ok') : badge('auto off', 'muted'),
    x.enable_interactive_search ? badge('interactive', 'ok') : badge('interactive off', 'muted'),
  ];
}

function showTestResult(title: string, res: TestResult): void {
  const body = h(
    'div',
    { class: 'stack' },
    h('div', { class: 'badges' }, res.ok ? badge('ok', 'ok') : badge('failed', 'error'), res.elapsed_ms !== undefined ? badge(`${res.elapsed_ms} ms`, 'muted') : null),
    h('p', null, res.message || '—'),
    res.details && Object.keys(res.details).length ? h('div', null, h('h3', null, 'Details'), pre(res.details)) : null,
    h('div', { class: 'modal-actions' }, h('button', { class: 'btn', onClick: () => m.close() }, 'Close')),
  );
  const m = openModal(title, body, { wide: true });
}

function openIndexerForm(existing: Indexer | null, onSaved: () => void): ReturnType<typeof openModal> {
  const isEdit = !!existing;
  const name = textInput('name', existing?.name ?? '', { required: true });
  const kind = selectInput('kind', KIND_OPTIONS, existing?.kind ?? 'torznab');
  const url = textInput('url', existing?.url ?? '', { placeholder: 'http://prowlarr:9696/1/api' });
  const apiKey = h('input', {
    type: 'password',
    name: 'api_key',
    autocomplete: 'new-password',
    placeholder: existing && existing.api_key ? `${existing.api_key} — leave blank to keep` : 'Prowlarr / indexer API key',
  }) as HTMLInputElement;
  const apiPath = textInput('api_path', existing?.api_path ?? '/api');
  const categories = textInput('categories', (existing?.categories ?? [7000]).join(', '), { placeholder: '7000, 7020' });
  const priority = numberInput('priority', existing?.priority ?? 25, { step: 1 });
  const enabled = checkboxField('Enabled', 'enabled', existing ? existing.enabled : true);
  const autoSearch = checkboxField('Automatic search', 'enable_automatic_search', existing ? existing.enable_automatic_search : true);
  const interactive = checkboxField('Interactive search', 'enable_interactive_search', existing ? existing.enable_interactive_search : true);
  const extra = textareaInput('extra', existing ? JSON.stringify(existing.extra ?? {}, null, 2) : '{}', { rows: '4', placeholder: EXTRA_HINTS[kind.value] });
  const extraHint = h('span', { class: 'hint' }, `Kind defaults: ${EXTRA_HINTS.torznab}`);
  const hintFor = (k: string) => {
    extraHint.textContent = EXTRA_HINTS[k] ? `Example: ${EXTRA_HINTS[k]}` : '';
    extra.placeholder = EXTRA_HINTS[k] ?? '{}';
  };
  hintFor(kind.value);
  kind.addEventListener('change', () => hintFor(kind.value));

  const msg = h('div', { class: 'form-msg' });
  const testOut = h('div', { class: 'form-msg' });
  const cb = (w: HTMLElement) => (w.querySelector('input[type=checkbox]') as HTMLInputElement).checked;

  const buildBody = (opts: { forTest?: boolean } = {}): Record<string, unknown> | null => {
    const extraRaw = extra.value.trim() || '{}';
    let extraObj: unknown;
    try {
      extraObj = JSON.parse(extraRaw);
      if (extraObj === null || typeof extraObj !== 'object' || Array.isArray(extraObj)) throw new Error('must be a JSON object');
    } catch (e) {
      msg.replaceChildren(h('div', { class: 'alert alert-error' }, `extra is not valid JSON: ${e instanceof Error ? e.message : String(e)}`));
      return null;
    }
    const cats = categories.value
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean)
      .map((s) => Number(s));
    if (cats.some((n) => !Number.isInteger(n) || n <= 0)) {
      msg.replaceChildren(h('div', { class: 'alert alert-error' }, 'categories must be a comma-separated list of integers (e.g. 7000, 7020).'));
      return null;
    }
    const body: Record<string, unknown> = {
      name: name.value.trim(),
      kind: kind.value,
      url: url.value.trim(),
      api_path: apiPath.value.trim() || '/api',
      categories: cats.length ? cats : [7000],
      priority: Number(priority.value || 25),
      enabled: cb(enabled),
      enable_automatic_search: cb(autoSearch),
      enable_interactive_search: cb(interactive),
      extra: extraObj,
    };
    const keyVal = apiKey.value.trim();
    if (!isEdit) {
      body.api_key = keyVal;
    } else if (keyVal && !keyVal.startsWith('••••')) {
      body.api_key = keyVal;
    }
    if (opts.forTest && !body.api_key && existing) {
      // saved test falls back to stored key server-side; see test handler below
    }
    return body;
  };

  const testBtn = h('button', { class: 'btn', type: 'button' }, 'Test') as HTMLButtonElement;
  testBtn.addEventListener('click', async () => {
    msg.replaceChildren();
    testOut.replaceChildren();
    const body = buildBody({ forTest: true });
    if (!body) return;
    testBtn.disabled = true;
    try {
      let res: TestResult;
      const typedKey = apiKey.value.trim();
      if (isEdit && !typedKey) {
        res = await apiPost<TestResult>(`/indexer/${existing!.id}/test`, {});
      } else {
        res = await apiPost<TestResult>('/indexer/test', body);
      }
      mount(
        testOut,
        h(
          'div',
          { class: `alert alert-${res.ok ? 'ok' : 'error'}` },
          `${res.ok ? 'Test passed' : 'Test failed'}: ${res.message || '—'}${res.elapsed_ms !== undefined ? ` (${res.elapsed_ms} ms)` : ''}`,
        ),
        res.details && Object.keys(res.details).length ? pre(res.details) : null,
      );
    } catch (err) {
      testOut.replaceChildren(h('div', { class: 'alert alert-error' }, err instanceof Error ? err.message : String(err)));
    } finally {
      testBtn.disabled = false;
    }
  });

  const saveBtn = h('button', { class: 'btn btn-primary', type: 'submit' }, isEdit ? 'Save changes' : 'Create indexer') as HTMLButtonElement;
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
        const body = buildBody();
        if (!body) return;
        saveBtn.disabled = true;
        try {
          if (isEdit) await apiPut<Indexer>(`/indexer/${existing!.id}`, body);
          else await apiPost<Indexer>('/indexer', body);
          toast(isEdit ? 'Indexer updated' : 'Indexer created', 'ok');
          modal.close();
          onSaved();
        } catch (err) {
          msg.replaceChildren(h('div', { class: 'alert alert-error' }, err instanceof Error ? err.message : String(err)));
          saveBtn.disabled = false;
        }
      },
    },
    h('div', { class: 'form-grid' }, field('Name', name), field('Kind', kind)),
    h('div', { class: 'form-grid' }, field('URL', url, 'Torznab base URL including indexer id, e.g. http://prowlarr:9696/1/api'), field('API key', apiKey)),
    h('div', { class: 'form-grid' }, field('API path', apiPath), field('Categories', categories, 'Comma-separated Torznab category IDs (7000 = Books)')),
    h('div', { class: 'form-grid' }, field('Priority', priority, 'Lower = tried earlier'), enabled),
    h('div', { class: 'form-grid' }, autoSearch, interactive, h('div')),
    field('Extra (JSON)', extra, undefined),
    extraHint,
    testOut,
    msg,
    h(
      'div',
      { class: 'modal-actions' },
      h('button', { class: 'btn', type: 'button', onClick: () => modal.close() }, 'Cancel'),
      testBtn,
      saveBtn,
    ),
  );
  const modal = openModal(isEdit ? `Edit indexer — ${existing!.name}` : 'Add indexer', form, { wide: true });
  return modal;
}

function openProwlarrImport(onDone: () => void): void {
  const url = textInput('url', 'http://prowlarr:9696', { placeholder: 'http://prowlarr:9696' });
  const apiKey = h('input', { type: 'password', name: 'api_key', autocomplete: 'new-password', placeholder: 'Prowlarr API key' }) as HTMLInputElement;
  const protoT = checkboxField('Torrent indexers → torznab', 'torrent', true);
  const protoU = checkboxField('Usenet indexers → newznab', 'usenet', true);
  const cats = textInput('categories', '7000', { placeholder: '7000' });
  const msg = h('div', { class: 'form-msg' });
  const btn = h('button', { class: 'btn btn-primary', type: 'submit' }, 'Import') as HTMLButtonElement;

  const form = h(
    'form',
    {
      class: 'stack',
      onSubmit: async (e: Event) => {
        e.preventDefault();
        msg.replaceChildren();
        const protocols: string[] = [];
        if ((protoT.querySelector('input') as HTMLInputElement).checked) protocols.push('torrent');
        if ((protoU.querySelector('input') as HTMLInputElement).checked) protocols.push('usenet');
        const categories = cats.value
          .split(',')
          .map((s) => Number(s.trim()))
          .filter((n) => Number.isInteger(n) && n > 0);
        btn.disabled = true;
        btn.textContent = 'Importing…';
        try {
          const res = await apiPost<{ created: number; updated: number; skipped: number; items: Indexer[] }>('/indexer/import/prowlarr', {
            url: url.value.trim(),
            api_key: apiKey.value.trim(),
            protocols,
            categories: categories.length ? categories : [7000],
          });
          toast(`Prowlarr import: ${res.created} created, ${res.updated} updated, ${res.skipped} skipped`, 'ok', 7000);
          modal.close();
          onDone();
        } catch (err) {
          msg.replaceChildren(h('div', { class: 'alert alert-error' }, err instanceof Error ? err.message : String(err)));
          btn.disabled = false;
          btn.textContent = 'Import';
        }
      },
    },
    field('Prowlarr URL', url),
    field('Prowlarr API key', apiKey),
    h('div', { class: 'form-grid' }, protoT, protoU),
    field('Categories', cats, 'Categories to assign to the imported rows (default 7000 books).'),
    msg,
    h(
      'div',
      { class: 'modal-actions' },
      h('button', { class: 'btn', type: 'button', onClick: () => modal.close() }, 'Cancel'),
      btn,
    ),
  );
  const modal = openModal('Import indexers from Prowlarr', form, { wide: true });
}
