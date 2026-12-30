// E2E (#389): in the plain editor an autosave must not touch the textarea
// when only the header stamp (`updated:`) differs, so the native undo stack
// stays exactly what the user typed: one Ctrl+Z removes one burst, Ctrl+Y
// puts it back, caret and scroll stay, and no extra saves happen.
// Run with: npx playwright test --config web/playwright.config.js e2e/undo-after-autosave.spec.js
// Requires `go build -o bin/noteroot ./cmd/noteroot` (assets are embedded).

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18995;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'undonb';
const ROOT = join(import.meta.dirname, '..', '..');
const HEADER = '---\nid: 20200101-aaaa\ncreated: 2020-01-01 10:00\nupdated: 2020-01-01 10:00\n---\n';
const headerOf = (text) => text.slice(0, text.indexOf('\n---\n', 4) + 5);
const SEED = `${HEADER}\n# Undo\n\nbody\n`;
const LONG = SEED + Array.from({ length: 150 }, (_, i) => `line ${i}`).join('\n') + '\n';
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
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-undo-'));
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
  for (const n of ['bursts', 'caret', 'switch', 'other', 'paste', 'quiet']) await put(`${n}.md`, SEED);
  for (const n of ['long', 'middle']) await put(`${n}.md`, LONG);
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

let puts = [];
test.beforeEach(async ({ page }) => {
  puts = [];
  page.on('request', (r) => { if (r.method() === 'PUT' && r.url().includes('/note?')) puts.push(r.url()); });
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

async function openEditor(page, name) {
  await page.locator(`#tree [data-path="${name}.md"]`).click();
  await page.locator('#editbtn').click();
  const ta = page.locator('#editbody');
  await ta.click();
  // Opening a note may fix its header once on its own; let that PUT pass so
  // the counts below only see what the test causes. A fixed pause is too
  // short on a loaded machine (#396): wait until no PUT has arrived for
  // longer than the autosave delay.
  let seen = -1;
  for (let i = 0; i < 40 && seen !== puts.length; i++) {
    seen = puts.length;
    await page.waitForTimeout(1500);
  }
  puts = [];
  return ta;
}

// Insert as one native undo step, then wait until the autosave PUT is done.
async function burst(page, text) {
  const before = puts.length;
  await page.keyboard.insertText(text);
  await expect.poll(() => puts.length, { timeout: 8000 }).toBe(before + 1);
  await expect(page.locator('#savestate')).toContainText('Saved');
}

const value = (ta) => ta.inputValue();
const caret = (ta) => ta.evaluate((e) => [e.selectionStart, e.selectionEnd]);
const scrollTop = (ta) => ta.evaluate((e) => e.scrollTop);

test('three bursts, an autosave after each: each Ctrl+Z removes exactly one burst, Ctrl+Y puts it back', async ({ page }) => {
  const ta = await openEditor(page, 'bursts');
  await page.keyboard.press('Control+End');
  const states = [await value(ta)];
  for (const w of ['ONE', 'TWO', 'THREE']) {
    await burst(page, w);
    states.push(await value(ta));
  }
  expect(states[3]).toBe(`${states[0]}ONETWOTHREE`);
  expect(headerOf(states[3])).toBe(headerOf(states[0])); // the header is never rewritten
  for (const want of [states[2], states[1], states[0]]) {
    await page.keyboard.press('Control+z');
    await expect(ta).toHaveValue(want);
  }
  for (const want of [states[1], states[2], states[3]]) {
    await page.keyboard.press('Control+y');
    await expect(ta).toHaveValue(want);
  }
});

test('toolbar Undo and Redo step the same way', async ({ page }) => {
  const ta = await openEditor(page, 'caret');
  await page.keyboard.press('Control+End');
  const base = await value(ta);
  await burst(page, 'ONE');
  await burst(page, 'TWO');
  await page.locator('#undobtn').click();
  await expect(ta).toHaveValue(`${base}ONE`);
  await page.locator('#undobtn').click();
  await expect(ta).toHaveValue(base);
  await page.locator('#redobtn').click();
  await expect(ta).toHaveValue(`${base}ONE`);
});

test('caret and scroll survive the autosave, the undo and the redo; typing after redo lands at the caret', async ({ page }) => {
  const ta = await openEditor(page, 'long');
  await page.keyboard.press('Control+End');
  const top0 = await scrollTop(ta);
  expect(top0).toBeGreaterThan(0);
  const base = await value(ta);
  await burst(page, 'ONE');
  const typed = await value(ta);
  expect(await caret(ta)).toEqual([typed.length, typed.length]);
  expect(await scrollTop(ta)).toBe(top0);

  await page.keyboard.press('Control+z');
  await expect(ta).toHaveValue(base);
  expect(await caret(ta)).toEqual([base.length, base.length]);
  expect(await scrollTop(ta)).toBe(top0);

  await page.keyboard.press('Control+y');
  await expect(ta).toHaveValue(typed);
  expect(await caret(ta)).toEqual([typed.length, typed.length]);
  expect(await scrollTop(ta)).toBe(top0);

  const beforeZ = puts.length;
  await page.keyboard.insertText('Z');
  await expect(ta).toHaveValue(`${typed}Z`);
  await expect.poll(() => puts.length, { timeout: 8000 }).toBe(beforeZ + 1);
  expect(headerOf(await value(ta))).toBe(headerOf(base));
});

test('typing in the middle of a long note: the caret stays there, undo and redo restore exactly', async ({ page }) => {
  const ta = await openEditor(page, 'middle');
  const base = await value(ta);
  const at = base.indexOf('line 75\n');
  await ta.evaluate((e, p) => { e.setSelectionRange(p, p); e.scrollTop = e.scrollHeight / 2; }, at);
  const top0 = await scrollTop(ta);
  await burst(page, 'MID');
  const typed = await value(ta);
  expect(typed).toBe(`${base.slice(0, at)}MID${base.slice(at)}`);
  expect(await caret(ta)).toEqual([at + 3, at + 3]);
  expect(await scrollTop(ta)).toBe(top0);
  await page.keyboard.press('Control+z');
  await expect(ta).toHaveValue(base);
  expect(await caret(ta)).toEqual([at, at]);
  await page.keyboard.press('Control+y');
  await expect(ta).toHaveValue(typed);
  expect(await caret(ta)).toEqual([at + 3, at + 3]);
});

test('a multi-line paste after an autosave is one undo step', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: BASE });
  const ta = await openEditor(page, 'paste');
  await page.keyboard.press('Control+End');
  const base = await value(ta);
  await burst(page, 'ONE');
  const before = await value(ta);
  await page.evaluate(() => navigator.clipboard.writeText('p1\np2\np3'));
  const n = puts.length;
  await page.keyboard.press('Control+v');
  await expect(ta).toHaveValue(`${before}p1\np2\np3`);
  await expect.poll(() => puts.length, { timeout: 8000 }).toBe(n + 1);
  await page.keyboard.press('Control+z');
  await expect(ta).toHaveValue(before);
  await page.keyboard.press('Control+z');
  await expect(ta).toHaveValue(base);
});

test('switching notes and back: no undo leaks across, the saved note reopens with its stamp', async ({ page }) => {
  await openEditor(page, 'switch');
  await page.keyboard.press('Control+End');
  await burst(page, 'ONE');
  await page.locator('#closebtn').click();
  await expect(page.locator('#editbody')).toBeHidden();
  const other = await openEditor(page, 'other');
  const otherBase = await value(other);
  await page.keyboard.press('Control+z');
  await expect(other).toHaveValue(otherBase);
  await page.locator('#closebtn').click();
  await expect(page.locator('#editbody')).toBeHidden();
  const back = await openEditor(page, 'switch');
  const reopened = await value(back);
  expect(reopened).toMatch(/body\nONE$/);
  expect(reopened).not.toMatch(/updated: 2020-01-01T10:00:00/); // the file carries the restamp
  await page.keyboard.press('Control+z');
  await expect(back).toHaveValue(reopened);
});

test('nothing changed after a save: no further PUT, not while idle, not on Done', async ({ page }) => {
  const ta = await openEditor(page, 'quiet');
  await page.keyboard.press('Control+End');
  await burst(page, 'ONE');
  await page.waitForTimeout(3000); // three autosave periods
  expect(puts.length).toBe(1);
  await page.locator('#closebtn').click();
  await expect(ta).toBeHidden();
  await page.waitForTimeout(500);
  expect(puts.length).toBe(1);
});
