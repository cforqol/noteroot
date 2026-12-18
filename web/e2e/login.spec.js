// E2E: single-user login mode (#88, ADR 0005) against the real server:
// sign-in form, wrong password, session cookie, an expired session in the
// middle of an edit, sign-out, and the brute-force throttle.
// Run with: npx playwright test --config web/playwright.config.js e2e/login.spec.js
// Requires `make build`.

import { test, expect } from '@playwright/test';
import { spawn, execFileSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18640;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'loginnb';
const USER = 'admin';
const PASS = 'correct horse battery';
const ROOT = join(import.meta.dirname, '..', '..');
const BIN = join(ROOT, 'bin/noteroot');
let serverProc = null;
let dataDir = null;

const login = (user, pass) => fetch(`${BASE}/api/v1/auth/login`, {
  method: 'POST',
  headers: { 'Content-Type': 'application/json', Origin: BASE },
  body: JSON.stringify({ username: user, password: pass }),
});

async function startServer() {
  const hash = execFileSync(BIN, ['hash-password'], { input: `${PASS}\n` }).toString().trim();
  serverProc = spawn(BIN, [], {
    env: {
      ...process.env,
      NOTEROOT_DATA_DIR: dataDir,
      NOTEROOT_LISTEN: `127.0.0.1:${PORT}`,
      NOTEROOT_AUTH_MODE: 'login',
      NOTEROOT_LOGIN_USER: USER,
      NOTEROOT_LOGIN_PASSWORD_HASH: hash,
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
      } catch { /* not up yet */ }
    }, 100);
  });
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-login-'));
  execFileSync(join(ROOT, 'scripts/new-notebook.sh'), [SLUG], { cwd: ROOT, env: { ...process.env, NOTEROOT_DATA_DIR: dataDir } });
  const vault = join(dataDir, 'notebooks', SLUG, 'vault');
  mkdirSync(vault, { recursive: true });
  writeFileSync(join(vault, 'essay.md'), '---\nid: 01ARZ3NDEKTSV4RRFFQ69G5FAV\n---\noriginal text\n');
  await startServer();
});

test.afterAll(() => {
  serverProc?.kill();
  rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
  });
});

// After signing in: wait for the notebook list, select ours, wait for its tree.
async function openNotebook(page) {
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
}

async function signInThroughForm(page, pass = PASS) {
  await expect(page.locator('#login-modal')).toBeVisible();
  await page.fill('#login-user', USER);
  await page.fill('#login-pass', pass);
  await page.click('#login-submit');
}

test('the API refuses everything without a session', async () => {
  for (const path of ['/api/v1/notebooks', `/n/${SLUG}/tree`, `/n/${SLUG}/raw?path=essay.md`]) {
    const r = await fetch(`${BASE}${path}`);
    expect(r.status, path).toBe(401);
  }
  // A forward-auth header is not an identity in login mode.
  const r = await fetch(`${BASE}/api/v1/notebooks`, { headers: { 'X-Auth-User': USER } });
  expect(r.status).toBe(401);
  expect((await fetch(`${BASE}/healthz`)).status).toBe(200);
});

test('the sign-in form: wrong password is refused, the right one loads the app, a reload stays signed in', async ({ page }) => {
  await page.goto(BASE);
  await signInThroughForm(page, 'not the password');
  await expect(page.locator('#login-error')).toHaveText('Wrong username or password.');
  await expect(page.locator('#login-modal')).toBeVisible();
  await expect(page.locator('#login-pass')).toHaveValue('');

  await page.fill('#login-pass', PASS);
  await page.click('#login-submit');
  await expect(page.locator('#login-modal')).toBeHidden();
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);

  const cookie = (await page.context().cookies()).find((c) => c.name === 'nr_session');
  expect(cookie).toMatchObject({ httpOnly: true, sameSite: 'Strict', path: '/' });
  expect(cookie.value.length).toBeGreaterThanOrEqual(32);
  // The page's own script cannot read the session.
  expect(await page.evaluate(() => document.cookie)).not.toContain('nr_session');

  await page.reload();
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await expect(page.locator('#login-modal')).toBeHidden();
});

test('a session that expires mid-edit: sign in again and the save goes through', async ({ page, context }) => {
  await page.goto(BASE);
  await signInThroughForm(page);
  await openNotebook(page);
  await page.locator('#tree [data-path="essay.md"]').click();
  await page.click('#editbtn');
  const ta = page.locator('#editbody');
  await ta.fill('typed before the session ended');

  await context.clearCookies(); // the server no longer knows this browser
  await page.click('#savebtn');
  await expect(page.locator('#login-modal')).toBeVisible();
  // What was typed is still there.
  await expect(ta).toHaveValue(/typed before the session ended\s*$/);

  await page.fill('#login-user', USER);
  await page.fill('#login-pass', PASS);
  await page.click('#login-submit');
  await expect(page.locator('#login-modal')).toBeHidden();
  await expect(page.locator('#savestate')).toHaveText('Saved.');

  const onDisk = readFileSync(join(dataDir, 'notebooks', SLUG, 'vault', 'essay.md'), 'utf8');
  expect(onDisk).toContain('typed before the session ended');
});

test('Sign out ends the session and the form comes back', async ({ page }) => {
  await page.goto(BASE);
  await signInThroughForm(page);
  await openNotebook(page);

  await page.click('#settingsbtn');
  await page.click('#settings-modal .settings-nav button[data-target="set-about"]');
  await expect(page.locator('#account-user')).toHaveText(USER);
  await page.click('#signout');
  await expect(page.locator('#login-modal')).toBeVisible();
  expect((await page.context().cookies()).find((c) => c.name === 'nr_session' && c.value)).toBeUndefined();
});

test('signing out in one tab drops the offline copies of the other and asks it to sign in again (#324)', async ({ context }) => {
  await context.addInitScript(() => localStorage.setItem('nr.helpSeen', '1'));
  const a = await context.newPage();
  await a.goto(BASE);
  await signInThroughForm(a);
  await openNotebook(a);
  const b = await context.newPage();
  await b.goto(BASE);
  await openNotebook(b);
  await b.locator('#tree [data-path="essay.md"]').click();
  await expect(b.locator('#note')).toContainText('essay');
  const copies = () => b.evaluate(() => new Promise((resolve) => {
    const r = indexedDB.open('noteroot-offline');
    r.onsuccess = () => {
      const g = r.result.transaction('notes').objectStore('notes').count();
      g.onsuccess = () => { r.result.close(); resolve(g.result); };
    };
  }));
  await expect.poll(copies).toBeGreaterThan(0);

  await a.click('#settingsbtn');
  await a.click('#settings-modal .settings-nav button[data-target="set-about"]');
  await a.click('#signout');

  await expect(b.locator('#login-modal')).toBeVisible();
  await expect.poll(copies).toBe(0);
  await a.close();
  await b.close();
});

test('an expired session removes the read copies but keeps what was typed and not synced (#346)', async ({ page, context }) => {
  await page.goto(BASE);
  await signInThroughForm(page);
  await openNotebook(page);
  await page.locator('#tree [data-path="essay.md"]').click();
  await expect(page.locator('#note')).toContainText('essay');
  const readCache = () => page.evaluate(async () => {
    const keys = await caches.keys();
    if (!keys.includes('noteroot-offline-v1')) return 0;
    return (await (await caches.open('noteroot-offline-v1')).keys()).length;
  });
  await expect.poll(readCache).toBeGreaterThan(0);
  const storedNotes = () => page.evaluate(() => new Promise((resolve) => {
    const r = indexedDB.open('noteroot-offline');
    r.onsuccess = () => {
      const g = r.result.transaction('notes').objectStore('notes').count();
      g.onsuccess = () => { r.result.close(); resolve(g.result); };
    };
  }));
  await expect.poll(storedNotes).toBeGreaterThan(0);

  await page.click('#editbtn');
  const ta = page.locator('#editbody');
  await ta.fill('typed before the session ended');
  await context.clearCookies(); // the session is gone
  await page.click('#savebtn');
  await expect(page.locator('#login-modal')).toBeVisible();

  await expect.poll(readCache).toBe(0);
  await expect.poll(storedNotes).toBe(0);
  await expect(ta).toHaveValue(/typed before the session ended\s*$/);
});

test('guessing the password is throttled, and the throttle holds against the right password', async () => {
  let last;
  for (let i = 0; i < 6; i += 1) last = await login(USER, `wrong guess number ${i}`);
  // The five-per-minute budget may already be partly spent by the tests
  // above (they share this address), so by the sixth guess it is certainly 429.
  expect(last.status).toBe(429);
  expect(Number(last.headers.get('retry-after'))).toBeGreaterThan(0);
  const ok = await login(USER, PASS);
  expect(ok.status).toBe(429);
});
