// Regenerates the README screenshots (docs/screenshots/*.png) from the real
// binary and a seeded demo notebook. Fixed viewports, light theme, no
// personal data. Not part of the test suite.
// Run from web/: node screenshots/capture.mjs   (needs `make build` and Playwright's chromium)

import { chromium } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18840;
const BASE = `http://127.0.0.1:${PORT}`;
const SLUG = 'demo';
const ROOT = join(import.meta.dirname, '..', '..');
const OUT = join(ROOT, 'docs', 'screenshots');

const NOTES = {
  'welcome.md': `---
title: Welcome to noteroot
tags: [start, demo]
---

# Welcome to noteroot

Plain markdown files on your own server. Everything you see here is a \`.md\` file you can \`cat\`, \`grep\` and \`git\`.

## What you can do

- [x] Write in **real Vim** or a plain editor
- [x] Link notes with [[Weekly review]] and see backlinks
- [x] Search every note instantly
- [ ] Install it as an app and read offline

> Notes are files. The app is just a window onto them.

| Feature | Where it lives |
| --- | --- |
| Notes | \`.md\` files |
| History | git |
| Index | rebuilt from disk |
`,
  'projects/launch-plan.md': `---
title: Launch plan
tags: [project, planning]
---

# Launch plan

Ship the first public version in three steps.

\`\`\`mermaid
graph LR
  Draft --> Review --> Publish
\`\`\`

## Tasks

- [x] Write the docs
- [x] Record a demo
- [ ] Announce

See also [[Weekly review]].
`,
  'projects/reading-list.md': `---
title: Reading list
tags: [books]
---

# Reading list

1. *The Pragmatic Programmer*
2. *Designing Data-Intensive Applications*
3. *A Philosophy of Software Design*
`,
  'journal/weekly-review.md': `---
title: Weekly review
tags: [journal, review]
---

# Weekly review

What went well, what did not, what is next.

## Went well

Finished the [[Launch plan]] draft and cleaned up the inbox.

## Next

Plan the next sprint and read one chapter.
`,
  'ideas.md': `---
title: Ideas
tags: [ideas]
---

# Ideas

A scratch list of things worth trying.

\`\`\`go
func main() {
\tfmt.Println("hello, notes")
}
\`\`\`
`,
};

async function put(path, body) {
  const r = await fetch(`${BASE}/n/${SLUG}/note?path=${encodeURIComponent(path)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
    body,
  });
  if (!r.ok) throw new Error(`seed ${path}: ${r.status}`);
}

async function waitForTree(page) {
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
}

async function settle(page) {
  // let fonts and highlighting finish; the page is static after this
  await page.evaluate(() => document.fonts.ready);
  await page.waitForTimeout(600);
}

// The version label would go stale in the README; hide it (CSSOM is allowed
// by the page's CSP, an injected style tag is not).
async function shot(page, name) {
  await page.evaluate(() => { document.getElementById('app-version').style.display = 'none'; });
  await page.screenshot({ path: join(OUT, name) });
}

async function openContext(browser, viewport, extra = {}) {
  const ctx = await browser.newContext({ viewport, deviceScaleFactor: 1, ...extra });
  await ctx.addInitScript(() => {
    localStorage.setItem('nr.theme', 'light');
    localStorage.setItem('nr.helpSeen', '1');
  });
  return ctx;
}

// Fold the sidebar sections the demo does not use so the note tree has room,
// (the version label is hidden in every shot: it would go stale).
async function tidy(page) {
  for (const id of ['daily-notes-toggle', 'collections-toggle', 'trash-toggle']) {
    const t = page.locator('#' + id);
    if ((await t.isVisible()) && (await t.getAttribute('aria-expanded')) === 'true') await t.click();
  }
}

// Never seed notes into a server that is already running on this port.
if (await fetch(`${BASE}/healthz`).then(() => true, () => false)) {
  throw new Error(`port ${PORT} is already in use`);
}
const dataDir = mkdtempSync(join(tmpdir(), 'nr-shots-'));
let server;
let browser;
try {
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  server = spawn(join(ROOT, 'bin/noteroot'), [], {
  env: { ...process.env, NOTEROOT_DATA_DIR: dataDir, NOTEROOT_LISTEN: `127.0.0.1:${PORT}`, NOTEROOT_AUTH_MODE: 'none' },
  stdio: 'ignore',
});
  for (let i = 0; i < 75; i += 1) {
    try { if ((await fetch(`${BASE}/healthz`)).ok) break; } catch { /* not ready */ }
    await new Promise((r) => setTimeout(r, 200));
  }
  for (const [p, b] of Object.entries(NOTES)) await put(p, b);
  mkdirSync(OUT, { recursive: true });
  browser = await chromium.launch();

  // 1. a rendered note beside the tree and the note panel
  {
    const ctx = await openContext(browser, { width: 1280, height: 800 });
    const page = await ctx.newPage();
    await page.goto(BASE);
    await waitForTree(page);
    await tidy(page);
    await page.locator('#tree [data-path="welcome.md"]').click();
    await page.waitForFunction(() => document.getElementById('note')?.textContent.includes('What you can do'));
    await settle(page);
    await shot(page, 'notes.png');

    // 2. the editor (real Vim) with a live read pane beside it
    await page.locator('#tree [data-path="ideas.md"]').click();
    await page.waitForFunction(() => document.getElementById('note')?.textContent.includes('scratch list'));
    await page.click('#editbtn');
    await page.waitForFunction(() => document.getElementById('editormode')?.textContent.length > 0);
    await settle(page);
    await shot(page, 'editor.png');
    await page.keyboard.press('Escape');
    await ctx.close();
  }

  // 3. live search
  {
    const ctx = await openContext(browser, { width: 1280, height: 800 });
    const page = await ctx.newPage();
    await page.goto(BASE);
    await waitForTree(page);
    await tidy(page);
    await page.locator('#tree [data-path="welcome.md"]').click();
    await page.waitForFunction(() => document.getElementById('note')?.textContent.includes('What you can do'));
    await page.fill('#q', 'review');
    await page.press('#q', 'Enter');
    await page.waitForFunction(() => document.querySelector('.hit'), null, { timeout: 15000 });
    await settle(page);
    await shot(page, 'search.png');
    await ctx.close();
  }

  // 4. phone layout
  {
    const ctx = await openContext(browser, { width: 390, height: 780 }, { isMobile: true, hasTouch: true });
    const page = await ctx.newPage();
    await page.goto(BASE);
    await waitForTree(page);
    if (!(await page.evaluate(() => document.body.classList.contains('tree-open')))) await page.click('#treebtn');
    await page.waitForTimeout(600); // the drawer slides in
    await page.locator('#tree [data-path="welcome.md"]').click();
    await page.waitForFunction(() => document.getElementById('note')?.textContent.includes('What you can do'));
    await settle(page);
    await shot(page, 'mobile.png');
    await ctx.close();
  }
} finally {
  if (browser) await browser.close();
  server?.kill();
  rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
}
