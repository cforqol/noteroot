// E2E (#394): the conflict banner's Reload must leave the plain editor exactly as a
// normal open does, so the next autosave neither doubles the header nor moves the caret.
// Run with: npx playwright test --config web/playwright.config.js e2e/conflict-reload.spec.js
// Requires `go build -o bin/noteroot ./cmd/noteroot` (assets are embedded).

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18997;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'cfreload';
const ROOT = join(import.meta.dirname, '..', '..');
const SEED = '---\nid: 01ABCDEFGH0JKMNPQRSTVWXY1234\ncreated: 2020-01-01T10:00:00\nupdated: 2020-01-01T10:00:00\n---\n\n# Conflict\n\nbody\n';
const THEIRS = SEED.replace('body', 'THEIRS line one\nTHEIRS line two').replace('updated: 2020-01-01T10:00:00', 'updated: 2020-02-02T11:00:00');
let serverProc = null;
let dataDir = null;

const fileText = async (name) => {
  const r = await fetch(`${BASE}/n/${SLUG}/raw?path=${encodeURIComponent(`${name}.md`)}`);
  return r.ok ? r.text() : `HTTP ${r.status}`;
};

async function put(path, body) {
  const r = await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8', 'X-CSRF-Token': '1' },
    body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-cfreload-'));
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
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

async function boot(page) {
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
    localStorage.setItem('nr.autosave', '1000');
  });
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.querySelectorAll('#tree .node').length > 0);
}

async function openEditor(page, name) {
  await page.locator(`#tree [data-path="${name}.md"]`).click();
  await page.locator('#editbtn').click();
  const ta = page.locator('#editbody');
  await expect(ta).not.toHaveValue('');
  await ta.click();
  await page.waitForLoadState('networkidle'); // an opening header fix may PUT once: let it land
  return ta;
}

// Lines that are exactly a header delimiter: two for one block.
const delimiters = (text) => text.split('\n').filter((l) => l === '---').length;

test('Reload after a two-tab conflict shows what a normal open shows, and the next save keeps one header', async ({ page, browser }) => {
  await put('a.md', SEED);
  await boot(page);
  const ta = await openEditor(page, 'a');
  await page.keyboard.press('Control+End');

  // Another writer saves the note, then this tab's edit is refused.
  await put('a.md', THEIRS);
  await page.keyboard.insertText('MINE');
  await expect(page.locator('#savestate')).toContainText('Changed elsewhere', { timeout: 8000 });

  // What a normal open of the same file shows (a second tab, opened after the write).
  const other = await browser.newPage();
  await boot(other);
  const normal = await openEditor(other, 'a');
  const expected = await normal.inputValue();
  await other.close();
  expect(expected).toContain('THEIRS line two');

  await page.locator('#cfreload').click();
  await expect(page.locator('#banner')).toBeHidden();
  await expect(ta).toHaveValue(expected);
  const caret = await ta.evaluate((el) => ({ s: el.selectionStart, e: el.selectionEnd, len: el.value.length, top: el.scrollTop }));
  expect(caret).toEqual({ s: expected.length, e: expected.length, len: expected.length, top: 0 });

  await page.keyboard.insertText('(zed)');
  await expect.poll(() => fileText('a'), { timeout: 15000 }).toContain('(zed)');
  const file = await fileText('a');
  expect(delimiters(file), file).toBe(2);
  expect(file.match(/^id: /gm)).toHaveLength(1);
  expect(file).toContain('id: 01ABCDEFGH0JKMNPQRSTVWXY1234');
  expect(file).toContain('THEIRS line two');
  expect(file).not.toContain('MINE');
  await expect(page.locator('#savestate')).toContainText('Saved.');
});

test('Reload on a note without a header block: a following save adds exactly one', async ({ page }) => {
  await put('b.md', '# Plain\n\nbody\n');
  await boot(page);
  const ta = await openEditor(page, 'b');
  await page.keyboard.press('Control+End');
  await put('b.md', '# Plain\n\nTHEIRS\n');
  await page.keyboard.insertText('MINE');
  await expect(page.locator('#savestate')).toContainText('Changed elsewhere', { timeout: 8000 });
  await page.locator('#cfreload').click();
  await expect(page.locator('#banner')).toBeHidden();
  await expect(ta).toHaveValue(/THEIRS/);
  await page.keyboard.insertText('(zed)');
  await expect.poll(() => fileText('b'), { timeout: 15000 }).toContain('(zed)');
  const file = await fileText('b');
  expect(delimiters(file), file).toBe(2);
  expect(file.match(/^id: /gm)).toHaveLength(1);
  expect(file).toContain('THEIRS');
});

test('Reload while the server cannot be reached keeps the editor and the banner', async ({ page, context }) => {
  await put('d.md', SEED);
  await boot(page);
  const ta = await openEditor(page, 'd');
  await page.keyboard.press('Control+End');
  await put('d.md', THEIRS);
  await page.keyboard.insertText('MINE');
  await expect(page.locator('#savestate')).toContainText('Changed elsewhere', { timeout: 8000 });
  const mine = await ta.inputValue();
  await context.setOffline(true);
  await expect.poll(() => page.evaluate(() => navigator.onLine)).toBe(false);
  await page.locator('#cfreload').click();
  await expect(page.locator('#savestate')).toContainText('Reload failed');
  await expect(page.locator('#cfreload')).toBeVisible();
  await expect(ta).toHaveValue(mine);
  await context.setOffline(false);
});

test('after Reload, undo and redo cannot bring the discarded text back (#395)', async ({ page }) => {
  await put('e.md', SEED);
  await boot(page);
  const ta = await openEditor(page, 'e');
  await page.keyboard.press('Control+End');
  await put('e.md', THEIRS);
  await page.keyboard.insertText('MINE');
  await expect(page.locator('#savestate')).toContainText('Changed elsewhere', { timeout: 8000 });
  await page.locator('#cfreload').click();
  await expect(page.locator('#banner')).toBeHidden();
  const loaded = await ta.inputValue();
  expect(loaded).toContain('THEIRS line two');

  await page.keyboard.press('Control+z');
  await expect(ta).toHaveValue(loaded);
  await page.keyboard.press('Control+Shift+z');
  await expect(ta).toHaveValue(loaded);
  await page.keyboard.press('Control+z');
  await page.keyboard.press('Control+z');
  await expect(ta).toHaveValue(loaded);

  // Nothing was dirtied, so nothing autosaves the discarded text.
  await page.waitForTimeout(1500);
  expect(await fileText('e')).not.toContain('MINE');
});
