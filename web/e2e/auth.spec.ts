import { expect, test } from '@playwright/test';
import { creds, loginWithPassword } from './fixtures';

test.describe('authentication', () => {
  test('login page loads, bad password shows an error, good password lands on the dashboard', async ({ page }) => {
    await page.goto('/');

    // Login card renders and reports the public health status.
    await expect(page.locator('.login-brand')).toHaveText('Librarry');
    await expect(page.locator('.login-tabs .tab')).toHaveText(['Username / password', 'API key']);
    await expect(page.locator('.login-foot')).toContainText(/Server .+ — (ok|warning|error)/i);

    // Bad password stays on the login page and shows the API error message.
    await page.fill('input[name="username"]', creds.username);
    await page.fill('input[name="password"]', 'definitely-not-the-password');
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(page.locator('.form-msg .alert-error')).toContainText('invalid username or password');
    await expect(page.locator('.login-brand')).toBeVisible();
    await expect(page.locator('.page-head h1')).toHaveCount(0);

    // Correct password signs in, shows the shell and renders the dashboard.
    await page.fill('input[name="password"]', creds.password);
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(page.locator('.page-head h1')).toHaveText('Dashboard');
    await expect(page.locator('.user-name')).toHaveText(creds.username);
    await expect(page.locator('.user-line .badge')).toHaveText('admin');
    await expect(page.locator('.side-foot')).toContainText('session auth');
    await expect(page.locator('.nav-link')).toContainText([
      'Dashboard',
      'Requests',
      'Series',
      'Search',
      'Queue',
      'History',
      'Wanted',
      'Calendar',
      'Loans',
      'Holds',
      'Notifications',
      'Settings',
    ]);
    await expect(page.locator('.card-title', { hasText: /^Counts$/ })).toBeVisible();
  });

  test('API key login path works and rejects a bad key', async ({ page }) => {
    await page.goto('/');
    await page.getByRole('button', { name: 'API key', exact: true }).click();
    await expect(page.locator('input[name="apikey"]')).toBeVisible();

    // Bad key is rejected; nothing is stored.
    await page.fill('input[name="apikey"]', 'lr_not_a_real_key');
    await page.getByRole('button', { name: 'Use API key', exact: true }).click();
    await expect(page.locator('.form-msg .alert-error')).toHaveText('The API key was rejected.');
    expect(await page.evaluate(() => localStorage.getItem('librarry.api_key'))).toBeNull();
    await expect(page.locator('.login-brand')).toBeVisible();

    // Valid bootstrap key signs in as admin with API-key auth. The bootstrap
    // key has no user row, so /auth/me reports it as "apikey:bootstrap".
    await page.fill('input[name="apikey"]', creds.apiKey);
    await page.getByRole('button', { name: 'Use API key', exact: true }).click();
    await expect(page.locator('.page-head h1')).toHaveText('Dashboard');
    await expect(page.locator('.user-name')).toHaveText('apikey:bootstrap');
    await expect(page.locator('.user-line .badge')).toHaveText('admin');
    await expect(page.locator('.side-foot')).toContainText('API key auth');
    expect(await page.evaluate(() => localStorage.getItem('librarry.api_key'))).toBe(creds.apiKey);

    // The dashboard's authenticated data loaded via the API key.
    await expect(page.locator('.card-title', { hasText: /^Server$/ })).toBeVisible();
    await expect(page.locator('.card-title', { hasText: /^Counts$/ })).toBeVisible();
  });

  test('sign out clears the session and returns to the login page', async ({ page }) => {
    await loginWithPassword(page);
    await page.getByRole('button', { name: 'Sign out', exact: true }).click();
    await expect(page.locator('.login-brand')).toBeVisible();
    expect(await page.evaluate(() => localStorage.getItem('librarry.api_key'))).toBeNull();
    await expect(page.locator('.user-name')).toHaveCount(0);
  });
});
