// E2E for the AI panel (#242): hidden without a sidecar; with a fake sidecar
// the question shows source cards before the first token, a citation opens
// the note and Stop ends the stream.
// Run with: npx playwright test --config web/playwright.config.js e2e/ai-panel.spec.js
// Requires `go build -o bin/noteroot ./cmd/noteroot`.

import { test, expect } from '@playwright/test';
import { spawn, execSync } from 'node:child_process';
import { createServer } from 'node:http';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const PORT = 18960;
const AI_PORT = 18961;
const PLAIN_PORT = 18962;
const DEAD_PORT = 18963;
const CLOSED_PORT = 18964;
const SECRET = 'e2e-secret-e2e-secret-e2e-secret-0123456789';
const SLUG = 'aipanel';
const SLUG_B = 'aipanelb';
const ROOT = join(import.meta.dirname, '..', '..');
const procs = [];
let dataDir = null;
let fake = null;
let hold = false;

const sse = (name, data) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`;

function startFake() {
  return new Promise((resolve) => {
    fake = createServer((req, res) => {
      if (req.headers['x-noteroot-ai-secret'] !== SECRET) { res.writeHead(403).end(); return; }
      const json = (obj, code = 200) => {
        res.writeHead(code, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify(obj));
      };
      if (req.url === '/health') return json({ notebook: SLUG });
      if (req.method === 'POST' && req.url === '/chat') {
        req.resume();
        return json({ run_id: 'run1' });
      }
      if (req.method === 'POST' && req.url === '/chat/run1/save') {
        let raw = '';
        req.on('data', (c) => { raw += c; });
        req.on('end', () => {
          const b = JSON.parse(raw || '{}');
          if (b.preview) return json({ path: 'ai/zebrafish.md', created: true, confidence: 'high', content: '# Zebrafish\n\nlive in a.md\n' });
          if (b.path === 'ai/taken.md') return json({ error: 'exists', code: 'path_exists' }, 409);
          return json({ path: b.path, created: true, confidence: 'high' });
        });
        return undefined;
      }
      if (req.url === '/chat/run1/stream') {
        res.writeHead(200, { 'Content-Type': 'text/event-stream' });
        res.write(sse('retrieval', { degraded: false, chunks: [{ path: 'a.md', line_start: 1, line_end: 3 }] }));
        setTimeout(() => {
          res.write(sse('token', { text: 'Zebrafish live in a.md.' }));
          res.write(sse('citation', { path: 'a.md', from: 4, to: 6 }));
          if (!hold) { res.write(sse('done', {})); res.end(); }
        }, 400);
        return undefined;
      }
      return json({ error: 'nope' }, 404);
    });
    fake.listen(AI_PORT, '127.0.0.1', resolve);
  });
}

async function startNoteroot(port, extraEnv) {
  const p = spawn(join(ROOT, 'bin/noteroot'), [], {
    env: {
      ...process.env,
      NOTEROOT_DATA_DIR: dataDir,
      NOTEROOT_LISTEN: `127.0.0.1:${port}`,
      NOTEROOT_AUTH_MODE: 'none',
      ...extraEnv,
    },
    stdio: 'ignore',
  });
  procs.push(p);
  const base = `http://127.0.0.1:${port}`;
  for (let i = 0; i < 75; i += 1) {
    try { if ((await fetch(`${base}/healthz`)).ok) return base; } catch { /* not ready */ }
    await new Promise((r) => setTimeout(r, 200));
  }
  throw new Error('server start timeout');
}

test.beforeAll(async () => {
  dataDir = mkdtempSync(join(tmpdir(), 'nr-e2e-ai-'));
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG}`, { cwd: ROOT });
  execSync(`NOTEROOT_DATA_DIR=${dataDir} ${join(ROOT, 'scripts/new-notebook.sh')} ${SLUG_B}`, { cwd: ROOT });
  await startFake();
  await startNoteroot(PORT, { NOTEROOT_AI_URL: `http://127.0.0.1:${AI_PORT}`, NOTEROOT_AI_SECRET: SECRET });
  await startNoteroot(PLAIN_PORT, {});
  await startNoteroot(DEAD_PORT, { NOTEROOT_AI_URL: `http://127.0.0.1:${CLOSED_PORT}`, NOTEROOT_AI_SECRET: SECRET });
  for (const port of [PORT, DEAD_PORT]) {
    const r = await fetch(`http://127.0.0.1:${port}/n/${SLUG}/note?path=a.md`, {
      method: 'PUT',
      headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
      body: '# Alpha\n\nzebrafish lives here\n',
    });
    if (!r.ok) throw new Error(`seed: ${r.status}`);
  }
});

test.afterAll(async () => {
  for (const p of procs) p.kill();
  if (fake) fake.close();
  if (dataDir) rmSync(dataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
});

test.beforeEach(async ({ page }) => {
  hold = false;
  await page.addInitScript(() => {
    localStorage.setItem('nr.editorPref', 'textarea');
    localStorage.setItem('nr.helpSeen', '1');
  });
});

async function openApp(page, base) {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto(base);
  await page.waitForFunction(() => document.getElementById('notebooks')?.options.length > 0);
  await page.selectOption('#notebooks', SLUG);
  await page.waitForFunction(() => document.getElementById('tree-status')?.textContent !== '');
}

test('without a sidecar the panel is hidden and the console is clean', async ({ page }) => {
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()); });
  await openApp(page, `http://127.0.0.1:${PLAIN_PORT}`);
  await page.waitForTimeout(500);
  await expect(page.locator('#ai-section')).toBeHidden();
  await expect(page.locator('.ai-panel')).toBeHidden();
  expect(errors).toEqual([]);
});

test('sources appear before the first token; a citation opens the note', async ({ page }) => {
  await openApp(page, `http://127.0.0.1:${PORT}`);
  await expect(page.locator('.ai-panel')).toBeVisible();
  await page.fill('.ai-form input', 'where do zebrafish live?');
  await page.click('.ai-form button[type=submit]');
  await expect(page.locator('.ai-sources button')).toHaveText('a.md:1-3');
  await expect(page.locator('.ai-answer')).toHaveText('');
  await expect(page.locator('.ai-answer')).toContainText('Zebrafish live');
  await expect(page.locator('.ai-citations button')).toHaveText('a.md:4-6');
  await page.click('.ai-citations button');
  await expect(page.locator('#note')).toContainText('zebrafish lives here');
  // #379: the cited lines are highlighted in the read view.
  await expect(page.locator('#note .cite-hit').first()).toBeVisible();
});

test('a citation of a note open in the textarea editor selects the cited lines (#380)', async ({ page }) => {
  await openApp(page, `http://127.0.0.1:${PORT}`);
  await page.locator('#tree [data-path="a.md"]').click();
  await expect(page.locator('#note')).toContainText('zebrafish lives here');
  await page.click('#editbtn');
  await expect(page.locator('#editbody')).toBeVisible();
  await page.fill('.ai-form input', 'where do zebrafish live?');
  await page.click('.ai-form button[type=submit]');
  await page.click('.ai-citations button');
  // the citation names file lines 4-6, the editor holds the whole file
  await expect(page.locator('#editbody')).toBeFocused();
  const [picked, want] = await page.$eval('#editbody', (t) => [
    t.value.slice(t.selectionStart, t.selectionEnd),
    t.value.split('\n').slice(3, 6).join('\n'),
  ]);
  expect(want.length).toBeGreaterThan(0);
  expect(picked).toBe(want);
});

test('save to note: preview, name clash banner, then saved with Open', async ({ page }) => {
  await openApp(page, `http://127.0.0.1:${PORT}`);
  await page.fill('.ai-form input', 'where do zebrafish live?');
  await page.click('.ai-form button[type=submit]');
  await expect(page.locator('.ai-citations button')).toHaveCount(1);
  await page.click('.ai-save');
  await expect(page.locator('.ai-save-preview')).toContainText('# Zebrafish');
  await expect(page.locator('.ai-save-name')).toHaveValue('ai/zebrafish.md');
  await page.fill('.ai-save-name', 'ai/taken.md');
  await page.click('.ai-save-confirm');
  await expect(page.locator('.ai-save-alert')).toContainText('already exists');
  await expect(page.locator('.ai-save-name')).toBeEditable();
  await page.fill('.ai-save-name', 'ai/free.md');
  await page.click('.ai-save-confirm');
  await expect(page.locator('.ai-save-done')).toContainText('Saved to ai/free.md');
  await expect(page.locator('.ai-save-open')).toBeVisible();
});

test('Stop ends the answer', async ({ page }) => {
  hold = true;
  await openApp(page, `http://127.0.0.1:${PORT}`);
  await page.fill('.ai-form input', 'question');
  await page.click('.ai-form button[type=submit]');
  await expect(page.locator('.ai-answer')).toContainText('Zebrafish live');
  const stop = page.locator('.ai-form button', { hasText: 'Stop' });
  await expect(stop).toBeVisible();
  await stop.click();
  await expect(stop).toBeHidden();
  await expect(page.locator('.ai-form button[type=submit]')).toBeEnabled();
});

test('switching notebook clears the panel and drops the old stream', async ({ page }) => {
  hold = true;
  await openApp(page, `http://127.0.0.1:${PORT}`);
  await page.fill('.ai-form input', 'question in A');
  await page.click('.ai-form button[type=submit]');
  await expect(page.locator('.ai-answer')).toContainText('Zebrafish live');
  await expect(page.locator('.ai-citations button')).toHaveCount(1);
  await page.selectOption('#notebooks', SLUG_B);
  await expect(page.locator('.ai-answer')).toHaveText('');
  await expect(page.locator('.ai-sources button')).toHaveCount(0);
  await expect(page.locator('.ai-citations button')).toHaveCount(0);
  await expect(page.locator('.ai-form input')).toHaveValue('');
  await expect(page.locator('.ai-form button', { hasText: 'Stop' })).toBeHidden();
  await page.waitForTimeout(800);
  await expect(page.locator('.ai-answer')).toHaveText('');
});

test('with the sidecar down the panel is hidden and notes still open', async ({ page }) => {
  await openApp(page, `http://127.0.0.1:${DEAD_PORT}`);
  await expect(page.locator('#ai-section')).toBeHidden();
  await page.locator('#tree [data-path="a.md"]').click();
  await expect(page.locator('#note')).toContainText('zebrafish lives here');
});

test('an ask only talks to the noteroot origin', async ({ page }) => {
  const origin = `http://127.0.0.1:${PORT}`;
  const urls = [];
  page.on('request', (r) => { if (r.url().startsWith('http')) urls.push(r.url()); });
  await openApp(page, origin);
  await page.fill('.ai-form input', 'where?');
  await page.click('.ai-form button[type=submit]');
  await expect(page.locator('.ai-citations button')).toHaveCount(1);
  expect(urls.length).toBeGreaterThan(0);
  expect(urls.filter((u) => !u.startsWith(`${origin}/`))).toEqual([]);
  expect(urls.some((u) => u.includes('/ai/chat'))).toBe(true);
  expect(urls.some((u) => u.includes(`:${AI_PORT}`))).toBe(false);
});
