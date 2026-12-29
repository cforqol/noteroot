// E2E (#389): in the plain editor one Undo after an autosave removes the typed
// text. The header restamp (`updated:`) the save applies must not be a
// separate undo step the user has to click through first.
// Run with: npx playwright test --config web/playwright.config.js e2e/undo-after-autosave.spec.js
// Requires `go build -o bin/noteroot ./cmd/noteroot` (assets are embedded).

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18995;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'undonb';
const ROOT = join(import.meta.dirname, '..', '..');
const SEED = '---\nid: 20200101-aaaa\ncreated: 2020-01-01 10:00\nupdated: 2020-01-01 10:00\n---\n\n# Undo\n\nbody\n';
let serverProc = null;
let dataDir = null;

async function put(path, body) {
  const r = await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8', 'X-CSRF-Token': '1' },
    body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-undo-'));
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
  for (const n of ['key', 'button', 'redo']) await put(`${n}.md`, SEED);
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
    localStorage.setItem('nr.autosave', '1000');
  });
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.querySelectorAll('#tree .node').length > 0);
});

// Open the note, type at the end and wait until the autosave restamped it.
async function typeAndAutosave(page, name) {
  await page.locator(`#tree [data-path="${name}.md"]`).click();
  await page.locator('#editbtn').click();
  const ta = page.locator('#editbody');
  await ta.click();
  await page.keyboard.press('Control+End');
  await page.keyboard.type('TYPED');
  await expect(ta).not.toHaveValue(/updated: 2020-01-01 10:00/, { timeout: 8000 });
  await expect(ta).toHaveValue(/body\nTYPED/);
  await expect(page.locator('#savestate')).toContainText('Saved');
  return ta;
}

test('one Ctrl+Z after an autosave removes the typed text', async ({ page }) => {
  const ta = await typeAndAutosave(page, 'key');
  await page.keyboard.press('Control+z');
  await expect(ta).not.toHaveValue(/TYPED/);
  await expect(ta).toHaveValue(/# Undo\n\nbody\n/);
});

test('one click on Undo after an autosave removes the typed text', async ({ page }) => {
  const ta = await typeAndAutosave(page, 'button');
  await page.locator('#undobtn').click();
  await expect(ta).not.toHaveValue(/TYPED/);
});

test('Redo after that undo restores the typed text', async ({ page }) => {
  const ta = await typeAndAutosave(page, 'redo');
  await page.locator('#undobtn').click();
  await expect(ta).not.toHaveValue(/TYPED/);
  await page.locator('#redobtn').click();
  await expect(ta).toHaveValue(/body\nTYPED/);
});
