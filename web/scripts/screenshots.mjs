// Capture README screenshots from a running Librarry instance.
//
//   LIBRARRY_URL=http://127.0.0.1:8787 LIBRARRY_PASSWORD=... node web/scripts/screenshots.mjs
//
// Writes PNGs into docs/screenshots/ (relative to the repo root). Uses the
// Playwright chromium already installed for the e2e suite.
import { chromium } from '@playwright/test';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const BASE = (process.env.LIBRARRY_URL || 'http://127.0.0.1:8787').replace(/\/$/, '');
const USER = process.env.LIBRARRY_USERNAME || 'admin';
const PASS = process.env.LIBRARRY_PASSWORD || '';
const here = path.dirname(fileURLToPath(import.meta.url));
const OUT = process.env.LIBRARRY_SHOTS_DIR || path.resolve(here, '../../docs/screenshots');

if (!PASS) {
  console.error('LIBRARRY_PASSWORD is required');
  process.exit(2);
}
fs.mkdirSync(OUT, { recursive: true });

const shot = async (page, name) => {
  const file = path.join(OUT, name);
  await page.screenshot({ path: file, fullPage: false });
  console.log('wrote', path.relative(process.cwd(), file));
};

const nav = async (page, label) => {
  await page.locator('.nav-link', { hasText: new RegExp(`^${label}$`) }).click();
  await page.waitForTimeout(700);
};

const browser = await chromium.launch();
const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 });
const page = await ctx.newPage();
page.setDefaultTimeout(20000);

// 1. Login page.
await page.goto(BASE + '/');
await page.locator('.login-brand').waitFor();
await shot(page, '01-login.png');

// 2. Sign in -> dashboard.
await page.fill('input[name="username"]', USER);
await page.fill('input[name="password"]', PASS);
await page.getByRole('button', { name: 'Sign in', exact: true }).click();
await page.locator('.page-head h1').filter({ hasText: 'Dashboard' }).waitFor();
await page.waitForTimeout(1500);
// hide transient toasts so the README shots are clean
await page.addStyleTag({ content: '.toast,.toasts,.notification{display:none!important}' });
await page.waitForTimeout(300);
await shot(page, '02-dashboard.png');

// 3. Series list.
await nav(page, 'Series');
await page.locator('#view table.tbl').waitFor();
await page.waitForTimeout(600);
await shot(page, '03-series.png');

// 4. Series detail (first row link if present).
const firstSeries = page.locator('#view table.tbl tbody tr a').first();
if (await firstSeries.count()) {
  await firstSeries.click();
  await page.waitForTimeout(900);
  await shot(page, '04-series-detail.png');
}

// 5. Search with results.
await nav(page, 'Search');
await page.fill('input[name="q"]', 'Levon Cade');
await page.locator('form button[type="submit"]').click();
await page.waitForTimeout(2500);
await shot(page, '05-search.png');

// 6-12. Remaining pages.
for (const [label, file] of [
  ['Queue', '06-queue.png'],
  ['History', '07-history.png'],
  ['Wanted', '08-wanted.png'],
  ['Calendar', '09-calendar.png'],
  ['Loans', '10-loans.png'],
  ['Holds', '11-holds.png'],
  ['Notifications', '12-notifications.png'],
  ['Settings', '13-settings.png'],
]) {
  try {
    await nav(page, label);
    await page.waitForTimeout(600);
    await shot(page, file);
  } catch (e) {
    console.error('skip', label, e.message);
  }
}

await browser.close();
console.log('done ->', OUT);
