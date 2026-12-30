// E2E for #83: the phone view (search dialog, no split view, notebook picker
// in the sidebar, one note-actions dropdown) against the real binary.
// Run with: npx playwright test --config web/playwright.config.js e2e/mobile.spec.js
// Requires `make build`.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18650;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'mobilenb';
const ROOT = join(import.meta.dirname, '..', '..');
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
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-mobile-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  serverProc = spawn(join(ROOT, 'bin/noteroot'), [], {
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
  await put('a.md', '# Alpha\n\nzebrafish lives here\n');
  await put('b.md', '# Beta\n\nsecond note\n');
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

test.use({ viewport: { width: 400, height: 800 } });

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
  });
});

async function openApp(page) {
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
}

async function openDrawer(page) {
  const open = await page.evaluate(() => document.body.classList.contains('tree-open'));
  if (!open) await page.click('#treebtn');
}

test('the search box is a button that opens a dialog with live results', async ({ page }) => {
  await openApp(page);
  await expect(page.locator('#q')).toBeHidden();
  await expect(page.locator('#search-btn')).toBeVisible();
  await page.click('#search-btn');
  await expect(page.locator('#search-popup')).toBeVisible();
  await page.fill('#search-popup-q', 'zebrafish');
  const hit = page.locator('#search-popup-results button.hit');
  await expect(hit).toHaveCount(1);
  await hit.click();
  await expect(page.locator('#search-popup')).toBeHidden();
  await expect(page.locator('#note')).toContainText('zebrafish lives here');
});

test('Escape closes the search dialog without picking', async ({ page }) => {
  await openApp(page);
  await page.click('#search-btn');
  await page.fill('#search-popup-q', 'zebrafish');
  await page.press('#search-popup-q', 'Escape');
  await expect(page.locator('#search-popup')).toBeHidden();
});

test('no split button, no split menu item; notebook picker is in the sidebar', async ({ page }) => {
  await openApp(page);
  await expect(page.locator('#splitbtn')).toBeHidden();
  await expect(page.locator('#sidebar #notebooks')).toHaveCount(1);
  await openDrawer(page);
  await page.locator('#tree [data-path="a.md"]').click({ button: 'right' });
  await expect(page.locator('.ctx-item', { hasText: 'Open' }).first()).toBeVisible();
  await expect(page.locator('.ctx-item', { hasText: 'Open in split pane' })).toHaveCount(0);
});

test('Copy and Edit are buttons on the note bar; History and Scroll sit behind a centered dropdown (#403)', async ({ page }) => {
  await openApp(page);
  await openDrawer(page);
  await page.locator('#tree [data-path="a.md"]').click();
  await expect(page.locator('#note')).toContainText('zebrafish');
  await expect(page.locator('#historybtn')).toBeHidden();
  await expect(page.locator('#autoscrollbtn')).toBeHidden();
  // Copy, Reload, Edit and the dropdown share one row, icon only
  const ys = [];
  for (const id of ['copybtn', 'notereloadbtn', 'editbtn', 'noteactionsbtn']) {
    await expect(page.locator('#' + id)).toBeVisible();
    const b = await page.locator('#' + id).boundingBox();
    ys.push(b.y + b.height / 2);
  }
  expect(Math.max(...ys) - Math.min(...ys)).toBeLessThanOrEqual(2);
  await expect(page.locator('#copybtn')).toHaveAccessibleName(/copy/i);
  await page.click('#noteactionsbtn');
  await expect(page.locator('.ctx-item')).toHaveText(['History', 'Scroll']);
  const menu = await page.locator('.ctx-menu').boundingBox();
  const vp = page.viewportSize();
  expect(Math.abs(menu.x + menu.width / 2 - vp.width / 2)).toBeLessThanOrEqual(2);
  expect(Math.abs(menu.y + menu.height / 2 - vp.height / 2)).toBeLessThanOrEqual(2);
  await page.keyboard.press('Escape');
  await page.locator('#editbtn').click();
  await expect(page.locator('#editor')).toBeVisible();
});

test('the sidebar has a live search box; picking a hit opens the note and closes the drawer (#146)', async ({ page }) => {
  await openApp(page);
  await openDrawer(page);
  await expect(page.locator('#sidebar-q')).toBeVisible();
  await page.fill('#sidebar-q', 'zebrafish');
  const hit = page.locator('#sidebar-results button.hit');
  await expect(hit).toHaveCount(1);
  await hit.click();
  await expect(page.locator('#note')).toContainText('zebrafish lives here');
  expect(await page.evaluate(() => document.body.classList.contains('tree-open'))).toBe(false);
  await expect(page.locator('#sidebar-q')).toHaveValue('');
});
