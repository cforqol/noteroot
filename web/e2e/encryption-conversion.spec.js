// E2E: the two encryption scenarios that need a conversion slow enough to
// observe (#184, follow-up to #173): E10 writes are paused while a conversion
// runs, E11 an interrupted enable run is resumed from Settings > Encryption.
// Run with: npx playwright test --config web/playwright.config.js e2e/encryption-conversion.spec.js
// Requires `make build`.
//
// No production change and no fixed sleeps: the notebook is seeded with
// enough notes that the real conversion (which since #192 also hides names
// and rewrites the git history) takes long enough to act on, and every wait
// polls the job status. If the machine is ever fast enough to finish before
// the test can act, the test fails with a message saying the seed is too small
// instead of passing vacuously.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync, mkdirSync, writeFileSync, readdirSync, readFileSync, statSync, existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18740;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'convnb';
const ROOT = join(import.meta.dirname, '..', '..');
const BIN = join(ROOT, 'bin/noteroot');
const PASSWORD = 'correct horse battery';
const MARK = 'CONVMARK';
const NOTES = 1500;
const FOLDERS = 30;

let serverProc = null;
let dataDir = null;

const nbDir = () => join(dataDir, 'notebooks', SLUG);
const noteName = (i) => `f${String(i % FOLDERS).padStart(2, '0')}/note-${String(i).padStart(4, '0')}.md`;
const noteBody = (i) => `# Note ${i}\n\n${MARK}-${i} ${'lorem ipsum dolor sit amet '.repeat(40)}\n`;

function startServer() {
  serverProc = spawn(BIN, [], {
    env: {
      ...process.env,
      NOTEROOT_DATA_DIR: dataDir,
      NOTEROOT_LISTEN: `127.0.0.1:${PORT}`,
      NOTEROOT_AUTH_MODE: 'none',
    },
    stdio: 'ignore',
  });
  return new Promise((resolve, reject) => {
    const timeout = setTimeout(() => reject(new Error('server start timeout')), 15000);
    const poll = setInterval(async () => {
      try {
        if ((await fetch(`${BASE}/healthz`)).ok) {
          clearInterval(poll);
          clearTimeout(timeout);
          resolve();
        }
      } catch { /* not ready */ }
    }, 100);
  });
}

// signal 'SIGKILL' simulates a crash: no shutdown hook runs.
async function stopServer(signal = 'SIGTERM') {
  if (!serverProc) return;
  const p = serverProc;
  serverProc = null;
  await new Promise((resolve) => {
    p.once('exit', resolve);
    p.kill(signal);
  });
}

const JSON_HEADERS = { 'Content-Type': 'application/json', 'X-CSRF-Token': '1' };
// A dropped connection names the call and its cause instead of a bare
// "fetch failed".
async function call(label, fn) {
  try {
    return await fn();
  } catch (e) {
    throw new Error(`${label}: ${e.message} (${e.cause?.code ?? e.cause?.message ?? 'no cause'})`, { cause: e });
  }
}
const post = (path, body) => call(`POST ${path}`, () => fetch(`${BASE}/n/${SLUG}/${path}`, { method: 'POST', headers: JSON_HEADERS, body: JSON.stringify(body ?? {}) }));
// A GET is safe to repeat, and must be: after the server was killed and
// restarted on the same port, fetch may reuse a pooled keep-alive socket the
// old process owned ("other side closed", UND_ERR_SOCKET).
async function getRetrying(label, url) {
  for (let attempt = 0; ; attempt++) {
    try {
      return await call(label, () => fetch(url));
    } catch (e) {
      if (attempt >= 5) throw e;
      await new Promise((r) => setTimeout(r, 200));
    }
  }
}
const getNote = (path) => getRetrying(`GET note ${path}`, `${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`);
const putNote = (path, body) => call(`PUT note ${path}`, () => fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
  method: 'PUT',
  headers: { 'Content-Type': 'text/markdown; charset=utf-8', 'X-CSRF-Token': '1' },
  body,
}));
// Same retry for the status read (also used while the server is busy).
async function status() {
  return (await getRetrying('GET encryption', `${BASE}/n/${SLUG}/encryption`)).json();
}

function filesUnder(dir) {
  const out = [];
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) out.push(...filesUnder(p));
    else out.push(p);
  }
  return out;
}
const notGit = (p) => !p.split('/').includes('.git');
// SQLite's -shm/-wal files may vanish between the listing and the read: skip them.
const readIfThere = (p) => { try { return readFileSync(p); } catch (e) { if (e.code === 'ENOENT') return Buffer.alloc(0); throw e; } };
const filesContaining = (dir, text) => filesUnder(dir).filter(notGit).filter((p) => readIfThere(p).includes(text));
const vaultFiles = () => filesUnder(join(nbDir(), 'vault')).filter(notGit).filter((p) => !p.endsWith('.nr-manifest'));
const blobFiles = () => filesUnder(join(nbDir(), '.notebook', 'resources'));

// Fresh notebook, seeded on disk (a single commit, so seeding is fast), plus
// attachments through the API. Each scenario gets its own.
async function freshNotebook() {
  await stopServer();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-conv-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  const vault = join(nbDir(), 'vault');
  for (let f = 0; f < FOLDERS; f++) mkdirSync(join(vault, `f${String(f).padStart(2, '0')}`));
  for (let i = 0; i < NOTES; i++) writeFileSync(join(vault, noteName(i)), noteBody(i));
  execSync('git add -A && git -c user.name=e2e -c user.email=e2e@example.invalid commit -q -m seed', { cwd: vault });
  await startServer();
  for (let i = 0; i < 3; i++) {
    const form = new FormData();
    form.append('file', new Blob([`attachment ${MARK}-A${i}`], { type: 'text/plain' }), `att${i}.txt`);
    const up = await call('POST resources', () => fetch(`${BASE}/n/${SLUG}/resources`, { method: 'POST', headers: { 'X-CSRF-Token': '1' }, body: form }));
    expect(up.ok, `attachment upload: ${up.status}`).toBe(true);
  }
  expect(vaultFiles().length).toBe(NOTES);
  expect(blobFiles().length).toBe(3);
}

async function waitJob(state = 'done') {
  await expect.poll(async () => (await status()).job?.state, { timeout: 120000, intervals: [100, 250, 500] }).toBe(state);
}

test.afterAll(async () => {
  await stopServer();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
  });
});

test.describe.configure({ mode: 'serial' });

test('E10: while a conversion runs a save is refused and changes nothing; afterwards it works', async () => {
  test.setTimeout(180000);
  await freshNotebook();

  const enable = await post('encryption/enable', { password: PASSWORD });
  expect(enable.status).toBe(202);

  // The job holds the notebook from the moment the request returns, so the
  // very next write is refused. Make sure the run really is still going.
  const refused = await putNote('during.md', `# During\n\n${MARK}-DURING\n`);
  const during = await status();
  expect(during.job?.state, 'the conversion finished before the test could act: the seed is too small').toBe('running');
  expect(refused.status).toBe(423);
  expect((await refused.json()).error).toContain('writes are paused');
  expect(refused.headers.get('retry-after')).toBeTruthy();

  await waitJob('done');
  // Nothing of the refused save reached the disk, in any form.
  expect(filesContaining(nbDir(), `${MARK}-DURING`)).toEqual([]);
  expect(vaultFiles().length).toBe(NOTES);
  // Every note is encrypted and nothing readable is left (names or content).
  expect(filesContaining(nbDir(), MARK)).toEqual([]);

  // After the job a save works, and the refused one was never partly applied.
  const missing = await getNote('during.md');
  expect(missing.status).toBe(404);
  const ok = await putNote('after.md', `# After\n\n${MARK}-AFTER\n`);
  expect(ok.status).toBeLessThan(300);
  const back = await getNote('after.md');
  expect(await back.text()).toContain(`${MARK}-AFTER`);
  expect(vaultFiles().length).toBe(NOTES + 1);
});

test('E11: an interrupted enable run shows the unfinished text and Resume…; a wrong password is refused; the right one finishes with nothing lost', async ({ page }) => {
  test.setTimeout(240000);
  await freshNotebook();

  const enable = await post('encryption/enable', { password: PASSWORD });
  expect(enable.status).toBe(202);
  // Crash the server part-way through the run.
  await expect.poll(async () => (await status()).job?.done ?? 0, { timeout: 60000, intervals: [10, 20, 50] }).toBeGreaterThan(0);
  const mid = await status();
  expect(mid.job?.state, 'the conversion finished before the test could interrupt it: the seed is too small').toBe('running');
  await stopServer('SIGKILL');
  await startServer();

  // After the restart the notebook is locked with an unfinished run recorded.
  const st = await status();
  expect(st.enabled).toBe(true);
  expect(st.pending).toBe('encrypt');
  expect(st.locked).toBe(true);

  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  // The notebook asks for its password on open; set that aside and go to Settings.
  const dlg = page.locator('.modal.dialog');
  await expect(dlg).toBeVisible();
  await dlg.locator('button', { hasText: 'Cancel' }).click();
  await page.locator('#settingsbtn').click();
  await page.locator('.settings-nav [data-target="set-encryption"]').click();
  await expect(page.locator('#encryption-info')).toContainText('unfinished encrypt run');
  await expect(page.locator('#encryption-resume')).toBeVisible();

  // A wrong password changes nothing.
  const before = vaultFiles().length;
  await page.locator('#encryption-resume').click();
  await dlg.locator('input[name="password"]').fill('definitely wrong');
  await dlg.locator('button[type="submit"]').click();
  await expect(page.locator('#toast')).toContainText('Wrong password.');
  expect((await status()).pending).toBe('encrypt');
  expect((await status()).job?.state ?? 'none').not.toBe('running');
  expect(vaultFiles().length).toBe(before);

  // The right one finishes the run.
  await page.locator('#encryption-resume').click();
  await dlg.locator('input[name="password"]').fill(PASSWORD);
  await dlg.locator('button[type="submit"]').click();
  await waitJob('done');
  const done = await status();
  expect(done.pending).toBe('');
  expect(done.locked).toBe(false);

  // Nothing lost or duplicated: every note and attachment is there once, and
  // none is readable on disk (content or name).
  expect(vaultFiles().length).toBe(NOTES);
  expect(blobFiles().length).toBe(3);
  expect(filesContaining(nbDir(), MARK)).toEqual([]);
  expect(filesUnder(nbDir()).filter(notGit).filter((p) => /note-\d{4}|\/f\d\d\//.test(p.slice(nbDir().length)))).toEqual([]);
  expect(existsSync(join(nbDir(), 'vault', 'f00'))).toBe(false);
  for (const i of [0, 1, NOTES / 2, NOTES - 1]) {
    const r = await getNote(noteName(i));
    expect(r.ok, `note ${i}`).toBe(true);
    expect(await r.text()).toContain(`${MARK}-${i} `);
  }
});
