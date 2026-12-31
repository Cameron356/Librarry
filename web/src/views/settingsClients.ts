// Settings → Download clients panel: list, create/edit, test.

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
import type { DownloadClient, TestResult } from '../types';

const KIND_OPTIONS: [string, string][] = [
  ['builtin', 'builtin (direct download into library)'],
  ['sabnzbd', 'sabnzbd (nzb)'],
  ['qbittorrent', 'qbittorrent (torrent)'],
];

const PROTOCOL_OPTIONS: [string, string][] = [
  ['http', 'http (direct / builtin)'],
  ['nzb', 'nzb'],
  ['torrent', 'torrent'],
];

const DEFAULT_PROTOCOL: Record<string, string> = { builtin: 'http', sabnzbd: 'nzb', qbittorrent: 'torrent' };

const EXTRA_HINT: Record<string, string> = {
  builtin: '{}',
  sabnzbd: '{"category_dir":""}',
  qbittorrent: '{"save_path":""}',
};

export function downloadClientsPanel(): HTMLElement {
  const root = h('div');
  const content = h('div');

  const load = async () => {
    mount(content, loadingBox('Loading download clients…'));
    try {
      const res = await apiGet<{ items: DownloadClient[] }>('/downloadclient');
      mount(content, renderClients(res.items ?? [], load));
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };

  root.append(
    card(
      'Download clients',
      h(
        'div',
        { class: 'toolbar' },
        h('button', { class: 'btn btn-primary', onClick: () => openClientForm(null, load) }, '+ Add download client'),
        h('span', { class: 'filter-grow' }),
        h('button', { class: 'btn', onClick: load }, 'Refresh'),
      ),
      h('p', { class: 'muted small' }, 'Grab routes by protocol: nzb → sabnzbd, torrent → qbittorrent, http → built-in direct fetch. Secrets are write-only and shown masked.'),
      content,
    ),
  );
  void load();
  return root;
}

function renderClients(items: DownloadClient[], reload: () => void): HTMLElement {
  const rows = items.map((c) => {
    const enableCb = h('input', {
      type: 'checkbox',
      checked: c.enabled,
      onChange: async (e: Event) => {
        const t = e.target as HTMLInputElement;
        try {
          await apiPatch(`/downloadclient/${c.id}`, { enabled: t.checked });
          toast(`${c.name}: ${t.checked ? 'enabled' : 'disabled'}`, 'ok');
          c.enabled = t.checked;
        } catch (err) {
          t.checked = !t.checked;
          toastError(err);
        }
      },
    });
    const hostCol = c.host ? `${c.host}${c.port ? `:${c.port}` : ''}${c.url_base || ''}` : '—';
    const testCell = c.last_test_at
      ? h(
          'div',
          { title: `${fmtDate(c.last_test_at)} — ${c.last_test_message || ''}` },
          h('span', { class: 'badges' }, c.last_test_ok ? badge('ok', 'ok') : badge('failed', 'error'), h('span', { class: 'muted small' }, fmtRelative(c.last_test_at))),
          h('div', { class: 'muted small truncate' }, c.last_test_message || ''),
        )
      : h('span', { class: 'muted' }, 'never tested');

    return [
      h(
        'div',
        null,
        h('strong', null, c.name),
        h('div', { class: 'muted small' }, `priority ${c.priority} · category ${c.category || '—'}${c.use_ssl ? ' · ssl' : ''}`),
      ),
      h('span', { class: 'badges' }, badge(c.kind, 'accent'), badge(c.protocol, 'muted')),
      hostCol,
      h('span', { class: 'badges' }, enableCb, c.username ? badge('user', 'muted') : null, c.password || c.api_key ? badge('secret set', 'muted') : null),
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
                const res = await apiPost<TestResult>(`/downloadclient/${c.id}/test`, {});
                showTestResult(`Download client test — ${c.name}`, res);
                reload();
              } catch (err) {
                toastError(err, 'Test failed');
              }
            },
          },
          'Test',
        ),
        h('button', { class: 'btn btn-sm', onClick: () => openClientForm(c, reload) }, 'Edit'),
        h(
          'button',
          {
            class: 'btn btn-sm btn-danger',
            onClick: async () => {
              const yes = await confirmModal('Delete download client', `Delete download client "${c.name}" (${c.kind})?`, 'Delete', true);
              if (!yes) return;
              try {
                await apiDelete(`/downloadclient/${c.id}`);
                toast('Download client deleted', 'ok');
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

  return h(
    'div',
    { class: 'table-wrap' },
    h(
      'table',
      { class: 'tbl' },
      h('thead', null, h('tr', null, ...['Client', 'Kind / protocol', 'Host', 'On', 'Last test', ''].map((t) => h('th', null, t)))),
      h(
        'tbody',
        null,
        rows.length
          ? rows.map((cells) => h('tr', null, ...cells.map((c) => h('td', null, c as unknown as Node))))
          : h('tr', null, h('td', { colspan: '6', class: 'empty' }, 'No download clients configured.')),
      ),
    ),
  );
}

function showTestResult(title: string, res: TestResult): void {
  let m: ReturnType<typeof openModal>;
  const body = h(
    'div',
    { class: 'stack' },
    h('div', { class: 'badges' }, res.ok ? badge('ok', 'ok') : badge('failed', 'error'), res.elapsed_ms !== undefined ? badge(`${res.elapsed_ms} ms`, 'muted') : null),
    h('p', null, res.message || '—'),
    res.details && Object.keys(res.details).length ? h('div', null, h('h3', null, 'Details'), pre(res.details)) : null,
    h('div', { class: 'modal-actions' }, h('button', { class: 'btn', onClick: () => m.close() }, 'Close')),
  );
  m = openModal(title, body, { wide: true });
}

function openClientForm(existing: DownloadClient | null, onSaved: () => void): void {
  const isEdit = !!existing;
  const name = textInput('name', existing?.name ?? '', { required: true });
  const kind = selectInput('kind', KIND_OPTIONS, existing?.kind ?? 'builtin');
  const protocol = selectInput('protocol', PROTOCOL_OPTIONS, existing?.protocol ?? 'http');
  const host = textInput('host', existing?.host ?? '', { placeholder: 'ftower.lan' });
  const port = numberInput('port', existing?.port ?? '', { min: 1, max: 65535, placeholder: '8080' });
  const useSsl = checkboxField('Use SSL (https)', 'use_ssl', existing ? existing.use_ssl : false);
  const urlBase = textInput('url_base', existing?.url_base ?? '', { placeholder: '/sabnzbd' });
  const username = textInput('username', existing?.username ?? '');
  const password = h('input', {
    type: 'password',
    name: 'password',
    autocomplete: 'new-password',
    placeholder: existing && existing.password ? `${existing.password} — leave blank to keep` : 'Password',
  }) as HTMLInputElement;
  const apiKey = h('input', {
    type: 'password',
    name: 'api_key',
    autocomplete: 'new-password',
    placeholder: existing && existing.api_key ? `${existing.api_key} — leave blank to keep` : 'API key',
  }) as HTMLInputElement;
  const category = textInput('category', existing?.category ?? 'books');
  const priority = numberInput('priority', existing?.priority ?? 1, { step: 1 });
  const enabled = checkboxField('Enabled', 'enabled', existing ? existing.enabled : true);
  const extra = textareaInput('extra', existing ? JSON.stringify(existing.extra ?? {}, null, 2) : '{}', { rows: '3' });
  const extraHint = h('span', { class: 'hint' }, `Example: ${EXTRA_HINT[kind.value] ?? '{}'}`);
  const applyKind = () => {
    protocol.value = DEFAULT_PROTOCOL[kind.value] ?? 'http';
    extraHint.textContent = `Example: ${EXTRA_HINT[kind.value] ?? '{}'}`;
    extra.placeholder = EXTRA_HINT[kind.value] ?? '{}';
  };
  kind.addEventListener('change', applyKind);
  applyKind();

  const msg = h('div', { class: 'form-msg' });
  const testOut = h('div', { class: 'form-msg' });
  const cb = (w: HTMLElement) => (w.querySelector('input[type=checkbox]') as HTMLInputElement).checked;

  const buildBody = (): Record<string, unknown> | null => {
    const extraRaw = extra.value.trim() || '{}';
    let extraObj: unknown;
    try {
      extraObj = JSON.parse(extraRaw);
      if (extraObj === null || typeof extraObj !== 'object' || Array.isArray(extraObj)) throw new Error('must be a JSON object');
    } catch (e) {
      msg.replaceChildren(h('div', { class: 'alert alert-error' }, `extra is not valid JSON: ${e instanceof Error ? e.message : String(e)}`));
      return null;
    }
    const body: Record<string, unknown> = {
      name: name.value.trim(),
      kind: kind.value,
      protocol: protocol.value,
      host: host.value.trim(),
      use_ssl: cb(useSsl),
      url_base: urlBase.value.trim(),
      username: username.value.trim(),
      category: category.value.trim() || 'books',
      priority: Number(priority.value || 1),
      enabled: cb(enabled),
      extra: extraObj,
    };
    if (port.value !== '') body.port = Number(port.value);
    const pw = password.value.trim();
    const ak = apiKey.value.trim();
    if (!isEdit) {
      if (pw) body.password = pw;
      if (ak) body.api_key = ak;
    } else {
      if (pw && !pw.startsWith('••••')) body.password = pw;
      if (ak && !ak.startsWith('••••')) body.api_key = ak;
    }
    return body;
  };

  const testBtn = h('button', { class: 'btn', type: 'button' }, 'Test') as HTMLButtonElement;
  testBtn.addEventListener('click', async () => {
    msg.replaceChildren();
    testOut.replaceChildren();
    const body = buildBody();
    if (!body) return;
    testBtn.disabled = true;
    try {
      let res: TestResult;
      const typedSecret = password.value.trim() || apiKey.value.trim();
      if (isEdit && !typedSecret) {
        res = await apiPost<TestResult>(`/downloadclient/${existing!.id}/test`, {});
      } else {
        res = await apiPost<TestResult>('/downloadclient/test', body);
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

  const saveBtn = h('button', { class: 'btn btn-primary', type: 'submit' }, isEdit ? 'Save changes' : 'Create download client') as HTMLButtonElement;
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
          if (isEdit) await apiPut<DownloadClient>(`/downloadclient/${existing!.id}`, body);
          else await apiPost<DownloadClient>('/downloadclient', body);
          toast(isEdit ? 'Download client updated' : 'Download client created', 'ok');
          modal.close();
          onSaved();
        } catch (err) {
          msg.replaceChildren(h('div', { class: 'alert alert-error' }, err instanceof Error ? err.message : String(err)));
          saveBtn.disabled = false;
        }
      },
    },
    h('div', { class: 'form-grid' }, field('Name', name), field('Kind', kind)),
    h('div', { class: 'form-grid' }, field('Protocol', protocol, 'Determines which releases route to this client.'), field('Category', category, 'Client category / label for downloads (default "books").')),
    h('div', { class: 'form-grid' }, field('Host', host), field('Port', port), field('URL base', urlBase), useSsl),
    h('div', { class: 'form-grid' }, field('Username', username), field('Password', password), field('API key', apiKey)),
    h('div', { class: 'form-grid' }, field('Priority', priority, 'Lower = tried first'), enabled, h('div')),
    field('Extra (JSON)', extra),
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
  const modal = openModal(isEdit ? `Edit download client — ${existing!.name}` : 'Add download client', form, { wide: true });
}
