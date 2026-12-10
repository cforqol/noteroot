// E2E for the read-only note storage banner (#282, delivered by #231).
// Run with: npx playwright test e2e/storage-readonly-banner.spec.js
//
// Starts the real server with the S3 notes opt-in (NOTEROOT_S3_NOTES) against
// a minimal in-process fake S3 that can be taken down and brought back on the
// same port. Edits a note, takes the store down, saves until the banner shows
// (the editor keeps the text), brings the store back and sees the banner clear
// and the text saved. Dummy keys only; the server output is discarded.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { createServer } from 'node:http';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const APP_PORT = 18900;
const S3_PORT = 18910;
const BASE = `http://127.0.0.1:${APP_PORT}`;
const BUCKET = 'robucket';
const NB = 'robook';
const NOTE = 'ro.md';

let serverProc = null;
let dataDir = null;
let s3 = null;

const esc = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;');

// Fake S3: PUT/GET/HEAD/DELETE and ListObjectsV2, objects kept across
// down/up so the notebook survives an outage. Honors If-None-Match: *.
function startFakeS3() {
  const objects = new Map(); // key -> { data, mod }
  let server = null;
  const sockets = new Set();

  const handler = (req, res) => {
    const u = new URL(req.url, `http://127.0.0.1:${S3_PORT}`);
    const rest = u.pathname.replace(/^\/+/, '');
    if (!rest.startsWith(`${BUCKET}`)) {
      res.writeHead(404).end();
      return;
    }
    const key = rest.slice(BUCKET.length + 1).split('/').map(decodeURIComponent).join('/');
    if (!key) {
      const prefix = u.searchParams.get('prefix') || '';
      const after = u.searchParams.get('continuation-token') || '';
      const max = Number(u.searchParams.get('max-keys')) || 1000;
      let keys = [...objects.keys()].filter((k) => k.startsWith(prefix) && k > after).sort();
      const truncated = keys.length > max;
      if (truncated) keys = keys.slice(0, max);
      const items = keys.map((k) => {
        const o = objects.get(k);
        return `<Contents><Key>${esc(k)}</Key><Size>${o.data.length}</Size><LastModified>${o.mod.toISOString()}</LastModified></Contents>`;
      }).join('');
      const next = truncated ? `<NextContinuationToken>${esc(keys[keys.length - 1])}</NextContinuationToken>` : '';
      res.writeHead(200, { 'Content-Type': 'application/xml' });
      res.end(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><IsTruncated>${truncated}</IsTruncated>${next}${items}</ListBucketResult>`);
      return;
    }
    if (req.method === 'PUT') {
      const chunks = [];
      req.on('data', (c) => chunks.push(c));
      req.on('end', () => {
        if (req.headers['if-none-match'] === '*' && objects.has(key)) {
          res.writeHead(412).end('<Error><Code>PreconditionFailed</Code></Error>');
          return;
        }
        objects.set(key, { data: Buffer.concat(chunks), mod: new Date() });
        res.writeHead(200).end();
      });
      return;
    }
    const obj = objects.get(key);
    if (req.method === 'GET' || req.method === 'HEAD') {
      if (!obj) {
        res.writeHead(404).end('<Error><Code>NoSuchKey</Code></Error>');
        return;
      }
      res.writeHead(200, { 'Content-Length': obj.data.length, 'Last-Modified': obj.mod.toUTCString() });
      res.end(req.method === 'GET' ? obj.data : undefined);
      return;
    }
    if (req.method === 'DELETE') {
      objects.delete(key);
      res.writeHead(204).end();
      return;
    }
    res.writeHead(405).end();
  };

  const state = {
    objects,
    async up() {
      server = createServer(handler);
      server.on('connection', (s) => {
        sockets.add(s);
        s.on('close', () => sockets.delete(s));
      });
      await new Promise((resolve, reject) => {
        server.once('error', reject);
        server.listen(S3_PORT, '127.0.0.1', resolve);
      });
    },
    async down() {
      if (!server) return;
      const s = server;
      server = null;
      for (const sock of sockets) sock.destroy();
      await new Promise((resolve) => s.close(resolve));
    },
  };
  return state;
}

async function waitForServer() {
  const deadline = Date.now() + 15000;
  for (;;) {
    try {
      const res = await fetch(`${BASE}/`);
      if (res.ok) return;
    } catch {
      /* not ready */
    }
    if (Date.now() > deadline) throw new Error('server start timeout');
    await new Promise((r) => setTimeout(r, 100));
  }
}

test.beforeAll(async () => {
  s3 = startFakeS3();
  await s3.up();
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-ro-'));
  const root = join(import.meta.dirname, '..', '..');
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(root, 'scripts/new-notebook.sh')} ${NB}`, { cwd: root });

  serverProc = spawn(join(root, 'bin/noteroot'), [], {
    env: {
      ...process.env,
      NOTEROOT_DATA_DIR: dataDir,
      NOTEROOT_LISTEN: `127.0.0.1:${APP_PORT}`,
      NOTEROOT_AUTH_MODE: 'none',
      NOTEROOT_S3_ENDPOINT: `http://127.0.0.1:${S3_PORT}`,
      NOTEROOT_S3_BUCKET: BUCKET,
      NOTEROOT_S3_REGION: 'us-east-1',
      NOTEROOT_S3_ACCESS_KEY: 'AKIDUMMYDUMMY',
      NOTEROOT_S3_SECRET_KEY: 'dummysecretdummysecret',
      NOTEROOT_S3_PATH_STYLE: 'true',
      NOTEROOT_S3_NOTES: 'true',
      NOTEROOT_S3_PROBE_SECONDS: '1', // fast re-probe while read-only
    },
    stdio: 'ignore',
  });
  await waitForServer();

  const put = await fetch(`${BASE}/n/${NB}/note?path=${NOTE}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
    body: '---\ntitle: RO\n---\n\nbase text\n',
  });
  if (!put.ok) throw new Error(`seed note failed: ${put.status}`);
});

test.afterAll(async () => {
  if (serverProc) {
    serverProc.kill();
    serverProc = null;
  }
  if (s3) {
    await s3.down();
    s3 = null;
  }
  if (dataDir) {
    rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
    dataDir = null;
  }
});

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem('nr.helpSeen', '1');
    localStorage.setItem('nr.editorPref', 'textarea'); // plain textarea: the default editor is Vim
  });
});

async function openEditor(page) {
  await page.goto(BASE);
  await page.waitForFunction(() => {
    const sel = document.getElementById('notebooks');
    return sel && sel.options.length > 0;
  }, { timeout: 10000 });
  await page.selectOption('#notebooks', NB);
  await page.waitForSelector('.node', { timeout: 10000 });
  await page.click('.node');
  await expect(page.locator('#note')).toContainText('base text', { timeout: 10000 });
  await page.locator('#editbtn').click();
  await expect(page.locator('#editbody')).toBeVisible({ timeout: 10000 });
}

const readNote = async () => {
  const res = await fetch(`${BASE}/n/${NB}/raw?path=${NOTE}`);
  return { status: res.status, text: await res.text() };
};

test.setTimeout(120000); // the banner clears on a 10 s poll once the store is back

test('banner appears when the store is down, clears when it is back, text is saved', async ({ page }) => {
  await openEditor(page);
  const banner = page.locator('#storage-banner');
  const editor = page.locator('#editbody');

  // Announced as a polite status region; hidden while the store is healthy.
  await expect(banner).toHaveAttribute('role', 'status');
  await expect(banner).toHaveAttribute('aria-live', 'polite');
  await expect(banner).toBeHidden();

  await editor.focus();
  await page.keyboard.press('Control+End');
  await page.keyboard.type('first edit ');
  await expect(page.locator('#savestate')).toHaveText('Saved.', { timeout: 10000 });
  expect((await readNote()).text).toContain('first edit');

  // Store down: keep typing and saving until the server goes read-only.
  await s3.down();
  let n = 0;
  await expect(async () => {
    await editor.focus();
    await page.keyboard.type(`x${n++} `);
    // Save at once (no autosave debounce) and let the attempt fail first.
    await page.keyboard.press('Control+s');
    await expect(page.locator('#savestate')).toContainText('Save failed', { timeout: 5000 });
    await expect(banner).toBeVisible({ timeout: 1500 });
  }).toPass({ timeout: 25000, intervals: [300] });

  // Announced text, mentions read-only, and the editor still holds the text.
  await expect(banner).toContainText('read-only');
  await expect(banner).toContainText('still read');
  await expect(editor).toHaveValue(/first edit x0/);

  // Keyboard flow is unaffected: focus stays in the editor and the banner
  // does not take focus.
  await editor.focus();
  expect(await page.evaluate(() => document.activeElement && document.activeElement.id)).toBe('editbody');

  // Done and Esc save and close, but a save that fails keeps the editor and
  // what was typed (the banner promises it).
  await page.click('#closebtn');
  await expect(page.locator('#savestate')).toContainText('Save failed', { timeout: 5000 });
  await expect(editor).toBeVisible();
  await expect(editor).toHaveValue(new RegExp('first edit x0'));
  await editor.focus();
  await page.keyboard.press('Escape');
  await expect(page.locator('#savestate')).toContainText('Save failed', { timeout: 5000 });
  await expect(editor).toBeVisible();
  await expect(editor).toHaveValue(new RegExp('first edit x0'));

  // Store back: banner clears by itself and the text reaches the store.
  await s3.up();
  await expect(banner).toBeHidden({ timeout: 25000 });
  // Saving resumes by itself: everything typed reaches the store, and the
  // editor keeps it (the save may refresh the `updated` header line).
  const lastTyped = `x${n - 1} `;
  await expect.poll(async () => (await readNote()).text, { timeout: 20000 }).toContain(lastTyped);
  expect((await readNote()).text).toContain('first edit x0');
  await expect(editor).toHaveValue(new RegExp(`first edit x0 .*${lastTyped.trim()}`));

  // Tab moves focus on and the editor still takes keys afterwards.
  await page.keyboard.press('Tab');
  expect(await page.evaluate(() => document.activeElement && document.activeElement.id)).not.toBe('storage-banner');
});
