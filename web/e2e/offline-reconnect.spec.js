// E2E (#393): in the plain editor, a text saved offline ("Saved on this device,
// will sync when online") and then a character typed right after the sync
// engine replayed it must both reach the file: the editor's baseSha has to
// follow the replay, or the next autosave is a 412 "Changed elsewhere" and the
// character never reaches the server.
// Run with: npx playwright test --config web/playwright.config.js e2e/offline-reconnect.spec.js
// Requires `go build -o bin/noteroot ./cmd/noteroot` (assets are embedded).

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18996;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'reconnnb';
const ROOT = join(import.meta.dirname, '..', '..');
const SEED = '---\nid: 20200101-bbbb\ncreated: 2020-01-01 10:00\nupdated: 2020-01-01 10:00\n---\n\n# Reconnect\n\nbody\n';
let serverProc = null;
let dataDir = null;

// What the server holds (the file's text), read over HTTP.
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
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-reconn-'));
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
  for (const n of ['a', 'b', 'c', 'd']) await put(`${n}.md`, SEED);
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
    localStorage.setItem('nr.autosave', '1000');
  });
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.querySelectorAll('#tree .node').length > 0);
});

async function goOffline(context, page) {
  await context.setOffline(true);
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
}
async function goOnline(context, page) {
  await context.setOffline(false);
  await page.evaluate(() => window.dispatchEvent(new Event('online')));
}

async function openEditor(page, name) {
  await page.locator(`#tree [data-path="${name}.md"]`).click();
  await page.locator('#editbtn').click();
  const ta = page.locator('#editbody');
  await ta.click();
  await page.waitForTimeout(1200); // an opening header fix may PUT once
  await page.keyboard.press('Control+End');
  return ta;
}

for (const gap of ['after the replay is done', 'right at reconnect']) {
  test(`offline save, reconnect, one character ${gap}: both reach the file`, async ({ page, context }) => {
    const name = gap === 'right at reconnect' ? 'b' : 'a';
    const ta = await openEditor(page, name);
    await goOffline(context, page);
    await page.keyboard.insertText('OFF');
    await expect(page.locator('#savestate')).toContainText('Saved on this device', { timeout: 8000 });
    expect(await fileText(name)).not.toContain('OFF');

    await goOnline(context, page);
    if (gap === 'after the replay is done') await expect.poll(() => fileText(name), { timeout: 10000 }).toContain('OFF');
    await page.keyboard.insertText('X');
    await expect(ta).toHaveValue(/OFFX$/);

    await expect.poll(() => fileText(name), { timeout: 15000 }).toMatch(/OFFX\n?$/);
    await expect(page.locator('#savestate')).not.toContainText('Changed elsewhere');
    await expect(page.locator('#banner')).toBeHidden();
  });
}

test('typing while the replay PUT is in flight: no Changed elsewhere, banner hidden, every character reaches the file', async ({ page, context }) => {
  const ta = await openEditor(page, 'c');
  await goOffline(context, page);
  await page.keyboard.insertText('OFF');
  await expect(page.locator('#savestate')).toContainText('Saved on this device', { timeout: 8000 });

  // The server applies the replayed PUT at once, but its answer reaches the page 3 s later.
  let held = false;
  await page.route(`**\u002Fn\u002F${SLUG}\u002Fnote**`, async (route) => {
    if (route.request().method() !== 'PUT' || held) return route.continue();
    held = true;
    const res = await route.fetch();
    await new Promise((r) => setTimeout(r, 3000));
    await route.fulfill({ response: res });
  });
  await goOnline(context, page);
  await expect.poll(() => fileText('c'), { timeout: 10000 }).toContain('OFF');
  await page.keyboard.insertText('X'); // the replay answer is still on its way
  await page.keyboard.insertText('Y');
  await expect(ta).toHaveValue(/OFFXY$/);

  const seen = new Set();
  const deadline = Date.now() + 7000;
  while (Date.now() < deadline) {
    seen.add(await page.locator('#savestate').innerText());
    await page.waitForTimeout(150);
  }
  expect([...seen].join('|')).not.toContain('Changed elsewhere');
  await expect(page.locator('#banner')).toBeHidden();
  await expect.poll(() => fileText('c'), { timeout: 15000 }).toMatch(/OFFXY\n?$/);
  await expect(page.locator('#savestate')).toContainText('Saved.');
});

test('a real conflict (another writer) still shows the banner and writes nothing of ours', async ({ page }) => {
  const ta = await openEditor(page, 'd');
  await put('d.md', SEED.replace('body', 'THEIRS'));
  await page.keyboard.insertText('MINE');
  await expect(ta).toHaveValue(/MINE$/);
  await expect(page.locator('#savestate')).toContainText('Changed elsewhere', { timeout: 8000 });
  await expect(page.locator('#banner')).toBeVisible();
  await expect(page.locator('#cfreload')).toBeVisible();
  await expect(page.locator('#cfforce')).toBeVisible();
  const file = await fileText('d');
  expect(file).toContain('THEIRS');
  expect(file).not.toContain('MINE');
});
