// E2E for #142 (trashed notes open read-only), #143 (daily notes carry the
// cache dot and the note menu) and #144 (root menu: cache all notes for
// offline), against the real server and service worker.
// Run with: npx playwright test --config web/playwright.config.js e2e/sidebar-features.spec.js
// Requires `make build` (app.js and the service worker are embedded).

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18810;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'sidebarnb';
const ROOT = join(import.meta.dirname, '..', '..');
const BIN = join(ROOT, 'bin/noteroot');
let serverProc = null;
let dataDir = null;

const note = (path) => `${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`;

async function put(path, body) {
  const r = await fetch(note(path), {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
    body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
}

async function trash(path) {
  const etag = (await fetch(note(path))).headers.get('ETag');
  const r = await fetch(note(path), { method: 'DELETE', headers: { 'If-Match': etag } });
  if (!r.ok) throw new Error(`trash ${path}: ${r.status}`);
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-sidebar-'));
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
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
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

// The first load is never controlled by the service worker it registers,
// so load, wait for it, and reload: everything after is intercepted.
async function openApp(page) {
  await page.goto(BASE);
  await selectNotebookAndWaitForTree(page);
  await page.evaluate(() => navigator.serviceWorker.ready);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
}

test('#142 a trashed note opens read-only; restoring makes it editable again', async ({ page }) => {
  await put('to-trash.md', '# Trash me\n\nbody of the trashed note\n\n- [ ] a task\n');
  await openApp(page);
  await trash('to-trash.md');
  await page.reload();
  await selectNotebookAndWaitForTree(page);

  const row = page.locator('#trash-sidebar-list .trash-item', { hasText: 'to-trash.md' });
  await row.locator('.trash-path').click();

  await expect(page.locator('#note')).toContainText('body of the trashed note');
  await expect(page.locator('.trash-banner-text')).toContainText('In the trash — read-only');
  await expect(row).toHaveClass(/active/);
  await expect(page.locator('#editbtn')).toBeHidden();
  await expect(page.locator('#note input[type=checkbox]')).toBeDisabled();

  // The edit shortcut does nothing, and no write request leaves the page.
  const writes = [];
  page.on('request', (r) => { if (r.method() !== 'GET' && r.method() !== 'HEAD') writes.push(`${r.method()} ${r.url()}`); });
  await page.locator('#note').click({ position: { x: 5, y: 5 } });
  await page.keyboard.press('e');
  await page.locator('#note input[type=checkbox]').click({ force: true, trial: false }).catch(() => {});
  await page.waitForTimeout(300);
  await expect(page.locator('#editor')).toBeHidden();
  expect(writes).toEqual([]);

  // Restore reopens it as a normal, editable note.
  await page.locator('#trash-banner-restore').click();
  await expect(page.locator('#tree [data-path="to-trash.md"]')).toBeVisible();
  await expect(page.locator('.trash-banner')).toHaveCount(0);
  await expect(page.locator('#editbtn')).toBeVisible();
});

test('#142 Esc leaves a trashed note; deleting it permanently asks first', async ({ page }) => {
  await put('trash-gone.md', '# Gone\n\ngone body\n');
  await openApp(page);
  await trash('trash-gone.md');
  await page.reload();
  await selectNotebookAndWaitForTree(page);

  const row = page.locator('#trash-sidebar-list .trash-item', { hasText: 'trash-gone.md' });
  await row.locator('.trash-path').click();
  await expect(page.locator('.trash-banner')).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(page.locator('.trash-banner')).toHaveCount(0);

  await row.locator('.trash-path').click();
  await page.locator('#trash-banner-delete').click();
  await page.getByRole('button', { name: 'Delete', exact: true }).click();
  await expect(row).toHaveCount(0);
  await expect(page.locator('.trash-banner')).toHaveCount(0);
});

test('#143 daily notes show the cache dot and the note menu, and Delete works', async ({ page }) => {
  await put('daily/2026-01-01.md', '# Jan 1\n\nfirst daily\n');
  await put('daily/2026-01-02.md', '# Jan 2\n\nsecond daily\n');
  await openApp(page);

  const first = page.locator('#daily-notes-list .daily-note-item', { hasText: '2026-01-02' });
  await expect(first.locator('.cache-dot')).toHaveClass(/cache-uncached/);

  await first.locator('.daily-note-link').click();
  await expect(page.locator('#note')).toContainText('second daily');
  await expect(first.locator('.cache-dot')).toHaveClass(/cache-fresh/);

  // The ⋯ button and the regular note menu, with Delete.
  await first.hover();
  await first.locator('.row-menu').click();
  const labels = await page.locator('.ctx-menu .ctx-item').allTextContents();
  expect(labels).toEqual(expect.arrayContaining(['Open', 'Rename…', 'Delete note…']));
  await page.locator('.ctx-menu .ctx-item', { hasText: 'Delete note…' }).click();
  await page.getByRole('button', { name: 'Delete', exact: true }).click();

  await expect(page.locator('#daily-notes-list .daily-note-item', { hasText: '2026-01-02' })).toHaveCount(0);
  await expect(page.locator('#daily-notes-count')).toHaveText('(1)');
  await expect(page.locator('#trash-sidebar-list .trash-item', { hasText: 'daily/2026-01-02.md' })).toBeVisible();
});

test('#144 the root menu caches every note, and they read offline afterwards', async ({ page, context }) => {
  await put('cache-a.md', '# Cache A\n\nalpha text for offline\n');
  await put('cache-b.md', '# Cache B\n\nbeta text for offline\n');
  await put('deep/cache-c.md', '# Cache C\n\ngamma text for offline\n');
  await openApp(page);

  const dot = (p) => page.locator(`#tree [data-path="${p}"] .cache-dot`);
  await expect(dot('cache-a.md')).toHaveClass(/cache-uncached/);

  await page.locator('#tree .root-zone .row-menu').click();
  await page.locator('.ctx-menu .ctx-item', { hasText: 'Cache all notes for offline' }).click();

  await expect(page.locator('#toast')).toContainText(/Cached all \d+ notes for offline/);
  for (const p of ['cache-a.md', 'cache-b.md', 'deep/cache-c.md']) {
    await expect(dot(p)).toHaveClass(/cache-fresh/);
  }

  // Offline: the item is disabled with the reason, and a never-opened note still reads.
  await context.setOffline(true);
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
  await page.locator('#tree .root-zone .row-menu').click();
  const item = page.locator('.ctx-menu .ctx-item').first();
  await expect(item).toHaveText('Cache all notes for offline (you are offline)');
  await expect(item).toBeDisabled();
  await page.keyboard.press('Escape');

  await page.locator('#tree [data-path="deep/cache-c.md"]').click();
  await expect(page.locator('#note')).toContainText('gamma text for offline');

  await context.setOffline(false);
  await page.evaluate(() => window.dispatchEvent(new Event('online')));
});

test('#144 the root row also opens its menu with a right-click', async ({ page }) => {
  await openApp(page);
  await page.locator('#tree .root-zone').click({ button: 'right' });
  await expect(page.locator('.ctx-menu .ctx-item').first()).toContainText('Cache all notes for offline');
});

test('#145 Settings groups its sections under headings and the nav still jumps to each', async ({ page }) => {
  await openApp(page);
  await page.click('#settingsbtn');

  const groups = await page.locator('.settings-nav .settings-nav-group').allTextContents();
  expect(groups).toEqual(['Interface', 'Writing', 'Notebook', 'Security', 'Extensions', 'System']);
  await expect(page.locator('.settings-nav .settings-nav-group').first()).toBeVisible();

  const nav = await page.locator('.settings-nav button').evaluateAll((bs) => bs.map((b) => b.dataset.target));
  const body = await page.locator('#settings-body > .settings-section').evaluateAll((ss) => ss.map((s) => s.id));
  expect(body).toEqual(nav);

  await page.click('.settings-nav button[data-target="set-encryption"]');
  await expect(page.locator('.settings-nav button[data-target="set-encryption"]')).toHaveClass(/active/);
  await expect(page.locator('#set-encryption')).toBeInViewport();

  // The last entry stays reachable: the taller nav scrolls inside the dialog.
  await page.click('.settings-nav button[data-target="set-about"]');
  await expect(page.locator('#set-about')).toBeInViewport();

  await page.setViewportSize({ width: 390, height: 800 });
  await expect(page.locator('.settings-nav .settings-nav-group').first()).toBeVisible();
  await page.click('.settings-nav button[data-target="set-about"]');
  await expect(page.locator('#set-about')).toBeInViewport();
});
