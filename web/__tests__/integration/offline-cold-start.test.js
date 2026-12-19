/**
 * Integration test for #156 (QA-2.1): the app starts while the session cannot
 * be read (login mode, no network yet: the session user stays unknown) and the
 * local store already has an owner. The owner's own cached notes, tree and
 * search must still work; the unknown user is never taken for another account.
 */
import { jest } from '@jest/globals';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import { IDBFactory } from 'fake-indexeddb';
import { openOfflineStore } from '../../lib/offline-store.js';
import { setOnline } from '../../lib/offline.js';
import { withoutWebCrypto, restoreWebCrypto } from '../mocks/no-webcrypto.js';

afterAll(restoreWebCrypto);

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const RAW_A = '# Alpha\n\nbase text about gardens\n';
const TREE = {
  name: '', path: '', isDir: true,
  children: [{ name: 'a.md', path: 'a.md', isDir: false, size: 1 }],
};
let down = false;
const respond = (status, body, headers = {}) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: (k) => headers[k] || '' },
  json: async () => body,
  clone() { return respond(status, body, headers); },
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  // The session can never be read in this test: the user stays unknown.
  if (down || u.pathname === '/api/v1/auth/session') throw new TypeError('Failed to fetch');
  switch (`${(init.method || 'GET').toUpperCase()} ${u.pathname}`) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, TREE);
    case 'GET /n/nb/encryption': return respond(200, { enabled: false });
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
const $q = (sel) => document.querySelector(sel);
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond, label = 'condition') {
  for (let i = 0; i < 400; i += 1) {
    if (await cond()) return;
    await sleep(5);
  }
  throw new Error(`timed out waiting for ${label}`);
}
async function withStore(fn) {
  const s = await openOfflineStore({ indexedDB: globalThis.indexedDB, storage: null, log: { debug() {}, warn() {} } });
  try {
    return await fn(s);
  } finally {
    s.close();
  }
}

beforeAll(async () => {
  globalThis.indexedDB = new IDBFactory();
  // What an earlier online run left: an owner, a kept copy and a kept tree.
  await withStore(async (s) => {
    await s.claimAccount('alice');
    await s.putNote('nb', 'a.md', { content: RAW_A, baseSha: 's1' });
    await s.putTreeData('nb', { tree: TREE });
  });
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
  window.caches = { delete: jest.fn(async () => true) };
  jest.spyOn(console, 'info').mockImplementation(() => {});
  jest.spyOn(console, 'debug').mockImplementation(() => {});
  jest.spyOn(console, 'warn').mockImplementation(() => {});
  localStorage.setItem('nr.editorPref', 'textarea');
  withoutWebCrypto();
  await import('../../app.js');
  await until(() => $('tree').querySelectorAll('.node').length > 0, 'initial tree');
});

afterAll(() => setOnline(true));
beforeEach(() => {
  localStorage.setItem('nr.offline.plain', JSON.stringify(['nb']));
  localStorage.setItem('nr.editorPref', 'textarea');
});

test('with the session unknown, the stored owner still reads its own note and searches its own notes offline', async () => {
  down = true;
  setOnline(false);
  $q('#tree [data-path="a.md"]').click();
  await until(() => $('offline-copy-banner'), 'kept copy opened');
  expect($('note').textContent).toContain('base text about gardens');

  $('q').value = 'gardens';
  $('q').dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
  await until(() => $q('#note .hit'), 'local results');
  expect([...document.querySelectorAll('#note .hit .muted')].map((p) => p.textContent)).toEqual(['a.md']);
  expect(await withStore((s) => s.getOwner())).toBe('alice');
});
