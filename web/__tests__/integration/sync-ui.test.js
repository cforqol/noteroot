/**
 * Integration test for #155: the sync indicator, the offline notice, the
 * pending-changes list and its Retry / Discard, wired into the app. The real
 * store runs on fake-indexeddb; the server is a fake fetch.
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

const RAW = '---\nid: 01ABCDEFGHJKMNPQRSTVWXYZ0100\ntitle: plain\ncreated: 2026-01-01T00:00\nupdated: 2026-01-01T00:00\n---\n\n# plain\n\nbase text\n';
const puts = [];
let down = false;
let refuse = false; // a PUT of an existing note is refused with 403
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
  const method = (init.method || 'GET').toUpperCase();
  if (down && method !== 'GET') throw new TypeError('Failed to fetch');
  const u = new URL(url, 'http://x');
  switch (`${method} ${u.pathname}`) {
    case 'GET /api/v1/auth/session': return respond(200, { mode: 'forward', authenticated: true, user: null });
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, { name: '', path: '', isDir: true, children: [{ name: 'a.md', path: 'a.md', isDir: false, size: 1 }] });
    case 'GET /n/nb/note': return respond(200, { path: 'a.md', html: '<p>server copy</p>', sha: 's1', title: 'plain' });
    case 'GET /n/nb/raw': return respond(200, RAW, { ETag: '"s1"' });
    case 'GET /n/nb/encryption': return respond(200, { enabled: false });
    case 'PUT /n/nb/note': {
      puts.push({ path: u.searchParams.get('path'), body: init.body, headers: init.headers });
      if (refuse && !init.headers['If-None-Match']) return respond(403, { error: 'forbidden' }, { 'Content-Type': 'application/json' });
      return respond(200, { sha: `new-${puts.length}`, id: `ULID-${puts.length}` }, { 'Content-Type': 'application/json' });
    }
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
const $q = (sel) => document.querySelector(sel);
const $a = (sel) => [...document.querySelectorAll(sel)];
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

const infoLog = [];
let saveNote;
let createNote;

beforeAll(async () => {
  globalThis.indexedDB = new IDBFactory();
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
  jest.spyOn(console, 'info').mockImplementation((...a) => { infoLog.push(a.map(String).join(' ').slice(0, 120)); });
  jest.spyOn(console, 'debug').mockImplementation(() => {});
  jest.spyOn(console, 'warn').mockImplementation(() => {});
  localStorage.setItem('nr.editorPref', 'textarea');
  withoutWebCrypto();
  await import('../../app.js');
  ({ saveNote, createNote } = await import('../../lib/notes-api.js'));
  await until(() => $('tree').querySelectorAll('.node').length > 0, 'initial tree');
  $q('#tree [data-path="a.md"]').click(); // an online open proves the notebook is plain
  await until(() => $('note').textContent.includes('server copy'), 'note read');
  await sleep(50);
});

afterAll(() => setOnline(true));

// A run is over when as many finished as started; its lock is released a moment
// later, so a test that goes online right away waits for that too (as offline-sync does).
const runsOpen = () => infoLog.filter((m) => m.includes('replay started')).length - infoLog.filter((m) => m.includes('replay finished')).length;
afterEach(async () => {
  await until(() => runsOpen() === 0, 'engine idle');
  await sleep(30);
  await until(() => runsOpen() === 0, 'engine idle');
});
beforeEach(() => localStorage.setItem('nr.offline.plain', JSON.stringify(['nb'])));

const kind = () => $('sync-status').dataset.kind;

test('offline with two queued changes the indicator says 2 pending, the notice says changes will sync, and it is announced', async () => {
  expect(kind()).toBe('idle');
  down = true;
  setOnline(false);
  await saveNote('nb', 'a.md', 'edit one', { baseSha: 's1' });
  await createNote('nb', 'b.md', 'brand new');
  await until(() => kind() === 'pending' && $('sync-status-label').textContent === '2 pending', 'two pending');
  expect($('netstatus').textContent).toBe('Offline: changes will sync');
  expect($('netstatus').title).not.toMatch(/read-only/);
  expect($('sync-status').getAttribute('aria-label')).toContain('2 changes will sync when you are back online');
  expect($('sync-live').textContent).toMatch(/2 changes will sync/);
  expect($('sync-signin').hidden).toBe(true);
});

test('the list shows both, opens from the indicator and closes with Escape', async () => {
  $('sync-status').click();
  await until(() => $a('.sync-panel .sync-item').length === 2, 'list');
  const text = $q('.sync-panel').textContent;
  expect(text).toContain('Edit');
  expect(text).toContain('a.md');
  expect(text).toContain('b.md');
  expect(text).toContain('Offline. 2 changes will sync');
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
  expect($q('.sync-panel')).toBeNull();
});

test('back online the replay drains, the indicator returns to idle and the unsynced marks are gone', async () => {
  down = false;
  setOnline(true);
  await until(async () => (await withStore((s) => s.listOutbox())).length === 0, 'outbox drained');
  await until(() => kind() === 'idle', 'idle again');
  expect($('sync-status-label').hidden).toBe(true);
  expect($('netstatus').hidden).toBe(true);
  await until(() => $a('#tree .node.unsynced').length === 0, 'unsynced marks cleared');
});

test('a refused change shows as an error with Retry and Discard; Discard keeps the text as a new note', async () => {
  down = true;
  setOnline(false);
  await saveNote('nb', 'a.md', 'refused text', { baseSha: 'new-1' });
  refuse = true;
  puts.length = 0;
  down = false;
  setOnline(true);
  await until(() => kind() === 'error', 'error state');
  expect($('sync-status-label').textContent).toBe('1 failed');
  $('sync-status').click();
  await until(() => $a('.sync-panel .sync-item').length === 1, 'list');
  expect($q('.sync-item-error').textContent).toContain('HTTP 403');
  const buttons = $a('.sync-panel .sync-item button').map((b) => b.textContent);
  expect(buttons).toEqual(['Retry', 'Discard']);

  $a('.sync-panel .sync-item button').find((b) => b.textContent === 'Discard').click();
  await until(() => $q('.modal.dialog'), 'confirmation');
  expect($q('.modal.dialog [name=keep]').checked).toBe(true);
  $q('.modal.dialog form').dispatchEvent(new Event('submit', { cancelable: true }));
  await until(async () => (await withStore((s) => s.listOutbox())).length === 0, 'operation removed');
  const kept = puts.find((p) => p.body === 'refused text' && /conflict/.test(p.path));
  expect(kept.path).toMatch(/^a \(conflict \d{4}-\d{2}-\d{2}\)\.md$/);
  await until(() => kind() === 'idle', 'idle after discard');
  await until(() => $q('.sync-empty'), 'empty list');
  refuse = false;
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
});

test('Retry sends a failed change again', async () => {
  down = true;
  setOnline(false);
  await saveNote('nb', 'a.md', 'second try', { baseSha: 'new-1' });
  refuse = true;
  down = false;
  setOnline(true);
  await until(() => kind() === 'error', 'error state');
  refuse = false;
  puts.length = 0;
  $('sync-status').click();
  await until(() => $a('.sync-panel .sync-item button').some((b) => b.textContent === 'Retry'), 'retry button');
  $a('.sync-panel .sync-item button').find((b) => b.textContent === 'Retry').click();
  await until(() => puts.some((p) => p.body === 'second try'), 'sent again');
  await until(() => kind() === 'idle', 'idle after retry');
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
});
