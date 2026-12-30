// E2E for #399 (ADR 0017): the top bar, the sidebar toolbar and the phone dock
// draw bundled SVG icons that have a size and take the colour of their button,
// in light and dark, on desktop and a 390 px phone.
// Requires `make build` (bin/noteroot).

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18998;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'iconsnb';
const ROOT = join(import.meta.dirname, '..', '..');
let serverProc = null;
let dataDir = null;

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-icons-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  serverProc = spawn(join(ROOT, 'bin/noteroot'), [], {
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
});

test.afterAll(async () => {
  if (serverProc) serverProc.kill();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

const VIEWPORTS = [
  { name: 'desktop', size: { width: 1280, height: 800 }, selectors: ['#settingsbtn', '#helpbtn', '#themebtn', '#treebtn', '#tree-expand', '#todays-note'] },
  { name: 'phone', size: { width: 390, height: 800 }, selectors: ['#treebtn', '#morebtn', '.dock-tab .dock-icon'] },
];

for (const vp of VIEWPORTS) {
  for (const theme of ['light', 'dark']) {
    test(`${vp.name}, ${theme}: icons are drawn in the button colour`, async ({ page }) => {
      await page.setViewportSize(vp.size);
      await page.addInitScript((t) => {
        localStorage.setItem('nr.helpSeen', '1');
        localStorage.setItem('nr.theme', t);
      }, theme);
      await page.goto(BASE);
      await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
      await page.selectOption('#notebooks', SLUG);
      await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
      if (vp.name === 'phone') await page.locator('#treebtn').click();

      for (const sel of vp.selectors) {
        const svg = page.locator(`${sel} svg.fa-icon, ${sel}.fa-icon`).first();
        await expect(svg, sel).toBeVisible();
        const box = await svg.boundingBox();
        expect(box.width, `${sel} width`).toBeGreaterThan(4);
        expect(box.height, `${sel} height`).toBeGreaterThan(4);
        const { fill, color } = await svg.evaluate((el) => ({
          fill: getComputedStyle(el).fill,
          color: getComputedStyle(el.closest('button, .dock-icon') || el.parentElement).color,
        }));
        expect(fill, `${sel} fill follows color`).toBe(color);
      }
    });
  }
}
