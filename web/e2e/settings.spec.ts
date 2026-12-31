import { expect, test } from '@playwright/test';
import { loginWithPassword } from './fixtures';

test.describe('settings', () => {
  test('creates an indexer through the Settings UI and persists it via the API', async ({ page }) => {
    await loginWithPassword(page);

    await page.locator('.nav-link', { hasText: /^Settings$/ }).click();
    await expect(page.locator('.page-head h1')).toHaveText('Settings');
    await expect(page.locator('.tabs .tab.active')).toHaveText('Indexers');
    // Fresh home ships with the built-in libgen indexer (priority 10).
    await expect(page.locator('.card table.tbl tbody tr', { hasText: 'libgen' })).toBeVisible();
    await expect(page.locator('.card table.tbl tbody tr')).toHaveCount(1);

    await page.getByRole('button', { name: '+ Add indexer' }).click();
    const modal = page.locator('#modal-root .modal[role="dialog"]');
    await expect(modal).toBeVisible();
    await expect(modal.locator('.modal-head h2')).toHaveText('Add indexer');

    // Field names come from web/src/views/settingsIndexers.ts.
    await modal.locator('input[name="name"]').fill('E2E Test Indexer');
    await modal.locator('select[name="kind"]').selectOption('torznab');
    await modal.locator('input[name="url"]').fill('http://prowlarr.e2e.invalid/1/api');
    await modal.locator('input[name="api_key"]').fill('e2e-indexer-api-key');
    await modal.locator('input[name="api_path"]').fill('/api');
    await modal.locator('input[name="categories"]').fill('7000, 7020');
    await modal.locator('input[name="priority"]').fill('10');
    await modal.getByRole('button', { name: 'Create indexer', exact: true }).click();

    // Modal closes, toast confirms, and the table reloads with the new row.
    await expect(modal).toHaveCount(0);
    await expect(page.locator('#toasts')).toContainText('Indexer created');
    const row = page.locator('.card table.tbl tbody tr', { hasText: 'E2E Test Indexer' });
    await expect(row).toBeVisible();
    await expect(row).toContainText('torznab');
    await expect(row).toContainText('P10');
    await expect(row).toContainText('url: http://prowlarr.e2e.invalid/1/api');
    await expect(row).toContainText('categories: 7000, 7020');
    // API key is masked when listed back from the API.
    await expect(row).not.toContainText('e2e-indexer-api-key');

    // Verify server-side persistence (page.request shares the session cookie).
    const res = await page.request.get('/api/v1/indexer');
    expect(res.ok()).toBeTruthy();
    const body = (await res.json()) as {
      items: Array<{
        name: string;
        kind: string;
        url: string;
        api_path: string;
        categories: number[];
        priority: number;
        enabled: boolean;
        enable_automatic_search: boolean;
        enable_interactive_search: boolean;
      }>;
    };
    const created = body.items.find((x) => x.name === 'E2E Test Indexer');
    expect(created).toBeTruthy();
    expect(created).toMatchObject({
      name: 'E2E Test Indexer',
      kind: 'torznab',
      url: 'http://prowlarr.e2e.invalid/1/api',
      api_path: '/api',
      categories: [7000, 7020],
      priority: 10,
      enabled: true,
      enable_automatic_search: true,
      enable_interactive_search: true,
    });

    // A reload of the settings page (hash preserved) shows the persisted row.
    await page.reload();
    await expect(page.locator('.page-head h1')).toHaveText('Settings');
    await expect(page.locator('.tabs .tab.active')).toHaveText('Indexers');
    await expect(page.locator('.card table.tbl tbody tr', { hasText: 'E2E Test Indexer' })).toBeVisible();
  });
});
