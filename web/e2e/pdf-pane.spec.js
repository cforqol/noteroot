// E2E: the PDF reader pane (#364): a PDF beside the note on a wide screen,
// below it on a phone, a resizable divider, the note stays editable, the
// layout and the open document are remembered. Run with:
// npx playwright test --config web/playwright.config.js e2e/pdf-pane.spec.js
// Requires `make build`.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18920;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'pdfnb';
const ROOT = join(import.meta.dirname, '..', '..');
const BIN = join(ROOT, 'bin/noteroot');
let serverProc = null;
let dataDir = null;
let pdfSrc = '';

async function put(path, body) {
  const r = await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
    body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-pdf-'));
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
  const up = await fetch(`${BASE}/n/${SLUG}/resources?filename=manual.pdf`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/pdf' },
    body: Buffer.from('%PDF-1.4\n%fake test fixture\n'),
  });
  if (!up.ok) throw new Error(`seed pdf: ${up.status}`);
  const { sha } = await up.json();
  pdfSrc = `/n/${SLUG}/resources/${sha}`;
  await put('docs.md', `# Docs\n\nRead [manual.pdf](${pdfSrc}) now.\n`);
  await put('plain.md', '# Plain\n\nNo documents here.\n');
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

async function openDocs(page) {
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
  if (await page.locator('#sidebar').isVisible() === false) await page.click('#menubtn').catch(() => {});
  await page.locator('#tree [data-path="docs.md"]').click();
  await expect(page.locator('#note')).toContainText('Read');
}

test('a PDF opens beside the note on a wide screen and the note stays editable', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openDocs(page);
  await page.locator('#note .embed-pdf-open').click();
  const pane = page.locator('#pdf-pane');
  await expect(pane).toBeVisible();
  await expect(page.locator('#pdf-frame')).toHaveAttribute('src', pdfSrc);
  const [n, p] = await Promise.all([page.locator('#note').boundingBox(), pane.boundingBox()]);
  expect(p.x).toBeGreaterThanOrEqual(n.x + n.width - 2);
  expect(Math.abs(p.height - n.height)).toBeLessThan(80);

  // the note stays editable beside the open PDF
  await page.click('#editbtn');
  await expect(page.locator('#editbody')).toBeVisible();
  await page.locator('#editbody').press('Control+End');
  await page.locator('#editbody').pressSequentially('\nedited beside the pdf');
  await expect(page.locator('#savestate')).toHaveText('Saved.', { timeout: 15000 });
  await expect(pane).toBeVisible();
  await page.click('#closebtn');
});

test('the divider resizes the pane by keyboard and by drag, and the document comes back after a reload', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openDocs(page);
  await page.locator('#note .embed-pdf-open').click();
  const pane = page.locator('#pdf-pane');
  const before = (await pane.boundingBox()).width;
  await page.locator('#pdf-divider').focus();
  await page.keyboard.press('ArrowLeft');
  await page.keyboard.press('ArrowLeft');
  const grown = (await pane.boundingBox()).width;
  expect(grown).toBeGreaterThan(before + 40);

  const d = await page.locator('#pdf-divider').boundingBox();
  await page.mouse.move(d.x + d.width / 2, d.y + 200);
  await page.mouse.down();
  await page.mouse.move(d.x + d.width / 2 + 300, d.y + 200, { steps: 5 });
  await page.mouse.up();
  const dragged = (await pane.boundingBox()).width;
  expect(dragged).toBeLessThan(grown - 100);

  await page.reload();
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await expect(page.locator('#pdf-frame')).toHaveAttribute('src', pdfSrc, { timeout: 15000 });
  const after = (await page.locator('#pdf-pane').boundingBox()).width;
  expect(Math.abs(after - dragged)).toBeLessThan(6);

  await page.click('#pdf-close');
  await expect(page.locator('#pdf-pane')).toBeHidden();
  await page.reload();
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await expect(page.locator('#pdf-pane')).toBeHidden();
});

test('on a phone the PDF sits below the note with a horizontal divider', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await openDocs(page);
  await page.locator('#note .embed-pdf-open').click();
  const pane = page.locator('#pdf-pane');
  await expect(pane).toBeVisible();
  const [n, p] = await Promise.all([page.locator('#note').boundingBox(), pane.boundingBox()]);
  expect(p.y).toBeGreaterThanOrEqual(n.y + n.height - 2);
  expect(p.width).toBeGreaterThan(300);
  await expect(page.locator('#pdf-divider')).toHaveAttribute('aria-orientation', 'horizontal');
  const before = (await pane.boundingBox()).height;
  await page.locator('#pdf-divider').focus();
  await page.keyboard.press('ArrowUp');
  expect((await pane.boundingBox()).height).toBeGreaterThan(before + 20);
});

test('opening the second pane closes the PDF reader', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openDocs(page);
  await page.locator('#note .embed-pdf-open').click();
  await expect(page.locator('#pdf-pane')).toBeVisible();
  await page.click('#splitbtn');
  await expect(page.locator('#pdf-pane')).toBeHidden();
  await expect(page.locator('#split-pane')).toBeVisible();
});

// Locking is the last test: it leaves the notebook locked for the others.
test('locking the notebook closes the PDF and it returns only after the unlock', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openDocs(page);
  await page.locator('#note .embed-pdf-open').click();
  await expect(page.locator('#pdf-pane')).toBeVisible();

  await page.click('#settingsbtn');
  await page.click('#settings-modal .settings-nav button[data-target="set-lock"]');
  await page.locator('#lock-notebook').click();
  const dlg = page.locator('.modal.dialog');
  await dlg.locator('input[name="password"]').fill('pdfpw');
  await dlg.locator('input[name="confirm"]').fill('pdfpw');
  await dlg.locator('button[type="submit"]').click();
  await expect(page.locator('#lock-notebook-info')).toContainText(/Locked/);
  await expect(page.locator('#pdf-pane')).toBeHidden();

  // a fresh session: the notebook is locked, so the remembered PDF stays away
  await page.context().clearCookies();
  await page.reload();
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await expect(page.locator('#tree-unlock-btn')).toBeVisible();
  await page.waitForTimeout(500);
  await expect(page.locator('#pdf-pane')).toBeHidden();
  await expect(page.locator('#pdf-frame')).not.toHaveAttribute('src', /.+/);

  await page.locator('#tree-unlock-btn').click();
  const unlock = page.locator('.modal.dialog');
  await unlock.locator('input[name="password"]').fill('pdfpw');
  await unlock.locator('button[type="submit"]').click();
  await expect(page.locator('#pdf-frame')).toHaveAttribute('src', pdfSrc, { timeout: 15000 });
});
