// Authenticated identity state.

import { api, getApiKey, setApiKey } from './api';
import type { Me } from './types';

export let currentMe: Me | null = null;

export function setCurrentMe(m: Me | null): void {
  currentMe = m;
}

export async function loadMe(): Promise<Me | null> {
  try {
    currentMe = await api<Me>('/auth/me');
    return currentMe;
  } catch {
    currentMe = null;
    return null;
  }
}

export function isAdmin(): boolean {
  return currentMe?.user?.role === 'admin';
}

export function displayRole(): string {
  return currentMe?.user?.role ?? '—';
}

export async function logout(): Promise<void> {
  try {
    await api('/auth/logout', { method: 'POST', body: {} });
  } catch {
    /* ignore: clearing local state matters more */
  }
  setApiKey(null);
  currentMe = null;
}

export function authLabel(): string {
  if (!currentMe) return '';
  return currentMe.auth_kind === 'apikey' ? 'API key' : 'session';
}

export function hasStoredKey(): boolean {
  return !!getApiKey();
}
