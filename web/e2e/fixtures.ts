import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, type Page } from '@playwright/test';

const here = path.dirname(fileURLToPath(import.meta.url));

/** Throwaway credentials shared with e2e/server.mjs (see credentials.json). */
export const creds = JSON.parse(readFileSync(path.join(here, 'credentials.json'), 'utf8')) as {
  username: string;
  password: string;
  apiKey: string;
};

/** Sign in through the login form (session cookie) and wait for the dashboard. */
export async function loginWithPassword(page: Page): Promise<void> {
  await page.goto('/');
  await expect(page.locator('.login-brand')).toHaveText('Librarry');
  await page.fill('input[name="username"]', creds.username);
  await page.fill('input[name="password"]', creds.password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page.locator('.page-head h1')).toHaveText('Dashboard');
}

/** Collect browser console errors and uncaught page errors that occur after this call. */
export function collectPageErrors(page: Page): string[] {
  const errors: string[] = [];
  page.on('console', (msg) => {
    if (msg.type() === 'error') errors.push(`console.error: ${msg.text()}`);
  });
  page.on('pageerror', (err) => {
    errors.push(`pageerror: ${err.message}`);
  });
  return errors;
}
