// Settings → Credentials panel: list, add/edit (schema-driven from GET /sources), test.

import { apiDelete, apiGet, apiPost, apiPut } from '../api';
import {
  badge,
  card,
  checkboxField,
  confirmModal,
  errorBox,
  field,
  fmtDate,
  fmtRelative,
  formatError,
  h,
  loadingBox,
  mount,
  numberInput,
  openModal,
  pre,
  selectInput,
  statusBadge,
  textInput,
  toast,
  toastError,
} from '../dom';
import type { Credential, SourceDef, SourceField, TestResult } from '../types';

interface CredTestResult extends TestResult {
  status?: string;
  quota?: { limit?: number; used?: number; day?: string } | null;
}

export function credentialsPanel(): HTMLElement {
  const root = h('div');
  const content = h('div');
  let sources: SourceDef[] = [];

  const load = async () => {
    mount(content, loadingBox('Loading credentials…'));
    try {
      const [creds, src] = await Promise.all([
        apiGet<{ items: Credential[] }>('/credential'),
        apiGet<{ items: SourceDef[] }>('/sources'),
      ]);
      sources = src.items ?? [];
      mount(content, renderCredentials(creds.items ?? [], sources, load));
    } catch (err) {
      mount(content, errorBox(err, load));
    }
  };

  const addBtn = h(
    'button',
    {
      class: 'btn btn-primary',
      onClick: () => {
        if (!sources.length) {
          toast('Source registry not loaded yet — press Refresh and retry', 'error');
          return;
        }
        openCredentialForm(null, sources, load);
      },
    },
    '+ Add credential',
  );

  root.append(
    card(
      'Credentials',
      h('div', { class: 'toolbar' }, addBtn, h('span', { class: 'filter-grow' }), h('button', { class: 'btn', onClick: load }, 'Refresh')),
      h('p', { class: 'muted small' }, 'Secrets are encrypted at rest and never returned by the API — only a mask and the field names are shown. Field definitions come from GET /sources.'),
      content,
    ),
  );
  void load();
  return root;
}

function renderCredentials(items: Credential[], sources: SourceDef[], reload: () => void): HTMLElement {
  const labelFor = (kind: string) => sources.find((s) => s.kind === kind)?.label ?? kind;
  const rows = items.map((c) => {
    const statusCell = h(
      'div',
      null,
      statusBadge(c.status),
      c.status_message ? h('div', { class: 'muted small truncate' }, c.status_message) : null,
    );
    const secretCell = c.secret_set
      ? h(
          'div',
          null,
          h('code', null, c.secret_mask || '••••'),
          h('div', { class: 'badges' }, ...(c.secret_fields ?? []).map((f) => badge(f, 'muted'))),
        )
      : h('span', { class: 'muted' }, 'no secret stored');
    const quotaCell = c.quota
      ? h(
          'span',
          { title: c.quota.day ? `day ${c.quota.day}` : '' },
          `${c.quota.used ?? 0} / ${c.quota.limit ?? 0}`,
          c.quota.day ? h('div', { class: 'muted small' }, c.quota.day) : null,
        )
      : '—';
    const testCell = c.last_test_at
      ? h(
          'div',
          { title: fmtDate(c.last_test_at) },
          h('span', { class: 'badges' }, c.last_test_ok ? badge('ok', 'ok') : badge('failed', 'error'), h('span', { class: 'muted small' }, fmtRelative(c.last_test_at))),
        )
      : h('span', { class: 'muted' }, 'never tested');
    return [
      h(
        'div',
        null,
        h('strong', null, c.label),
        h('div', { class: 'muted small' }, `${labelFor(c.kind)} · ${c.kind}${c.enabled ? '' : ' · disabled'}`),
      ),
      statusCell,
      secretCell,
      quotaCell,
      `P${c.priority ?? 100}`,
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
                const res = await apiPost<CredTestResult>(`/credential/${c.id}/test`, {});
                showCredTestResult(c, res);
                reload();
              } catch (err) {
                toastError(err, 'Test failed');
              }
            },
          },
          'Test',
        ),
        h('button', { class: 'btn btn-sm', onClick: () => openCredentialForm(c, sources, reload) }, 'Edit'),
        h(
          'button',
          {
            class: 'btn btn-sm btn-danger',
            onClick: async () => {
              const yes = await confirmModal('Delete credential', `Delete credential "${c.label}" (${c.kind})?`, 'Delete', true);
              if (!yes) return;
              try {
                await apiDelete(`/credential/${c.id}`);
                toast('Credential deleted', 'ok');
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
      h('thead', null, h('tr', null, ...['Credential', 'Status', 'Secret', 'Quota', 'Prio', 'Last test', ''].map((t) => h('th', null, t)))),
      h(
        'tbody',
        null,
        rows.length
          ? rows.map((cells) => h('tr', null, ...cells.map((c) => h('td', null, c as unknown as Node))))
          : h('tr', null, h('td', { colspan: '7', class: 'empty' }, 'No credentials yet. Add a library card, account or token above.')),
      ),
    ),
  );
}

function showCredTestResult(c: Credential, res: CredTestResult): void {
  let m: ReturnType<typeof openModal>;
  const body = h(
    'div',
    { class: 'stack' },
    h(
      'div',
      { class: 'badges' },
      res.ok ? badge('ok', 'ok') : badge('failed', 'error'),
      res.status ? statusBadge(res.status) : null,
      res.elapsed_ms !== undefined ? badge(`${res.elapsed_ms} ms`, 'muted') : null,
    ),
    h('p', null, res.message || '—'),
    res.quota
      ? h('div', { class: 'kv-grid' }, h('span', { class: 'kv' }, h('span', { class: 'kv-label' }, 'Quota'), h('span', { class: 'kv-value' }, `${res.quota.used ?? 0} / ${res.quota.limit ?? 0}${res.quota.day ? ` (${res.quota.day})` : ''}`)))
      : null,
    res.details && Object.keys(res.details).length ? h('div', null, h('h3', null, 'Details'), pre(res.details)) : null,
    h('div', { class: 'modal-actions' }, h('button', { class: 'btn', onClick: () => m.close() }, 'Close')),
  );
  m = openModal(`Credential test — ${c.label}`, body, { wide: true });
}

interface RenderedField {
  spec: SourceField;
  el: HTMLInputElement;
}

function openCredentialForm(existing: Credential | null, sources: SourceDef[], onSaved: () => void): void {
  const isEdit = !!existing;
  const kindOptions: [string, string][] = sources.map((s) => [
    s.kind,
    `${s.label} — ${s.kind}${s.implemented ? '' : ' (unsupported)'}`,
  ]);
  const kind = selectInput('kind', kindOptions, existing?.kind ?? (sources[0]?.kind ?? 'libby_card'));
  kind.disabled = isEdit;
  const label = textInput('label', existing?.label ?? '', { placeholder: 'e.g. DoD MWR Library — Cameron', required: true });
  const priority = numberInput('priority', existing?.priority ?? 100, { step: 1 });
  const enabled = checkboxField('Enabled', 'enabled', existing ? existing.enabled : true);
  const fieldsBox = h('div', { class: 'stack' });
  const msg = h('div', { class: 'form-msg' });
  const secretNote = h('div');

  let settingsRefs: RenderedField[] = [];
  let secretRefs: RenderedField[] = [];
  let clearSecretCb: HTMLInputElement | null = null;

  const renderFields = () => {
    settingsRefs = [];
    secretRefs = [];
    clearSecretCb = null;
    fieldsBox.replaceChildren();
    secretNote.replaceChildren();
    const def = sources.find((s) => s.kind === kind.value);
    if (!def) {
      fieldsBox.appendChild(h('p', { class: 'muted' }, 'Unknown credential kind.'));
      return;
    }
    const fields = def.fields ?? [];
    if (!fields.length) {
      fieldsBox.appendChild(h('p', { class: 'muted' }, 'This kind has no fields to configure.'));
    }
    const sameKind = isEdit && existing?.kind === kind.value;
    const settingsFields = fields.filter((f) => !f.secret);
    const secretFields = fields.filter((f) => f.secret);

    for (const spec of settingsFields) {
      const existingVal = sameKind ? existing?.settings?.[spec.name] : undefined;
      const el = buildInput(spec, existingVal, existingVal === undefined ? defaultOf(spec) : existingVal, '');
      settingsRefs.push({ spec, el });
      fieldsBox.appendChild(field(`${spec.name}${spec.required ? ' *' : ''}`, el, spec.help));
    }
    if (secretFields.length) {
      fieldsBox.appendChild(h('h3', null, 'Secret fields'));
      for (const spec of secretFields) {
        const el = buildInput(spec, '', '', sameKind && existing?.secret_set ? `${existing.secret_mask || '••••'} — leave blank to keep stored value` : '');
        secretRefs.push({ spec, el });
        fieldsBox.appendChild(field(`${spec.name}${spec.required ? ' *' : ''} (secret)`, el, spec.help));
      }
      if (sameKind && existing?.secret_set) {
        const wrap = checkboxField('Clear stored secret', 'clear_secret', false, 'Sends secret: null, removing the encrypted secret from this credential.');
        clearSecretCb = wrap.querySelector('input[type=checkbox]');
        secretNote.appendChild(wrap);
      }
    }
    if (!def.implemented) {
      secretNote.appendChild(
        h('div', { class: 'alert alert-warn' }, `Not implemented yet: ${def.reason || 'adapter unavailable'}. The credential can be saved but tests will return "unsupported".`),
      );
    }
  };

  kind.addEventListener('change', renderFields);
  renderFields();

  const collect = (): { settings: Record<string, unknown>; secret: Record<string, unknown> | null; anySecret: boolean } => {
    const settings: Record<string, unknown> = {};
    for (const { spec, el } of settingsRefs) {
      if (spec.type === 'bool') {
        settings[spec.name] = el.checked;
      } else if (spec.type === 'number') {
        const v = el.value.trim();
        if (v !== '') settings[spec.name] = Number(v);
      } else {
        const v = el.value.trim();
        if (v !== '') settings[spec.name] = v;
      }
    }
    const secret: Record<string, unknown> = {};
    let anySecret = false;
    for (const { spec, el } of secretRefs) {
      const v = el.value.trim();
      if (v !== '') {
        secret[spec.name] = v;
        anySecret = true;
      }
    }
    return { settings, secret: anySecret ? secret : null, anySecret };
  };

  const saveBtn = h('button', { class: 'btn btn-primary', type: 'submit' }, isEdit ? 'Save changes' : 'Create credential') as HTMLButtonElement;
  const form = h(
    'form',
    {
      class: 'stack',
      onSubmit: async (e: Event) => {
        e.preventDefault();
        msg.replaceChildren();
        if (!label.value.trim()) {
          msg.replaceChildren(h('div', { class: 'alert alert-error' }, 'Label is required.'));
          return;
        }
        const collected = collect();
        const settings = collected.settings;
        const anySecret = collected.anySecret;
        const body: Record<string, unknown> = {
          label: label.value.trim(),
          settings,
          priority: Number(priority.value || 100),
          enabled: (enabled.querySelector('input[type=checkbox]') as HTMLInputElement).checked,
        };
        if (!isEdit) {
          body.kind = kind.value;
          if (anySecret) body.secret = collected.secret;
        } else {
          if (anySecret) body.secret = collected.secret;
          else if (clearSecretCb?.checked) body.secret = null;
        }
        saveBtn.disabled = true;
        try {
          if (isEdit) await apiPut<Credential>(`/credential/${existing!.id}`, body);
          else await apiPost<Credential>('/credential', body);
          toast(isEdit ? 'Credential updated' : 'Credential created', 'ok');
          modal.close();
          onSaved();
        } catch (err) {
          msg.replaceChildren(h('div', { class: 'alert alert-error' }, formatError(err)));
          saveBtn.disabled = false;
        }
      },
    },
    h('div', { class: 'form-grid' }, field('Kind', kind), field('Label', label)),
    h('div', { class: 'form-grid' }, field('Priority', priority, 'Lower = tried earlier in the lending chain'), enabled, h('div')),
    fieldsBox,
    secretNote,
    msg,
    h(
      'div',
      { class: 'modal-actions' },
      h('button', { class: 'btn', type: 'button', onClick: () => modal.close() }, 'Cancel'),
      saveBtn,
    ),
  );
  const modal = openModal(isEdit ? `Edit credential — ${existing!.label}` : 'Add credential', form, { wide: true });
}

function defaultOf(spec: SourceField): unknown {
  if (spec.default !== undefined) return spec.default;
  if (spec.type === 'bool') return true;
  return undefined;
}

function buildInput(spec: SourceField, existingVal: unknown, fallback: unknown, secretPlaceholder: string): HTMLInputElement {
  const val = existingVal !== undefined && existingVal !== null ? existingVal : fallback;
  if (spec.type === 'bool') {
    return h('input', { type: 'checkbox', checked: val === undefined ? true : !!val }) as HTMLInputElement;
  }
  if (spec.type === 'number') {
    return numberInput(spec.name, val !== undefined && val !== null ? String(val) : '', {});
  }
  if (spec.type === 'password' || spec.secret) {
    return h('input', {
      type: 'password',
      autocomplete: 'new-password',
      placeholder: secretPlaceholder || spec.help || '',
    }) as HTMLInputElement;
  }
  return textInput(spec.name, val !== undefined && val !== null ? String(val) : '', {
    placeholder: spec.help ?? '',
  });
}
