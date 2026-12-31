import { defineConfig, devices } from '@playwright/test';
import { existsSync, readFileSync } from 'node:fs';
import net from 'node:net';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
// Written by e2e/server.mjs once the Go server is up; read by test workers so
// the main runner and the worker processes agree on the ephemeral port.
const runtimeFile = path.join(here, 'e2e', '.runtime.json');

async function freePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.once('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      const port = addr && typeof addr === 'object' ? addr.port : 0;
      srv.close(() => resolve(port));
    });
  });
}

async function resolvePort(): Promise<number> {
  if (process.env.LIBRARRY_E2E_PORT) return Number(process.env.LIBRARRY_E2E_PORT);
  // Test workers are spawned with TEST_WORKER_INDEX after the webServer is
  // healthy, so they read the port the runner launched the server on.
  if (process.env.TEST_WORKER_INDEX !== undefined && existsSync(runtimeFile)) {
    try {
      const info = JSON.parse(readFileSync(runtimeFile, 'utf8')) as { port?: number };
      if (info.port) return Number(info.port);
    } catch {
      /* fall through to a fresh port */
    }
  }
  return freePort();
}

const port = await resolvePort();
const baseURL = `http://127.0.0.1:${port}`;

export default defineConfig({
  testDir: './e2e',
  testMatch: '**/*.spec.ts',
  outputDir: './test-results',
  fullyParallel: false,
  workers: 1,
  retries: process.env.CI ? 1 : 0,
  forbidOnly: !!process.env.CI,
  timeout: 30_000,
  expect: { timeout: 10_000 },
  reporter: [['list']],
  use: {
    baseURL,
    browserName: 'chromium',
    headless: true,
    actionTimeout: 10_000,
    navigationTimeout: 20_000,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    video: 'off',
  },
  projects: [
    {
      name: 'chromium',
      use: { ...devices['Desktop Chrome'], browserName: 'chromium', headless: true },
    },
  ],
  webServer: {
    // Starts the real Go binary (`../librarry` or $LIBRARRY_BIN) with a fresh
    // temp home, seeded admin password and bootstrap API key on `port`.
    command: 'node e2e/server.mjs',
    cwd: here,
    url: `${baseURL}/api/v1/system/health`,
    reuseExistingServer: false,
    timeout: 60_000,
    stdout: 'pipe',
    stderr: 'pipe',
    gracefulShutdown: { signal: 'SIGTERM', timeout: 5_000 },
    env: {
      LIBRARRY_E2E_PORT: String(port),
      ...(process.env.LIBRARRY_BIN ? { LIBRARRY_BIN: process.env.LIBRARRY_BIN } : {}),
    },
  },
});
