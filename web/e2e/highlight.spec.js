// E2E: highlights in the reader (#362) against the real server — a selection becomes
// ==text== in the right paragraph (repeated text, bold, links), shows as a highlight,
// and can be removed again; code is never marked.
// Run with: npx playwright test e2e/highlight.spec.js (from web/)
// Requires `make build` (app.js is embedded).

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18880;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'hlnb';
const ROOT = join(import.meta.dirname, '..', '..');
const BIN = join(ROOT, 'bin/noteroot');
let serverProc = null;
let dataDir = null;

const put = async (path, body) => {
  const r = await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
    method: 'PUT', headers: { 'Content-Type': 'text/markdown; charset=utf-8' }, body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
};
const source = async (path) => (await fetch(`${BASE}/n/${SLUG}/raw?path=${encodeURIComponent(path)}`)).text();

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-hl-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  serverProc = spawn(BIN, [], {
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

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem('nr.helpSeen', '1');
  });
});

async function open(page, path) {
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.locator(`#tree [data-path="${path}"]`).click();
}

/** Select `text` (the n-th paragraph-level occurrence in the block with the given index) inside the reader. */
async function select(page, blockIndex, text) {
  await expect(page.locator('#note [data-sl]').nth(blockIndex)).toContainText(text.split(' ')[0]);
  await page.evaluate(([i, t]) => {
    const block = document.querySelectorAll('#note [data-sl]')[i];
    const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
    let acc = '';
    const nodes = [];
    for (let n = walker.nextNode(); n; n = walker.nextNode()) { nodes.push([n, acc.length]); acc += n.data; }
    const at = acc.indexOf(t);
    const at0 = at;
    const at1 = at + t.length;
    const [sn, ss] = nodes.find(([n, st]) => at0 >= st && at0 < st + n.data.length);
    const [en, es] = nodes.find(([n, st]) => at1 > st && at1 <= st + n.data.length);
    const range = document.createRange();
    range.setStart(sn, at0 - ss);
    range.setEnd(en, at1 - es);
    const sel = getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
  }, [blockIndex, text]);
}

/** Select and wait for the popover; the reader may be drawn once more just after a note opens, which drops a selection. */
async function selectShown(page, blockIndex, text) {
  await expect(async () => {
    await select(page, blockIndex, text);
    await expect(page.locator('.hl-pop')).toBeVisible({ timeout: 1500 });
    await expect(page.getByRole('button', { name: 'Highlight', exact: true })).toBeVisible({ timeout: 1500 });
  }).toPass({ timeout: 15000 });
}

// Select and click Highlight together: under load a redraw can drop the selection (and the popover) between the two.
async function highlightSelection(page, pick) {
  await expect(async () => {
    await pick();
    await page.getByRole('button', { name: 'Highlight', exact: true }).click({ timeout: 1500 });
  }).toPass({ timeout: 20000 });
}

test('selecting words highlights the right paragraph and shows them marked; the source gets ==text==', async ({ page }) => {
  await put('hl.md', '# Notes\n\nthe same words here\n\nthe same words there with **bold text** and a [link](http://example.org/x) end\n');
  await open(page, 'hl.md');
  await expect(page.locator('#note')).toContainText('same words there');


  await highlightSelection(page, () => select(page, 2, 'same words'));
  await expect(page.locator('#note mark')).toHaveText('same words');
  expect(await source('hl.md')).toContain('\nthe same words here\n\nthe ==same words== there with **bold text** and a [link](http://example.org/x) end\n');
  // the first paragraph, with the same words, is untouched
  await expect(page.locator('#note [data-sl]').nth(1).locator('mark')).toHaveCount(0);
});

test('a selection across bold text and a link is marked piece by piece, and Remove takes one out', async ({ page }) => {
  await put('hl2.md', 'start **bold text** middle [link text](http://example.org/x) end\n');
  await open(page, 'hl2.md');
  await highlightSelection(page, () => select(page, 1, 'bold text middle link'));
  await expect(page.locator('#note mark').first()).toBeVisible();
  expect(await source('hl2.md')).toContain('\nstart **==bold text==** ==middle== [==link== text](http://example.org/x) end\n');
  await page.locator('#note mark').first().click();
  await page.getByRole('button', { name: 'Remove highlight' }).click();
  await expect(page.locator('#note mark')).toHaveCount(2);
  expect(await source('hl2.md')).toContain('\nstart **bold text** ==middle== [==link== text](http://example.org/x) end\n');
});

test('code is never marked, and a note that changed since it was drawn is not marked wrongly', async ({ page }) => {
  await put('hl3.md', 'plain `code span` plain\n');
  await open(page, 'hl3.md');
  await select(page, 1, 'code span');
  await page.waitForTimeout(400);
  await expect(page.locator('.hl-pop')).toBeHidden();

  await put('hl4.md', 'alpha beta gamma\n');
  await open(page, 'hl4.md');
  await selectShown(page, 1, 'beta');
  await put('hl4.md', 'completely different text now\n'); // changed elsewhere
  await page.getByRole('button', { name: 'Highlight', exact: true }).click();
  await expect(page.locator('.toast, #toast').first()).toContainText('changed since this page was drawn');
  expect(await source('hl4.md')).toContain('\ncompletely different text now\n');
  expect(await source('hl4.md')).not.toContain('==');
});

test('a triple click on a paragraph offers Highlight and marks all of it', async ({ page }) => {
  await put('hl5.md', 'first paragraph here\n\nsecond paragraph there\n');
  await open(page, 'hl5.md');
  const para = page.locator('#note p', { hasText: 'second paragraph' });
  await expect(para).toBeVisible();
  // A redraw of the reader just after the note opens drops the selection, so the triple
  // click is repeated until the popover is up.
  await highlightSelection(page, () => para.click({ clickCount: 3 }));
  await expect(page.locator('#note mark')).toHaveText('second paragraph there');
  expect(await source('hl5.md')).toContain('\n==second paragraph there==\n');
});
