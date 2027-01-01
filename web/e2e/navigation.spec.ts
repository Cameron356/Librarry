import { expect, test } from '@playwright/test';
import { collectPageErrors, loginWithPassword } from './fixtures';

test.describe('navigation', () => {
  test('Series list and Search page render without console errors', async ({ page }) => {
    await loginWithPassword(page);

    // Collect errors only after login: the initial unauthenticated /auth/me
    // probe and the login POST are expected to 401 before we are signed in.
    const errors = collectPageErrors(page);

    // Series list.
    await page.locator('.nav-link', { hasText: /^Series$/ }).click();
    await expect(page.locator('.page-head h1')).toHaveText('Series');
    await expect(page.locator('.nav-link', { hasText: /^Series$/ })).toHaveClass(/active/);
    await expect(page.locator('#view table.tbl')).toBeVisible();
    // Fresh DB: empty state text rather than rows (the table sits below the filter card).
    await expect(page.locator('#view table.tbl tbody')).toContainText('No series match this filter.');
    await expect(page.getByRole('button', { name: '+ Add series' })).toBeVisible();
    await expect(page.locator('input[name="q"]')).toBeVisible();

    // Search page.
    await page.locator('.nav-link', { hasText: /^Search$/ }).click();
    await expect(page.locator('.page-head h1')).toHaveText('Search');
    await expect(page.locator('.nav-link', { hasText: /^Search$/ })).toHaveClass(/active/);
    await expect(page.locator('input[name="q"]')).toBeVisible();
    await expect(page.locator('input[name="author"]')).toBeVisible();
    await expect(page.locator('select[name="mode"]')).toHaveValue('interactive');
    await expect(page.locator('form button[type="submit"]')).toHaveText('Search');
    await expect(page.locator('.muted', { hasText: 'Enter a query to search' })).toBeVisible();

    // No console errors or uncaught exceptions during either navigation.
    expect(errors).toEqual([]);
  });

  test('nav covers the expected pages and renders each empty state without crashing', async ({ page }) => {
    await loginWithPassword(page);
    const errors = collectPageErrors(page);

    for (const [link, heading] of [
      ['Requests', 'Requests'],
      ['Queue', 'Queue'],
      ['History', 'History'],
      ['Wanted', 'Wanted'],
      ['Calendar', 'Calendar'],
      ['Loans', 'Loans'],
      ['Holds', 'Holds'],
      ['Notifications', 'Notifications'],
    ] as const) {
      await page.locator('.nav-link', { hasText: new RegExp(`^${link}$`) }).click();
      await expect(page.locator('.page-head h1')).toContainText(heading);
    }
    expect(errors).toEqual([]);
  });
});
