// E2E: the scratchpad (#22) in a real browser against the real binary: N opens
// a scratchpad that creates nothing on the server, Save turns it into a normal
// note named after its heading (or a typed name), leaving asks Save / Discard,
// and Shift+N keeps the name-first dialog.
// Run with: npx playwright test --config web/playwright.config.js e2e/scratchpad.spec.js
// Requires `make build`.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync, existsSync, readFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18730;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'scratchnb';
const ROOT = join(import.meta.dirname, '..', '..');
let serverProc = null;
let dataDir = null;
const noteFile = (name) => join(dataDir, 'notebooks', SLUG, 'vault', name);

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-scratch-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  serverProc = spawn(join(ROOT, 'bin/noteroot'), [], {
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
  const r = await fetch(`${BASE}/n/${SLUG}/note?path=seed.md`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8', 'X-CSRF-Token': '1' },
    body: '# Seed\n\nexisting\n',
  });
  if (!r.ok) throw new Error(`seed: ${r.status}`);
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    if (!sessionStorage.getItem('nr.test-init')) {
      sessionStorage.setItem('nr.test-init', '1');
      localStorage.clear();
      localStorage.setItem('nr.editorPref', 'textarea');
      localStorage.setItem('nr.helpSeen', '1');
    }
  });
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.querySelectorAll('#tree .node').length > 0);
});

test.describe.configure({ mode: 'serial' });

const dlg = (page) => page.locator('.modal.dialog');

test('N opens a scratchpad: nothing is created, and an empty one leaves silently', async ({ page }) => {
  await page.locator('#tree [data-path="seed.md"]').click();
  await expect(page.locator('#note')).toContainText('existing');
  await page.locator('#note').click();
  await page.keyboard.press('n');
  await expect(page.locator('#editor')).toBeVisible();
  await expect(page.locator('#editbody')).toHaveValue('# ');
  await expect(page.locator('#lockstate')).toContainText('not saved');
  await expect(page.locator('#tree .node')).toHaveCount(1);
  await page.click('#closebtn');
  await expect(page.locator('#editor')).toBeHidden();
  await expect(dlg(page)).toHaveCount(0);
  await expect(page.locator('#tree .node')).toHaveCount(1);
});

test('Save names the note after its heading and continues editing it', async ({ page }) => {
  await page.keyboard.press('n');
  await page.locator('#editbody').fill('# Fresh idea\n\nfirst words');
  await page.click('#savebtn');
  await expect(dlg(page).locator('input[name="name"]')).toHaveValue('Fresh idea');
  await dlg(page).locator('button[type="submit"]').click();
  await expect(page.locator('#tree [data-path="Fresh idea.md"]')).toBeVisible();
  await expect(page.locator('#editor')).toBeVisible();
  await expect(page.locator('#lockstate')).not.toContainText('not saved');
  expect(readFileSync(noteFile('Fresh idea.md'), 'utf8')).toContain('first words');
  await page.click('#closebtn');
});

test('without a heading the typed name becomes the heading; Discard leaves nothing behind', async ({ page }) => {
  await page.keyboard.press('n');
  await page.locator('#editbody').fill('words with no heading');
  await page.click('#savebtn');
  await expect(dlg(page).locator('input[name="name"]')).toHaveValue('');
  await dlg(page).locator('input[name="name"]').fill('typed name');
  await dlg(page).locator('button[type="submit"]').click();
  await expect(page.locator('#tree [data-path="typed name.md"]')).toBeVisible();
  expect(readFileSync(noteFile('typed name.md'), 'utf8')).toContain('# typed name');
  await page.click('#closebtn');

  await page.locator('#note').click();
  await page.keyboard.press('n');
  await page.locator('#editbody').fill('# Throwaway\n\nnot kept');
  await page.click('#closebtn');
  await expect(dlg(page)).toContainText('Save this scratchpad?');
  await dlg(page).locator('button', { hasText: 'Discard' }).click();
  await expect(page.locator('#editor')).toBeHidden();
  expect(existsSync(noteFile('Throwaway.md'))).toBe(false);
});

test('Shift+N still opens the name-first dialog', async ({ page }) => {
  await page.locator('#tree [data-path="seed.md"]').click();
  await page.locator('#note').click();
  await page.keyboard.press('Shift+N');
  await expect(dlg(page).locator('input[name="name"]')).toBeVisible();
  await expect(page.locator('#editor')).toBeHidden();
  await dlg(page).locator('button', { hasText: 'Cancel' }).click();
});
