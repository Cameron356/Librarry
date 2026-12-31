import { expect, test } from '@playwright/test';
import { loginWithPassword } from './fixtures';

test.describe('dashboard', () => {
  test('shows counts, server/database/auth cards and the health section', async ({ page }) => {
    await loginWithPassword(page);

    // Header reports the version/platform.
    await expect(page.locator('.page-head h1')).toHaveText('Dashboard');
    await expect(page.locator('.page-head p.muted')).toContainText('/');

    // Core cards.
    for (const title of ['Health', 'Server', 'Database', 'Auth', 'Health checks', 'Commands']) {
      await expect(page.locator('.card-title', { hasText: new RegExp(`^${title}$`) })).toBeVisible();
    }

    // Counts card lists the expected count tiles with numeric values.
    const counts = page.locator('.card', {
      has: page.locator('.card-title', { hasText: /^Counts$/ }),
    });
    await expect(counts).toBeVisible();
    const labels = ['Series', 'Monitored series', 'Books', 'Files', 'Queue rows', 'History rows', 'Blocklisted', 'Jobs queued', 'Jobs running'];
    await expect(counts.locator('.count-label')).toHaveText(labels);
    const values = await counts.locator('.count-num').allTextContents();
    expect(values).toHaveLength(labels.length);
    for (const v of values) expect(v).toMatch(/^\d+$/);

    // Health card shows a status badge and error/warning counters.
    const healthCard = page.locator('.card', {
      has: page.locator('.card-title', { hasText: /^Health$/ }),
    });
    await expect(healthCard.locator('.badge').first()).toHaveText(/^(ok|warning|error)$/i);
    await expect(healthCard.locator('.kv-label', { hasText: /^Status$/ })).toBeVisible();
    await expect(healthCard.locator('.kv-label', { hasText: /^Errors$/ })).toBeVisible();
    await expect(healthCard.locator('.kv-label', { hasText: /^Warnings$/ })).toBeVisible();

    // Health checks card renders a table (or the explicit empty message).
    const checksCard = page.locator('.card', {
      has: page.locator('.card-title', { hasText: /^Health checks$/ }),
    });
    await expect(checksCard).toBeVisible();
    await expect(checksCard.locator('table.tbl, p.muted').first()).toBeVisible();

    // Server card exposes version and platform; Database card shows OK; Auth card shows mode.
    const serverCard = page.locator('.card', {
      has: page.locator('.card-title', { hasText: /^Server$/ }),
    });
    await expect(serverCard.locator('.kv', { hasText: /^Version/ })).toContainText(/\d+\.\d+|dev/);
    const dbCard = page.locator('.card', {
      has: page.locator('.card-title', { hasText: /^Database$/ }),
    });
    await expect(dbCard.locator('.kv', { hasText: /^OK/ }).locator('.badge')).toHaveText('ok');
    const authCard = page.locator('.card', {
      has: page.locator('.card-title', { hasText: /^Auth$/ }),
    });
    await expect(authCard.locator('.kv', { hasText: /^Mode/ })).toContainText('local');

    // Recent jobs card is present (empty state on a fresh home).
    const jobsCard = page.locator('.card', {
      has: page.locator('.card-title', { hasText: /^Recent jobs$/ }),
    });
    await expect(jobsCard).toBeVisible();
    await expect(jobsCard.locator('table.tbl')).toBeVisible();

    // Refresh re-fetches without crashing.
    await page.getByRole('button', { name: 'Refresh', exact: true }).click();
    await expect(page.locator('.page-head h1')).toHaveText('Dashboard');
    await expect(page.locator('.card-title', { hasText: /^Counts$/ })).toBeVisible();
  });
});
