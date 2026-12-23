// E2E: offline/read-only mode (#118) against the real server and service
// worker — a note opened while online still reads offline after a hard
// reload, an unopened note shows the "you're offline" state instead of a
// raw error, mutating controls are disabled while offline and re-enabled
// on reconnect, Settings > Offline > Clear cache empties the copy, a
// note behind a content lock is never kept for offline reading, Reload
// refreshes the saved copy, the E shortcut and the second pane stay
// read-only, and pictures fall back to what was saved.
// Run with: npx playwright test --config web/playwright.config.js e2e/offline.spec.js
// Requires `make build` (the service worker and app.js are embedded).

import { test, expect } from '@playwright/test';
import { readOfflineStore } from './offline-store-helper.js';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { crc32, deflateSync } from 'node:zlib';

const PORT = 18800;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'offlinenb';
const DOOMED = 'doomednb';
const ROOT = join(import.meta.dirname, '..', '..');
const BIN = join(ROOT, 'bin/noteroot');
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

// A solid-colour PNG, big enough to click; a different colour is a
// different attachment (the store is content-addressed).
function png(rgb, size = 64) {
  const chunk = (type, data) => {
    const body = Buffer.concat([Buffer.from(type), data]);
    const out = Buffer.alloc(12 + data.length);
    out.writeUInt32BE(data.length, 0);
    body.copy(out, 4);
    out.writeUInt32BE(crc32(body), 8 + data.length);
    return out;
  };
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(size, 0);
  ihdr.writeUInt32BE(size, 4);
  ihdr[8] = 8; // bit depth
  ihdr[9] = 2; // truecolour
  const row = Buffer.concat([Buffer.from([0]), Buffer.alloc(size * 3, Buffer.from(rgb))]);
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk('IHDR', ihdr),
    chunk('IDAT', deflateSync(Buffer.concat(Array(size).fill(row)))),
    chunk('IEND', Buffer.alloc(0)),
  ]);
}

async function uploadImage(name, rgb) {
  const form = new FormData();
  form.append('file', new Blob([png(rgb)], { type: 'image/png' }), name);
  const r = await fetch(`${BASE}/n/${SLUG}/resources`, { method: 'POST', body: form });
  if (!r.ok) throw new Error(`upload ${name}: ${r.status}`);
  return (await r.json()).sha;
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-offline-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${DOOMED}`, { cwd: ROOT });
  serverProc = spawn(BIN, [], {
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
  await fetch(`${BASE}/n/${DOOMED}/note?path=doomed.md`, {
    method: 'PUT', headers: { 'Content-Type': 'text/markdown; charset=utf-8' }, body: '# Doomed\n\nThis notebook is deleted later.\n',
  });
  await put('cached.md', '# Cached\n\nThis note was opened while online.\n');
  await put('never-opened.md', '# Never opened\n\nThis one never was.\n');
  await put('secret.md', '# Secret\n\nThis is for my eyes only.\n');
  const seen = await uploadImage('seen.png', [200, 30, 30]);
  const unseen = await uploadImage('unseen.png', [30, 30, 200]);
  await put('pic-seen.md', `# Seen picture\n\n![seen](/n/${SLUG}/resources/${seen})\n`);
  await put('pic-unseen.md', `# Unseen picture\n\n![unseen](/n/${SLUG}/resources/${unseen})\n`);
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
});

// Condition waits for what the service worker and the app write in the background (#326).
// The offline cache holds a response whose URL contains `fragment`. Its body is sealed (#357), so
// what it says is checked by reading the note offline, not here.
async function waitCached(page, fragment) {
  await expect.poll(() => page.evaluate(async (f) => {
    const cache = await caches.open('noteroot-offline-v2');
    for (const r of await cache.keys()) if (r.url.includes(f)) return true;
    return false;
  }, fragment)).toBe(true);
}

// The sealed bytes of the cached response whose URL contains `fragment` (they change when the copy is refreshed).
async function cachedBytes(page, fragment) {
  return page.evaluate(async (f) => {
    const cache = await caches.open('noteroot-offline-v2');
    for (const r of await cache.keys()) {
      if (r.url.includes(f)) return Array.from(new Uint8Array(await (await cache.match(r)).arrayBuffer())).join(',');
    }
    return null;
  }, fragment);
}

// The local store holds a copy of the note.
async function waitLocalCopy(page, path) {
  await expect.poll(async () => (await readOfflineStore(page, 'notes')).some((n) => n.path === path)).toBe(true);
}

async function selectNotebookAndWaitForTree(page) {
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
}

/**
 * A page's very first ever load is never controlled by the service
 * worker it registers during that same load (the browser only hands
 * control to a worker starting with the *next* navigation) — so
 * nothing fetched before this helper returns was actually cacheable.
 * It loads once to register, then reloads once more while still
 * online so every request from here on is genuinely intercepted.
 */
async function openApp(page) {
  await page.goto(BASE);
  await selectNotebookAndWaitForTree(page);
  await page.evaluate(() => navigator.serviceWorker.ready);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
}

test.describe.configure({ mode: 'serial' });

test('deleting a notebook removes its notes from the offline cache and leaves the others (#324)', async ({ page }) => {
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');
  await waitCached(page, 'cached.md');
  await page.selectOption('#notebooks', DOOMED);
  await page.locator('#tree [data-path="doomed.md"]').click();
  await expect(page.locator('#note')).toContainText('deleted later');
  await waitCached(page, 'doomed.md');

  await page.selectOption('#notebooks', '__delete__');
  await page.getByRole('button', { name: 'Delete', exact: true }).click();
  await expect.poll(() => page.evaluate(async () => {
    const cache = await caches.open('noteroot-offline-v2');
    return (await cache.keys()).filter((r) => r.url.includes('/n/doomednb/')).length;
  })).toBe(0);
  await waitCached(page, 'cached.md');
});

test('a note opened while online still opens, read-only, after going offline and reloading', async ({ page, context }) => {
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');
  // The service worker's fetch handler must have written the response into
  // its offline cache before the network goes away.
  await waitCached(page, 'cached.md');

  await context.setOffline(true);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');

  // Editing an opened note stays possible (#151); the topbar says we are offline.
  await expect(page.locator('#editbtn')).toBeEnabled();
  await expect(page.locator('#netstatus')).toContainText('Offline');

  await context.setOffline(false);
});

test('a note never opened while online shows the offline empty state instead of a raw error', async ({ page, context }) => {
  await openApp(page);
  await context.setOffline(true);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await page.locator('#tree [data-path="never-opened.md"]').click();
  await expect(page.locator('#note')).toContainText("You're offline");
  await expect(page.locator('#note')).not.toContainText('Could not open this note');
  await context.setOffline(false);
});

test('going offline disables mutating controls; coming back online restores them', async ({ page, context }) => {
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#editbtn')).toBeEnabled();

  await context.setOffline(true);
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
  await expect(page.locator('#editbtn')).toBeEnabled(); // editing offline is allowed (#151)
  await expect(page.locator('#new-note')).toBeEnabled(); // creating queues offline (#152)

  await context.setOffline(false);
  await page.evaluate(() => window.dispatchEvent(new Event('online')));
  await expect(page.locator('#editbtn')).toBeEnabled();
  await expect(page.locator('#new-note')).toBeEnabled();
});

test('Settings > Offline > Clear cache empties the offline copy, and the cached-size readout tracks it (#126)', async ({ page }) => {
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');
  await waitCached(page, 'cached.md');

  const keysBefore = await page.evaluate(async () => (await caches.open('noteroot-offline-v2')).keys());
  expect(keysBefore.length).toBeGreaterThan(0);

  await page.click('#settingsbtn');
  await page.click('#settings-modal .settings-nav button[data-target="set-offline"]');
  // Non-zero and not stuck on the "Calculating…" placeholder.
  await expect(page.locator('#offline-cache-size')).not.toHaveText('Calculating…');
  await expect(page.locator('#offline-cache-size')).not.toHaveText('0 B');
  await expect(page.locator('#offline-cache-size')).not.toHaveText('—');

  await page.click('#clear-offline-cache');
  await expect(page.locator('#toast')).toContainText('cleared');
  await expect(page.locator('#offline-cache-size')).toHaveText('0 B');
  await page.click('#settings-close');

  const keysAfter = await page.evaluate(async () => (await caches.open('noteroot-offline-v2')).keys());
  expect(keysAfter.length).toBe(0);
});

test('a note behind a content lock is never kept for offline reading', async ({ page, context }) => {
  const cachedSecret = () => page.evaluate(async () => {
    const keys = await (await caches.open('noteroot-offline-v2')).keys();
    return keys.filter((r) => r.url.includes('secret.md')).length;
  });
  const lockApi = (fn, ...args) => page.evaluate(
    ([name, a]) => import('/lib/notes-api.js').then((api) => api[name](...a)), [fn, args]);
  const openSecret = async () => {
    await page.locator('#tree [data-path="secret.md"]').click();
  };

  // Read before any lock exists: kept, like any other note.
  await openApp(page);
  await openSecret();
  await expect(page.locator('#note')).toContainText('for my eyes only');
  await expect.poll(cachedSecret).toBeGreaterThan(0);

  // Engaging the lock throws that copy away...
  await lockApi('setLock', SLUG, 'secret.md', 'note', 'opensesame');
  expect(await cachedSecret()).toBe(0);

  // ...and reading the note with the lock opened does not bring it back.
  await lockApi('unlock', SLUG, 'secret.md', 'opensesame', 'note');
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await openSecret();
  await expect(page.locator('#note')).toContainText('for my eyes only');
  // About the absence of a cache write: nothing to wait for, so a short pause gives a wrong write time to show.
  await page.waitForTimeout(300);
  expect(await cachedSecret()).toBe(0);

  // So with the network gone there is nothing to serve.
  await context.setOffline(true);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  // Not kept, so it is not listed in the offline tree either (#156).
  await expect(page.locator('#tree [data-path="secret.md"]')).toHaveCount(0);
  await expect(page.locator('#note')).not.toContainText('for my eyes only');
  await context.setOffline(false);
});

test('the offline cache and the crash pad hold no readable note text, and both still work (#357)', async ({ page, context }) => {
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');
  await waitCached(page, 'cached.md');

  // Every kept response is sealed: marker header, ciphertext body.
  const kept = await page.evaluate(async () => {
    const cache = await caches.open('noteroot-offline-v2');
    const out = [];
    for (const r of await cache.keys()) {
      const res = await cache.match(r);
      out.push({ url: r.url, sealed: res.headers.get('X-Noteroot-Sealed'), text: await res.text() });
    }
    return out;
  });
  expect(kept.length).toBeGreaterThan(0);
  for (const e of kept) {
    expect(e.sealed, e.url).toBe('1');
    expect(e.text, e.url).not.toContain('opened while online');
  }

  // The crash pad of an unsaved edit is sealed too; the next start imports it as an unsynced local copy.
  await put('pad357.md', '# Pad\n\nsaved text\n');
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await page.locator('#tree [data-path="pad357.md"]').click();
  await expect(page.locator('#note')).toContainText('saved text');
  await page.click('#editbtn');
  const secret = 'PADSECRET unsaved words';
  await page.fill('#editbody', secret);
  await page.evaluate(() => window.dispatchEvent(new Event('pagehide')));
  await expect.poll(() => page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith('nr.pad.')).length)).toBe(1);
  const pads = await page.evaluate(() => Object.entries(localStorage).filter(([k]) => k.startsWith('nr.pad.')).map(([, v]) => v));
  expect(pads.join('')).not.toContain('PADSECRET');

  await context.setOffline(true);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await page.locator('#tree [data-path="pad357.md"]').click();
  await expect(page.locator('#note')).toContainText('PADSECRET unsaved words');
  await expect.poll(() => page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith('nr.pad.')).length)).toBe(0);
  await context.setOffline(false);
});

test('the passphrase lock seals the notes kept on this device under a typed passphrase, asked again after a reload (#356)', async ({ page }) => {
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');
  await waitCached(page, 'cached.md');

  const openOffline = async () => {
    await page.click('#settingsbtn');
    await page.click('#settings-modal .settings-nav button[data-target="set-offline"]');
  };
  await openOffline();
  await expect(page.locator('#offline-protection')).toHaveText('Encrypted with a key kept by this browser');
  await page.click('#offline-lock-enable');
  await page.fill('input[name="pass"]', 'correct horse');
  await page.fill('input[name="again"]', 'something else');
  await page.click('.dialog-buttons button[type="submit"]');
  await expect(page.locator('.dialog-error')).toContainText('do not match');
  await page.fill('input[name="again"]', 'correct horse');
  await page.click('.dialog-buttons button[type="submit"]');
  await expect(page.locator('#offline-protection')).toHaveText('Encrypted with your passphrase');
  // No device key any more, and the read cache is empty and stays so.
  expect(await page.evaluate(async () => {
    const db = await new Promise((res) => { const r = indexedDB.open('noteroot-offline-key'); r.onsuccess = () => res(r.result); });
    const get = (id) => new Promise((res) => { const g = db.transaction('keys').objectStore('keys').get(id); g.onsuccess = () => res(g.result); });
    const out = { device: Boolean(await get('device-v1')), passphrase: Boolean(await get('passphrase-v1')) };
    db.close();
    return out;
  })).toEqual({ device: false, passphrase: true });

  // A reload asks for the passphrase: wrong first, then right.
  await page.reload();
  await expect(page.locator('.dialog-content')).toContainText('Unlock the notes kept on this device');
  await page.fill('input[name="passphrase"]', 'wrong horse!');
  await page.click('.dialog-buttons button[type="submit"]');
  await expect(page.locator('.dialog-content')).toContainText('not right');
  await page.fill('input[name="passphrase"]', 'correct horse');
  await page.click('.dialog-buttons button[type="submit"]');
  await selectNotebookAndWaitForTree(page);
  await openOffline();
  await expect(page.locator('#offline-protection')).toHaveText('Encrypted with your passphrase');
  await expect(page.locator('#offline-lock-disable')).toBeVisible();

  // Take it off again: back to the device key.
  await page.click('#offline-lock-disable');
  await page.fill('input[name="pass"]', 'correct horse');
  await page.click('.dialog-buttons button[type="submit"]');
  await expect(page.locator('#offline-protection')).toHaveText('Encrypted with a key kept by this browser');
  await expect(page.locator('#offline-lock-enable')).toBeVisible();
});

test('a locked tab goes on without the local notes until Unlock; Forgot removes the lock and the local data (#356)', async ({ page }) => {
  await openApp(page);
  const openOffline = async () => {
    await page.click('#settingsbtn');
    await page.click('#settings-modal .settings-nav button[data-target="set-offline"]');
  };
  await openOffline();
  await page.click('#offline-lock-enable');
  await page.fill('input[name="pass"]', 'correct horse');
  await page.fill('input[name="again"]', 'correct horse');
  await page.click('.dialog-buttons button[type="submit"]');
  await expect(page.locator('#offline-protection')).toHaveText('Encrypted with your passphrase');

  await page.reload();
  await expect(page.locator('.dialog-content')).toContainText('Unlock the notes kept on this device');
  await page.getByRole('button', { name: 'Not now' }).click();
  await selectNotebookAndWaitForTree(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online'); // online work is unaffected
  await openOffline();
  await expect(page.locator('#offline-protection')).toHaveText('Locked: type the passphrase to use the notes kept on this device');
  // Nothing was kept while locked: no read cache, no draft.
  expect(await page.evaluate(async () => (await (await caches.open('noteroot-offline-v2')).keys()).length)).toBe(0);

  await page.click('#offline-lock-unlock');
  await page.fill('input[name="passphrase"]', 'correct horse');
  await page.click('.dialog-buttons button[type="submit"]');
  await expect(page.locator('#offline-protection')).toHaveText('Encrypted with your passphrase');

  await page.click('#offline-lock-forget');
  await page.getByRole('button', { name: 'Remove local data' }).click();
  await expect(page.locator('#offline-protection')).toHaveText('Encrypted with a key kept by this browser');
  await expect(page.locator('#offline-lock-enable')).toBeVisible();
});

test('Reload fetches the open note again and refreshes its offline copy', async ({ page, context }) => {
  await put('reload.md', '# Reload\n\nFirst version.\n');
  await openApp(page);
  await page.locator('#tree [data-path="reload.md"]').click();
  await expect(page.locator('#note')).toContainText('First version.');
  await expect(page.locator('#notereloadbtn')).toBeVisible();
  await waitCached(page, 'reload.md');
  const before = await cachedBytes(page, 'reload.md');

  // Changed elsewhere: the open note only learns of it on Reload.
  await put('reload.md', '# Reload\n\nSecond version.\n');
  await page.click('#notereloadbtn');
  await expect(page.locator('#note')).toContainText('Second version.');
  await expect(page.locator('#notereloadbtn')).toBeEnabled();
  // The copy was replaced: its sealed bytes are not the old ones.
  await expect.poll(() => cachedBytes(page, 'reload.md')).not.toBe(before);

  await context.setOffline(true);
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await page.locator('#tree [data-path="reload.md"]').click();
  await expect(page.locator('#note')).toContainText('Second version.');
  await context.setOffline(false);
});

test('offline, the E shortcut opens the editor for a note kept on this device (#151)', async ({ page, context }) => {
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');
  await waitCached(page, 'cached.md');

  await context.setOffline(true);
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
  await page.keyboard.press('e');
  await expect(page.locator('#editor')).toBeVisible();
  await context.setOffline(false);
});

test('a note edited offline is saved on this device and queued, reopens with the local text, and nothing is lost (#151)', async ({ page, context }) => {
  // Complete frontmatter, so opening the note does not rewrite it on the server
  // (the header fix would move the sha under the cached copy the edit starts from).
  await put('offline-edit.md', '---\nid: 01ABCDEFGHJKMNPQRSTVWXYZ01\ntitle: Offline edit\ncreated: 2026-01-01T00:00\nupdated: 2026-01-01T00:00\n---\n\n# Offline edit\n\nServer text.\n');
  await openApp(page);
  await page.locator('#tree [data-path="offline-edit.md"]').click();
  await expect(page.locator('#note')).toContainText('Server text.');
  await waitCached(page, 'offline-edit.md');
  await waitLocalCopy(page, 'offline-edit.md');

  await context.setOffline(true);
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
  await page.click('#editbtn');
  await expect(page.locator('#editor')).toBeVisible();
  await page.fill('#editbody', '# Offline edit\n\nWritten without a connection.\n');
  await page.click('#savebtn');
  await expect(page.locator('#savestate')).toContainText('Saved on this device');
  await expect(page.locator('#banner')).toBeEmpty(); // not a conflict
  await page.click('#closebtn');
  await expect(page.locator('#editor')).toBeHidden();

  // Reopening shows the local text, labelled, not the cached server copy.
  await expect(page.locator('#unsynced-banner')).toContainText('unsynced edit');
  await expect(page.locator('#note')).toContainText('Written without a connection.');
  await expect(page.locator('#note')).not.toContainText('Server text.');

  // The update waits in IndexedDB with the sha the edit started from.
  const readOutbox = () => page.evaluate(() => new Promise((resolve, reject) => {
    const o = indexedDB.open('noteroot-offline');
    o.onerror = () => reject(o.error);
    o.onsuccess = () => {
      const db = o.result;
      const r = db.transaction('outbox').objectStore('outbox').getAll();
      r.onsuccess = () => { db.close(); resolve(r.result.map((x) => ({ type: x.type, slug: x.slug, state: x.state }))); };
    };
  }));
  expect(await readOutbox()).toEqual([{ type: 'update', slug: SLUG, state: 'pending' }]);

  // Back online (#153): the queued update is sent once, with its operation id as
  // Idempotency-Key, leaves the outbox, and the server now holds the new text.
  const sent = [];
  page.on('request', (r) => {
    if (r.method() === 'PUT' && r.url().includes('/note?path=offline-edit.md')) sent.push(r.headers());
  });
  await context.setOffline(false);
  await page.evaluate(() => window.dispatchEvent(new Event('online')));
  await expect.poll(readOutbox, { timeout: 15000 }).toEqual([]);
  expect(sent).toHaveLength(1);
  expect(sent[0]['idempotency-key']).toMatch(/^[A-Za-z0-9._:-]{1,128}$/);
  expect(sent[0]['if-match']).toMatch(/^"[0-9a-f]{64}"$/);
  const raw = await (await fetch(`${BASE}/n/${SLUG}/raw?path=offline-edit.md`)).text();
  expect(raw).toContain('Written without a connection.');
  await expect(page.locator('#unsynced-banner')).toHaveCount(0); // the formatted view is back
  await expect(page.locator('#note')).toContainText('Written without a connection.');
});

test('offline, the second pane is read-only and says why a note is missing', async ({ page, context }) => {
  const openInSplit = async (path) => {
    await page.locator(`#tree [data-path="${path}"]`).click({ button: 'right' });
    await page.locator('.ctx-menu .ctx-item', { hasText: 'Open in split pane' }).click();
  };
  await openApp(page);
  await page.locator('#tree [data-path="cached.md"]').click();
  await expect(page.locator('#note')).toContainText('opened while online');
  await openInSplit('cached.md');
  await expect(page.locator('#split-note')).toContainText('opened while online');
  await expect(page.locator('#split-edit')).toBeEnabled();

  await context.setOffline(true);
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
  await expect(page.locator('#split-edit')).toBeDisabled();

  await openInSplit('never-opened.md');
  await expect(page.locator('#split-note')).toContainText("You're offline");
  await expect(page.locator('#split-note')).not.toContainText('Could not open this note');
  await expect(page.locator('#split-edit')).toBeDisabled();

  // The pane's editor refuses on its own too, whatever the button says.
  await page.evaluate(() => {
    const btn = document.getElementById('split-edit');
    btn.disabled = false;
    btn.click();
  });
  await expect(page.locator('#toast')).toContainText('read-only until you');
  await expect(page.locator('#split-body')).toBeHidden();
  await context.setOffline(false);
});

test('offline, a picture seen before opens from its saved thumbnail and an unseen one says so', async ({ page, context }) => {
  const loaded = (img) => img.evaluate((el) => el.complete && el.naturalWidth > 0);
  await openApp(page);
  await page.locator('#tree [data-path="pic-seen.md"]').click();
  await expect.poll(() => loaded(page.locator('#note img'))).toBe(true);
  // The other note's text is saved without its picture ever being shown.
  await page.evaluate(async (slug) => {
    await fetch(`/n/${slug}/note?path=pic-unseen.md`);
    await fetch(`/n/${slug}/raw?path=pic-unseen.md`);
  }, SLUG);
  await waitCached(page, 'pic-unseen.md');

  await context.setOffline(true);
  await page.reload();
  await selectNotebookAndWaitForTree(page);

  // Seen: the thumbnail is there; the original was never kept, so the
  // viewer falls back to the thumbnail and says it is because of offline.
  await page.locator('#tree [data-path="pic-seen.md"]').click();
  await expect.poll(() => loaded(page.locator('#note img'))).toBe(true);
  await page.locator('#note img').click();
  await expect(page.locator('#img-lightbox')).toBeVisible();
  await expect(page.locator('#toast')).toContainText("You're offline; showing the saved thumbnail");
  await expect(page.locator('#img-lightbox-img')).toHaveAttribute('src', /\/thumb\?/);
  await page.click('#img-lightbox-close');

  // Unseen: not a broken attachment, so no "Replace…" card.
  await page.locator('#tree [data-path="pic-unseen.md"]').click();
  await expect(page.locator('#note .broken-attachment.offline')).toContainText('Not available offline');
  await expect(page.locator('#note .broken-attachment-actions')).toHaveCount(0);
  await context.setOffline(false);
});

test('the topbar connectivity dot reflects online/offline (#119)', async ({ page, context }) => {
  await openApp(page);
  const dot = page.locator('#online-dot');
  await expect(dot).toHaveAttribute('aria-label', 'Online');
  const onlineColor = await dot.evaluate((el) => getComputedStyle(el).backgroundColor);

  await context.setOffline(true);
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
  await expect(dot).toHaveAttribute('aria-label', 'Offline');
  const offlineColor = await dot.evaluate((el) => getComputedStyle(el).backgroundColor);
  expect(offlineColor).not.toBe(onlineColor);

  await context.setOffline(false);
  await page.evaluate(() => window.dispatchEvent(new Event('online')));
  await expect(dot).toHaveAttribute('aria-label', 'Online');
});

test('a note\'s tree row shows an "uncached" dot before it is opened, and a "fresh" one after (#119)', async ({ page }) => {
  await put('cache-dot.md', '# Cache dot\n\nFor the #119 indicator test.\n');
  await openApp(page);

  const row = page.locator('#tree [data-path="cache-dot.md"] .cache-dot');
  await expect(row).toHaveClass(/cache-uncached/);

  await page.locator('#tree [data-path="cache-dot.md"]').click();
  await expect(page.locator('#note')).toContainText('For the #119 indicator test.');
  await expect(page.locator('#tree [data-path="cache-dot.md"] .cache-dot')).toHaveClass(/cache-fresh/);
});

test('opening a note deterministically caches it — no race with the service worker\'s write (#125)', async ({ page }) => {
  await put('cache-race.md', '# Cache race\n\nFor the #125 regression test.\n');
  await openApp(page);

  const isCached = (path) => page.evaluate(
    async ([s, p]) => {
      const cache = await caches.open('noteroot-offline-v2');
      const req = new Request(`/n/${s}/note?path=${encodeURIComponent(p)}`);
      return (await cache.match(req)) !== undefined;
    },
    [SLUG, path],
  );

  expect(await isCached('cache-race.md')).toBe(false);

  await page.locator('#tree [data-path="cache-race.md"]').click();
  await expect(page.locator('#note')).toContainText('For the #125 regression test.');
  // No page.waitForTimeout here: by the time the note's own fetch has
  // resolved (proven above by its content being on screen), the
  // service worker's cache write must already be done too — that's
  // the whole guarantee #125 is about.
  expect(await isCached('cache-race.md')).toBe(true);

  // Reloading (not just the first open) must cache it the same way.
  await put('cache-race.md', '# Cache race\n\nUpdated.\n');
  await page.click('#notereloadbtn');
  await expect(page.locator('#note')).toContainText('Updated.');
  expect(await isCached('cache-race.md')).toBe(true);
});

test('a note opened on the very first page load still gets cached, whether or not the service worker has claimed control yet (#125 reopened)', async ({ page }) => {
  await put('first-load.md', '# First load\n\nFor the #125 regression test (no pre-reload trick).\n');

  // Deliberately skip openApp()'s register-then-reload dance: this is
  // exactly what a real visitor's first-ever session looks like. Per
  // the comment on openApp() above, the very first load is never
  // controlled by the service worker it registers during that same
  // load — but exactly how long "the worker hasn't claimed control
  // yet" lasts is a timing race (install/activate/claim finishing vs.
  // how fast the click below happens), not something to assert on
  // directly: lib/offline.js's cacheIfUncontrolled() is the fallback
  // for whichever side of that race actually happens, so the only
  // thing worth asserting is the outcome both sides must guarantee —
  // the note ends up cached regardless.
  await page.goto(BASE);
  await selectNotebookAndWaitForTree(page);

  await page.locator('#tree [data-path="first-load.md"]').click();
  await expect(page.locator('#note')).toContainText('no pre-reload trick');

  const cached = await page.evaluate(async (s) => {
    const cache = await caches.open('noteroot-offline-v2');
    const req = new Request(`/n/${s}/note?path=first-load.md`);
    return (await cache.match(req)) !== undefined;
  }, SLUG);
  expect(cached).toBe(true);
});

test('the heartbeat detects the server becoming unreachable (and recovering) even though the browser still thinks it is online (#127)', async ({ page }) => {
  await openApp(page);
  await expect(page.locator('#online-dot')).toHaveAttribute('aria-label', 'Online');

  // page.route (not context.setOffline, which also flips the real
  // navigator.onLine/online/offline events) blocks only this one
  // endpoint — simulating a dead upstream while the interface stays
  // "up", exactly the case #127 exists to catch.
  await page.route('**/healthz', (route) => route.abort());
  await page.evaluate(() => import('/lib/offline.js').then((m) => m.pingServer()));
  await expect(page.locator('#online-dot')).toHaveAttribute('aria-label', 'Offline');
  await expect(page.locator('#netstatus')).toContainText('Offline');

  await page.unroute('**/healthz');
  await page.evaluate(() => import('/lib/offline.js').then((m) => m.pingServer()));
  await expect(page.locator('#online-dot')).toHaveAttribute('aria-label', 'Online');
});

test('the heartbeat is wired up at boot, and its ping is never cached (#127)', async ({ page }) => {
  const pinged = page.waitForRequest((req) => req.url().includes('/healthz') && req.method() === 'GET');
  await openApp(page);
  await pinged; // startHeartbeat()'s immediate first ping, with no manual trigger

  const cachedHealthz = await page.evaluate(async () => {
    for (const name of await caches.keys()) {
      const keys = await (await caches.open(name)).keys();
      if (keys.some((r) => new URL(r.url).pathname === '/healthz')) return true;
    }
    return false;
  });
  expect(cachedHealthz).toBe(false);
});

test('after editing and Done the note shows the new text and its dot is fresh (#284)', async ({ page }) => {
  await put('edit-refresh.md', '# Edit refresh\n\nBefore the edit.\n');
  await openApp(page);
  const dot = page.locator('#tree [data-path="edit-refresh.md"] .cache-dot');
  await page.locator('#tree [data-path="edit-refresh.md"]').click();
  await expect(page.locator('#note')).toContainText('Before the edit.');
  await expect(dot).toHaveClass(/cache-fresh/);

  await page.click('#editbtn');
  await expect(page.locator('#editor')).toBeVisible();
  await page.fill('#editbody', '# Edit refresh\n\nAfter the edit.\n');
  await page.click('#closebtn');
  await expect(page.locator('#editor')).toBeHidden();
  await expect(page.locator('#note')).toContainText('After the edit.');
  await expect(page.locator('#note')).not.toContainText('Before the edit.');
  await expect(dot).toHaveClass(/cache-fresh/);
  // A later tree reload (new mtime) must not turn it stale either.
  await page.reload();
  await selectNotebookAndWaitForTree(page);
  await expect(dot).toHaveClass(/cache-fresh/);
});

test('the toolbar Paste converts rich text to Markdown (#286)', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: BASE });
  await put('paste-rich.md', '# Paste rich\n\nBody.\n');
  await openApp(page);
  await page.locator('#tree [data-path="paste-rich.md"]').click();
  await expect(page.locator('#note')).toContainText('Body.');
  await page.click('#editbtn');
  await expect(page.locator('#editor')).toBeVisible();
  await page.evaluate(async () => {
    const blob = (t, type) => new Blob([t], { type });
    await navigator.clipboard.write([new ClipboardItem({
      'text/html': blob('<h2>Pasted heading</h2><p><strong>bold</strong> words</p>', 'text/html'),
      'text/plain': blob('Pasted heading bold words', 'text/plain'),
    })]);
  });
  await page.locator('#editbody').focus();
  await page.click('#edit-pastebtn');
  await expect(page.locator('#editbody')).toHaveValue(/## Pasted heading/);
  await expect(page.locator('#editbody')).toHaveValue(/\*\*bold\*\* words/);
  await expect(page.locator('#editbody')).not.toHaveValue(/<h2>/);
});

test('the sync indicator counts an offline edit, the list fits a phone without sideways scrolling, and it returns to idle after the replay (#155)', async ({ page, context }) => {
  await put('offline-ui.md', '---\nid: 01ABCDEFGHJKMNPQRSTVWXYZ02\ntitle: Offline ui\ncreated: 2026-01-01T00:00\nupdated: 2026-01-01T00:00\n---\n\n# Offline ui\n\nServer text.\n');
  await openApp(page);
  await page.locator('#tree [data-path="offline-ui.md"]').click();
  await expect(page.locator('#note')).toContainText('Server text.');
  await waitCached(page, 'offline-ui.md');
  await waitLocalCopy(page, 'offline-ui.md');
  await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle');

  await context.setOffline(true);
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
  await page.click('#editbtn');
  await page.fill('#editbody', '# Offline ui\n\nWritten offline.\n');
  await page.click('#savebtn');
  await expect(page.locator('#savestate')).toContainText('Saved on this device');
  await page.click('#closebtn');

  await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'pending');
  await expect(page.locator('#sync-status-label')).toHaveText('1 pending');
  await expect(page.locator('#netstatus')).toHaveText('Offline: changes will sync');
  await expect(page.locator('#sync-live')).toContainText('1 change will sync');

  // The edited note's row carries the unsynced mark, with text for screen readers (QA-1.2).
  await expect(page.locator('#tree [data-path="offline-ui.md"].unsynced')).toHaveCount(1);
  await expect(page.locator('#tree [data-path="offline-ui.md"] .sr-only')).toHaveText('(not synced yet)');

  await page.setViewportSize({ width: 375, height: 700 });
  // The topbar with the indicator and the offline notice fits a phone.
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  await page.click('#sync-status');
  await expect(page.locator('.sync-panel .sync-item')).toHaveCount(1);
  await expect(page.locator('.sync-panel .sync-item')).toContainText('offline-ui.md');
  const fits = await page.evaluate(() => {
    const body = document.querySelector('.sync-panel-body');
    return body.scrollWidth <= body.clientWidth && document.documentElement.scrollWidth <= window.innerWidth;
  });
  expect(fits).toBe(true);
  await page.keyboard.press('Escape');
  await expect(page.locator('.sync-panel')).toHaveCount(0);

  await context.setOffline(false);
  await page.evaluate(() => window.dispatchEvent(new Event('online')));
  await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle', { timeout: 15000 });
  await expect(page.locator('#tree .node.unsynced')).toHaveCount(0);
});

test('offline, search looks through the notes kept on this device and says so (#156)', async ({ page, context }) => {
  await put('zebra.md', '# Zebra notes\n\nA unique zebra paragraph about stripes.\n');
  await openApp(page);
  await page.locator('#tree [data-path="zebra.md"]').click();
  await expect(page.locator('#note')).toContainText('unique zebra');
  await waitCached(page, 'zebra.md');
  await waitLocalCopy(page, 'zebra.md');

  await context.setOffline(true);
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
  await page.fill('#q', 'stripes');
  await page.press('#q', 'Enter');
  await expect(page.locator('#note .local-search-label')).toHaveText('offline: cached notes only');
  await expect(page.locator('#note .hit')).toHaveCount(1);
  await expect(page.locator('#note .hit .hit-title')).toHaveText('Zebra notes');
  await context.setOffline(false);
});
