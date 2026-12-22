// E2E: comments on selected text (#363) against the real server. A selection becomes a link to a
// comment note in `_comments`; the comment shows in a popup on hover, can be edited there, attached to
// another selection, unlinked (it becomes an orphan, listed in the sidebar) and deleted (to the trash).
// Run with: npx playwright test e2e/comments.spec.js (from web/)
// Requires `make build` (app.js is embedded).

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18940;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'cmnb';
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
const commentIds = (text) => [...text.matchAll(/\[\[([0-9A-Z]{28})\|/g)].map((m) => m[1]);

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-cm-'));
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

/** Select `text` inside the block with the given index of the reader. */
async function select(page, blockIndex, text) {
  await expect(page.locator('#note [data-sl]').nth(blockIndex)).toContainText(text.split(' ')[0]);
  await page.evaluate(([i, t]) => {
    const block = document.querySelectorAll('#note [data-sl]')[i];
    const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
    let acc = '';
    const nodes = [];
    for (let n = walker.nextNode(); n; n = walker.nextNode()) { nodes.push([n, acc.length]); acc += n.data; }
    const at = acc.indexOf(t);
    const end = at + t.length;
    const [sn, ss] = nodes.find(([n, st]) => at >= st && at < st + n.data.length);
    const [en, es] = nodes.find(([n, st]) => end > st && end <= st + n.data.length);
    const range = document.createRange();
    range.setStart(sn, at - ss);
    range.setEnd(en, end - es);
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
  }).toPass({ timeout: 15000 });
}

const popup = (page) => page.locator('.cm-pop:not([hidden])');

async function addComment(page, blockIndex, text, body) {
  await selectShown(page, blockIndex, text);
  await page.locator('.hl-pop').getByRole('button', { name: 'Comment', exact: true }).click();
  await page.locator('.dialog textarea[name="body"]').fill(body);
  await page.locator('.dialog').getByRole('button', { name: 'Add comment' }).click();
}

test('a selection becomes a comment: hover shows the body without frontmatter, edit saves, attach adds a second link, unlinking leaves an orphan', async ({ page }) => {
  await put('c1.md', 'alpha beta gamma delta\n\nsecond paragraph here\n');
  await open(page, 'c1.md');
  await expect(page.locator('#note')).toContainText('second paragraph');

  // create
  await addComment(page, 1, 'beta', 'My **bold** remark');
  await expect(page.locator('#note a.comment')).toHaveCount(1);
  await expect(page.locator('#note a.comment')).toHaveText('beta');
  const [id] = commentIds(await source('c1.md'));
  expect(id).toBeTruthy();
  expect(await source('c1.md')).toContain(`alpha [[${id}|beta]] gamma delta`);
  const stored = await source(`_comments/${id}.md`);
  expect(stored).toContain('type: comment');
  expect(stored).toContain('quote: beta');
  expect(stored).toContain('My **bold** remark');
  // the comment note is not in the tree
  await expect(page.locator('#tree [data-path^="_comments"]')).toHaveCount(0);

  // hover: the rendered body, no frontmatter
  await page.locator('#note a.comment').hover();
  await expect(popup(page)).toBeVisible();
  await expect(popup(page).locator('.cm-body strong')).toHaveText('bold');
  await expect(popup(page)).not.toContainText('type: comment');
  await expect(popup(page)).not.toContainText('quote:');

  // edit in the popup
  await popup(page).getByRole('button', { name: 'Edit' }).click();
  await expect(popup(page).locator('textarea')).toHaveValue('My **bold** remark\n');
  await popup(page).locator('textarea').fill('Edited remark');
  await popup(page).getByRole('button', { name: 'Save' }).click();
  await expect(popup(page).locator('.cm-body')).toContainText('Edited remark');
  const edited = await source(`_comments/${id}.md`);
  expect(edited).toContain('type: comment');
  expect(edited).toContain('Edited remark');
  expect(edited).not.toContain('My **bold**');
  await page.keyboard.press('Escape');
  await expect(popup(page)).toHaveCount(0);

  // attach the same comment to another selection
  await selectShown(page, 2, 'second');
  await page.locator('.hl-pop').getByRole('button', { name: 'Attach comment' }).click();
  await page.locator('.dialog select[name="id"]').selectOption(id);
  await page.locator('.dialog').getByRole('button', { name: 'Attach', exact: true }).click();
  await expect(page.locator('#note a.comment')).toHaveCount(2);
  expect(commentIds(await source('c1.md'))).toEqual([id, id]);

  // unlink both: the comment note stays and is listed as not linked
  await page.locator('#note a.comment').nth(1).click();
  await popup(page).getByRole('button', { name: 'Remove link' }).click();
  await expect(page.locator('#note a.comment')).toHaveCount(1);
  expect(await source('c1.md')).toContain('\nsecond paragraph here\n');
  await page.locator('#note a.comment').click();
  await popup(page).getByRole('button', { name: 'Remove link' }).click();
  await expect(page.locator('#note a.comment')).toHaveCount(0);
  expect(await source('c1.md')).toContain('alpha beta gamma delta');
  expect(await source(`_comments/${id}.md`)).toContain('Edited remark'); // kept
  await expect(page.locator('#comments-section')).toBeVisible();
  await expect(page.locator('#comments-list .comment-item .badge-orphan')).toHaveText('not linked');
  await expect(page.locator('#comments-count')).toContainText('1 not linked');
});

test('cancelling the compose dialog creates nothing; a comment can be deleted to the trash and its link keeps its text', async ({ page }) => {
  await put('c2.md', 'one two three four\n');
  await open(page, 'c2.md');
  await expect(page.locator('#note')).toContainText('one two');

  await selectShown(page, 1, 'two');
  await page.locator('.hl-pop').getByRole('button', { name: 'Comment', exact: true }).click();
  await page.locator('.dialog').getByRole('button', { name: 'Cancel' }).click();
  await expect(page.locator('#note a.comment')).toHaveCount(0);
  expect(await source('c2.md')).not.toContain('[[');
  const before = await (await fetch(`${BASE}/n/${SLUG}/comments`)).json();

  await addComment(page, 1, 'three', 'to be deleted');
  await expect(page.locator('#note a.comment')).toHaveCount(1);
  const [id] = commentIds(await source('c2.md'));
  const list = await (await fetch(`${BASE}/n/${SLUG}/comments`)).json();
  expect(list.comments.length).toBe(before.comments.length + 1);

  await page.locator('#note a.comment').click();
  await popup(page).getByRole('button', { name: 'Delete comment' }).click();
  await expect(page.locator('.dialog')).toContainText('1 link');
  await page.locator('.dialog').getByRole('button', { name: 'Delete' }).click();
  await expect(page.locator('#note a.comment')).toHaveCount(0);
  await expect(page.locator('#note .wikilink.dead')).toHaveText('three');
  const trash = await (await fetch(`${BASE}/n/${SLUG}/trash`)).json();
  expect(JSON.stringify(trash.entries)).toContain(id);
  expect((await fetch(`${BASE}/n/${SLUG}/raw?path=${encodeURIComponent(`_comments/${id}.md`)}`)).status).toBe(404);
});

test('the note panel lists the comments of the open note', async ({ page }) => {
  await put('c3.md', 'red green blue\n');
  await open(page, 'c3.md');
  await expect(page.locator('#note')).toContainText('red green');
  await addComment(page, 1, 'green', 'panel remark');
  await expect(page.locator('#note a.comment')).toHaveCount(1);
  await page.locator('#readpanebtn').click();
  const panel = page.locator('#rp-comments');
  if (!(await panel.isVisible())) await page.locator('#readpanebtn').click();
  await expect(panel).toBeVisible();
  await expect(panel.locator('a.comment')).toHaveText('green');
  await expect(page.locator('#rp-out')).toBeHidden();
});

test.describe('on a phone', () => {
  test.use({ viewport: { width: 390, height: 800 }, hasTouch: true });

  test('tapping a comment link opens its popup instead of navigating', async ({ page }) => {
    await put('c4.md', 'north south east west\n');
    await open(page, 'c4.md');
    await expect(page.locator('#note')).toContainText('north south');
    await addComment(page, 1, 'south', 'phone remark');
    await expect(page.locator('#note a.comment')).toHaveCount(1);
    await page.locator('#note a.comment').tap();
    await expect(popup(page)).toBeVisible();
    await expect(popup(page).locator('.cm-body')).toContainText('phone remark');
    await expect(page.locator('#note')).toContainText('north south east west');
    // the popup sits inside the viewport and its buttons can be tapped
    const box = await popup(page).boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(390);
    await popup(page).getByRole('button', { name: 'Edit' }).tap();
    await expect(popup(page).locator('textarea')).toBeVisible();
  });
});
