/**
 * Integration test for #236: Settings, Integrations shows what the S3
 * backend was seen to support, and Probe again redraws it.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const respond = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: () => '' },
  json: async () => body,
  text: async () => JSON.stringify(body),
});

const caps = (cond) => ({
  put: { ok: true }, get: { ok: true }, head: { ok: true }, delete: { ok: true }, 'list-v2': { ok: true },
  'conditional-writes': cond,
});

let s3Configured = true;
let statusProbe = { addressing: 'path', probedAt: '2026-12-09T10:00:00Z', caps: caps({ ok: false, reason: 'not honoured' }) };
let probeCalls = 0;

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const route = `${(init.method || 'GET').toUpperCase()} ${u.pathname}`;
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, { name: '', path: '', isDir: true, children: [] });
    case 'GET /api/v1/integrations/status':
      return respond(200, { karakeep: false, slink: false, s3: s3Configured, ...(s3Configured && statusProbe ? { s3Probe: statusProbe } : {}) });
    case 'POST /api/v1/integrations/s3/probe':
      probeCalls += 1;
      return respond(200, { ok: true, probe: { addressing: 'path', probedAt: '2026-12-09T11:00:00Z', caps: caps({ ok: true }) } });
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond, label = 'condition') {
  for (let i = 0; i < 400; i += 1) {
    if (cond()) return;
    await sleep(5);
  }
  throw new Error(`timed out waiting for ${label}`);
}

beforeAll(async () => {
  document.documentElement.innerHTML = html.replace(/<script[\s\S]*?<\/script>/g, '');
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (media) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} }),
  });
  global.ResizeObserver = window.ResizeObserver = class {
    observe() {} unobserve() {} disconnect() {}
  };
  globalThis.fetch = fakeFetch;
  window.fetch = fakeFetch;
  await import('../../app.js');
  await until(() => $('notebooks').value === 'nb', 'booted');
});

const item = (c) => document.querySelector(`#s3-capabilities li[data-capability="${c}"]`);

test('the recorded probe is listed, a missing capability is stated as text', async () => {
  $('settingsbtn').click();
  await until(() => item('put'), 'capability list');
  expect(item('put').textContent).toBe('Write objects: works');
  expect(item('conditional-writes').textContent).toBe('Conditional writes (optional): missing (not honoured)');
  expect($('probe-s3').disabled).toBe(false);
  expect($('s3-capabilities').getAttribute('role')).toBe('status');
});

test('Probe again asks the server and redraws the list', async () => {
  $('probe-s3').click();
  await until(() => item('conditional-writes')?.dataset.ok === 'true', 'redrawn');
  expect(probeCalls).toBe(1);
  expect($('probe-s3').disabled).toBe(false);
});

test('without S3 there is no list to show and nothing to probe', async () => {
  s3Configured = false;
  $('settings-close').click();
  $('settingsbtn').click();
  await until(() => $('s3-capabilities').textContent === 'Not probed yet.', 'hint');
  expect($('probe-s3').disabled).toBe(true);
});
