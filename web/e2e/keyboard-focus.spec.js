// E2E: keyboard focus (#10, #185) in a real browser against the real binary:
// Tab switches focus between the open note and the sidebar, arrow keys move
// through sidebar rows, Tab returns to the note, and Tab keeps its normal
// meaning in the editor and in dialogs.
// Run with: npx playwright test --config web/playwright.config.js e2e/keyboard-focus.spec.js
// Requires `make build`.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18720;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'kbnb';
const ROOT = join(import.meta.dirname, '..', '..');
let serverProc = null;
let dataDir = null;

async function put(path, body) {
  const r = await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8', 'X-CSRF-Token': '1' },
    body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-kb-'));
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
  await put('alpha.md', '# Alpha\n\nfirst note\n');
  await put('beta.md', '# Beta\n\nsecond note\n');
  await put('work/plan.md', '# Plan\n\nin a folder\n');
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
  await page.waitForFunction(() => document.querySelectorAll('#tree .node').length > 0);
});

const inSidebar = (page) => page.evaluate(() => Boolean(document.activeElement?.closest('#sidebar')));
const activeIs = (page, id) => page.evaluate((i) => document.activeElement?.id === i, id);

test.describe.configure({ mode: 'serial' });

test('Tab moves focus from the note to the sidebar and back', async ({ page }) => {
  await page.locator('#tree [data-path="alpha.md"]').click();
  await expect(page.locator('#note')).toContainText('first note');
  await page.locator('#note').click(); // focus lands in the note pane
  await page.keyboard.press('Tab');
  expect(await inSidebar(page)).toBe(true);
  // The open note's row is where focus lands.
  await expect(page.locator('#tree [data-path="alpha.md"]')).toBeFocused();
  await page.keyboard.press('Tab');
  expect(await activeIs(page, 'note')).toBe(true);
});

test('arrow keys walk the sidebar; Tab returns to the note', async ({ page }) => {
  await page.locator('#tree [data-path="beta.md"]').click();
  await expect(page.locator('#note')).toContainText('second note');
  await page.locator('#note').click();
  await page.keyboard.press('Tab');
  await page.keyboard.press('Home');
  const first = await page.evaluate(() => document.activeElement?.textContent);
  await page.keyboard.press('ArrowDown');
  const second = await page.evaluate(() => document.activeElement?.textContent);
  expect(second).not.toBe(first);
  expect(await inSidebar(page)).toBe(true);
  await page.keyboard.press('End');
  await page.keyboard.press('Tab');
  expect(await activeIs(page, 'note')).toBe(true);
});

test('Left and Right collapse and expand a folder', async ({ page }) => {
  const folder = page.locator('#tree .node.dir[data-path="work"]');
  await folder.focus();
  if ((await folder.getAttribute('aria-expanded')) === 'false') await page.keyboard.press('ArrowRight');
  await expect(folder).toHaveAttribute('aria-expanded', 'true');
  await page.keyboard.press('ArrowLeft');
  await expect(folder).toHaveAttribute('aria-expanded', 'false');
  await page.keyboard.press('ArrowRight');
  await expect(folder).toHaveAttribute('aria-expanded', 'true');
});

test('the sidebar is a single tab stop', async ({ page }) => {
  const stops = await page.evaluate(() => [...document.querySelectorAll('#sidebar #tree .node, #sidebar .bookmark-link')]
    .filter((r) => r.tabIndex === 0).length);
  expect(stops).toBe(1);
});

test('Tab keeps its normal meaning in the editor and in dialogs', async ({ page }) => {
  await page.locator('#tree [data-path="alpha.md"]').click();
  await expect(page.locator('#note')).toContainText('first note');
  await page.locator('#editbtn').click();
  await page.locator('#editbody').click();
  await page.keyboard.press('Tab');
  expect(await activeIs(page, 'editbody')).toBe(true);
  expect(await page.locator('#editbody').inputValue()).toContain('    '); // indent, not a focus switch
  await page.locator('#closebtn').click();

  // With a dialog open the switch stays out of the way: Tab is not intercepted.
  await page.evaluate(() => {
    window.__tabPrevented = null;
    window.addEventListener('keydown', (e) => { if (e.key === 'Tab') window.__tabPrevented = e.defaultPrevented; });
  });
  await page.locator('#settingsbtn').click();
  await page.keyboard.press('Tab');
  expect(await page.evaluate(() => window.__tabPrevented)).toBe(false);
});
