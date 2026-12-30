// E2E for #400 (ADR 0018): compact icon chrome (measured sizes), the 40 px
// phone hit area and the "Show icon labels" setting.
// Run with: npx playwright test --config web/playwright.config.js e2e/icon-compact.spec.js
// Requires `make build`. NR_BIN points at another binary (to measure "before");
// NR_MEASURE_ONLY=1 prints the numbers without asserting them.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18671;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'compactnb';
const ROOT = join(import.meta.dirname, '..', '..');
const BIN = process.env.NR_BIN || join(ROOT, 'bin/noteroot');
const MEASURE_ONLY = process.env.NR_MEASURE_ONLY === '1';
const MOBILE = { width: 390, height: 844 };
const DESKTOP = { width: 1280, height: 800 };
let serverProc = null;
let dataDir = null;

// Before #400 (measured from the old CSS): top bar 49, dock 57, tree tools
// 45 desktop and 61 phone. Targets after, plus or minus 1 px.
const LIMIT = { topbarDesktop: 39, topbarPhone: 41, dock: 45, dockNoLabels: 41, toolsDesktop: 39, toolsPhone: 51 };

function expectAtMost(actual, max) {
  if (!MEASURE_ONLY) expect(actual).toBeLessThanOrEqual(max + 1);
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-compact-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  serverProc = spawn(BIN, [], {
    env: { ...process.env, NOTEROOT_DATA_DIR: dataDir, NOTEROOT_LISTEN: `127.0.0.1:${PORT}`, NOTEROOT_AUTH_MODE: 'none' },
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
  const put = async (path, body) => {
    const r = await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
      method: 'PUT', headers: { 'Content-Type': 'text/markdown; charset=utf-8' }, body,
    });
    if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
  };
  await put('guide.md', '---\ntags: [alpha]\n---\n# Guide\n\n## Setup\n\ntext\n');
  await put('projects/one.md', '# One\n');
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

async function openDrawer(page) {
  if (!(await page.evaluate(() => document.body.classList.contains('tree-open')))) await page.click('#treebtn');
  await expect.poll(async () => (await page.locator('#sidebar').boundingBox()).x).toBe(0);
}

// Close the drawer and wait for its slide-out transition to finish, so a probe
// never sees the sidebar still covering the bars.
async function closeDrawer(page) {
  await page.evaluate(() => document.body.classList.remove('tree-open'));
  await expect.poll(() => page.locator('#sidebar').evaluate((el) => el.getBoundingClientRect().right)).toBeLessThanOrEqual(0);
}

const height = (page, sel) => page.locator(sel).first().evaluate((el) => el.getBoundingClientRect().height);

async function openNote(page) {
  await page.evaluate(() => document.querySelector('#tree [data-path="guide.md"]').click());
  await expect(page.locator('#note')).toContainText('Setup');
}

test('desktop heights: top bar and tree tools', async ({ page }) => {
  await openApp(page, DESKTOP);
  const topbar = await height(page, 'header.topbar');
  const tools = await height(page, '.tree-tools');
  console.log('MEASURE desktop', JSON.stringify({ topbar, tools }));
  expectAtMost(topbar, LIMIT.topbarDesktop);
  expectAtMost(tools, LIMIT.toolsDesktop);
});

test('phone heights: top bar, tree tools and dock, with and without labels', async ({ page }) => {
  await openApp(page, MOBILE);
  const topbar = await height(page, 'header.topbar');
  await openDrawer(page);
  const tools = await height(page, '#sidebar .tree-tools');
  const dock = await height(page, '#sidebar .dock');
  console.log('MEASURE phone', JSON.stringify({ topbar, tools, dock }));
  expectAtMost(topbar, LIMIT.topbarPhone);
  expectAtMost(tools, LIMIT.toolsPhone);
  expectAtMost(dock, LIMIT.dock);
  await page.evaluate(() => { document.body.dataset.iconLabels = 'off'; });
  const dockOff = await height(page, '#sidebar .dock');
  console.log('MEASURE phone labels off', JSON.stringify({ dock: dockOff }));
  expectAtMost(dockOff, LIMIT.dockNoLabels);
  if (!MEASURE_ONLY) expect(await page.locator('#sidebar .dock-tab:visible').first().evaluate((el) => el.getBoundingClientRect().height)).toBeGreaterThanOrEqual(40);
});

test('phone: every control in the bars is at least 40 px wide and its 40 px height is hittable', async ({ page }) => {
  test.skip(MEASURE_ONLY);
  await openApp(page, MOBILE);
  await openDrawer(page);
  const bad = await page.evaluate(() => {
    const out = [];
    const sel = 'header.topbar :is(.btn, .sync-status), .tree-tools :is(.btn), .multi-bar :is(.btn), .dock-tab, .note-bar :is(.btn)';
    for (const el of document.querySelectorAll(sel)) {
      const r = el.getBoundingClientRect();
      if (!r.width || !r.height) continue;
      const cx = r.left + r.width / 2;
      const cy = r.top + r.height / 2;
      if (r.width < 39.5) out.push(`${el.id || el.className}: width ${r.width}`);
      for (const dy of el.matches('.dock-tab') ? [0] : [-19, 19]) {
        const hit = document.elementFromPoint(cx, cy + dy);
        if (!hit || !(hit === el || el.contains(hit))) out.push(`${el.id || el.className}: y${dy} hits ${hit && (hit.id || hit.className)}`);
      }
    }
    return out;
  });
  expect(bad).toEqual([]);
});

test('phone: note bar buttons keep a 40 px hit height with a note open (QA-1.1)', async ({ page }) => {
  test.skip(MEASURE_ONLY);
  await openApp(page, MOBILE);
  await openDrawer(page);
  await openNote(page);
  await closeDrawer(page);
  const bad = await page.evaluate(() => {
    const out = [];
    for (const el of document.querySelectorAll('.note-bar .btn')) {
      const r = el.getBoundingClientRect();
      if (!r.width || !r.height) continue;
      const cx = r.left + r.width / 2;
      const cy = r.top + r.height / 2;
      for (const dy of [-19, 19]) {
        const hit = document.elementFromPoint(cx, cy + dy);
        if (!hit || !(hit === el || el.contains(hit))) out.push(`${el.id}: y${dy} hits ${hit && (hit.id || hit.className)}`);
      }
    }
    return out;
  });
  expect(bad).toEqual([]);
});

test('phone: edit toolbar buttons keep a 40 px hit height (QA-2.1)', async ({ page }) => {
  test.skip(MEASURE_ONLY);
  await openApp(page, MOBILE);
  await openDrawer(page);
  await openNote(page);
  await closeDrawer(page);
  await page.evaluate(() => document.getElementById('editbtn').click());
  await expect(page.locator('#editor')).toBeVisible();
  const bad = await page.evaluate(() => {
    const out = [];
    for (const el of document.querySelectorAll('#editor .toolbar .btn, #editor .toolbar select, .note-bar .btn')) {
      const r = el.getBoundingClientRect();
      if (!r.width || !r.height) continue;
      const cx = r.left + r.width / 2;
      const cy = r.top + r.height / 2;
      for (const dy of [-19, 19]) {
        const hit = document.elementFromPoint(cx, cy + dy);
        if (!hit || !(hit === el || el.contains(hit))) out.push(`${el.id || el.className}: y${dy} hits ${hit && (hit.id || hit.className)}`);
      }
    }
    return out;
  });
  expect(bad).toEqual([]);
});

test('the search popup opens right below the top bar, desktop and phone', async ({ page }) => {
  test.skip(MEASURE_ONLY);
  for (const vp of [DESKTOP, MOBILE]) {
    await openApp(page, vp);
    await page.evaluate(() => { document.getElementById('search-popup').hidden = false; });
    await expect(page.locator('.search-popup')).toBeVisible();
    // the popup slides down (animation): measure once it has settled
    await page.locator('.search-popup').evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)));
    const top = await page.locator('.search-popup').evaluate((el) => el.getBoundingClientRect().top);
    const bottom = await height(page, 'header.topbar');
    expect(Math.abs(top - bottom)).toBeLessThanOrEqual(1);
  }
});

test('Show icon labels: hides text at once, keeps names, survives reload, is per device', async ({ page, browser }) => {
  test.skip(MEASURE_ONLY);
  await openApp(page, MOBILE);
  await openDrawer(page);
  await expect(page.locator('#sidebar .dock-label').first()).toBeVisible();
  // The Settings button folds into the more menu on a phone; click it directly.
  await page.evaluate(() => document.getElementById('settingsbtn').click());
  const box = page.locator('[data-setting="iconLabels"]');
  await box.scrollIntoViewIfNeeded();
  await box.setChecked(false);
  await expect(page.locator('body')).toHaveAttribute('data-icon-labels', 'off');
  const clipped = await page.locator('#sidebar .dock-label').first().evaluate((el) => {
    const r = el.getBoundingClientRect();
    return [r.width, r.height];
  });
  expect(clipped[0]).toBeLessThanOrEqual(1);
  expect(clipped[1]).toBeLessThanOrEqual(1);
  await page.evaluate(() => document.getElementById('settings-close').click());
  expect(await height(page, '#sidebar .dock')).toBeLessThanOrEqual(LIMIT.dockNoLabels + 1);
  await expect(page.getByRole('tab', { name: 'Notes' })).toBeVisible();
  await expect(page.locator('#sidebar .dock-tab[data-dock-view="tags"]')).toHaveAttribute('title', 'Tags');

  await page.reload();
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await expect(page.locator('body')).toHaveAttribute('data-icon-labels', 'off');

  const fresh = await browser.newContext({ viewport: MOBILE });
  const other = await fresh.newPage();
  await other.addInitScript(() => localStorage.setItem('nr.helpSeen', '1'));
  await other.goto(BASE);
  await other.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await expect(other.locator('body')).toHaveAttribute('data-icon-labels', 'on');
  await fresh.close();
});

test('with labels off a note keeps accessible names, and the more menu keeps its text', async ({ page }) => {
  test.skip(MEASURE_ONLY);
  await page.addInitScript(() => localStorage.setItem('nr.iconLabels', 'off'));
  await openApp(page, DESKTOP);
  await openNote(page);
  await expect(page.getByRole('button', { name: 'Edit', exact: true })).toBeVisible();
  const edit = await page.locator('#editbtn .btn-label').evaluate((el) => {
    const r = el.getBoundingClientRect();
    return [r.width, r.height];
  });
  expect(edit[0]).toBeLessThanOrEqual(1);
  expect(edit[1]).toBeLessThanOrEqual(1);
  await expect(page.locator('#editbtn')).toHaveAttribute('title', /Edit/);

  await openApp(page, MOBILE);
  await page.click('#morebtn');
  const menu = page.locator('.ctx-menu');
  await expect(menu).toContainText('Settings');
  await expect(menu).toContainText('Help');
});
