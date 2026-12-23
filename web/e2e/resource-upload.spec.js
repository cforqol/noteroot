// E2E tests for stage 7 resource upload (local storage mode).
// Run with: npx playwright test --config web/playwright.config.js
//
// Covers: drag-and-drop upload → markdown insertion → autosave →
// rendered note, image thumbnail rewriting, and the presign API's
// {direct:true} response when object storage is not configured.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18200;
const BASE = `http://127.0.0.1:${PORT}`;
let serverProc = null;
let dataDir = null;

// 1x1 red PNG.
const PNG_1X1 = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
);

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-up-'));
  const root = join(import.meta.dirname, '..', '..');
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(root, 'scripts/new-notebook.sh')} upnote`, { cwd: root });

  serverProc = spawn(join(root, 'bin/noteroot'), [], {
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
        const res = await fetch(`${BASE}/`);
        if (res.ok) {
          clearInterval(poll);
          clearTimeout(timeout);
          resolve();
        }
      } catch {
        /* not ready */
      }
    }, 200);
  });

  await fetch(`${BASE}/n/upnote/note?path=test.md`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
    body: '---\ntitle: Upload Note\n---\n\nDrop files here.\n',
  });
});

test.afterAll(() => {
  if (serverProc) {
    serverProc.kill();
    serverProc = null;
  }
  if (dataDir) {
    rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
    dataDir = null;
  }
});

// openEditor navigates to the note and opens the plain-text editor
// (mobile viewport forces textarea mode, avoiding the vim iframe).
async function openEditor(page) {
  await page.setViewportSize({ width: 375, height: 812 });
  await page.goto(BASE);
  await page.waitForFunction(() => {
    const sel = document.getElementById('notebooks');
    return sel && sel.options.length > 0;
  }, { timeout: 10000 });
  await page.selectOption('#notebooks', 'upnote');
  await page.waitForSelector('.node', { timeout: 10000 });
  await page.click('.node');
  await expect(page.locator('#note')).toContainText('Drop files here', { timeout: 10000 });
  await page.click('#noteactionsbtn'); await page.click('.ctx-item:has-text("Edit")'); // phone view: Edit is in the dropdown (#83)
  await expect(page.locator('#editbody')).toBeVisible({ timeout: 10000 });
  await expect(page.locator('#editormode')).toHaveText('plain text');
}

// dropFile dispatches a synthetic drop with a File on the editor.
async function dropFile(page, name, content, mimeType) {
  await page.evaluate(({ name, content, mimeType, isBinary }) => {
    let file;
    if (isBinary) {
      const bytes = Uint8Array.from(atob(content), (c) => c.charCodeAt(0));
      file = new File([bytes], name, { type: mimeType });
    } else {
      file = new File([content], name, { type: mimeType });
    }
    const dt = new DataTransfer();
    dt.items.add(file);
    const editor = document.getElementById('editor');
    const ev = new Event('drop', { bubbles: true, cancelable: true });
    ev.dataTransfer = dt;
    editor.dispatchEvent(ev);
  }, {
    name,
    content: mimeType.startsWith('image/') ? PNG_1X1.toString('base64') : content,
    mimeType,
    isBinary: mimeType.startsWith('image/'),
  });
}

// Skip the first-run welcome modal so it never covers the page under test.
test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem('nr.helpSeen', '1'));
});

test.describe('drag-and-drop upload (local mode)', () => {
  test('text upload inserts markdown, autosaves, and renders on reload', async ({ page }) => {
    await openEditor(page);

    await dropFile(page, 'e2e.txt', 'hello from e2e', 'text/plain');

    // Markdown link inserted at the cursor.
    await expect(page.locator('#editbody')).toHaveValue(
      /\[e2e\.txt\]\(\/n\/upnote\/resources\/[a-f0-9]{64}\)/,
      { timeout: 15000 },
    );
    await expect(page.locator('#savestate')).toContainText('Uploaded e2e.txt', { timeout: 15000 });

    // Autosave (2s debounce) persists the note.
    await expect(page.locator('#savestate')).toHaveText('Saved.', { timeout: 15000 });

    // Reload in read mode: link renders with the resource href.
    await page.reload();
    await page.waitForFunction(() => {
      const sel = document.getElementById('notebooks');
      return sel && sel.options.length > 0;
    }, { timeout: 10000 });
    await page.selectOption('#notebooks', 'upnote');
    await page.waitForSelector('.node', { timeout: 10000 });
    await page.click('.node');
    const link = page.locator('#note a', { hasText: 'e2e.txt' });
    await expect(link).toBeVisible({ timeout: 10000 });
    await expect(link).toHaveAttribute('href', /\/n\/upnote\/resources\/[a-f0-9]{64}/);

    // The blob itself is servable.
    const href = await link.getAttribute('href');
    const res = await page.request.get(`${BASE}${href}`);
    expect(res.status()).toBe(200);
    expect(await res.text()).toBe('hello from e2e');
  });

  test('a page hide after a save leaves no crash pad, and one with unsaved text keeps it (#342)', async ({ page }) => {
    await openEditor(page);
    const pads = () => page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith('nr.pad.')));

    await dropFile(page, 'pad.txt', 'pad payload', 'text/plain');
    await expect(page.locator('#savestate')).toHaveText('Saved.', { timeout: 15000 });
    await page.evaluate(() => window.dispatchEvent(new Event('pagehide')));
    expect(await pads()).toEqual([]);

    await page.fill('#editbody', `${await page.inputValue('#editbody')}\nunsaved tail`);
    await page.evaluate(() => window.dispatchEvent(new Event('pagehide')));
    await expect.poll(async () => (await pads()).length).toBe(1); // sealed first (#357)
  });

  test('duplicate upload reports dedup, store unchanged', async ({ page }) => {
    await openEditor(page);

    await dropFile(page, 'dup.txt', 'duplicate payload', 'text/plain');
    await expect(page.locator('#savestate')).toContainText('Uploaded dup.txt', { timeout: 15000 });

    // Same content again → presign exists short-circuit.
    await dropFile(page, 'dup.txt', 'duplicate payload', 'text/plain');
    await expect(page.locator('#savestate')).toContainText('already uploaded (dedup)', { timeout: 15000 });

    // Only one resource entry for that sha in the list. (Journal entries
    // serialize with capitalised field names: SHA, Filename, State, …)
    const list = await page.request.get(`${BASE}/n/upnote/resources`);
    const body = await list.json();
    const entries = body.resources || [];
    const shas = entries.map((r) => r.SHA);
    expect(shas.length).toBeGreaterThan(0);
    expect(new Set(shas).size).toBe(shas.length);
    // Both uploads committed exactly once each.
    const committed = entries.filter((r) => r.State === 'committed');
    expect(committed.length).toBe(shas.length);
  });

  test('image upload renders as a rewritten thumbnail after reload', async ({ page }) => {
    await openEditor(page);

    await dropFile(page, 'pic.png', '', 'image/png');
    await expect(page.locator('#editbody')).toHaveValue(
      /\[pic\.png\]\(\/n\/upnote\/resources\/[a-f0-9]{64}\)|!\[pic\.png\]\(\/n\/upnote\/resources\/[a-f0-9]{64}\)/,
      { timeout: 15000 },
    );
    await expect(page.locator('#savestate')).toContainText('Uploaded pic.png', { timeout: 15000 });
    await expect(page.locator('#savestate')).toHaveText('Saved.', { timeout: 15000 });

    await page.reload();
    await page.waitForFunction(() => {
      const sel = document.getElementById('notebooks');
      return sel && sel.options.length > 0;
    }, { timeout: 10000 });
    await page.selectOption('#notebooks', 'upnote');
    await page.waitForSelector('.node', { timeout: 10000 });
    await page.click('.node');

    // Rendered note uses the thumb URL (stage 6 rewrite) and loads.
    const img = page.locator('#note img[src*="/thumb"]');
    await expect(img).toBeVisible({ timeout: 10000 });
    const loaded = await img.evaluate((el) => el.complete && el.naturalWidth > 0);
    expect(loaded).toBe(true);
  });

  test('clicking the rendered image opens a lightbox with the full-resolution image', async ({ page }) => {
    await openEditor(page);
    await dropFile(page, 'pic2.png', '', 'image/png');
    await expect(page.locator('#editbody')).toHaveValue(
      /\[pic2\.png\]\(\/n\/upnote\/resources\/[a-f0-9]{64}\)|!\[pic2\.png\]\(\/n\/upnote\/resources\/[a-f0-9]{64}\)/,
      { timeout: 15000 },
    );
    await expect(page.locator('#savestate')).toHaveText('Saved.', { timeout: 15000 });

    await page.reload();
    await page.waitForFunction(() => {
      const sel = document.getElementById('notebooks');
      return sel && sel.options.length > 0;
    }, { timeout: 10000 });
    await page.selectOption('#notebooks', 'upnote');
    await page.waitForSelector('.node', { timeout: 10000 });
    await page.click('.node');

    const img = page.locator('#note img[alt="pic2.png"]');
    await expect(img).toBeVisible({ timeout: 10000 });
    await img.click();

    const lbImg = page.locator('#img-lightbox-img');
    await expect(page.locator('#img-lightbox')).toBeVisible();
    await expect(lbImg).toHaveAttribute('src', /\/n\/upnote\/resources\/[a-f0-9]{64}$/, { timeout: 10000 });
    const loaded = await lbImg.evaluate((el) => el.complete && el.naturalWidth > 0);
    expect(loaded).toBe(true);
  });
});

test.describe('presign API (local mode)', () => {
  test('reports direct:true when object storage is not configured', async ({ page }) => {
    await page.goto(BASE);
    const result = await page.evaluate(async () => {
      const sha = 'a'.repeat(64);
      const r = await fetch('/n/upnote/resources/presign', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ sha, size: 10, filename: 'x.txt', mime: 'text/plain' }),
      });
      return { status: r.status, body: await r.json() };
    });
    expect(result.status).toBe(200);
    expect(result.body.direct).toBe(true);
    expect(result.body.uploadURL).toBeUndefined();
  });

  test('stats report the local backend', async ({ page }) => {
    await page.goto(BASE);
    const stats = await page.evaluate(async () => {
      const r = await fetch('/n/upnote/resources/stats');
      return r.json();
    });
    expect(stats.backend).toBe('local');
    expect(stats.journal).toBeDefined();
  });

  test('presign-read falls back to the server URL in local mode', async ({ page }) => {
    await page.goto(BASE);
    const read = await page.evaluate(async () => {
      // Seed our own blob so the test is order-independent.
      const up = await fetch('/n/upnote/resources?filename=readseed.txt', {
        method: 'POST',
        headers: { 'Content-Type': 'text/plain' },
        body: 'read seed',
      });
      const created = await up.json();
      if (!created.sha) return { error: 'upload failed' };
      const r = await fetch(`/n/upnote/resources/${created.sha}/presign-read`);
      return { status: r.status, body: await r.json(), sha: created.sha };
    });
    expect(read.status).toBe(200);
    expect(read.body.direct).toBe(true);
    expect(read.body.url).toBe(`/n/upnote/resources/${read.sha}`);
  });

  test('policy rejection surfaces on presign from the browser', async ({ page }) => {
    await page.goto(BASE);
    const result = await page.evaluate(async () => {
      const r = await fetch('/n/upnote/resources/presign', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          sha: 'b'.repeat(64),
          size: 60 * 1024 * 1024, // > 50 MiB
          filename: 'huge.bin',
          mime: 'application/octet-stream',
        }),
      });
      return { status: r.status, body: await r.json() };
    });
    expect(result.status).toBe(413);
    expect(result.body.error).toBeTruthy();
  });
});

// Resumable chunked upload (#117): anything larger than one 4 MiB chunk
// goes up through /n/{slug}/uploads in offset-fenced pieces, so a
// dropped connection costs one chunk, not the whole transfer.
test.describe('chunked upload of a large file (#117)', () => {
  const MIB = 1024 * 1024;

  // dropLargeFile builds a file of `size` bytes in the page and drops
  // it on the editor. The bytes follow from size + salt alone, so the
  // same salt is "the same file picked again", while the default gives
  // every drop content the store has never seen (no dedup shortcut).
  // Resolves to the file's sha256.
  async function dropLargeFile(page, name, size, salt = Date.now()) {
    return page.evaluate(async ({ name, size, salt }) => {
      const bytes = new Uint8Array(size);
      let x = (size ^ salt) >>> 0;
      for (let i = 0; i < size; i++) {
        x = (Math.imul(x, 1664525) + 1013904223) >>> 0;
        bytes[i] = 32 + ((x >>> 16) % 95); // printable ASCII
      }
      const digest = await crypto.subtle.digest('SHA-256', bytes);
      const sha = [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, '0')).join('');
      const dt = new DataTransfer();
      dt.items.add(new File([bytes], name, { type: 'text/plain' }));
      const ev = new Event('drop', { bubbles: true, cancelable: true });
      ev.dataTransfer = dt;
      document.getElementById('editor').dispatchEvent(ev);
      return sha;
    }, { name, size, salt });
  }

  // watchUploads records every request to the chunked-upload routes as
  // "METHOD path[@offset]" and lets a test decide the fate of each one
  // that changes something. Recording listens to the page rather than
  // the route: the status GET is answered through the service worker,
  // which page.route() does not see.
  async function watchUploads(page, decide = () => 'pass') {
    const describe = (req) => {
      const offset = req.headers()['x-noteroot-offset'];
      const path = new URL(req.url()).pathname.replace(/\/uploads\/[A-Za-z0-9_-]+/, '/uploads/ID');
      return `${req.method()} ${path}${offset === undefined ? '' : `@${Number(offset) / MIB}M`}`;
    };
    const seen = [];
    const record = (req) => {
      if (/\/n\/upnote\/uploads(\/|$)/.test(new URL(req.url()).pathname)) seen.push(describe(req));
    };
    page.on('request', record);
    const counts = new Map();
    await page.route('**/n/upnote/uploads**', async (route) => {
      const entry = describe(route.request());
      counts.set(entry, (counts.get(entry) || 0) + 1);
      const verdict = decide(entry, counts.get(entry));
      if (verdict === 'drop') {
        // The connection dies before the request reaches the server.
        await route.abort('connectionreset');
      } else if (verdict === 'lose-answer') {
        // The server gets and stores the chunk; the answer never arrives.
        await route.fetch();
        await route.abort('connectionreset');
      } else if (verdict !== 'hang') {
        // ('hang' is never answered: the page goes away mid-request.)
        await route.continue();
      }
    });
    return seen;
  }

  async function storedSha(page, sha) {
    const res = await page.request.get(`${BASE}/n/upnote/resources/${sha}`);
    expect(res.status()).toBe(200);
    const { createHash } = await import('node:crypto');
    return createHash('sha256').update(await res.body()).digest('hex');
  }

  test('survives dropped connections without resending what already arrived', async ({ page }) => {
    await openEditor(page);
    const seen = await watchUploads(page, (entry, nth) => {
      if (entry === 'PATCH /n/upnote/uploads/ID@4M' && nth === 1) return 'drop';
      if (entry === 'PATCH /n/upnote/uploads/ID@8M' && nth === 1) return 'lose-answer';
      return 'pass';
    });

    // Every text the save-state line goes through.
    await page.evaluate(() => {
      window.__states = [];
      const el = document.getElementById('savestate');
      new MutationObserver(() => window.__states.push(el.textContent))
        .observe(el, { childList: true, characterData: true, subtree: true });
    });

    const sha = await dropLargeFile(page, 'big.txt', 13 * MIB);

    await expect(page.locator('#savestate')).toContainText('Uploaded big.txt', { timeout: 60000 });
    // Progress was shown as the chunks went up: 4, 8, 12 and 13 of 13 MiB.
    const states = await page.evaluate(() => window.__states);
    for (const pct of [0, 30, 61, 92, 100]) expect(states).toContain(`Uploading big.txt… ${pct}%`);
    await expect(page.locator('#editbody')).toHaveValue(new RegExp(`\\[big\\.txt\\]\\(/n/upnote/resources/${sha}\\)`));

    expect(seen).toEqual([
      'POST /n/upnote/uploads',
      'PATCH /n/upnote/uploads/ID@0M',
      'PATCH /n/upnote/uploads/ID@4M', // dropped before it was sent
      'GET /n/upnote/uploads/ID', // "how much do you have?" -> 4M
      'PATCH /n/upnote/uploads/ID@4M',
      'PATCH /n/upnote/uploads/ID@8M', // stored, answer lost
      'GET /n/upnote/uploads/ID', // -> 12M: the chunk is not sent again
      'PATCH /n/upnote/uploads/ID@12M',
      'POST /n/upnote/uploads/ID/complete',
    ]);
    // What landed in the store is byte-for-byte the file that was dropped.
    expect(await storedSha(page, sha)).toBe(sha);
  });

  test('picking the same file after a reload continues where the upload stopped', async ({ page }) => {
    await openEditor(page);
    const salt = Date.now();
    let firstVisit = true;
    let reached;
    const stuck = new Promise((resolve) => { reached = resolve; });
    const seen = await watchUploads(page, (entry) => {
      if (!firstVisit || entry !== 'PATCH /n/upnote/uploads/ID@4M') return 'pass';
      reached();
      return 'hang';
    });
    await dropLargeFile(page, 'resume.txt', 9 * MIB, salt);
    await stuck;
    expect(seen).toEqual([
      'POST /n/upnote/uploads',
      'PATCH /n/upnote/uploads/ID@0M',
      'PATCH /n/upnote/uploads/ID@4M',
    ]);

    // The tab is reloaded with the second chunk still in flight: that
    // request dies with the page and never reaches the server.
    firstVisit = false;
    await openEditor(page);
    seen.length = 0;
    const sha = await dropLargeFile(page, 'resume.txt', 9 * MIB, salt);

    await expect(page.locator('#savestate')).toContainText('Uploaded resume.txt', { timeout: 60000 });
    // No new upload was begun and the first 4 MiB were not sent again.
    expect(seen).toEqual([
      'GET /n/upnote/uploads/ID',
      'PATCH /n/upnote/uploads/ID@4M',
      'PATCH /n/upnote/uploads/ID@8M',
      'POST /n/upnote/uploads/ID/complete',
    ]);
    expect(await storedSha(page, sha)).toBe(sha);
  });

  test('a file that fits in one chunk still goes up in a single request', async ({ page }) => {
    await openEditor(page);
    const seen = await watchUploads(page);
    const single = page.waitForRequest((req) => req.method() === 'POST' && req.url().includes('/n/upnote/resources?filename=small.txt'));

    await dropLargeFile(page, 'small.txt', 1 * MIB);

    await single;
    await expect(page.locator('#savestate')).toContainText('Uploaded small.txt', { timeout: 30000 });
    expect(seen).toEqual([]);
  });
});
