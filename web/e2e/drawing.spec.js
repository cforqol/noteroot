// E2E: freehand drawing (#354): Attach → Draw…, pen, undo, saved as a PNG
// attachment and linked in the note, on a desktop and a phone viewport. Run with:
// npx playwright test --config web/playwright.config.js e2e/drawing.spec.js
// Requires `make build`.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18930;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'drawnb';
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

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-draw-'));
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
  await put('sketch.md', '# Sketch\n\nDrawing below:\n');
  await put('sketch2.md', '# Sketch two\n\nPhone drawing:\n');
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

async function openEditor(page, path, text) {
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
  await page.locator(`#tree [data-path="${path}"]`).click();
  await expect(page.locator('#note')).toContainText(text);
  await page.click('#editbtn');
  await expect(page.locator('#editormode')).toHaveText('plain text');
  await page.locator('#editbody').press('Control+End');
}

async function stroke(page, from, to) {
  const box = await page.locator('.draw-canvas').boundingBox();
  await page.mouse.move(box.x + from[0] * box.width, box.y + from[1] * box.height);
  await page.mouse.down();
  await page.mouse.move(box.x + to[0] * box.width, box.y + to[1] * box.height, { steps: 8 });
  await page.mouse.up();
}

async function openPad(page) {
  await page.click('#attachbtn');
  await page.locator('.ctx-menu .ctx-item', { hasText: 'Draw' }).click();
  await expect(page.locator('.draw-canvas')).toBeVisible();
}

// The share of non-white pixels on the pad, read straight from the canvas.
const inkOf = (page) => page.locator('.draw-canvas').evaluate((c) => {
  const d = c.getContext('2d').getImageData(0, 0, c.width, c.height).data;
  let n = 0;
  for (let i = 0; i < d.length; i += 4) if (d[i] < 250 || d[i + 1] < 250 || d[i + 2] < 250) n += 1;
  return n;
});

test('a drawing is saved as a PNG attachment and linked in the note', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openEditor(page, 'sketch.md', 'Drawing below:');
  await openPad(page);

  // an empty drawing is not inserted
  await page.locator('.modal.dialog button[type="submit"]').click();
  await expect(page.locator('.dialog-error')).toHaveText('Draw something first.');

  await page.locator('button[aria-label="Blue"]').click();
  await stroke(page, [0.1, 0.1], [0.9, 0.9]);
  const inked = await inkOf(page);
  expect(inked).toBeGreaterThan(200);
  await stroke(page, [0.1, 0.9], [0.9, 0.1]);
  expect(await inkOf(page)).toBeGreaterThan(inked);
  await page.locator('button[aria-label="Undo (Ctrl+Z)"]').click();
  expect(await inkOf(page)).toBe(inked);

  await page.locator('.modal.dialog button[type="submit"]').click();
  await expect(page.locator('#editbody')).toHaveValue(
    new RegExp(`!\\[drawing-\\d{8}-\\d{6}\\.png\\]\\(/n/${SLUG}/resources/[a-f0-9]{64}\\)`),
    { timeout: 15000 },
  );
  const src = (await page.locator('#editbody').inputValue()).match(/\((\/n\/[^)]+\/resources\/[a-f0-9]{64})\)/)[1];
  await expect(page.locator('#savestate')).toHaveText('Saved.', { timeout: 15000 });
  await page.click('#closebtn');

  const img = page.locator('#note img').first();
  await expect(img).toBeVisible();
  await expect.poll(() => img.evaluate((i) => i.complete && i.naturalWidth > 0)).toBe(true);

  const res = await fetch(`${BASE}${src}`);
  expect(res.headers.get('content-type')).toBe('image/png');
  const bytes = new Uint8Array(await res.arrayBuffer());
  expect([...bytes.slice(0, 8)]).toEqual([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
});

test('on a phone the pad fits the screen and can be drawn on by touch', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
  await page.locator('#tree [data-path="sketch2.md"]').click();
  await expect(page.locator('#note')).toContainText('Phone drawing:');
  await page.click('#noteactionsbtn');
  await page.locator('.ctx-item', { hasText: 'Edit' }).click();
  await page.click('#attachbtn');
  await page.locator('.ctx-menu .ctx-item', { hasText: 'Draw' }).click();

  const canvas = page.locator('.draw-canvas');
  await expect(canvas).toBeVisible();
  const box = await canvas.boundingBox();
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(390);

  // a touch stroke through the pointer events
  await canvas.evaluate((c) => {
    const r = c.getBoundingClientRect();
    const fire = (type, x, y) => c.dispatchEvent(new PointerEvent(type, {
      pointerId: 7, pointerType: 'touch', isPrimary: true, bubbles: true, cancelable: true, clientX: r.left + x * r.width, clientY: r.top + y * r.height,
    }));
    fire('pointerdown', 0.2, 0.2);
    for (let i = 1; i <= 10; i += 1) fire('pointermove', 0.2 + i * 0.06, 0.2 + i * 0.06);
    fire('pointerup', 0.8, 0.8);
  });
  expect(await inkOf(page)).toBeGreaterThan(100);
  await page.locator('.modal.dialog button[type="submit"]').click();
  await expect(page.locator('#editbody')).toHaveValue(/!\[drawing-\d{8}-\d{6}\.png\]\(\/n\/drawnb\/resources\/[a-f0-9]{64}\)/, { timeout: 15000 });
});
