// E2E for the 0.3.0 mobile/desktop UI: #296 full-width sidebar on phones,
// #297 hidden note path in the read-mode bar, #298 uniform dropdown arrows.
// Run with: npx playwright test --config web/playwright.config.js e2e/mobile-ui-0-3-0.spec.js
// Requires `make build`.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18660;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'mobuinb';
const ROOT = join(import.meta.dirname, '..', '..');
const MOBILE = { width: 390, height: 844 };
const DESKTOP = { width: 1280, height: 800 };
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
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-mobui-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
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
  await put('a.md', '# Alpha\n\nzebrafish lives here\n');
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

async function openApp(page, viewport) {
  await page.setViewportSize(viewport);
  await page.goto(BASE);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
}

async function isTreeOpen(page) {
  return page.evaluate(() => document.body.classList.contains('tree-open'));
}

async function openDrawer(page) {
  if (!(await isTreeOpen(page))) await page.click('#treebtn');
  await expect.poll(() => isTreeOpen(page)).toBe(true);
  await expect.poll(async () => (await box(page, '#sidebar')).x).toBe(0);
}

async function openNote(page) {
  // The tree can be redrawn just after it first shows (the click then lands on a detached
  // row), so the click is retried until the note actually opens.
  await expect(async () => {
    await page.locator('#tree [data-path="a.md"]').first().click({ force: true, timeout: 3000 });
    await expect(page.locator('#note')).toContainText('zebrafish', { timeout: 3000 });
  }).toPass({ timeout: 30000 });
  await expect(page.locator('#note-bar')).toBeVisible();
}

const box = (page, sel) => page.locator(sel).boundingBox();

test('#296 mobile: the open sidebar is as wide as the viewport and closes as before', async ({ page }) => {
  await openApp(page, MOBILE);
  await openDrawer(page);
  const b = await box(page, '#sidebar');
  expect(b.width).toBe(MOBILE.width);
  expect(b.x).toBe(0);
  await page.click('#treebtn');
  await expect.poll(() => isTreeOpen(page)).toBe(false);
  await expect.poll(async () => { const c = await box(page, '#sidebar'); return c.x + c.width; }).toBeLessThanOrEqual(0);
});

test('#296 desktop: the sidebar is not full width', async ({ page }) => {
  await openApp(page, DESKTOP);
  const b = await box(page, '#sidebar');
  expect(b.width).toBeLessThan(DESKTOP.width / 2);
});

test('#297 mobile: the note path is visually hidden but stays in the DOM and the a11y tree', async ({ page }) => {
  await openApp(page, MOBILE);
  await openDrawer(page);
  await openNote(page);
  await expect.poll(() => isTreeOpen(page)).toBe(false);
  const path = page.locator('#note-path');
  await expect(path).toHaveCount(1);
  expect(await path.textContent()).toContain('a.md');
  const b = await box(page, '#note-path');
  expect(b.width <= 1 && b.height <= 1).toBe(true);
  const st = await path.evaluate((e) => {
    const c = getComputedStyle(e);
    return { display: c.display, visibility: c.visibility };
  });
  expect(st.display).not.toBe('none');
  expect(st.visibility).toBe('visible');
  expect(await page.locator('#note-bar').ariaSnapshot()).toContain('a.md');
  // actions stay visible and right-aligned
  const bar = await box(page, '#note-bar');
  // phone view folds Copy/History/Reload into the note-actions button
  await expect(page.locator('#noteactionsbtn')).toBeVisible();
  const actions = await box(page, '#noteactionsbtn');
  expect(Math.abs(bar.x + bar.width - (actions.x + actions.width))).toBeLessThanOrEqual(16);
});

test('#297 desktop: the note path shows and Copy/History/Reload/Edit stay right-aligned', async ({ page }) => {
  await openApp(page, DESKTOP);
  await openNote(page);
  await expect(page.locator('#note-path')).toBeVisible();
  for (const id of ['copybtn', 'historybtn', 'notereloadbtn', 'editbtn']) {
    await expect(page.locator('#' + id)).toBeVisible();
  }
  const p = await box(page, '#note-path');
  const copy = await box(page, '#copybtn');
  const bar = await box(page, '#note-bar');
  const edit = await box(page, '#editbtn');
  expect(p.x + p.width).toBeLessThanOrEqual(copy.x);
  expect(Math.abs(bar.x + bar.width - (edit.x + edit.width))).toBeLessThanOrEqual(16);
});

const IDS = ['notebooks', 'new-more', 'multi-download-more', 'new-note', 'multi-download'];

// Measure in one evaluate so the app cannot re-hide the multi bar between steps.
// The multi-select bar is hidden until notes are selected; show it for the check.
async function arrows(page, tokenOverride) {
  return page.evaluate(({ ids, override }) => {
    document.getElementById('multi-bar').hidden = false;
    // inline on the root: a page style tag may be blocked by the CSP
    if (override) document.documentElement.style.setProperty('--dropdown-size', override);
    const token = getComputedStyle(document.documentElement).getPropertyValue('--dropdown-size').trim();
    const out = {};
    for (const id of ids) {
      const e = document.getElementById(id);
      const r = e.getBoundingClientRect();
      const c = getComputedStyle(e);
      out[id] = { x: r.x, y: r.y, w: r.width, h: r.height, font: c.fontSize, minH: c.minHeight };
    }
    return { token, out };
  }, { ids: IDS, override: tokenOverride });
}

function expectAligned(out) {
  for (const [main, caret] of [['new-note', 'new-more'], ['multi-download', 'multi-download-more']]) {
    expect(Math.abs(out[main].y - out[caret].y), `${main} top`).toBeLessThanOrEqual(1);
    expect(Math.abs(out[main].h - out[caret].h), `${main} height`).toBeLessThanOrEqual(1);
  }
}

const THREE = ['notebooks', 'new-more', 'multi-download-more'];

async function expectMobileSizes(page) {
  const { token, out } = await arrows(page);
  expect(token).toBe('40px');
  for (const id of THREE) {
    expect(out[id].h, id).toBeGreaterThanOrEqual(40);
    expect(out[id].w, id).toBeGreaterThanOrEqual(40);
    expect(out[id].minH, id).toBe(token);
  }
  // split-main buttons follow the token too, so each pair stays aligned
  for (const id of ['new-note', 'multi-download']) expect(out[id].h, id).toBeGreaterThanOrEqual(40);
  expect(out['new-more'].font).toBe(out['multi-download-more'].font);
  expect(out['new-more'].w).toBe(out['multi-download-more'].w);
  expectAligned(out);
}

test('#298 mobile: dropdown arrows are >=40x40, share the size token and stay aligned', async ({ page }) => {
  await openApp(page, MOBILE);
  await openDrawer(page);
  await expectMobileSizes(page);
});

test('#298 desktop: dropdown arrows are >=28px high, share the token and stay aligned', async ({ page }) => {
  await openApp(page, DESKTOP);
  const { token, out } = await arrows(page);
  expect(token).toBe('28px');
  for (const id of THREE) {
    expect(out[id].h, id).toBeGreaterThanOrEqual(28);
    expect(out[id].minH, id).toBe(token);
  }
  for (const id of ['new-note', 'multi-download']) expect(out[id].h, id).toBeGreaterThanOrEqual(28);
  expect(out['new-more'].font).toBe(out['multi-download-more'].font);
  expect(out['new-more'].w).toBe(out['multi-download-more'].w);
  expectAligned(out);
});

test('#298 the three controls follow the size token (no hard-coded size)', async ({ page }) => {
  for (const vp of [DESKTOP, MOBILE]) {
    await openApp(page, vp);
    if (vp === MOBILE) await openDrawer(page);
    const { token, out } = await arrows(page, '60px');
    expect(token).toBe('60px');
    for (const id of [...THREE, 'new-note', 'multi-download']) {
      expect(out[id].minH, id).toBe('60px');
      expect(out[id].h, id).toBeGreaterThanOrEqual(60);
    }
  }
});

test.describe('#298 touch device on a wide viewport', () => {
  test.use({ viewport: { width: 1024, height: 768 }, hasTouch: true, isMobile: true });

  test('(pointer: coarse) gives 40x40 targets above 720px', async ({ page }) => {
    await page.goto(BASE);
    await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
    expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true);
    expect(await page.evaluate(() => innerWidth)).toBeGreaterThan(720);
    await expectMobileSizes(page);
  });
});

test('mobile: pressing New note in the sidebar closes the sidebar; on a desktop it stays', async ({ page }) => {
  await openApp(page, MOBILE);
  await openDrawer(page);
  await page.click('#new-note');
  await expect(page.locator('#editbody')).toBeVisible();
  await expect.poll(() => isTreeOpen(page)).toBe(false);

  await openApp(page, DESKTOP);
  await page.click('#new-note');
  await expect(page.locator('#editbody')).toBeVisible();
  expect((await box(page, '#sidebar')).x).toBeGreaterThanOrEqual(0); // still on screen
});
