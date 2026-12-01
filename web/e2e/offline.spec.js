// E2E: offline/read-only mode (#118) against the real server and service
// worker — a note opened while online still reads offline after a hard
// reload, an unopened note shows the "you're offline" state instead of a
// raw error, mutating controls are disabled while offline and re-enabled
// on reconnect, Settings > Offline > Clear cache empties the copy, and a
// note behind a content lock is never kept for offline reading.
// Run with: npx playwright test --config web/playwright.config.js e2e/offline.spec.js
// Requires `make build` (the service worker and app.js are embedded).

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18800;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'offlinenb';
const ROOT = join(import.meta.dirname, '..', '..');
const BIN = join(ROOT, 'bin/noteroot');
let serverProc = null;
let dataDir = null;

async function put(path, body) {
  const r = await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
    body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-offline-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  serverProc = spawn(BIN, [], {
    env: {
      ...process.env,
      NOTEROOT_DATA_DIR: dataDir,
      NOTEROOT_LISTEN: `127.0.0.1:${PORT}`,
      NOTEROOT_AUTH_MODE: 'none',
    },
    stdio: 'ignore',
  });
  await new Promise((resolve, reject) => {
    const timeout = setTimeout(() => reject(new Error('server start timeout')), 15000);
    const poll = setInterval(async () => {
      try {
        if ((await fetch(`${BASE}/healthz`)).ok) {
          clearInterval(poll);
          clearTimeout(timeout);
          resolve();
        }
      } catch { /* not ready */ }
    }, 200);
  });
  await put('cached.md', '# Cached\n\nThis note was opened while online.\n');
  await put('never-opened.md', '# Never opened\n\nThis one never was.\n');
  await put('secret.md', '# Secret\n\nThis is for my eyes only.\n');
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true });
});

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
  });
});

async function selectNotebookAndWaitForTree(page) {
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
}

/**
 * A page's very first ever load is never controlled by the service
 * worker it registers during that same load (the browser only hands
 * control to a worker starting with the *next* navigation) — so
 * nothing fetched before this helper returns was actually cacheable.
 * It loads once to register, then reloads once more while still
 * online so every request from here on is genuinely intercepted.
 */
async function openApp(page) {
  await page.goto(BASE);
  await selectNotebookAndWaitForTree(page);
  await page.evaluate(() => navigator.serviceWorker.ready);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
}

test.describe.configure({ mode: 'serial' });

test('a note opened while online still opens, read-only, after going offline and reloading', async ({ page, context }) => {
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');
  // Give the service worker's fetch handler a moment to finish writing
  // the response into its offline cache before the network goes away.
  await page.waitForTimeout(300);

  await context.setOffline(true);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');

  // Read-only: the Edit button and the topbar status both say so.
  await expect(page.locator('#editbtn')).toBeDisabled();
  await expect(page.locator('#netstatus')).toContainText('Offline');

  await context.setOffline(false);
});

test('a note never opened while online shows the offline empty state instead of a raw error', async ({ page, context }) => {
  await openApp(page);
  await context.setOffline(true);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await page.locator('#tree [data-path="never-opened.md"]').click();
  await expect(page.locator('#note')).toContainText("You're offline");
  await expect(page.locator('#note')).not.toContainText('Could not open this note');
  await context.setOffline(false);
});

test('going offline disables mutating controls; coming back online restores them', async ({ page, context }) => {
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#editbtn')).toBeEnabled();

  await context.setOffline(true);
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
  await expect(page.locator('#editbtn')).toBeDisabled();
  await expect(page.locator('#new-note')).toBeDisabled();

  await context.setOffline(false);
  await page.evaluate(() => window.dispatchEvent(new Event('online')));
  await expect(page.locator('#editbtn')).toBeEnabled();
  await expect(page.locator('#new-note')).toBeEnabled();
});

test('Settings > Offline > Clear cache empties the offline copy', async ({ page }) => {
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');
  await page.waitForTimeout(300);

  const keysBefore = await page.evaluate(async () => (await caches.open('noteroot-offline-v1')).keys());
  expect(keysBefore.length).toBeGreaterThan(0);

  await page.click('#settingsbtn');
  await page.click('#settings-modal .settings-nav button[data-target="set-offline"]');
  await page.click('#clear-offline-cache');
  await expect(page.locator('#toast')).toContainText('cleared');
  await page.click('#settings-close');

  const keysAfter = await page.evaluate(async () => (await caches.open('noteroot-offline-v1')).keys());
  expect(keysAfter.length).toBe(0);
});

test('a note behind a content lock is never kept for offline reading', async ({ page, context }) => {
  const cachedSecret = () => page.evaluate(async () => {
    const keys = await (await caches.open('noteroot-offline-v1')).keys();
    return keys.filter((r) => r.url.includes('secret.md')).length;
  });
  const lockApi = (fn, ...args) => page.evaluate(
    ([name, a]) => import('/lib/notes-api.js').then((api) => api[name](...a)), [fn, args]);
  const openSecret = async () => {
    await page.locator('#tree [data-path="secret.md"]').click();
  };

  // Read before any lock exists: kept, like any other note.
  await openApp(page);
  await openSecret();
  await expect(page.locator('#note')).toContainText('for my eyes only');
  await expect.poll(cachedSecret).toBeGreaterThan(0);

  // Engaging the lock throws that copy away...
  await lockApi('setLock', SLUG, 'secret.md', 'note', 'opensesame');
  expect(await cachedSecret()).toBe(0);

  // ...and reading the note with the lock opened does not bring it back.
  await lockApi('unlock', SLUG, 'secret.md', 'opensesame', 'note');
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await openSecret();
  await expect(page.locator('#note')).toContainText('for my eyes only');
  await page.waitForTimeout(300);
  expect(await cachedSecret()).toBe(0);

  // So with the network gone there is nothing to serve.
  await context.setOffline(true);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await openSecret();
  await expect(page.locator('#note')).toContainText("You're offline");
  await expect(page.locator('#note')).not.toContainText('for my eyes only');
  await context.setOffline(false);
});
