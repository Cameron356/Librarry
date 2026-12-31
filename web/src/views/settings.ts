// Settings shell (tab routing) + General tab (config overview, settings table).

import { apiGet, apiPut } from '../api';
import {
  card,
  errorBox,
  h,
  kv,
  loadingBox,
  mount,
  pageHeader,
  toast,
  toastError,
} from '../dom';
import { navigate, type RouteContext } from '../router';
import { currentMe, isAdmin, authLabel } from '../session';
import { indexersPanel } from './settingsIndexers';
import { downloadClientsPanel } from './settingsClients';
import { credentialsPanel } from './settingsCredentials';
import { notificationSettingsCard } from './notificationsForm';

const TABS: { id: string; label: string }[] = [
  { id: 'indexers', label: 'Indexers' },
  { id: 'downloadclients', label: 'Download clients' },
  { id: 'credentials', label: 'Credentials' },
  { id: 'notifications', label: 'Notifications' },
  { id: 'general', label: 'General' },
];

export function settingsView(ctx: RouteContext): HTMLElement {
  const raw = (ctx.params.tab ?? 'indexers').toLowerCase();
  const tab = TABS.some((t) => t.id === raw) ? raw : 'indexers';
  const root = h('div', { class: 'view-body' });

  const tabBar = h(
    'div',
    { class: 'tabs', role: 'tablist' },
    ...TABS.map((t) =>
      h(
        'button',
        {
          class: `tab${t.id === tab ? ' active' : ''}`,
          role: 'tab',
          'aria-selected': t.id === tab ? 'true' : 'false',
          onClick: () => navigate(`/settings/${t.id}`),
        },
        t.label,
      ),
    ),
  );

  let body: HTMLElement;
  switch (tab) {
    case 'downloadclients':
      body = downloadClientsPanel();
      break;
    case 'credentials':
      body = credentialsPanel();
      break;
    case 'notifications':
      body = h('div', null, notificationSettingsCard(), h('p', { class: 'muted small' }, h('a', { href: '#/notifications' }, 'Open the notification event log →')));
      break;
    case 'general':
      body = generalPanel();
      break;
    case 'indexers':
    default:
      body = indexersPanel();
      break;
  }

  if (!isAdmin()) {
    root.append(
      pageHeader('Settings', 'Administration'),
      h('div', { class: 'alert alert-warn' }, 'Most settings endpoints require the admin role. You can view read-only data on this page.'),
      tabBar,
      body,
    );
  } else {
    root.append(pageHeader('Settings', 'Indexers, download clients, credentials, notifications and system configuration'), tabBar, body);
  }
  return root;
}

interface ConfigResponse {
  config_file: string;
  general?: Record<string, unknown>;
  libgen?: Record<string, unknown>;
  ssh?: Record<string, unknown>;
  zlib_phone?: Record<string, unknown>;
  database?: Record<string, unknown>;
  hardcover?: Record<string, unknown>;
  api?: Record<string, unknown>;
  auth?: Record<string, unknown>;
  scheduler?: Record<string, unknown>;
}

function flatten(obj: Record<string, unknown>, prefix = ''): [string, unknown][] {
  const out: [string, unknown][] = [];
  for (const [k, v] of Object.entries(obj ?? {})) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (v !== null && typeof v === 'object' && !Array.isArray(v)) {
      out.push(...flatten(v as Record<string, unknown>, key));
    } else {
      out.push([key, v]);
    }
  }
  return out;
}

function generalPanel(): HTMLElement {
  const root = h('div');
  const configBox = h('div');
  const settingsBox = h('div');
  const me = currentMe;

  const accountCard = card(
    'Account',
    h(
      'div',
      { class: 'kv-grid' },
      kv('Username', me?.user.username ?? '—'),
      kv('Role', me?.user.role ?? '—'),
      kv('Auth kind', authLabel()),
      kv('Auth source', me?.user.auth_source ?? '—'),
      kv('Email', me?.user.email || '—'),
      kv('User ID', me?.user.id ?? '—'),
      kv('OIDC', me?.oidc?.enabled ? `enabled (${me.oidc.issuer_url ?? ''})` : 'disabled'),
    ),
  );

  const loadConfig = async () => {
    mount(configBox, loadingBox('Loading config…'));
    try {
      const cfg = await apiGet<ConfigResponse>('/config');
      const sections: [string, Record<string, unknown> | undefined][] = [
        ['General', cfg.general],
        ['Database', cfg.database],
        ['API', cfg.api],
        ['Auth', cfg.auth],
        ['Scheduler', cfg.scheduler],
        ['Libgen', cfg.libgen],
        ['SSH / backend', cfg.ssh],
        ['Hardcover', cfg.hardcover],
        ['Z-Library phone', cfg.zlib_phone],
      ];
      const cards = sections
        .filter(([, obj]) => obj && Object.keys(obj).length)
        .map(([title, obj]) =>
          card(
            title,
            h(
              'div',
              { class: 'kv-grid' },
              ...flatten(obj as Record<string, unknown>).map(([k, v]) =>
                kv(k, typeof v === 'boolean' ? (v ? 'true' : 'false') : Array.isArray(v) ? (v as unknown[]).join(', ') || '—' : v === '' || v === null || v === undefined ? '—' : typeof v === 'object' ? JSON.stringify(v) : String(v)),
              ),
            ),
          ),
        );
      mount(
        configBox,
        card(
          'Configuration (read-only)',
          h('p', { class: 'muted small' }, `Config file: ${cfg.config_file || '—'}. Secrets are masked by the API. Edit the TOML file or use PUT /config to change the redacted effective config.`),
        ),
        ...cards,
      );
    } catch (err) {
      mount(configBox, errorBox(err, loadConfig));
    }
  };

  interface SettingRow {
    key: string;
    value: unknown;
  }

  const loadSettings = async () => {
    mount(settingsBox, loadingBox('Loading settings…'));
    try {
      const res = await apiGet<{ items: SettingRow[] }>('/system/settings');
      mount(settingsBox, renderSettings(res.items ?? [], loadSettings));
    } catch (err) {
      mount(settingsBox, errorBox(err, loadSettings));
    }
  };

  root.append(
    accountCard,
    card(
      'System settings (settings table)',
      h('p', { class: 'muted small' }, 'Editable key/value store exposed at GET/PUT /system/settings. Values are JSON: strings in quotes, booleans true/false, numbers bare, arrays like ["epub","pdf"]. Only known keys are accepted.'),
      settingsBox,
    ),
    configBox,
  );
  void loadConfig();
  void loadSettings();
  return root;
}

function renderSettings(items: { key: string; value: unknown }[], reload: () => void): HTMLElement {
  const admin = isAdmin();
  const sorted = items.slice().sort((a, b) => a.key.localeCompare(b.key));
  const rows = sorted.map((it) => {
    const original = JSON.stringify(it.value);
    const input = h('input', { type: 'text', value: original, class: 'mono-input', disabled: !admin }) as HTMLInputElement;
    const saveBtn = h('button', { class: 'btn btn-sm btn-primary', disabled: !admin }, 'Save') as HTMLButtonElement;
    saveBtn.addEventListener('click', async () => {
      let parsed: unknown;
      try {
        parsed = JSON.parse(input.value);
      } catch {
        parsed = input.value;
      }
      saveBtn.disabled = true;
      try {
        await apiPut('/system/settings', { items: [{ key: it.key, value: parsed }] });
        toast(`Saved ${it.key}`, 'ok');
        reload();
      } catch (err) {
        toastError(err, `Save ${it.key} failed`);
        saveBtn.disabled = false;
      }
    });
    return [
      h('code', null, it.key),
      input,
      h(
        'div',
        { class: 'row-actions' },
        saveBtn,
        h(
          'button',
          {
            class: 'btn btn-sm',
            disabled: !admin,
            onClick: () => {
              input.value = original;
            },
          },
          'Reset',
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
      h('thead', null, h('tr', null, h('th', null, 'Key'), h('th', null, 'Value (JSON)'), h('th', null, ''))),
      h(
        'tbody',
        null,
        rows.length
          ? rows.map((cells) => h('tr', null, ...cells.map((c) => h('td', null, c as unknown as Node))))
          : h('tr', null, h('td', { colspan: '3', class: 'empty' }, 'No settings rows.')),
      ),
    ),
  );
}
