// E2E: voice recordings (#94, ADR 0014): Attach → Record voice… and New note → Voice note, with
// Chromium's fake microphone. Nothing is uploaded before Save or Insert, a denied microphone sends
// nothing, and the stored recording is served as audio with nosniff. Run with:
// npx playwright test --config web/playwright.config.js e2e/voice.spec.js
// Requires `go build -o bin/noteroot ./cmd/noteroot`.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18990;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'voicenb';
const ROOT = join(import.meta.dirname, '..', '..');
const BIN = join(ROOT, 'bin/noteroot');
let serverProc = null;
let dataDir = null;

test.use({
  launchOptions: { args: ['--use-fake-ui-for-media-stream', '--use-fake-device-for-media-stream'] },
  permissions: ['microphone'],
});

async function put(path, body) {
  const r = await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
    body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-voice-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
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
  await put('talk.md', '# Talk\n\nRecording below:\n');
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

async function openNotebook(page) {
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
}

const dialog = (page) => page.locator('.modal.dialog[aria-label]').first();
const btn = (page, name) => dialog(page).getByRole('button', { name, exact: true });

async function recordTwoSeconds(page) {
  await btn(page, 'Record').click();
  await expect(dialog(page).locator('.rec-badge')).toHaveText('Recording');
  await page.waitForTimeout(1200);
  await btn(page, 'Pause').click();
  await expect(dialog(page).locator('.rec-badge')).toHaveText('Paused');
  await btn(page, 'Resume').click();
  await page.waitForTimeout(900);
  await btn(page, 'Stop').click();
  await expect(dialog(page).locator('.rec-preview')).toBeVisible();
}

test('record, preview, discard, then Insert in an open note', async ({ page }) => {
  const posts = [];
  page.on('request', (r) => { if (r.method() === 'POST' && r.url().includes('resources?filename=')) posts.push(r.url()); });
  await openNotebook(page);
  await page.locator('#tree [data-path="talk.md"]').click();
  await expect(page.locator('#note')).toContainText('Recording below:');
  await page.click('#editbtn');
  await expect(page.locator('#editormode')).toHaveText('plain text');
  await page.locator('#editbody').press('Control+End');

  await page.click('#attachbtn');
  await page.locator('.ctx-menu .ctx-item', { hasText: 'Record voice' }).click();
  await recordTwoSeconds(page);
  expect(posts).toHaveLength(0); // nothing leaves the device before Insert

  // Discard asks, then returns to the start
  await btn(page, 'Discard').click();
  await page.locator('.modal.dialog button.danger').click();
  await expect(btn(page, 'Record')).toBeVisible();
  expect(posts).toHaveLength(0);

  await recordTwoSeconds(page);
  await btn(page, 'Insert').click();
  await expect(page.locator('.modal.dialog')).toHaveCount(0);
  const text = await page.locator('#editbody').inputValue();
  const m = /\[Voice recording \d{2}:\d{2}\]\(\/n\/voicenb\/resources\/([a-f0-9]{64})\)/.exec(text);
  expect(m).not.toBeNull();
  expect(posts).toHaveLength(1);

  const res = await fetch(`${BASE}/n/${SLUG}/resources/${m[1]}`);
  expect(res.status).toBe(200);
  expect(res.headers.get('content-type')).toMatch(/^audio\//);
  expect(res.headers.get('x-content-type-options')).toBe('nosniff');
  expect(res.headers.get('permissions-policy')).toBe('microphone=(self), camera=(), geolocation=()');
});

test('a new voice note holds a heading and a player', async ({ page }) => {
  await openNotebook(page);
  await page.click('#new-more');
  await page.locator('.ctx-menu .ctx-item', { hasText: 'Voice note' }).click();
  await recordTwoSeconds(page);
  await dialog(page).locator('input[name="name"]').fill('standup');
  await btn(page, 'Save').click();
  await expect(page.locator('.modal.dialog')).toHaveCount(0);
  await expect(page.locator('#note audio')).toHaveCount(1);
  await expect(page.locator('#note h1')).toContainText('standup');
});

test('a blocked microphone shows a message and uploads nothing', async ({ browser }) => {
  const ctx = await browser.newContext({ permissions: [] });
  const page = await ctx.newPage();
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
    navigator.mediaDevices.getUserMedia = () => Promise.reject(new DOMException('no', 'NotAllowedError'));
  });
  const posts = [];
  page.on('request', (r) => { if (r.method() === 'POST') posts.push(r.url()); });
  await openNotebook(page);
  await page.click('#new-more');
  await page.locator('.ctx-menu .ctx-item', { hasText: 'Voice note' }).click();
  await btn(page, 'Record').click();
  await expect(dialog(page).locator('.dialog-error')).toContainText('blocked');
  expect(posts.filter((u) => u.includes('/resources'))).toHaveLength(0);
  await ctx.close();
});

test('offline: Save offers Download, queues nothing, and saves when back online', async ({ page, context }) => {
  await openNotebook(page);
  await page.click('#new-more');
  await page.locator('.ctx-menu .ctx-item', { hasText: 'Voice note' }).click();
  await recordTwoSeconds(page);
  await context.setOffline(true);
  await btn(page, 'Save').click();
  await expect(dialog(page).locator('.dialog-error')).toContainText('offline');
  await expect(dialog(page).getByRole('link', { name: 'Download' })).toBeVisible();
  // back online: the open dialog saves the take by itself
  await context.setOffline(false);
  await expect(page.locator('.modal.dialog')).toHaveCount(0);
  await expect(page.locator('#note audio')).toHaveCount(1);
});
