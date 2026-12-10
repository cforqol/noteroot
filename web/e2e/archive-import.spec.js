// E2E: importing a notes archive from another app (#140) through the
// Import… button: pick a folder, preview, confirm, notes and attachments land.
// Run with: npx playwright test --config web/playwright.config.js e2e/archive-import.spec.js
// Requires `make build` and the `zip` command.

import { test, expect } from '@playwright/test';
import { spawn, execSync, execFileSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, writeFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18630;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'archivenb';
const SLUG2 = 'sidebarnb';
const SLUG3 = 'roundtripnb';
const ROOT = join(import.meta.dirname, '..', '..');
const PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
let serverProc = null;
let dataDir = null;
let workDir = null;
let zipPath = null;

async function source(path) {
  const r = await fetch(`${BASE}/n/${SLUG}/raw?path=${encodeURIComponent(path)}`);
  return r.text();
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-archive-'));
  workDir = mkdtempSync(join(tmpdir(), 'nr-e2e-archive-src-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  for (const extra of [SLUG2, SLUG3]) {
    execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${extra}`, { cwd: ROOT });
  }

  // The archive: one markdown note, one html note, an image in a folder
  // with an arbitrary name, and a link to a file that is not in the archive.
  const src = join(workDir, 'src');
  mkdirSync(join(src, 'Trip', 'my-pictures'), { recursive: true });
  writeFileSync(join(src, 'Trip', 'plan.md'),
    '# Plan\n\n![map](my-pictures/map.png)\n\n![gone](my-pictures/missing.png)\n');
  writeFileSync(join(src, 'Trip', 'todo.html'), '<p>pack bags</p>\n');
  writeFileSync(join(src, 'Trip', 'my-pictures', 'map.png'), PNG);
  zipPath = join(workDir, 'trip.zip');
  execFileSync('zip', ['-qr', zipPath, 'Trip'], { cwd: src });

  serverProc = spawn(join(ROOT, 'bin/noteroot'), [], {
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
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
  if (workDir) rmSync(workDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
  });
});

test('a zip from another app imports after a preview, with attachments uploaded', async ({ page }) => {
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');

  await page.locator('#import-file').setInputFiles(zipPath);

  const dialog = page.locator('.dialog');
  await expect(dialog).toContainText('Import trip.zip');
  await dialog.getByRole('button', { name: 'Preview' }).click();

  await expect(dialog).toContainText('Nothing has changed yet');
  await expect(dialog).toContainText('2 new notes, 1 attachment to add, 1 link skipped');
  // Nothing is written until the user confirms.
  expect((await fetch(`${BASE}/n/${SLUG}/raw?path=${encodeURIComponent('Trip/plan.md')}`)).status).toBe(404);

  await dialog.getByRole('button', { name: 'Import', exact: true }).click();
  await expect(page.locator('.dialog')).toContainText('Import complete');
  await expect(page.locator('.dialog')).toContainText('2 new notes, 1 attachment added, 1 link skipped');
  await page.getByRole('button', { name: 'Done' }).click();

  const plan = await source('Trip/plan.md');
  expect(plan).toMatch(/!\[map\]\(\/n\/archivenb\/resources\/[0-9a-f]+\)/);
  expect(plan).toContain('![gone](my-pictures/missing.png)');
  expect(await source('Trip/todo.md')).toMatch(/# todo\s+<p>pack bags<\/p>/);
});

test('the endpoint refuses a file that is not an archive with 415', async () => {
  const r = await fetch(`${BASE}/n/${SLUG}/import/archive?name=x.zip`, {
    method: 'POST', headers: { 'Content-Type': 'application/octet-stream' }, body: Buffer.from('not an archive'),
  });
  expect(r.status).toBe(415);
});

async function openNotebook(page, slug) {
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', slug);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
}

async function pickViaSidebar(page, file) {
  await page.click('#new-more');
  const [chooser] = await Promise.all([
    page.waitForEvent('filechooser'),
    page.locator('.ctx-menu .ctx-item', { hasText: 'Import file…' }).click(),
  ]);
  await chooser.setFiles(file);
}

test('sidebar "Import file…" accepts a zip, previews it and imports notes with attachments (#191)', async ({ page }) => {
  await openNotebook(page, SLUG2);
  await pickViaSidebar(page, zipPath);
  const dialog = page.locator('.dialog');
  await expect(dialog).toContainText('Import trip.zip');
  await dialog.getByRole('button', { name: 'Preview' }).click();
  await dialog.getByRole('button', { name: 'Import', exact: true }).click();
  await expect(page.locator('.dialog')).toContainText('Import complete');
  await page.getByRole('button', { name: 'Done' }).click();
  const plan = await (await fetch(`${BASE}/n/${SLUG2}/raw?path=${encodeURIComponent('Trip/plan.md')}`)).text();
  expect(plan).toMatch(new RegExp(`!\\[map\\]\\(/n/${SLUG2}/resources/[0-9a-f]{64}\\)`));
});

test('sidebar import refuses an unsupported file with a visible message (#191)', async ({ page }) => {
  await openNotebook(page, SLUG2);
  const bad = join(workDir, 'photo.png');
  writeFileSync(bad, PNG);
  await pickViaSidebar(page, bad);
  await expect(page.locator('.toast')).toContainText('Import accepts .zip');
});

test('a zip downloaded with attachments re-imports with filename, type and links intact (#190, #191)', async ({ page }) => {
  // Source notebook: one note linking an uploaded image.
  const up = await fetch(`${BASE}/n/${SLUG}/resources?filename=cat.png`, {
    method: 'POST', headers: { 'Content-Type': 'image/png' }, body: PNG,
  });
  const { sha } = await up.json();
  await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent('Pets/cat.md')}`, {
    method: 'PUT', headers: { 'Content-Type': 'text/markdown' },
    body: `# Cat\n\n![cat](/n/${SLUG}/resources/${sha})\n`,
  });
  const exp = await fetch(`${BASE}/n/${SLUG}/export/selection?path=${encodeURIComponent('Pets/cat.md')}&attachments=1`);
  expect(exp.status).toBe(200);
  const exported = join(workDir, 'pets.zip');
  writeFileSync(exported, Buffer.from(await exp.arrayBuffer()));
  // The image sits in the zip at exactly the path the note links to.
  const listing = execFileSync('unzip', ['-Z1', exported]).toString().split('\n');
  expect(listing).toContain(`n/${SLUG}/resources/${sha}`);

  await openNotebook(page, SLUG3);
  await pickViaSidebar(page, exported);
  const dialog = page.locator('.dialog');
  await dialog.getByRole('button', { name: 'Preview' }).click();
  await dialog.getByRole('button', { name: 'Import', exact: true }).click();
  await expect(page.locator('.dialog')).toContainText('Import complete');
  await page.getByRole('button', { name: 'Done' }).click();

  const list = await (await fetch(`${BASE}/n/${SLUG3}/resources?state=committed`)).json();
  const entry = list.resources.find((r) => r.Filename === 'cat.png');
  expect(entry?.MIME).toBe('image/png');
  const note = await (await fetch(`${BASE}/n/${SLUG3}/raw?path=${encodeURIComponent('Pets/cat.md')}`)).text();
  expect(note).toContain(`/n/${SLUG3}/resources/${entry.SHA}`);
});
