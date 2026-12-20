// E2E: offline editing and sync end to end (#161, part of #148) against the
// real server, service worker and IndexedDB: go offline, create and edit,
// reload offline, reconnect and find the final text on the server with the
// sync indicator idle; edit-edit and delete-edit conflicts and the conflict
// dialog (keep both, use local, use remote, delete anyway); two tabs where
// only one replays; an expired session (needs sign-in, outbox intact, syncs
// after sign-in) against a real login-mode server; a locked or encrypted
// notebook that refuses offline edits and stores nothing; offline rename and
// delete; discard (with its confirmation and the keep-as-new-note default);
// retry of a failed operation; and the tree and tags drawn from the local
// store after an offline reload.
//
// Deterministic by construction: no fixed sleeps. Every wait is a web-first
// assertion or an `expect.poll` on a condition (outbox contents, the sync
// indicator's `data-kind`, the server's files). Connectivity is flipped with
// `context.setOffline` plus the matching window event, so the app learns of
// it at once instead of when its heartbeat next ticks. The suite runs once at
// a desktop viewport and once at a phone viewport (the playwright config has
// a single project, like pwa.spec.js).
//
// Session expiry is real: a second server runs in login mode (as in
// login.spec.js) and the test clears the session cookie while offline.
//
// Run with: npx playwright test --config web/playwright.config.js e2e/offline-sync.spec.js
// Requires `make build` (the service worker and app.js are embedded).

import { test, expect } from '@playwright/test';
import { spawn, execFileSync } from 'node:child_process';
import { mkdtempSync, rmSync, openSync, closeSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { readOfflineStore } from './offline-store-helper.js';

const PORT = 18870;
const LOGIN_PORT = 18871;
const BASE = `http://127.0.0.1:${PORT}`;
const LOGIN_BASE = `http://127.0.0.1:${LOGIN_PORT}`;
const SLUG = 'syncnb';
const ENC_SLUG = 'encsyncnb';
const USER = 'admin';
const PASS = 'correct horse battery';
const ENC_PASS = 'enc-pass-for-e2e-1';
const ROOT = join(import.meta.dirname, '..', '..');
const BIN = join(ROOT, 'bin/noteroot');
const procs = [];
const dirs = [];
const logs = [];
let anyFailed = false;

// --- server side -----------------------------------------------------------

async function startServer({ port, env, slugs }) {
  const dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-offline-sync-'));
  dirs.push(dataDir);
  for (const slug of slugs) {
    execFileSync(join(ROOT, 'scripts/new-notebook.sh'), [slug], { cwd: ROOT, env: { ...process.env, NOTEROOT_DATA_DIR: dataDir } });
  }
  // Server output goes to server.log in the data dir's sibling (kept on failure for CI artifacts),
  // or to this process's output when DEBUG is set.
  const logPath = `${dataDir}.server.log`;
  const logFd = process.env.DEBUG ? null : openSync(logPath, 'a');
  const proc = spawn(BIN, [], {
    env: { ...process.env, NOTEROOT_DATA_DIR: dataDir, NOTEROOT_LISTEN: `127.0.0.1:${port}`, ...env },
    stdio: logFd === null ? 'inherit' : ['ignore', logFd, logFd],
  });
  if (logFd !== null) closeSync(logFd);
  logs.push(logPath);
  procs.push(proc);
  const base = `http://127.0.0.1:${port}`;
  await expect.poll(async () => {
    try { return (await fetch(`${base}/healthz`)).ok; } catch { return false; }
  }, { timeout: 15000, intervals: [100] }).toBe(true);
}

test.beforeAll(async () => {
  await startServer({ port: PORT, env: { NOTEROOT_AUTH_MODE: 'none' }, slugs: [SLUG, ENC_SLUG] });
  const hash = execFileSync(BIN, ['hash-password'], { input: `${PASS}\n` }).toString().trim();
  await startServer({
    port: LOGIN_PORT,
    env: { NOTEROOT_AUTH_MODE: 'login', NOTEROOT_LOGIN_USER: USER, NOTEROOT_LOGIN_PASSWORD_HASH: hash },
    slugs: [SLUG],
  });
});

test.afterEach(({}, info) => { if (info.status !== info.expectedStatus) anyFailed = true; });

test.afterAll(async () => {
  for (const p of procs) p.kill();
  for (const d of dirs) rmSync(d, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
  // The logs stay when a test failed (their paths are in the output); clean runs remove them.
  if (!process.env.KEEP_SERVER_LOGS && !anyFailed) for (const l of logs) rmSync(l, { force: true, maxRetries: 10, retryDelay: 200 });
});

const CSRF = { 'X-CSRF-Token': '1' };

async function put(path, body, { base = BASE, slug = SLUG, headers = {} } = {}) {
  const r = await fetch(`${base}/n/${slug}/note?path=${encodeURIComponent(path)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8', ...CSRF, ...headers },
    body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
}

const ids = new Map();
// A note with complete frontmatter, so opening it does not rewrite it on the
// server (that would move the sha under the copy an offline edit starts from).
// The id is fixed per title: a second server edit of the same note keeps it.
function note(title, text, tags = []) {
  if (!ids.has(title)) ids.set(title, `01ABCDEFGHJKMNPQRSTVWX${String(ids.size).padStart(4, '0')}`);
  const tagLine = tags.length ? `tags: [${tags.join(', ')}]\n` : '';
  return `---\nid: ${ids.get(title)}\ntitle: ${title}\ncreated: 2026-01-01T00:00\nupdated: 2026-01-01T00:00\n${tagLine}---\n\n# ${title}\n\n${text}\n`;
}
// What the editor holds for that note: the heading must stay the title, or a
// manual save offers to rename the file first.
const body = (title, text) => `# ${title}\n\n${text}\n`;

// The login-mode server: one session for the seeds and for the browsers.
let sessionValue = null;
async function loginSession() {
  if (sessionValue) return sessionValue;
  const r = await fetch(`${LOGIN_BASE}/api/v1/auth/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Origin: LOGIN_BASE },
    body: JSON.stringify({ username: USER, password: PASS }),
  });
  if (!r.ok) throw new Error(`login: ${r.status}`);
  sessionValue = /nr_session=([^;]+)/.exec(r.headers.getSetCookie().join(';'))[1];
  return sessionValue;
}
async function signedInContext(context) {
  await context.addCookies([{ name: 'nr_session', value: await loginSession(), url: LOGIN_BASE, httpOnly: true, sameSite: 'Strict' }]);
}
async function putLogin(path, text) {
  await put(path, text, { base: LOGIN_BASE, headers: { Cookie: `nr_session=${await loginSession()}`, Origin: LOGIN_BASE } });
}

// The conflict copies of `stem` on the server (`stem (conflict DATE).md`).
async function copiesOf(stem) {
  return flatten(await tree()).filter((n) => !n.isDir && n.path.startsWith(`${stem} (conflict `));
}
const trashText = async () => JSON.stringify(await trashed());

let encReady = false;
// The encrypted notebook: one note, encrypted, key loaded (so the UI can open it).
async function ensureEncrypted() {
  if (encReady) return;
  const json = { 'Content-Type': 'application/json', ...CSRF };
  await put('enc-note.md', note('enc-note', 'Encrypted body.'), { slug: ENC_SLUG });
  const enable = await fetch(`${BASE}/n/${ENC_SLUG}/encryption/enable`, { method: 'POST', headers: json, body: JSON.stringify({ password: ENC_PASS }) });
  if (!enable.ok) throw new Error(`enable encryption: ${enable.status}`);
  const status = async () => (await (await fetch(`${BASE}/n/${ENC_SLUG}/encryption`)).json());
  await expect.poll(async () => (await status()).job?.state, { timeout: 20000 }).toBe('done');
  if ((await status()).locked) {
    const unlock = await fetch(`${BASE}/n/${ENC_SLUG}/encryption/unlock`, { method: 'POST', headers: json, body: JSON.stringify({ password: ENC_PASS }) });
    if (!unlock.ok) throw new Error(`unlock encryption: ${unlock.status}`);
  }
  encReady = true;
}

async function raw(path, { base = BASE, slug = SLUG } = {}) {
  const r = await fetch(`${base}/n/${slug}/raw?path=${encodeURIComponent(path)}`);
  return r.ok ? r.text() : null;
}

async function tree(slug = SLUG) {
  return (await fetch(`${BASE}/n/${slug}/tree`)).json();
}

function flatten(node, out = []) {
  for (const c of node?.children || node?.items || []) {
    out.push(c);
    flatten(c, out);
  }
  return out;
}

async function trashed() {
  return ((await (await fetch(`${BASE}/n/${SLUG}/trash`)).json()).entries || []);
}

// --- browser side ----------------------------------------------------------

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
  });
});

async function waitForTree(page, slug = SLUG) {
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', slug);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
}

// The first load is not controlled by the worker it registers: load, wait for
// the worker, reload while still online so every later request is intercepted.
async function openApp(page, { base = BASE, slug = SLUG, signedIn = null } = {}) {
  await page.goto(base);
  if (signedIn) await signIn(page, signedIn);
  await waitForTree(page, slug);
  await page.evaluate(() => navigator.serviceWorker.ready);
  await page.reload();
  await waitForTree(page, slug);
}

async function signIn(page, pass = PASS) {
  await expect(page.locator('#login-modal')).toBeVisible();
  await page.fill('#login-user', USER);
  await page.fill('#login-pass', pass);
  await page.click('#login-submit');
  await expect(page.locator('#login-modal')).toBeHidden();
}

// Connectivity as the app sees it: the network goes and the window event says so.
async function goOffline(context) {
  await context.setOffline(true);
  await Promise.all(context.pages().map((p) => p.evaluate(() => window.dispatchEvent(new Event('offline')))));
}
async function goOnline(context) {
  await context.setOffline(false);
  await Promise.all(context.pages().map((p) => p.evaluate(() => window.dispatchEvent(new Event('online')))));
}

// The sidebar is a drawer on a phone and open on a desktop.
async function showTree(page) {
  // The drawer is always "visible" to the DOM; the body class says whether it is slid in.
  if (page.viewportSize().width < 700 && !(await page.evaluate(() => document.body.classList.contains('tree-open')))) {
    await page.click('#treebtn');
    await expect(page.locator('body.tree-open')).toHaveCount(1);
  }
  await expect(page.locator('#tree')).toBeVisible();
}
const node = (page, path) => page.locator(`#tree [data-path="${path}"]`);
async function openNote(page, path) {
  await showTree(page);
  await node(page, path).click();
}
async function rowMenu(page, path, item) {
  await showTree(page);
  await node(page, path).click({ button: 'right' });
  await page.locator('.ctx-menu .ctx-item', { hasText: item }).click();
}
async function fillDialog(page, values) {
  const dlg = page.locator('.dialog');
  await expect(dlg).toBeVisible();
  for (const [name, v] of Object.entries(values)) await dlg.locator(`[name="${name}"]`).fill(v);
  await dlg.locator('button[type=submit]').click();
  await expect(dlg).toHaveCount(0);
}

const readStore = (page, storeName) => readOfflineStore(page, storeName);
const outbox = (page) => readStore(page, 'outbox')
  .then((ops) => ops.map((o) => ({ type: o.type, state: o.state, path: o.path, newPath: o.newPath })));
const syncKind = (page) => page.locator('#sync-status').getAttribute('data-kind');

// Edit the open note's text in the editor and save it (online or off).
async function editAndSave(page, text, expectedState) {
  if (page.viewportSize().width < 700) { // a phone has one note-actions menu instead of the Edit button
    await page.click('#noteactionsbtn');
    await page.locator('.ctx-menu .ctx-item', { hasText: 'Edit' }).click();
  } else {
    await page.click('#editbtn');
  }
  await expect(page.locator('#editor')).toBeVisible();
  await page.fill('#editbody', text);
  await page.click('#savebtn');
  if (expectedState) await expect(page.locator('#savestate')).toContainText(expectedState);
  await page.click('#closebtn');
  await expect(page.locator('#editor')).toBeHidden();
}

// Open a note online so its local copy exists, and wait for that copy to exist.
async function warm(page, path, text) {
  await openNote(page, path);
  await expect(page.locator('#note')).toContainText(text);
  await expect.poll(async () => (await readStore(page, 'notes')).some((n) => n.path === path)).toBe(true);
}

// The service worker's cached tree and tags answers of the test notebook.
const cachedStructure = (page) => page.evaluate(async () => {
  const cache = await caches.open('noteroot-offline-v2');
  return (await cache.keys()).filter((r) => /^\/n\/syncnb\/(tree|tags)$/.test(new URL(r.url).pathname)).length;
});
const dropCachedStructure = (page) => page.evaluate(async () => {
  const cache = await caches.open('noteroot-offline-v2');
  for (const r of await cache.keys()) {
    if (/^\/n\/syncnb\/(tree|tags)$/.test(new URL(r.url).pathname)) await cache.delete(r);
  }
});

async function openSyncPanel(page) {
  await page.click('#sync-status');
  await expect(page.locator('.sync-panel')).toBeVisible();
}
async function closeSyncPanel(page) {
  await page.keyboard.press('Escape');
  await expect(page.locator('.sync-panel')).toHaveCount(0);
}

test.describe.configure({ mode: 'serial' });

for (const [name, viewport] of [['desktop', { width: 1280, height: 800 }], ['mobile', { width: 400, height: 800 }]]) {
  test.describe(`${name} viewport`, () => {
    test.use({ viewport });
    const P = `${name}-`; // note names are unique per viewport: both share one server

    test('offline: create and edit a note, reload offline, reconnect: the server has the final text and the indicator is idle', async ({ page, context }) => {
      await openApp(page);
      await goOffline(context);

      // Create through the name-first dialog while offline.
      await showTree(page);
      await page.click('#new-more');
      await page.locator('.ctx-menu .ctx-item', { hasText: 'New note with name…' }).click();
      await fillDialog(page, { name: `${P}created` });
      await expect(page.locator('#editor')).toBeVisible();
      // The heading matches the file name, or a manual save offers a rename first.
      await page.fill('#editbody', `# ${P}created\n\nFirst offline text.\n`);
      await page.click('#savebtn');
      await expect(page.locator('#savestate')).toContainText('Saved on this device');
      // A second edit of the same note, still offline.
      await page.fill('#editbody', `# ${P}created\n\nFinal offline text.\n`);
      await page.click('#savebtn');
      await expect(page.locator('#savestate')).toContainText('Saved on this device');
      await page.click('#closebtn');
      await expect(page.locator('#editor')).toBeHidden();
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'pending');

      // At rest (#158): the browser's storage holds the text only as ciphertext.
      const atRest = JSON.stringify([await readOfflineStore(page, 'notes', { raw: true }), await readOfflineStore(page, 'outbox', { raw: true })]);
      expect(atRest).not.toContain('Final offline text');
      expect(atRest).not.toContain('First offline text');
      expect(atRest).toContain('nrEnc');
      if (page.viewportSize().width >= 700) { // on a phone Settings sits behind the top bar menu
        await page.click('#settingsbtn');
        await page.click('#settings-modal .settings-nav button[data-target="set-offline"]');
        await expect(page.locator('#offline-protection')).toHaveText('Encrypted with a key kept by this browser');
        await page.click('#settings-close');
      }

      // Reload while offline: the queue and the note survive.
      await page.reload();
      await waitForTree(page);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'pending');
      await expect(node(page, `${P}created.md`)).toHaveCount(1);
      await openNote(page, `${P}created.md`);
      await expect(page.locator('#note')).toContainText('Final offline text.');
      await expect(page.locator('#unsynced-banner')).toContainText('unsynced edit');
      expect((await outbox(page)).map((o) => o.type)).toContain('create');
      expect(await raw(`${P}created.md`)).toBeNull(); // nothing reached the server yet

      await goOnline(context);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle', { timeout: 15000 });
      await expect.poll(() => outbox(page)).toEqual([]);
      expect(await raw(`${P}created.md`)).toContain('Final offline text.');
      expect(await raw(`${P}created.md`)).not.toContain('First offline text.');
      await expect(page.locator('#tree .node.unsynced')).toHaveCount(0);
    });

    // --- conflicts ---------------------------------------------------------

    // A note edited here offline and, differently, on the server meanwhile.
    async function makeEditConflict(page, context, stem) {
      const path = `${stem}.md`;
      await put(path, note(stem, 'Server original.'));
      await openApp(page);
      await warm(page, path, 'Server original.');
      await goOffline(context);
      await editAndSave(page, body(stem, 'Local offline edit.'), 'Saved on this device');
      await put(path, note(stem, 'Server edit made meanwhile.'));
      await goOnline(context);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'conflicts', { timeout: 15000 });
      await expect.poll(() => outbox(page)).toEqual([]);
      return path;
    }

    // A note deleted here offline and edited on the server meanwhile.
    async function makeDeleteConflict(page, context, stem) {
      const path = `${stem}.md`;
      await put(path, note(stem, 'Server original.'));
      await openApp(page);
      await warm(page, path, 'Server original.');
      await goOffline(context);
      await rowMenu(page, path, 'Delete note');
      await fillDialog(page, {});
      await expect(node(page, path)).toHaveCount(0);
      await put(path, note(stem, 'Server edit made meanwhile.'));
      await goOnline(context);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'conflicts', { timeout: 15000 });
      await expect.poll(() => outbox(page)).toEqual([]);
      return path;
    }

    async function reviewConflict(page) {
      await openSyncPanel(page);
      await page.locator('.sync-item[data-conflict] button', { hasText: 'Review' }).click();
      await expect(page.locator('.dialog')).toBeVisible();
    }
    const dialogTitle = (page) => page.locator('.dialog h2');
    const dialogSubmit = (page) => page.locator('.dialog button[type=submit]');

    test('edit-edit conflict: the server text stays, the local text is a conflict copy, no text is lost, keep both then dismiss', async ({ page, context }) => {
      const path = await makeEditConflict(page, context, `${P}ee-both`);
      const stem = `${P}ee-both`;
      // The remote stays; the local text sits next to it.
      expect(await raw(path)).toContain('Server edit made meanwhile.');
      expect(await raw(path)).not.toContain('Local offline edit.');
      const copies = await copiesOf(stem);
      expect(copies).toHaveLength(1);
      expect(await raw(copies[0].path)).toContain('Local offline edit.');
      await expect(page.locator('#sync-status-label')).toHaveText('1 conflict');
      await expect(node(page, copies[0].path)).toHaveCount(1); // the tree shows the copy

      await reviewConflict(page);
      await expect(dialogTitle(page)).toHaveText('Edited in two places');
      await expect(page.locator('.dialog .sync-pane-text')).toHaveCount(2);
      await expect(page.locator('.dialog .sync-pane-text').nth(0)).toHaveValue(/Server edit made meanwhile\./);
      await expect(page.locator('.dialog .sync-pane-text').nth(1)).toHaveValue(/Local offline edit\./);

      // Keep both is the default: nothing changes, the entry waits to be dismissed.
      await dialogSubmit(page).click();
      await expect(page.locator('.dialog')).toHaveCount(0);
      await expect(page.locator('#toast')).toContainText('Both versions are kept');
      await expect(page.locator('.sync-item[data-conflict]')).toHaveCount(1);
      expect(await raw(path)).toContain('Server edit made meanwhile.');
      expect(await raw(copies[0].path)).toContain('Local offline edit.');

      await page.locator('.sync-item[data-conflict] button', { hasText: 'Review' }).click();
      await page.locator('.dialog button[data-action="dismiss"]').click();
      await expect(page.locator('.sync-empty')).toBeVisible();
      await closeSyncPanel(page);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle');
      expect(await copiesOf(stem)).toHaveLength(1); // dismissing keeps both notes
    });

    test('conflict dialog, use local: the local text goes over the server note after a confirmation, the copy stays', async ({ page, context }) => {
      const stem = `${P}ee-local`;
      const path = await makeEditConflict(page, context, stem);
      await reviewConflict(page);
      await page.locator('.dialog button[data-action="use-local"]').click();
      await expect(dialogTitle(page)).toHaveText('Use your version?');
      await dialogSubmit(page).click();
      await expect(page.locator('#toast')).toContainText('Your version was saved over the server note');
      await expect(page.locator('.sync-empty')).toBeVisible();
      await closeSyncPanel(page);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle');
      await expect.poll(() => raw(path)).toContain('Local offline edit.');
      // The server's version is still there, in the copy-less note's history only: the copy holds the local text.
      expect(await copiesOf(stem)).toHaveLength(1);
    });

    test('conflict dialog, use remote: the server text stays and the copy goes to the trash', async ({ page, context }) => {
      const stem = `${P}ee-remote`;
      const path = await makeEditConflict(page, context, stem);
      await reviewConflict(page);
      await page.locator('.dialog button[data-action="use-remote"]').click();
      await expect(dialogTitle(page)).toHaveText('Use the server version?');
      await expect(page.locator('.dialog [name=keep]')).not.toBeChecked();
      await dialogSubmit(page).click();
      await expect(page.locator('#toast')).toContainText('The server version was kept');
      await expect(page.locator('.sync-empty')).toBeVisible();
      await closeSyncPanel(page);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle');
      expect(await raw(path)).toContain('Server edit made meanwhile.');
      await expect.poll(async () => (await copiesOf(stem)).length).toBe(0);
      // Moved to the trash, not destroyed.
      expect(await trashText()).toContain(stem);
    });

    test('conflict dialog, use remote with "keep my text as a new note": the copy stays', async ({ page, context }) => {
      const stem = `${P}ee-remote-keep`;
      const path = await makeEditConflict(page, context, stem);
      await reviewConflict(page);
      await page.locator('.dialog button[data-action="use-remote"]').click();
      await page.locator('.dialog [name=keep]').check();
      await dialogSubmit(page).click();
      await expect(page.locator('.sync-empty')).toBeVisible();
      await closeSyncPanel(page);
      expect(await raw(path)).toContain('Server edit made meanwhile.');
      const copies = await copiesOf(stem);
      expect(copies).toHaveLength(1);
      expect(await raw(copies[0].path)).toContain('Local offline edit.');
    });

    test('delete-edit conflict, delete anyway: the changed note is deleted after a confirmation (trash)', async ({ page, context }) => {
      const stem = `${P}de-anyway`;
      const path = await makeDeleteConflict(page, context, stem);
      expect(await raw(path)).toContain('Server edit made meanwhile.'); // not deleted behind the user's back
      await reviewConflict(page);
      await expect(dialogTitle(page)).toHaveText('Deleted here, changed on the server');
      await expect(page.locator('.dialog .sync-pane-text')).toHaveCount(1); // only the server's version
      await page.locator('.dialog button[data-action="delete-anyway"]').click();
      await expect(dialogTitle(page)).toHaveText('Delete this note?');
      await dialogSubmit(page).click();
      await expect(page.locator('#toast')).toContainText('The note was deleted');
      await closeSyncPanel(page);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle');
      await expect.poll(() => raw(path)).toBeNull();
      expect(await trashText()).toContain(stem);
    });

    test('delete-edit conflict, keep note (the default): the note stays and the entry is cleared', async ({ page, context }) => {
      const stem = `${P}de-keep`;
      const path = await makeDeleteConflict(page, context, stem);
      await reviewConflict(page);
      await dialogSubmit(page).click(); // "Keep note"
      await expect(page.locator('#toast')).toContainText('The note was kept');
      await expect(page.locator('.sync-empty')).toBeVisible();
      await closeSyncPanel(page);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle');
      expect(await raw(path)).toContain('Server edit made meanwhile.');
      await expect(node(page, path)).toHaveCount(1);
    });

    // --- two tabs ----------------------------------------------------------

    test('two tabs: only one replays the queue and both end up consistent', async ({ page, context }) => {
      const stem = `${P}two-tabs`;
      const path = `${stem}.md`;
      await put(path, note(stem, 'Server original.'));
      await openApp(page);
      await warm(page, path, 'Server original.');
      const other = await context.newPage();
      await other.addInitScript(() => {
        localStorage.setItem('nr.editorPref', 'textarea');
        localStorage.setItem('nr.helpSeen', '1');
      });
      await other.goto(BASE);
      await waitForTree(other);

      const sent = [];
      context.on('request', (r) => {
        if (r.method() === 'PUT' && r.url().includes(`/note?path=${stem}.md`)) sent.push(r.headers()['idempotency-key']);
      });
      await goOffline(context);
      await editAndSave(page, body(stem, 'Written in the first tab.'), 'Saved on this device');
      await expect.poll(() => outbox(other)).toHaveLength(1); // the same store, seen from the other tab

      await goOnline(context);
      for (const p of [page, other]) {
        await expect(p.locator('#sync-status')).toHaveAttribute('data-kind', 'idle', { timeout: 15000 });
        await expect.poll(() => outbox(p)).toEqual([]);
        await expect(p.locator('#tree .node.unsynced')).toHaveCount(0);
      }
      await expect.poll(() => raw(path)).toContain('Written in the first tab.');
      expect(sent).toHaveLength(1); // one replay, not one per tab
      // The other tab shows what the server has now.
      await openNote(other, path);
      await expect(other.locator('#note')).toContainText('Written in the first tab.');
      await other.close();
    });

    // --- expired session ----------------------------------------------------

    // Login mode (real server): the app's own sign-in form takes the refused
    // replay, holds it, and sends it once the user is signed in again.
    test('login mode, session expired while offline: the sign-in form asks, the outbox stays intact, and after signing in it syncs', async ({ page, context }) => {
      const stem = `${P}expired`;
      const path = `${stem}.md`;
      await putLogin(path, note(stem, 'Server original.'));
      await signedInContext(context);
      await openApp(page, { base: LOGIN_BASE });
      await warm(page, path, 'Server original.');
      await goOffline(context);
      await editAndSave(page, body(stem, 'Written before the session ended.'), 'Saved on this device');
      await expect.poll(() => outbox(page)).toHaveLength(1);

      await context.clearCookies(); // the server no longer knows this browser
      await goOnline(context);
      await expect(page.locator('#login-modal')).toBeVisible({ timeout: 15000 });
      // Nothing was lost or sent: the change is still queued (being sent, behind the form).
      expect((await outbox(page)).map((o) => o.type)).toEqual(['update']);
      await page.fill('#login-user', USER);
      await page.fill('#login-pass', PASS);
      await page.click('#login-submit');
      await expect(page.locator('#login-modal')).toBeHidden();
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle', { timeout: 15000 });
      await expect.poll(() => outbox(page)).toEqual([]);
      const cookie = `nr_session=${await loginSession()}`;
      const r = await fetch(`${LOGIN_BASE}/n/${SLUG}/raw?path=${encodeURIComponent(path)}`, { headers: { Cookie: cookie } });
      expect(await r.text()).toContain('Written before the session ended.');
    });

    // Behind a forward-auth proxy the server never sees the refusal: the proxy
    // answers the replayed write with its own login page. The e2e server has no
    // proxy mode, so the proxy is played by `page.route` (the same answers a
    // proxy gives: its HTML login page, or a 401 that is not the API's JSON).
    for (const [how, answer] of [
      ['an HTML login page', { status: 200, contentType: 'text/html', body: '<html><body>Please sign in</body></html>' }],
      ['a 401 that is not the API\'s', { status: 401, contentType: 'text/plain', body: 'unauthorized' }],
      ['a 302 to a login host', { status: 302, headers: { Location: 'https://login.example.invalid/sign-in' }, body: '' }],
    ]) {
      test(`proxy session expired while offline (${how}): "sign in to sync", the outbox is intact, and after signing in it syncs`, async ({ page, context }) => {
        const stem = `${P}proxy-${how.startsWith('an HTML') ? 'html' : how.startsWith('a 302') ? '302' : '401'}`;
        const path = `${stem}.md`;
        await put(path, note(stem, 'Server original.'));
        await openApp(page);
        await warm(page, path, 'Server original.');
        const wall = (route) => (route.request().method() === 'PUT' ? route.fulfill(answer) : route.fallback());
        const url = new RegExp(`/n/${SLUG}/note\\?path=${stem}\\.md`);
        await page.route(url, wall);
        await goOffline(context);
        await editAndSave(page, body(stem, 'Written before the session ended.'), 'Saved on this device');

        await goOnline(context);
        await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'needs-sign-in', { timeout: 15000 });
        await expect(page.locator('#sync-status-label')).toHaveText('Sign in to sync');
        await expect(page.locator('#sync-signin')).toBeVisible();
        // Nothing was lost or sent: the operation waits as it was.
        expect(await outbox(page)).toEqual([{ type: 'update', state: 'pending', path, newPath: undefined }]);
        expect(await raw(path)).toContain('Server original.');

        // The user signs in (elsewhere, in the proxy) and comes back to this tab.
        await page.unroute(url, wall);
        await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
        await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle', { timeout: 15000 });
        await expect.poll(() => outbox(page)).toEqual([]);
        await expect.poll(() => raw(path)).toContain('Written before the session ended.');
      });
    }

    // --- protected notebooks -------------------------------------------------

    async function expectRefusedOffline(page, context, slug, path) {
      await goOffline(context);
      // The notice speaks for a whole notebook; a single locked note only disables its own editing.
      if (slug === ENC_SLUG) await expect(page.locator('#netstatus')).toContainText('Offline: read-only');
      await expect(page.locator('#editbtn')).toBeDisabled();
      await page.keyboard.press('e');
      await expect(page.locator('#toast')).toContainText('locked or encrypted');
      await expect(page.locator('#editor')).toBeHidden();
      // Nothing was stored on this device and nothing waits to be sent.
      expect(await outbox(page)).toEqual([]);
      expect((await readStore(page, 'notes')).filter((n) => n.slug === slug && (n.path === path || slug === ENC_SLUG))).toEqual([]);
      expect((await readStore(page, 'tree')).filter((t) => t.slug === ENC_SLUG)).toEqual([]);
    }

    test('an encrypted notebook refuses offline edits and nothing of it is stored locally', async ({ page, context }) => {
      await ensureEncrypted();
      await openApp(page, { slug: ENC_SLUG });
      await openNote(page, 'enc-note.md');
      await expect(page.locator('#note')).toContainText('Encrypted body.');
      await expectRefusedOffline(page, context, ENC_SLUG, 'enc-note.md');
    });

    test('a note behind a content lock refuses offline edits and nothing of it is stored locally', async ({ page, context }) => {
      const stem = `${P}locked`;
      const path = `${stem}.md`;
      await put(path, note(stem, 'Behind a lock.'));
      await openApp(page);
      const lockApi = (fn, ...args) => page.evaluate(([name, a]) => import('/lib/notes-api.js').then((api) => api[name](...a)), [fn, args]);
      await lockApi('setLock', SLUG, path, 'note', 'opensesame');
      await lockApi('unlock', SLUG, path, 'opensesame', 'note');
      await page.reload();
      await waitForTree(page);
      await openNote(page, path);
      await expect(page.locator('#note')).toContainText('Behind a lock.');
      await expectRefusedOffline(page, context, SLUG, path);
    });

    // --- rename and delete -----------------------------------------------------

    test('rename and delete done offline replay in order: the server shows the rename and the trashed note', async ({ page, context }) => {
      const oldStem = `${P}ren-old`;
      const newStem = `${P}ren-new`;
      const delStem = `${P}del-me`;
      await put(`${oldStem}.md`, note(oldStem, 'To be renamed.'));
      await put(`${delStem}.md`, note(delStem, 'To be deleted.'));
      await openApp(page);
      await warm(page, `${oldStem}.md`, 'To be renamed.');
      await warm(page, `${delStem}.md`, 'To be deleted.');
      await goOffline(context);

      await rowMenu(page, `${oldStem}.md`, 'Rename…');
      await fillDialog(page, { name: newStem });
      await expect(node(page, `${newStem}.md`)).toHaveCount(1);
      await expect(node(page, `${oldStem}.md`)).toHaveCount(0);
      await rowMenu(page, `${delStem}.md`, 'Delete note');
      await fillDialog(page, {});
      await expect(node(page, `${delStem}.md`)).toHaveCount(0);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'pending');
      // A sidebar rename carries the title and heading along: an update follows it.
      expect((await outbox(page)).map((o) => o.type)).toEqual(['rename', 'update', 'delete']);
      expect(await raw(`${oldStem}.md`)).not.toBeNull(); // nothing reached the server yet

      await goOnline(context);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle', { timeout: 15000 });
      await expect.poll(() => outbox(page)).toEqual([]);
      expect(await raw(`${newStem}.md`)).toContain('To be renamed.');
      expect(await raw(`${oldStem}.md`)).toBeNull();
      expect(await raw(`${delStem}.md`)).toBeNull();
      expect(await trashText()).toContain(delStem);
      await expect(node(page, `${newStem}.md`)).toHaveCount(1);
      await expect(node(page, `${delStem}.md`)).toHaveCount(0);
    });

    // --- pending-changes list: discard and retry ------------------------------------

    async function queueOfflineEdit(page, context, stem) {
      const path = `${stem}.md`;
      await put(path, note(stem, 'Server original.'));
      await openApp(page);
      await warm(page, path, 'Server original.');
      await goOffline(context);
      await editAndSave(page, body(stem, 'Local offline edit.'), 'Saved on this device');
      await expect.poll(() => outbox(page)).toHaveLength(1);
      return path;
    }
    const discardButton = (page) => page.locator('.sync-item[data-seq]').getByRole('button', { name: /^Discard/ });

    test('discard asks first (cancel keeps the change) and keeps the text as a new note by default', async ({ page, context }) => {
      const stem = `${P}discard-keep`;
      const path = await queueOfflineEdit(page, context, stem);
      await openSyncPanel(page);
      await discardButton(page).click();
      await expect(page.locator('.dialog h2')).toHaveText('Discard this change?');
      await expect(page.locator('.dialog [name=keep]')).toBeChecked(); // the default keeps the text
      await page.locator('.dialog button', { hasText: 'Cancel' }).click();
      await expect(page.locator('.dialog')).toHaveCount(0);
      expect(await outbox(page)).toHaveLength(1);
      await expect(page.locator('.sync-item[data-seq]')).toHaveCount(1);

      await discardButton(page).click();
      await dialogSubmit(page).click(); // Discard, with the default
      await expect(page.locator('#toast')).toContainText('Your text was saved as');
      // The update is gone and the new note waits (the list passes through both while it works).
      await expect(page.locator('.sync-item[data-seq] .sync-item-type')).toHaveText(['New note']);
      await expect(page.locator('.sync-item[data-seq]')).toContainText('(conflict ');
      await closeSyncPanel(page);

      await goOnline(context);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle', { timeout: 15000 });
      await expect.poll(() => outbox(page)).toEqual([]);
      expect(await raw(path)).toContain('Server original.'); // the discarded edit never went over the note
      const copies = await copiesOf(stem);
      expect(copies).toHaveLength(1);
      expect(await raw(copies[0].path)).toContain('Local offline edit.');
    });

    test('discard without keeping the text removes the change and sends nothing', async ({ page, context }) => {
      const stem = `${P}discard-drop`;
      const path = await queueOfflineEdit(page, context, stem);
      await openSyncPanel(page);
      await discardButton(page).click();
      await page.locator('.dialog [name=keep]').uncheck();
      await dialogSubmit(page).click();
      await expect(page.locator('.sync-empty')).toBeVisible();
      await closeSyncPanel(page);
      expect(await outbox(page)).toEqual([]);
      await goOnline(context);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle', { timeout: 15000 });
      expect(await raw(path)).toContain('Server original.');
      expect(await copiesOf(stem)).toHaveLength(0);
    });

    test('a refused change shows as failed in the list and Retry sends it once the cause is gone', async ({ page, context }) => {
      const stem = `${P}retry`;
      const path = `${stem}.md`;
      await put(path, note(stem, 'Server original.'));
      await openApp(page);
      await warm(page, path, 'Server original.');
      const refuse = (route) => (route.request().method() === 'PUT'
        ? route.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ error: 'refused for the test' }) })
        : route.fallback());
      await page.route(new RegExp(`/n/${SLUG}/note\\?path=${stem}\\.md`), refuse);
      await goOffline(context);
      await editAndSave(page, body(stem, 'Local offline edit.'), 'Saved on this device');
      await goOnline(context);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'error', { timeout: 15000 });
      await expect(page.locator('#sync-status-label')).toHaveText('1 failed');
      expect(await outbox(page)).toEqual([{ type: 'update', state: 'failed', path, newPath: undefined }]);

      await openSyncPanel(page);
      await expect(page.locator('.sync-item[data-seq]')).toContainText('Needs attention');
      await expect(page.locator('.sync-item[data-seq] .sync-item-error')).toContainText('HTTP 400');
      expect(await raw(path)).toContain('Server original.');

      await page.unroute(new RegExp(`/n/${SLUG}/note\\?path=${stem}\\.md`), refuse);
      await page.locator('.sync-item[data-seq]').getByRole('button', { name: /^Retry/ }).click();
      await expect(page.locator('.sync-empty')).toBeVisible({ timeout: 15000 });
      await closeSyncPanel(page);
      await expect(page.locator('#sync-status')).toHaveAttribute('data-kind', 'idle');
      await expect.poll(() => outbox(page)).toEqual([]);
      await expect.poll(() => raw(path)).toContain('Local offline edit.');
    });

    // --- the local view of the tree and the tags -----------------------------------

    test('after a reload offline the tree and the tags are drawn from the local store', async ({ page, context }) => {
      const tag = `${P}zebratag`;
      const folder = `${P}folder`;
      await put(`${folder}/inside.md`, note(`${P}inside`, 'In a folder.', [tag]));
      await put(`${P}top.md`, note(`${P}top`, 'At the top.', [tag]));
      await openApp(page);
      await warm(page, `${folder}/inside.md`, 'In a folder.');
      await warm(page, `${P}top.md`, 'At the top.');
      await expect(page.locator('#tags-list')).toContainText(`#${tag}`);

      // The service worker keeps its own copy of the tree and tags answers: drop those (the
      // notebook list and the notes stay), so only the local store can draw them after the reload.
      expect(await cachedStructure(page)).toBeGreaterThan(0);
      await dropCachedStructure(page);
      expect(await cachedStructure(page)).toBe(0);
      await goOffline(context);
      await page.reload();
      await waitForTree(page);
      await expect(page.locator('#netstatus')).toContainText('Offline');
      expect(await cachedStructure(page)).toBe(0); // nothing served them from the cache again
      await expect(node(page, folder)).toHaveCount(1);
      await expect(node(page, `${folder}/inside.md`)).toHaveCount(1);
      await expect(node(page, `${P}top.md`)).toHaveCount(1);
      await expect(page.locator('#tags-list')).toContainText(`#${tag}`);
      await expect(page.locator('#tags-list .tag-item', { hasText: `#${tag}` }).locator('.count')).toHaveText('2');
    });
  });
}
