// Login view: username/password (session cookie) or API key.

import { api, ApiError, setApiKey } from '../api';
import { h, field, textInput, passwordInput, toast } from '../dom';
import { loadMe } from '../session';
import type { HealthResponse } from '../types';

export function loginView(onSuccess: () => void): HTMLElement {
  const root = h('div', { class: 'login-wrap' });
  const card = h('div', { class: 'login-card' });
  root.appendChild(card);

  let mode: 'password' | 'apikey' = 'password';
  const msgBox = h('div', { class: 'form-msg' });
  const tabsEl = h('div', { class: 'tabs login-tabs' });
  const formBox = h('div');

  const renderTabs = () => {
    tabsEl.replaceChildren(
      h('button', { class: `tab${mode === 'password' ? ' active' : ''}`, onClick: () => { mode = 'password'; render(); } }, 'Username / password'),
      h('button', { class: `tab${mode === 'apikey' ? ' active' : ''}`, onClick: () => { mode = 'apikey'; render(); } }, 'API key'),
    );
  };

  const showMsg = (text: string, kind: 'error' | 'ok' = 'error') => {
    msgBox.replaceChildren(h('div', { class: `alert alert-${kind}` }, text));
  };

  const render = () => {
    renderTabs();
    msgBox.replaceChildren();
    if (mode === 'password') {
      const username = textInput('username', '', { autocomplete: 'username', placeholder: 'admin', required: true });
      const password = passwordInput('password', '', { placeholder: 'Password', required: true });
      const submit = h('button', { class: 'btn btn-primary btn-block', type: 'submit' }, 'Sign in') as HTMLButtonElement;
      const form = h(
        'form',
        { class: 'stack', onSubmit: async (e: Event) => {
          e.preventDefault();
          submit.disabled = true;
          submit.textContent = 'Signing in…';
          try {
            setApiKey(null);
            await api('/auth/login', { method: 'POST', body: { username: username.value.trim(), password: password.value } });
            const me = await loadMe();
            if (!me) throw new Error('Login succeeded but the session could not be read.');
            toast('Signed in', 'ok');
            onSuccess();
          } catch (err) {
            if (err instanceof ApiError && err.status === 429) {
              const retry = err.details && typeof err.details === 'object' ? (err.details as Record<string, unknown>).retry_after : undefined;
              showMsg(`${err.message}${retry ? ` (retry after ${retry}s)` : ''}`);
            } else {
              showMsg(err instanceof Error ? err.message : String(err));
            }
          } finally {
            submit.disabled = false;
            submit.textContent = 'Sign in';
          }
        } },
        field('Username', username),
        field('Password', password),
        submit,
      );
      formBox.replaceChildren(form);
    } else {
      const key = passwordInput('apikey', '', { placeholder: 'lr_…', spellcheck: 'false' });
      const submit = h('button', { class: 'btn btn-primary btn-block', type: 'submit' }, 'Use API key') as HTMLButtonElement;
      const form = h(
        'form',
        { class: 'stack', onSubmit: async (e: Event) => {
          e.preventDefault();
          const v = key.value.trim();
          if (!v) {
            showMsg('Enter an API key.');
            return;
          }
          submit.disabled = true;
          submit.textContent = 'Checking…';
          try {
            setApiKey(v);
            const me = await loadMe();
            if (!me) {
              setApiKey(null);
              showMsg('The API key was rejected.');
              return;
            }
            toast(`Authenticated as ${me.user.username}`, 'ok');
            onSuccess();
          } catch (err) {
            setApiKey(null);
            showMsg(err instanceof Error ? err.message : String(err));
          } finally {
            submit.disabled = false;
            submit.textContent = 'Use API key';
          }
        } },
        field('API key', key, 'Stored in this browser (localStorage) and sent as x-api-key. Leave blank and use password login on shared machines.'),
        submit,
      );
      formBox.replaceChildren(form);
    }
  };

  const healthLine = h('span', { class: 'muted' }, '');
  card.append(
    h('div', { class: 'login-brand' }, 'Librarry'),
    h('p', { class: 'muted login-sub' }, 'Books, series and acquisition control'),
    tabsEl,
    msgBox,
    formBox,
    h('div', { class: 'login-foot' }, healthLine),
  );

  // Public health probe (no auth) to show whether the server is reachable.
  api<HealthResponse>('/system/health')
    .then((res) => {
      healthLine.textContent = `Server ${res.version} — ${res.status}`;
    })
    .catch(() => {
      healthLine.textContent = 'Server unreachable';
    });

  render();
  return root;
}
