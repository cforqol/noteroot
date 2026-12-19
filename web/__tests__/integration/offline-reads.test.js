/**
 * Integration test for #156: notes, tree and tags kept in the local store are
 * read without the server (editor start, sidebar, search), "Cache all notes"
 * fills the store, and Settings > Offline sizes and clears it. The real store
 * runs on fake-indexeddb; the server is a fake fetch that can go away.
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

const RAW_A = '---\nid: 01ABCDEFGHJKMNPQRSTVWXYZ0100\ntitle: Alpha note\ncreated: 2026-01-01T00:00\nupdated: 2026-01-01T00:00\n---\n\n# Alpha note\n\nbase text about gardens\n';
const RAW_B = '# Beta\n\nsecond note, mentions tomatoes\n';
const TREE = {
  name: '', path: '', isDir: true,
  children: [
    { name: 'a.md', path: 'a.md', isDir: false, size: 1 },
    { name: 'b.md', path: 'b.md', isDir: false, size: 1 },
    { name: 'dir', path: 'dir', isDir: true, children: [] },
  ],
};
let down = false;
let denied = null; // a note the server marks as not for keeping offline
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
  if (down) throw new TypeError('Failed to fetch');
  const method = (init.method || 'GET').toUpperCase();
  const u = new URL(url, 'http://x');
  const path = u.searchParams.get('path');
  switch (`${method} ${u.pathname}`) {
    case 'GET /api/v1/auth/session': return respond(200, { mode: 'login', authenticated: true, user: 'alice' });
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, TREE);
    case 'GET /n/nb/tags': return respond(200, { tags: { garden: ['a.md'] } });
    case 'GET /n/nb/note': return respond(200, { path, html: `<p>server copy of ${path}</p>`, sha: path === 'a.md' ? 's1' : 's2', title: path });
    case 'GET /n/nb/raw': return respond(200, path === 'a.md' ? RAW_A : RAW_B, {
      ETag: path === 'a.md' ? '"s1"' : '"s2"', ...(path === denied ? { 'X-Noteroot-Offline-Cache': 'deny' } : {}),
    });
    case 'GET /n/nb/encryption': return respond(200, { enabled: false });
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
const goOffline = () => { down = true; setOnline(false); };
const goOnline = () => { down = false; setOnline(true); };
const treeNames = () => $a('#tree .node .label').map((l) => l.textContent);

let deleteCache;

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
  deleteCache = jest.fn(async () => true);
  window.caches = { delete: deleteCache };
  jest.spyOn(console, 'info').mockImplementation(() => {});
  jest.spyOn(console, 'debug').mockImplementation(() => {});
  jest.spyOn(console, 'warn').mockImplementation(() => {});
  localStorage.setItem('nr.editorPref', 'textarea');
  withoutWebCrypto();
  await import('../../app.js');
  await until(() => $('tree').querySelectorAll('.node').length > 0, 'initial tree');
});

afterAll(() => setOnline(true));
// The setup clears localStorage after each test; the marker is what an online open leaves.
beforeEach(() => {
  localStorage.setItem('nr.offline.plain', JSON.stringify(['nb']));
  localStorage.setItem('nr.editorPref', 'textarea');
});

test('opening a note online keeps its markdown with the sha, and the tree and tags are kept too', async () => {
  $q('#tree [data-path="a.md"]').click();
  await until(() => $('note').textContent.includes('server copy of a.md'), 'note read');
  await until(async () => (await withStore((s) => s.getNote('nb', 'a.md')))?.baseSha === 's1', 'copy kept');
  const copy = await withStore((s) => s.getNote('nb', 'a.md'));
  expect(copy).toMatchObject({ content: RAW_A, baseSha: 's1', dirty: false });
  await until(async () => (await withStore((s) => s.getTreeData('nb')))?.tags, 'tree and tags kept');
  const kept = await withStore((s) => s.getTreeData('nb'));
  expect(kept.tree.children.map((c) => c.name)).toEqual(['a.md', 'b.md', 'dir']);
  expect(kept.tags).toEqual({ garden: ['a.md'] });
});

test('offline, the kept copy opens as source, and the editor starts from it', async () => {
  goOffline();
  $q('#tree [data-path="b.md"]').click(); // never opened: nothing kept
  await until(() => /isn't saved for offline reading/.test($('note').textContent), 'not saved message');
  $q('#tree [data-path="a.md"]').click();
  await until(() => $('offline-copy-banner'), 'offline copy banner');
  expect($('note').textContent).toContain('base text about gardens');
  expect($('unsynced-banner')).toBeNull();
  $('editbtn').click();
  await until(() => !$('editor').hidden && $('editbody').value.includes('base text about gardens'), 'editor');
  // A save is queued against the sha the copy was fetched at.
  $('editbody').value += 'edited offline\n';
  $('editbody').dispatchEvent(new Event('input'));
  $('savebtn').click();
  await until(() => /Saved on this device/.test($('savestate').textContent), 'queued');
  const ops = await withStore((s) => s.listOutbox());
  expect(ops[0]).toMatchObject({ type: 'update', path: 'a.md', baseSha: 's1' });
  $('closebtn').click();
  await until(() => $('editor').hidden, 'editor closed');
});

test('offline, the sidebar and the tags are drawn from the store, with the queued changes on top', async () => {
  window.dispatchEvent(new CustomEvent('nr:replay-finished', { detail: { outcome: 'drained', sent: 0 } }));
  // The request would fail (no server, no service worker here): the tree can only come from the store.
  await until(() => $a('#tree .node.unsynced').length > 0, 'queued edit marked in the redrawn tree');
  expect(treeNames()).toEqual(['a', 'b', 'dir']);
});

test('offline, search looks through the kept notes and says so', async () => {
  await withStore((s) => s.putNote('nb', 'b.md', { content: RAW_B, baseSha: 's2' }));
  $('q').value = 'tomatoes';
  $('q').dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
  await until(() => $q('#note .local-search-label'), 'local results');
  expect($q('#note .local-search-label').textContent).toBe('offline: cached notes only');
  expect($a('#note .hit .muted').map((p) => p.textContent)).toEqual(['b.md']);
  $q('#note .hit').click();
  await until(() => $('offline-copy-banner'), 'result opened from the kept copy');
  expect($('note').textContent).toContain('second note, mentions tomatoes');
});

test('the live search box uses the kept notes offline too', async () => {
  const box = $('sidebar-results');
  $('sidebar-q').value = 'gardens';
  $('sidebar-q').dispatchEvent(new Event('input'));
  await until(() => box.querySelector('.local-search-label'), 'live local results');
  expect([...box.querySelectorAll('.hit .muted')].map((p) => p.textContent)).toEqual(['a.md']);
  $('sidebar-q').value = '';
  $('sidebar-q').dispatchEvent(new Event('input'));
  await until(() => !box.querySelector('.local-search-label'), 'cleared');
});

test('Settings > Offline counts the store; Clear cache removes clean copies and keeps unsynced changes by default', async () => {
  goOnline(); // the queued edit stays queued: the replay below is not waited for
  down = true; // ... but the server is unreachable, so it cannot be sent
  setOnline(false);
  $('settingsbtn').click();
  await until(() => /\d/.test($('offline-cache-size').textContent) && $('offline-cache-size').textContent !== 'Calculating…', 'size shown');
  expect($('offline-cache-size').textContent).not.toMatch(/^0 ?B$/);
  const before = (await withStore((s) => s.listNotes('nb'))).length;
  expect(before).toBe(2);

  $('clear-offline-cache').click();
  await until(() => $q('.modal.dialog'), 'confirmation');
  expect($q('.modal.dialog').textContent).toMatch(/1 unsaved note copy, 1 queued change/);
  const cancel = [...$a('.modal.dialog button')].find((b) => b.textContent === 'Cancel');
  cancel.click();
  await until(() => /1 unsynced change/.test($('toast').textContent) || /2 unsynced changes/.test($('toast').textContent), 'kept message');
  expect(await withStore((s) => s.listOutbox())).toHaveLength(1);
  const left = await withStore((s) => s.listNotes('nb'));
  expect(left.map((n) => n.path)).toEqual(['a.md']);
  expect(left[0].dirty).toBe(true);
  expect(await withStore((s) => s.getTreeData('nb'))).toBeNull();
  expect(deleteCache).toHaveBeenCalled();
});

test('confirming the question discards the unsynced changes too', async () => {
  $('clear-offline-cache').click();
  await until(() => $q('.modal.dialog'), 'confirmation');
  $q('.modal.dialog form').dispatchEvent(new Event('submit', { cancelable: true }));
  await until(async () => (await withStore((s) => s.listOutbox())).length === 0, 'outbox emptied');
  expect(await withStore((s) => s.listNotes('nb'))).toEqual([]);
  await until(() => /Unsynced changes were removed too/.test($('toast').textContent), 'discard message');
});

test('with nothing unsynced Clear cache asks nothing', async () => {
  goOnline();
  await withStore((s) => s.putNote('nb', 'c.md', { content: 'clean', baseSha: 'x' }));
  $('clear-offline-cache').click();
  await until(async () => (await withStore((s) => s.listNotes('nb'))).length === 0, 'cleaned');
  expect($q('.modal.dialog')).toBeNull();
});

const rootMenu = () => $q('#tree .root-zone .row-menu');
async function cacheAll() {
  $('toast').textContent = '';
  rootMenu().click();
  await until(() => $q('.ctx-menu .ctx-item'), 'root menu');
  $q('.ctx-menu .ctx-item').click();
  await until(() => /^Cached all \d+ notes/.test($('toast').textContent), 'cache all done');
}

test('"Cache all notes for offline" also keeps every note as an editable copy at its sha', async () => {
  goOnline();
  await cacheAll();
  const notes = await withStore((s) => s.listNotes('nb'));
  expect(notes.map((n) => [n.path, n.baseSha, n.dirty]).sort()).toEqual([['a.md', 's1', false], ['b.md', 's2', false]]);
});

test('a note the server marks as not for keeping is not stored, and a copy kept earlier goes', async () => {
  denied = 'b.md';
  await cacheAll();
  expect((await withStore((s) => s.listNotes('nb'))).map((n) => n.path)).toEqual(['a.md']);
  denied = null;
});

test('an excluded folder is left out of the offline search and of the kept tree', async () => {
  const { excludeScope, resetExclusions } = await import('../../lib/offline-policy.js');
  resetExclusions(); // the denied note of the test before is still excluded in memory
  await withStore((s) => s.putNote('nb', 'dir/x.md', { content: '# Hidden\n\nmentions tomatoes too\n', baseSha: 'sx' }));
  await withStore((s) => s.putNote('nb', 'b.md', { content: RAW_B, baseSha: 's2' }));
  await withStore((s) => s.putTreeData('nb', { tree: { ...TREE, children: [...TREE.children, { name: 'secret', path: 'secret', isDir: true, children: [] }] } }));
  excludeScope('nb', 'dir');
  excludeScope('nb', 'secret');
  goOffline();
  $('q').value = 'tomatoes';
  $('q').dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
  await until(() => $q('#note .hit'), 'local results');
  expect($a('#note .hit .muted').map((p) => p.textContent)).toEqual(['b.md']);
  window.dispatchEvent(new CustomEvent('nr:replay-finished', { detail: { outcome: 'drained', sent: 0 } }));
  await sleep(100);
  expect($a('#tree [data-path]').map((n) => n.dataset.path)).not.toContain('secret');
  resetExclusions();
  goOnline();
});

test('data of another known account is not shown offline: no search hits, no kept copy', async () => {
  await withStore((s) => s.claimAccount('someone-else'));
  goOffline();
  $('q').value = 'tomatoes';
  $('q').dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
  await until(() => /No matches/.test($('note').textContent), 'no hits');
  expect($q('#note .hit')).toBeNull();
  $q('#tree [data-path="a.md"]').click();
  await until(() => /isn't saved for offline reading/.test($('note').textContent), 'not saved message');
  expect($('offline-copy-banner')).toBeNull();
});
