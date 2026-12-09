/**
 * Integration tests for #231: the read-only banner of the note storage,
 * driven by the real index.html and app.js against a fake API.
 */
import { jest } from '@jest/globals';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');
const appSrc = readFileSync(join(here, '..', '..', 'app.js'), 'utf8');

const respond = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: () => '' },
  json: async () => body,
  text: async () => JSON.stringify(body),
});

let status = { enabled: false, readOnly: false };
let statusCalls = 0;
let statusStatus = 200;

async function fakeFetch(url) {
  const u = new URL(url, 'http://x');
  switch (`GET ${u.pathname}`) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'alpha' }] });
    case 'GET /n/alpha/tree': return respond(200, { name: '', path: '', isDir: true, children: [] });
    case 'GET /api/v1/storage/status':
      statusCalls += 1;
      return statusStatus === 200 ? respond(200, { notes: status }) : respond(statusStatus, { error: 'x' });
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

async function bootApp() {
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
  await until(() => $('notebooks').value === 'alpha', 'booted');
}

beforeEach(() => {
  jest.resetModules();
  localStorage.clear();
  status = { enabled: false, readOnly: false };
  statusCalls = 0;
  statusStatus = 200;
});

describe('read-only note storage banner (#231)', () => {
  test('the banner is a polite live region, hidden by default', () => {
    document.documentElement.innerHTML = html.replace(/<script[\s\S]*?<\/script>/g, '');
    const el = $('storage-banner');
    expect(el.getAttribute('role')).toBe('status');
    expect(el.getAttribute('aria-live')).toBe('polite');
    expect(el.hidden).toBe(true);
  });

  test('notes not in an object store: no banner', async () => {
    await bootApp();
    await until(() => statusCalls > 0, 'asked');
    expect($('storage-banner').hidden).toBe(true);
  });

  test('read-only: the banner says so and that notes can still be read', async () => {
    status = { enabled: true, readOnly: true };
    await bootApp();
    await until(() => !$('storage-banner').hidden, 'banner');
    await until(() => $('storage-banner').textContent !== '', 'banner text');
    expect($('storage-banner').textContent).toMatch(/read-only/i);
    expect($('storage-banner').textContent).toMatch(/still read/i);
    // The notebook tree stays usable.
    expect($('tree')).not.toBeNull();
  });

  test('writable store: no banner', async () => {
    status = { enabled: true, readOnly: false };
    await bootApp();
    await until(() => statusCalls > 0, 'asked');
    await sleep(20);
    expect($('storage-banner').hidden).toBe(true);
  });

  test('an old server without the route does not break boot', async () => {
    statusStatus = 404;
    await bootApp();
    await until(() => statusCalls > 0, 'asked');
    expect($('storage-banner').hidden).toBe(true);
  });

  test('a save refused as read-only asks the server for the state again', () => {
    // The save error path refreshes the banner on the stable error code.
    expect(appSrc).toMatch(/e\.code === "storage_read_only"\) storageStatus\.refresh\(\)/);
  });
});
