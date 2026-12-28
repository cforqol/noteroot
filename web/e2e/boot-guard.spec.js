// E2E for the boot guard (lib/boot-guard.js): a page whose service worker or cache serves a
// broken script repairs itself (unregisters the worker, clears the app's caches, reloads),
// ?nr-reset=1 does the same by hand, and a server that is really broken does not cause a
// reload loop. Run with: npx playwright test --config playwright.config.js e2e/boot-guard.spec.js
// Requires `go build -o bin/noteroot ./cmd/noteroot`.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18950;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'guardnb';
const ROOT = join(import.meta.dirname, '..', '..');
let serverProc = null;
let dataDir = null;

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-guard-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  serverProc = spawn(join(ROOT, 'bin/noteroot'), [], {
    env: { ...process.env, NOTEROOT_DATA_DIR: dataDir, NOTEROOT_LISTEN: `127.0.0.1:${PORT}`, NOTEROOT_AUTH_MODE: 'none' },
    stdio: 'ignore',
  });
  await new Promise((resolve, reject) => {
    const timeout = setTimeout(() => reject(new Error('server start timeout')), 15000);
    const poll = setInterval(async () => {
      try {
        if ((await fetch(`${BASE}/healthz`)).ok) { clearInterval(poll); clearTimeout(timeout); resolve(); }
      } catch { /* not ready */ }
    }, 200);
  });
  await fetch(`${BASE}/n/${SLUG}/note?path=a.md`, { method: 'PUT', headers: { 'Content-Type': 'text/markdown' }, body: '# A\n\nhello\n' });
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

const booted = (page) => page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0, null, { timeout: 20000 });

// The state seen in the field: the worker's cache holds a script whose body does not match its
// Content-Encoding, so the browser fails the load.
async function poisonCache(page) {
  await page.evaluate(async () => {
    const name = (await caches.keys()).find((k) => k.startsWith('noteroot-static-'));
    const cache = await caches.open(name);
    await cache.put('/lib/tree-view.js', new Response('not gzip at all', { headers: { 'Content-Type': 'text/javascript', 'Content-Encoding': 'gzip' } }));
  });
}

async function installedWorker(page) {
  await page.goto(BASE);
  await booted(page);
  await page.evaluate(() => navigator.serviceWorker.ready);
  await page.reload();
  await booted(page);
  await expect.poll(() => page.evaluate(() => !!navigator.serviceWorker.controller)).toBe(true);
}

test('a poisoned worker cache is repaired by the page itself', async ({ page }) => {
  await installedWorker(page);
  await poisonCache(page);
  await page.reload();
  await booted(page); // the guard unregistered the worker, cleared the caches and reloaded
  expect(await page.evaluate(() => JSON.parse(sessionStorage.getItem('nr.recover')).n)).toBe(1);
  const text = await page.evaluate(async () => (await fetch('/lib/tree-view.js')).text());
  expect(text).toContain('export');
  await expect.poll(() => page.evaluate(async () => (await navigator.serviceWorker.getRegistrations()).length)).toBeGreaterThan(0); // registered afresh
});

test('?nr-reset=1 repairs by hand and drops the parameter', async ({ page }) => {
  await installedWorker(page);
  await poisonCache(page);
  await page.goto(`${BASE}/?nr-reset=1`);
  await booted(page);
  expect(new URL(page.url()).search).toBe('');
  const ok = await page.evaluate(async () => (await (await fetch('/lib/tree-view.js')).text()).includes('export'));
  expect(ok).toBe(true);
});

test('a script that stays broken causes two repairs at most, then a note, not a reload loop', async ({ browser }) => {
  const ctx = await browser.newContext({ serviceWorkers: 'block' });
  const page = await ctx.newPage();
  let hits = 0;
  await page.route('**/lib/tree-view.js', (r) => { hits++; return r.fulfill({ status: 500, body: 'no' }); });
  await page.goto(BASE);
  await expect(page.locator('#nr-boot-guard-note')).toContainText('nr-reset=1', { timeout: 30000 });
  expect(hits).toBeLessThanOrEqual(3);
  await ctx.close();
});
