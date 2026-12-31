// Shared notification/webhook settings card (used by Notifications and Settings).

import { apiGet, apiPut } from '../api';
import {
  card,
  checkboxField,
  errorBox,
  field,
  h,
  loadingBox,
  mount,
  textInput,
  toast,
  toastError,
} from '../dom';
import { isAdmin } from '../session';
import type { NotificationSettings } from '../types';

export function notificationSettingsCard(): HTMLElement {
  const root = h('div');
  const admin = isAdmin();

  const load = async () => {
    mount(root, loadingBox('Loading notification settings…'));
    try {
      const s = await apiGet<NotificationSettings>('/notifications/settings');
      mount(root, render(s));
    } catch (err) {
      mount(root, errorBox(err, load));
    }
  };

  const render = (s: NotificationSettings): HTMLElement => {
    const enabled = checkboxField('Notifications enabled', 'enabled', s.enabled);
    const onGrab = checkboxField('On grab', 'on_grab', s.on_grab);
    const onImport = checkboxField('On import', 'on_import', s.on_import);
    const onFailure = checkboxField('On failure', 'on_failure', s.on_failure);
    const onHealth = checkboxField('On health', 'on_health', s.on_health);
    const url = textInput('webhook_url', '', {
      type: 'url',
      placeholder: s.webhook_set ? `Currently set (${s.webhook_url}) — type a new URL to replace` : 'https://example.com/hooks/librarry',
    });
    const msg = h('div', { class: 'form-msg' });
    const disableAll = !admin;
    [enabled, onGrab, onImport, onFailure, onHealth].forEach((w) => {
      const cb = w.querySelector('input[type=checkbox]') as HTMLInputElement;
      cb.disabled = disableAll;
    });
    url.disabled = disableAll;

    const save = h('button', { class: 'btn btn-primary', type: 'submit' }, 'Save settings') as HTMLButtonElement;
    const clear = h('button', { class: 'btn btn-danger', type: 'button' }, 'Clear webhook URL') as HTMLButtonElement;
    const grab = (w: HTMLElement) => (w.querySelector('input[type=checkbox]') as HTMLInputElement).checked;

    const put = async (body: Record<string, unknown>, okMsg: string) => {
      msg.replaceChildren();
      save.disabled = true;
      try {
        const updated = await apiPut<NotificationSettings>('/notifications/settings', body);
        toast(okMsg, 'ok');
        mount(root, render(updated));
      } catch (err) {
        msg.replaceChildren(h('div', { class: 'alert alert-error' }, err instanceof Error ? err.message : String(err)));
        save.disabled = false;
      }
    };

    const form = h(
      'form',
      {
        class: 'stack',
        onSubmit: (e: Event) => {
          e.preventDefault();
          const body: Record<string, unknown> = {
            enabled: grab(enabled),
            on_grab: grab(onGrab),
            on_import: grab(onImport),
            on_failure: grab(onFailure),
            on_health: grab(onHealth),
          };
          const v = url.value.trim();
          if (v && !v.startsWith('••••')) body.webhook_url = v;
          void put(body, 'Notification settings saved');
        },
      },
      h('div', { class: 'form-grid' }, enabled, onGrab, onImport),
      h('div', { class: 'form-grid' }, onFailure, onHealth, h('div')),
      field(
        'Webhook URL',
        url,
        s.webhook_set
          ? 'A webhook URL is stored. The value is masked by the API; leave blank to keep it, or type a new http(s) URL to replace it.'
          : 'No webhook URL stored yet.',
      ),
      msg,
      disableAll
        ? h('p', { class: 'muted' }, 'Only admins can change notification settings.')
        : h(
            'div',
            { class: 'modal-actions' },
            h('span', { class: 'filter-grow' }),
            clear,
            save,
          ),
    );
    clear.addEventListener('click', () => {
      void put({ webhook_url: '' }, 'Webhook URL cleared');
    });

    return card('Notification webhook', form);
  };

  void load();
  return root;
}
