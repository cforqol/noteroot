// E2E: near-duplicate report opened from Settings > Data (#312), against the
// real binary: no button in the sidebar, the Settings row opens the report,
// Settings closes, focus returns to the Settings button, a listed note opens,
// and on a phone the row stays inside the dialog.
// Run with: npx playwright test e2e/duplicates.spec.js (from web/)
// Requires `make build`.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18850;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'dupnb';
const ROOT = join(import.meta.dirname, '..', '..');
let serverProc = null;
let dataDir = null;

const TEXT = '# Meeting notes\n\n' + 'The quick brown fox jumps over the lazy dog while the team reviews the quarterly plan in detail. '.repeat(8) + '\n';

async function put(path, body) {
  const r = await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
    body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-dup-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  serverProc = spawn(join(ROOT, 'bin/noteroot'), [], {
    env: { ...process.env, NOTEROOT_DATA_DIR: dataDir, NOTEROOT_LISTEN: `127.0.0.1:${PORT}`, NOTEROOT_AUTH_MODE: 'none' },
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
  await put('original.md', TEXT);
  await put('copy.md', TEXT + 'One extra line.\n');
  await put('other.md', '# Something else\n\nCompletely unrelated words about gardening, soil and seeds.\n');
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
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
});

async function openDataSettings(page) {
  if (await page.locator('#settingsbtn').isVisible()) {
    await page.click('#settingsbtn');
  } else {
    // on a phone the gear is folded into the ⋮ menu
    await page.click('#morebtn');
    await page.getByRole('menuitem', { name: /settings/i }).click();
  }
  await page.click('#settings-modal .settings-nav button[data-target="set-data"]');
}

test('the sidebar has no near-duplicate button; Settings > Data opens the report and focus returns', async ({ page }) => {
  await expect(page.locator('#sidebar #dup-open')).toHaveCount(0);
  await openDataSettings(page);
  await expect(page.locator('#set-data')).toContainText('almost identical');
  await page.click('#dup-open');
  await expect(page.locator('#settings-modal')).toBeHidden();
  const dialog = page.locator('.dialog');
  await expect(dialog).toContainText('almost identical');
  await expect(dialog.locator('.dup-group')).toHaveCount(1);
  await expect(dialog.locator('.dup-note')).toHaveCount(2);
  await dialog.locator('.dup-note', { hasText: 'copy.md' }).click();
  await expect(page.locator('.dialog')).toHaveCount(0);
  await expect(page.locator('#note')).toContainText('One extra line');
});

test('closing the report returns the focus to the Settings button', async ({ page }) => {
  await openDataSettings(page);
  await page.click('#dup-open');
  await expect(page.locator('.dup-group')).toHaveCount(1);
  await page.locator('.dialog .dialog-buttons button').last().click();
  await expect(page.locator('#settingsbtn')).toBeFocused();
});

test.describe('phone width', () => {
  test.use({ viewport: { width: 390, height: 780 } });

  test('the Settings row and its button fit inside the dialog', async ({ page }) => {
    await openDataSettings(page);
    const row = page.locator('#set-data .setting', { has: page.locator('#dup-open') });
    await row.scrollIntoViewIfNeeded();
    const modal = await page.locator('#settings-modal .modal-content, #settings-modal').first().boundingBox();
    const btn = await page.locator('#dup-open').boundingBox();
    expect(btn.x).toBeGreaterThanOrEqual(0);
    expect(btn.x + btn.width).toBeLessThanOrEqual(modal.x + modal.width + 1);
    await page.click('#dup-open');
    await expect(page.locator('.dup-group')).toHaveCount(1);
    await page.locator('.dialog .dialog-buttons button').last().click();
    await expect(page.locator('#morebtn')).toBeFocused();
  });
});
