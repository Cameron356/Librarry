#!/usr/bin/env node
// E2E web server helper for Playwright.
//
// Starts the real Go `librarry serve` binary on an ephemeral (or
// LIBRARRY_E2E_PORT) port against a throwaway temp home, with a seeded admin
// password (--admin-password-file) and a bootstrap API key (LIBRARRY_API_KEY).
// Waits for the public GET /api/v1/system/health endpoint, then stays alive
// (forwarding signals to the child) until Playwright stops it.
//
// The tests read the same credentials from e2e/credentials.json. These are
// throwaway values for the temporary test instance only — never real secrets.
//
// Env:
//   LIBRARRY_E2E_PORT  listen port (optional; a free port is picked when unset)
//   LIBRARRY_BIN       path to the librarry binary (default: ../librarry)

import { spawn } from 'node:child_process';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import net from 'node:net';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const webDir = path.resolve(here, '..');
const creds = JSON.parse(readFileSync(path.join(here, 'credentials.json'), 'utf8'));

const log = (...args) => console.log('[librarry-e2e]', ...args);

function freePort() {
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

const port = process.env.LIBRARRY_E2E_PORT ? Number(process.env.LIBRARRY_E2E_PORT) : await freePort();
if (!Number.isInteger(port) || port <= 0 || port > 65535) {
  console.error(`[librarry-e2e] invalid LIBRARRY_E2E_PORT: ${process.env.LIBRARRY_E2E_PORT}`);
  process.exit(1);
}

const binary = process.env.LIBRARRY_BIN
  ? path.resolve(process.env.LIBRARRY_BIN)
  : path.resolve(webDir, '..', 'librarry');

if (!existsSync(binary)) {
  console.error(
    `[librarry-e2e] librarry binary not found at ${binary}\n` +
      '  Build it with:  cd /path/to/librarry && go build -o librarry ./cmd/librarry\n' +
      '  or point LIBRARRY_BIN at an existing binary.',
  );
  process.exit(1);
}

const tmpRoot = mkdtempSync(path.join(tmpdir(), 'librarry-e2e-'));
const homeDir = path.join(tmpRoot, 'home');
const libraryDir = path.join(tmpRoot, 'library');
const passwordFile = path.join(tmpRoot, 'admin.password');
mkdirSync(homeDir, { recursive: true });
mkdirSync(libraryDir, { recursive: true });
writeFileSync(passwordFile, `${creds.password}\n`, { mode: 0o600 });

// Scrub inherited Librarry config so the test instance is self-contained.
const childEnv = { ...process.env };
for (const key of [
  'BOOK_ACQUIRE_CONFIG',
  'BOOK_ACQUIRE_HOME',
  'BOOK_ACQUIRE_DB',
  'BOOK_ACQUIRE_API_LISTEN',
  'BOOK_ACQUIRE_LIBRARY_DIR',
  'BOOK_ACQUIRE_BACKEND',
  'LIBRARRY_ADMIN_PASSWORD',
  'LIBRARRY_AUTH_MODE',
  'LIBRARRY_API_KEY',
]) {
  delete childEnv[key];
}
Object.assign(childEnv, {
  BOOK_ACQUIRE_HOME: homeDir,
  BOOK_ACQUIRE_BACKEND: 'local',
  BOOK_ACQUIRE_LIBRARY_DIR: libraryDir,
  LIBRARRY_API_KEY: creds.apiKey,
});

const args = [
  '--home',
  homeDir,
  'serve',
  '--listen',
  `127.0.0.1:${port}`,
  '--admin-password-file',
  passwordFile,
  '--no-scheduler',
];

log(`starting ${binary} ${args.join(' ')}`);
log(`temp home: ${homeDir}`);

const runtimeFile = path.join(here, '.runtime.json');
let child = null;
let stopping = false;

function cleanup() {
  try {
    rmSync(runtimeFile, { force: true });
  } catch {
    /* best effort */
  }
  try {
    rmSync(tmpRoot, { recursive: true, force: true });
  } catch {
    /* best effort */
  }
}

function stop(signal = 'SIGTERM', exitCode = 0) {
  if (stopping) return;
  stopping = true;
  if (child && child.exitCode === null && child.signalCode === null) {
    try {
      child.kill(signal);
    } catch {
      /* already gone */
    }
    const killer = setTimeout(() => {
      if (child && child.exitCode === null && child.signalCode === null) {
        try {
          child.kill('SIGKILL');
        } catch {
          /* ignore */
        }
      }
    }, 3000);
    killer.unref();
    child.once('exit', () => {
      clearTimeout(killer);
      cleanup();
      process.exit(exitCode);
    });
    // Do not let the process hang forever if the child ignores both signals.
    setTimeout(() => {
      cleanup();
      process.exit(exitCode);
    }, 5000).unref();
  } else {
    cleanup();
    process.exit(exitCode);
  }
}

process.on('SIGTERM', () => stop('SIGTERM', 0));
process.on('SIGINT', () => stop('SIGINT', 0));
process.on('SIGHUP', () => stop('SIGTERM', 0));
process.on('exit', cleanup);

const recentLog = [];
function record(chunk) {
  for (const line of String(chunk).split(/\r?\n/)) {
    if (!line.trim()) continue;
    recentLog.push(line);
    if (recentLog.length > 40) recentLog.shift();
  }
}

child = spawn(binary, args, {
  cwd: tmpRoot,
  env: childEnv,
  stdio: ['ignore', 'pipe', 'pipe'],
});
child.stdout.on('data', (chunk) => {
  record(chunk);
  process.stdout.write(chunk);
});
child.stderr.on('data', (chunk) => {
  record(chunk);
  process.stderr.write(chunk);
});
child.on('error', (err) => {
  console.error(`[librarry-e2e] failed to spawn librarry: ${err.message}`);
  cleanup();
  process.exit(1);
});
child.on('exit', (code, signal) => {
  if (stopping) return;
  console.error(`[librarry-e2e] librarry exited unexpectedly (code=${code} signal=${signal})`);
  cleanup();
  process.exit(code === 0 ? 1 : (code ?? 1));
});

const healthUrl = `http://127.0.0.1:${port}/api/v1/system/health`;
// Publish the chosen port so Playwright test workers (which re-evaluate the
// config) use the same baseURL as the runner that spawned us.
writeFileSync(
  runtimeFile,
  JSON.stringify({ port, baseURL: `http://127.0.0.1:${port}`, pid: process.pid }) + '\n',
);

const deadline = Date.now() + 30_000;
let ready = false;
let lastErr = null;
while (Date.now() < deadline && !stopping) {
  try {
    const res = await fetch(healthUrl, { signal: AbortSignal.timeout(1000) });
    if (res.ok) {
      const body = await res.json().catch(() => ({}));
      log(`ready at http://127.0.0.1:${port} (health=${body.status ?? 'ok'})`);
      ready = true;
      break;
    }
    lastErr = new Error(`HTTP ${res.status}`);
  } catch (err) {
    lastErr = err;
  }
  await new Promise((r) => setTimeout(r, 150));
}

if (!ready) {
  console.error(`[librarry-e2e] server did not become healthy at ${healthUrl}: ${lastErr?.message ?? 'timeout'}`);
  if (recentLog.length) {
    console.error('[librarry-e2e] last server output:');
    for (const line of recentLog) console.error(`  ${line}`);
  }
  stop('SIGKILL', 1);
}
