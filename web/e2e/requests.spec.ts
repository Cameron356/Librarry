import { expect, test, type Page } from '@playwright/test';
import { collectPageErrors, creds, loginWithPassword } from './fixtures';

const USER = { username: 'sister', password: 'SisterPass123' };

async function ensureUser(page: Page): Promise<void> {
  const res = await page.request.post('/api/v1/user', {
    headers: { 'x-api-key': creds.apiKey },
    data: { username: USER.username, password: USER.password, role: 'user' },
  });
  // 201 on creation, 409 if a previous run already created the account.
  expect([201, 409]).toContain(res.status());
}

async function loginAsUser(page: Page): Promise<void> {
  await page.goto('/');
  await expect(page.locator('.login-brand')).toHaveText('Librarry');
  await page.fill('input[name="username"]', USER.username);
  await page.fill('input[name="password"]', USER.password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page.locator('.page-head h1')).toHaveText('Requests');
}

test.describe('request portal', () => {
  test('role=user lands on Requests, searches, requests a book and sees it in My requests', async ({ page }) => {
    await ensureUser(page);
    await loginAsUser(page);

    const errors = collectPageErrors(page);

    // Nav has Requests near the top and it is the active page; no admin controls.
    await expect(page.locator('.nav-link').first()).toHaveText('Dashboard');
    await expect(page.locator('.nav-link').nth(1)).toHaveText('Requests');
    await expect(page.locator('.nav-link', { hasText: /^Requests$/ })).toHaveClass(/active/);
    await expect(page.locator('.nav-link', { hasText: /^Settings$/ })).toHaveCount(0);
    await expect(page.locator('.card-title', { hasText: /^My requests$/ })).toBeVisible();
    await expect(page.locator('.req-approve')).toHaveCount(0);

    // Mock the external metadata lookup so the e2e run does not depend on the network.
    await page.route('**/api/v1/book/lookup*', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          query: 'hobbit',
          results: [
            {
              title: 'The Hobbit',
              author: 'J.R.R. Tolkien',
              year: 1937,
              isbn: '9780261102217',
              description: 'A hobbit goes on an unexpected adventure.',
              cover_url: '',
              source: 'openlibrary',
            },
          ],
        }),
      });
    });

    // Big search box + Search.
    await expect(page.locator('input[name="q"]')).toHaveAttribute('placeholder', 'Search for a book by title or author');
    await page.fill('input[name="q"]', 'hobbit');
    await page.locator('.req-search-btn').click();

    // Result card with title, author, description and a Request button.
    const resultCard = page.locator('.req-result');
    await expect(resultCard).toHaveCount(1);
    await expect(resultCard.locator('.req-result-title')).toHaveText('The Hobbit');
    await expect(resultCard).toContainText('J.R.R. Tolkien');
    await expect(resultCard).toContainText('A hobbit goes on an unexpected adventure.');
    const reqBtn = resultCard.locator('.req-request-btn');
    await expect(reqBtn).toHaveText('Request');
    await reqBtn.click();

    await expect(page.locator('#toasts')).toContainText('Requested “The Hobbit”');

    // Appears in My requests with an approved/searching status chip.
    const item = page.locator('.req-item', { hasText: 'The Hobbit' });
    await expect(item).toBeVisible();
    await expect(item.locator('.req-status')).toHaveText(/^(Approved|Searching)$/);
    // No admin-only approve/deny buttons for role=user.
    await expect(item.locator('.req-approve')).toHaveCount(0);
    await expect(item.locator('.req-deny')).toHaveCount(0);
    // Approved requests can be cancelled by their owner.
    await expect(item.locator('.req-cancel')).toHaveText('Cancel');

    // Duplicate prevention: the result button flips to Already requested.
    await expect(reqBtn).toHaveText('Already requested');
    await expect(reqBtn).toBeDisabled();

    // Server-side persistence: exactly one request exists for this user.
    const listRes = await page.request.get('/api/v1/request', { headers: { 'x-api-key': creds.apiKey } });
    expect(listRes.ok()).toBeTruthy();
    const body = (await listRes.json()) as { items: Array<{ title: string; status: string; book_id: number | null }> };
    const mine = body.items.filter((r) => r.title === 'The Hobbit');
    expect(mine.length).toBe(1);
    expect(['approved', 'searching', 'available']).toContain(mine[0].status);
    expect(mine[0].book_id).toBeTruthy();

    expect(errors).toEqual([]);
  });

  test('admin sees a pending request and Approves it', async ({ page }) => {
    // Require approval for new requests.
    const setRes = await page.request.put('/api/v1/system/settings', {
      headers: { 'x-api-key': creds.apiKey },
      data: { 'requests.auto_approve': false },
    });
    expect(setRes.ok()).toBeTruthy();

    // Create a pending request as the family user via the API.
    const createdRes = await page.request.post('/api/v1/request', {
      headers: { 'x-api-key': creds.apiKey },
      data: { title: 'Pending E2E Book', author: 'E2E Author', note: 'Please add' },
    });
    expect(createdRes.status()).toBe(201);
    const created = (await createdRes.json()) as { id: number; status: string };
    expect(created.status).toBe('pending');

    try {
      await loginWithPassword(page);
      await expect(page.locator('.page-head h1')).toHaveText('Dashboard');
      await page.locator('.nav-link', { hasText: /^Requests$/ }).click();
      await expect(page.locator('.page-head h1')).toHaveText('Requests');
      await expect(page.locator('.card-title', { hasText: /^All requests$/ })).toBeVisible();

      const row = page.locator('.req-item', { hasText: 'Pending E2E Book' });
      await expect(row).toBeVisible();
      await expect(row.locator('.req-status')).toHaveText('Pending');
      await expect(row.locator('.req-approve')).toHaveText('Approve');
      await expect(row.locator('.req-deny')).toHaveText('Deny');

      await row.locator('.req-approve').click();
      await expect(page.locator('#toasts')).toContainText('Approved “Pending E2E Book”');
      await expect(row.locator('.req-status')).toHaveText(/^(Approved|Searching|Available)$/);
      await expect(row.locator('.req-approve')).toHaveCount(0);
      await expect(row.locator('.req-item-detail')).toContainText('Book:');

      // Persisted: book linked and decided_by recorded.
      const detailRes = await page.request.get(`/api/v1/request/${created.id}`, {
        headers: { 'x-api-key': creds.apiKey },
      });
      expect(detailRes.ok()).toBeTruthy();
      const detail = (await detailRes.json()) as {
        status: string;
        book_id: number | null;
        decided_by: number | null;
        decided_at: string | null;
      };
      expect(detail.book_id).toBeTruthy();
      expect(detail.decided_by).toBeTruthy();
      expect(detail.decided_at).toBeTruthy();
      expect(['approved', 'searching', 'available']).toContain(detail.status);
    } finally {
      // Restore the frictionless default for any later spec.
      await page.request.put('/api/v1/system/settings', {
        headers: { 'x-api-key': creds.apiKey },
        data: { 'requests.auto_approve': true },
      });
    }
  });
});
