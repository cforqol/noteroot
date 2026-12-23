/**
 * Integration test for #153: the sync engine wired into the app. The real
 * store runs on fake-indexeddb; the server is a fake fetch. An edit queued
 * offline is replayed when the app is back online, once, with the operation
 * id as Idempotency-Key and its base sha as If-Match.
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
const structure = []; // folder, rename and delete requests, in the order they arrive
const taken = new Set(); // paths the server already has: a create-only write there gets 412
let deleteStale = false; // a guarded delete finds the note changed elsewhere
const syncLog = []; // the engine's info lines: a run is over when as many finished as started
let down = false;
let putMode = 'ok'; // ok | html | conflict | stale (412 unless the write is guarded by the newer version)
let remoteRaw = RAW; // what the raw source route answers
let remoteEtag = 's1';
let sessionUser = null; // the signed-in account the session endpoint reports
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
  // A dead connection fails reads too. A read still in flight that is answered while
  // the test is "offline" would make the app declare itself online again (every
  // answer without the offline-cache tag does), under the test's feet.
  if (down) throw new TypeError('Failed to fetch');
  const u = new URL(url, 'http://x');
  const route = `${method} ${u.pathname}`;
  switch (route) {
    case 'POST /n/nb/folder':
      structure.push(['POST folder', JSON.parse(init.body).path, init.headers['Idempotency-Key'], puts.length]);
      return respond(201, {}, { 'Content-Type': 'application/json' });
    case 'PATCH /n/nb/note':
      structure.push(['PATCH note', init.body, init.headers['Idempotency-Key']]);
      return respond(200, {}, { 'Content-Type': 'application/json' });
    case 'DELETE /n/nb/note':
      structure.push(['DELETE note', u.searchParams.get('path'), init.headers['If-Match']]);
      if (deleteStale) return respond(412, { error: 'changed', currentSha: 'r2' }, { 'Content-Type': 'application/json' });
      return respond(200, { trashed: ['t'] }, { 'Content-Type': 'application/json' });
    case 'GET /api/v1/auth/session': return respond(200, { mode: 'forward', authenticated: true, user: sessionUser });
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, { name: '', path: '', isDir: true, children: [{ name: 'a.md', path: 'a.md', isDir: false, size: 1 }] });
    case 'GET /n/nb/note': return respond(200, { path: 'a.md', html: '<p>server copy</p>', sha: 's1', title: 'plain' });
    case 'GET /n/nb/raw': return respond(200, remoteRaw, { ETag: `"${remoteEtag}"` });
    case 'GET /n/nb/encryption': return respond(200, { enabled: false });
    case 'PUT /n/nb/note': {
      puts.push({ path: u.searchParams.get('path'), body: init.body, headers: init.headers, redirect: init.redirect });
      if (putMode === 'html') {
        return { ...respond(200, '<html>login</html>', { 'Content-Type': 'text/html' }), json: async () => { throw new SyntaxError('html'); } };
      }
      if (putMode === 'stale' && init.headers['If-Match'] !== `"${remoteEtag}"`) return respond(412, { error: 'changed', currentSha: remoteEtag }, { 'Content-Type': 'application/json' });
      if (putMode === 'conflict' && u.searchParams.get('path') === 'a.md') return respond(412, { error: 'changed', currentSha: 'remote9' }, { 'Content-Type': 'application/json' });
      if (taken.has(u.searchParams.get('path')) && init.headers['If-None-Match'] === '*') return respond(412, { error: 'exists', currentSha: 'remote1' }, { 'Content-Type': 'application/json' });
      return respond(200, { sha: `new-${puts.length}`, id: `ULID-${puts.length}` }, { 'Content-Type': 'application/json' });
    }
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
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

let saveNote;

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
  // The engine logs console.info('[sync]', 'replay started', {...}): the event name is the
  // second argument, so the whole line is kept for runsOpen() to match.
  jest.spyOn(console, 'info').mockImplementation((...a) => { syncLog.push(a.map(String).join(' ')); });
  global.__warns = [];
  jest.spyOn(console, 'warn').mockImplementation((...a) => { global.__warns.push(a.map(String).join(' ')); });
  localStorage.setItem('nr.editorPref', 'textarea');
  withoutWebCrypto();
  await import('../../app.js');
  ({ saveNote } = await import('../../lib/notes-api.js'));
  await until(() => $('tree').querySelectorAll('.node').length > 0, 'initial tree');
  $('tree').querySelector('[data-path="a.md"]').click(); // an online open proves the notebook is plain
  await until(() => $('note').textContent.includes('server copy'), 'note read');
  // The read is mirrored into the local store a moment later: an edit queued before
  // that write would be overwritten by it.
  await until(async () => (await withStore((s) => s.getNote('nb', 'a.md')))?.baseSha === 's1', 'the read kept in the local store');
});

afterAll(() => setOnline(true));

// The outbox is empty a moment before a run ends. A test that starts while the
// last one's run is still finishing sees that run's events and an extra run,
// so each test leaves the engine idle for the next.
const runsOpen = () => syncLog.filter((m) => m.includes('replay started')).length - syncLog.filter((m) => m.includes('replay finished')).length;
afterEach(async () => {
  await until(async () => runsOpen() === 0 && (await withStore((s) => s.listOutbox())).every((o) => o.state !== 'inflight'), 'engine idle');
});

// The test setup clears localStorage between tests: the online open above
// proved the notebook plain, so the marker it left is put back.
beforeEach(() => localStorage.setItem('nr.offline.plain', JSON.stringify(['nb'])));

async function goOffline() {
  down = true;
  setOnline(false);
}

test('an edit queued offline is sent once when the app is back online, with its key and base sha, then leaves the outbox', async () => {
  await goOffline();
  expect(await saveNote('nb', 'a.md', 'edited offline', { baseSha: 's1' })).toMatchObject({ queued: true });
  const [queued] = await withStore((s) => s.listOutbox());
  expect(queued).toMatchObject({ type: 'update', baseSha: 's1', state: 'pending' });
  puts.length = 0;
  expect(puts).toEqual([]);

  down = false;
  setOnline(true);
  await until(async () => (await withStore((s) => s.listOutbox())).length === 0, 'outbox drained');
  expect(puts).toHaveLength(1);
  expect(puts[0]).toMatchObject({ path: 'a.md', body: 'edited offline', redirect: 'manual' });
  expect(puts[0].headers['Idempotency-Key']).toBe(queued.opId);
  expect(puts[0].headers['If-Match']).toBe('"s1"');
  const copy = await withStore((s) => s.getNote('nb', 'a.md'));
  expect(copy).toMatchObject({ content: 'edited offline', dirty: false, baseSha: 'new-1' });
});

test('a login page in answer to a replayed edit pauses the engine; the outbox is untouched; after sign-in it continues', async () => {
  await goOffline();
  await saveNote('nb', 'a.md', 'second edit', { baseSha: 'new-1' });
  puts.length = 0;
  putMode = 'html';
  const finished = [];
  window.addEventListener('nr:replay-finished', (e) => finished.push(e.detail));
  down = false;
  setOnline(true);
  await until(() => finished.some((d) => d.outcome === 'needs-sign-in'), 'sign-in pause');
  const ops = await withStore((s) => s.listOutbox());
  expect(ops).toHaveLength(1);
  expect(ops[0]).toMatchObject({ state: 'pending', attempts: 0 });
  expect(puts).toHaveLength(1);

  putMode = 'ok';
  Object.defineProperty(document, 'hidden', { configurable: true, value: false });
  document.dispatchEvent(new Event('visibilitychange')); // back in the tab after signing in
  await until(async () => (await withStore((s) => s.listOutbox())).length === 0, 'resumed');
  expect(puts).toHaveLength(2);
  expect(puts[1].headers['Idempotency-Key']).toBe(ops[0].opId); // the same operation, same key
});

test('a 412 on replay keeps the remote, saves the local text as a conflict copy and records a conflict entry (#154)', async () => {
  await goOffline();
  await saveNote('nb', 'a.md', 'will conflict', { baseSha: 'new-2' });
  puts.length = 0;
  putMode = 'conflict';
  const finished = [];
  window.addEventListener('nr:replay-finished', (e) => finished.push(e.detail));
  const changed = [];
  window.addEventListener('nr:conflicts-changed', (e) => changed.push(e.detail.count));
  down = false;
  setOnline(true);
  await until(() => finished.some((d) => d.outcome === 'drained'), 'run finished');
  expect(await withStore((s) => s.listOutbox())).toEqual([]);
  const [entry] = await withStore((s) => s.listConflicts());
  expect(entry).toMatchObject({
    slug: 'nb', path: 'a.md', kind: 'edit-edit', localText: 'will conflict', remoteText: RAW, remoteSha: 's1',
  });
  expect(entry.copyPath).toMatch(/^a \(conflict \d{4}-\d{2}-\d{2}\)\.md$/);
  const copyPut = puts.find((p) => p.path === entry.copyPath);
  expect(copyPut).toMatchObject({ body: 'will conflict' });
  expect(copyPut.headers['If-None-Match']).toBe('*');
  expect(copyPut.headers['If-Match']).toBeUndefined();
  // The local copy is the remote text again, clean; the conflict is counted.
  expect(await withStore((s) => s.getNote('nb', 'a.md'))).toMatchObject({ content: RAW, dirty: false, baseSha: 's1' });
  expect(changed).toContain(1);
  putMode = 'ok';
});

test('an offline edit of other lines than the remote one is merged, not kept as a conflict copy (#316)', async () => {
  const base = 'one\ntwo\nthree\nfour\nfive\n';
  await withStore((s) => s.putNote('nb', 'a.md', { content: base, baseSha: 's1', dirty: false }));
  await goOffline();
  await saveNote('nb', 'a.md', 'ONE\ntwo\nthree\nfour\nfive\n', { baseSha: 's1' });
  expect((await withStore((s) => s.listOutbox()))[0].baseContent).toBe(base);
  const conflictsBefore = (await withStore((s) => s.listConflicts())).length;
  puts.length = 0;
  putMode = 'stale';
  remoteRaw = 'one\ntwo\nthree\nfour\nFIVE\n';
  remoteEtag = 's2';
  const finished = [];
  window.addEventListener('nr:replay-finished', (e) => finished.push(e.detail));
  const merged = [];
  window.addEventListener('nr:note-merged', (e) => merged.push(e.detail));
  down = false;
  setOnline(true);
  await until(() => finished.some((d) => d.outcome === 'drained'), 'run finished');
  expect(puts.map((p) => p.headers['If-Match'])).toEqual(['"s1"', '"s2"']);
  expect(puts[1].body).toBe('ONE\ntwo\nthree\nfour\nFIVE\n');
  expect(await withStore((s) => s.listOutbox())).toEqual([]);
  expect(await withStore((s) => s.listConflicts())).toHaveLength(conflictsBefore);
  expect(await withStore((s) => s.getNote('nb', 'a.md'))).toMatchObject({ content: 'ONE\ntwo\nthree\nfour\nFIVE\n', dirty: false });
  expect(merged).toEqual([{ slug: 'nb', path: 'a.md' }]);
  putMode = 'ok';
  remoteRaw = RAW;
  remoteEtag = 's1';
});

const pressButton = async (label) => {
  await until(() => [...document.querySelectorAll('button')].some((b) => b.textContent === label), `button ${label}`);
  [...document.querySelectorAll('button')].find((b) => b.textContent === label).click();
};
const dialogText = () => document.body.textContent;

describe('structure changes replay through the real store (#152)', () => {
  const queue = () => import('../../lib/offline-structure.js');
  // The conflict the earlier edit test left is not part of these.
  beforeEach(() => withStore(async (st) => { for (const c of await st.listConflicts()) await st.removeConflict(c.id); }));
  const outboxEmpty = async () => (await withStore((st) => st.listOutbox())).length === 0;

  test('a folder is created before its children, a rename and a delete follow, the server id replaces the temporary one', async () => {
    await withStore(async (st) => {
      await st.putNote('nb', 'old.md', { content: 'old text', baseSha: 's5' });
      await st.putNote('nb', 'gone.md', { content: 'gone text', baseSha: 'g1' });
    });
    await goOffline();
    const q = await queue();
    await q.queueCreateFolder('nb', 'fresh');
    await q.queueCreateNote('nb', 'fresh/n.md', 'brand new');
    await q.queueMoveNote('nb', 'old.md', 'fresh/moved.md');
    await q.queueDeleteNote('nb', 'gone.md');
    expect((await withStore((st) => st.listOutbox())).map((o) => o.type)).toEqual(['create', 'create', 'move', 'delete']);
    puts.length = 0;
    structure.length = 0;

    down = false;
    setOnline(true);
    await until(outboxEmpty, 'outbox drained');
    expect(structure.map((r) => r.slice(0, 2))).toEqual([
      ['POST folder', 'fresh'],
      ['PATCH note', JSON.stringify({ from: 'old.md', to: 'fresh/moved.md' })],
      ['DELETE note', 'gone.md'],
    ]);
    expect(structure[2][2]).toBe('"g1"'); // the guard is the version the user saw
    expect(puts).toHaveLength(1);
    expect(puts[0]).toMatchObject({ path: 'fresh/n.md', body: expect.stringContaining('brand new') });
    expect(puts[0].headers['If-None-Match']).toBe('*');
    expect(structure[0][3]).toBe(0); // no note was written when the folder was created
    const created = await withStore((st) => st.getNote('nb', 'fresh/n.md'));
    expect(created).toMatchObject({ dirty: false });
    expect(created.tempId).toBeUndefined();
    expect(created.serverId).toBe(`ULID-${puts.length}`);
    expect(await withStore((st) => st.getNote('nb', 'gone.md'))).toBeNull();
    expect(await withStore((st) => st.listConflicts())).toEqual([]);
  });

  test('a path the server has already is a create-create conflict that keeps the remote; a delete of a note edited elsewhere is not applied', async () => {
    await withStore((st) => st.putNote('nb', 'edited.md', { content: 'local view', baseSha: 'e1' }));
    await goOffline();
    const q = await queue();
    await q.queueCreateNote('nb', 'dup.md', 'my version');
    await q.queueDeleteNote('nb', 'edited.md');
    taken.add('dup.md');
    deleteStale = true;
    puts.length = 0;
    structure.length = 0;

    down = false;
    setOnline(true);
    await until(outboxEmpty, 'outbox drained');
    const entries = await withStore((st) => st.listConflicts());
    expect(entries.map((e) => [e.kind, e.path]).sort()).toEqual([['create-create', 'dup.md'], ['delete-edit', 'edited.md']]);
    const cc = entries.find((e) => e.kind === 'create-create');
    expect(cc.copyPath).toMatch(/^dup \(conflict .*\)\.md$/);
    expect(puts.map((p) => p.path)).toEqual(['dup.md', cc.copyPath]); // the remote note was never written
    expect(structure.filter((r) => r[0] === 'DELETE note')).toHaveLength(1); // tried once, refused
    taken.clear();
    deleteStale = false;
  });
});

describe('another account (#153)', () => {
  // The session reads as `user` (the page learns it when a run reads the session).
  const signInAs = async (user) => {
    sessionUser = user;
    down = false;
    // The run the reconnect starts reads the session and claims the data; it is over
    // when it announces it. Going on earlier queues the next edit, and changes the
    // session, under a run that is still reading the account and the outbox.
    const finished = new Promise((resolve) => window.addEventListener('nr:replay-finished', resolve, { once: true }));
    setOnline(false);
    setOnline(true);
    await finished;
    await until(async () => (await withStore((st) => st.getOwner())) === user, `owner ${user}`);
  };
  const editOffline = async (path = 'b.md') => {
    await goOffline();
    const res = await saveNote('nb', path, `${sessionUser} wrote ${path}`, { baseSha: 's1' });
    puts.length = 0;
    return res;
  };
  const goOnline = () => { down = false; setOnline(true); };
  const drained = () => until(async () => (await withStore((s) => s.listOutbox())).length === 0, 'outbox drained');

  test('edits queued by one account are not sent under another: the dialog names the account, Discard clears the store and the offline cache and continues', async () => {
    await withStore((s) => s.clear());
    await signInAs('alice');
    expect(await withStore((s) => s.getOwner())).toBe('alice');
    await editOffline();
    sessionUser = 'bob';
    goOnline();
    await until(() => dialogText().includes('Unsynced changes from another account (alice) are stored on this device'), 'the dialog');
    expect(puts).toEqual([]);
    expect(await withStore((s) => s.listOutbox())).toHaveLength(1);
    expect(window.caches.delete).not.toHaveBeenCalled();

    await pressButton('Discard');
    await until(async () => (await withStore((s) => s.listOutbox())).length === 0, 'store cleared');
    expect(puts).toEqual([]); // never sent
    expect(window.caches.delete).toHaveBeenCalledWith('noteroot-offline-v2');
    expect(window.caches.delete).toHaveBeenCalledWith('noteroot-offline-v1'); // the plain cache of an older release too (#357)
    expect(window.caches.delete).not.toHaveBeenCalledWith(expect.stringContaining('static'));
    await until(async () => (await withStore((s) => s.getOwner())) === 'bob', 'new owner recorded');
  });

  test('the same account replays normally', async () => {
    window.caches.delete.mockClear();
    await signInAs('alice'); // bob left nothing unsynced: the data follows the user
    expect(window.caches.delete).toHaveBeenCalledWith('noteroot-offline-v2'); // the previous account's read cache goes too
    expect(window.caches.delete).toHaveBeenCalledTimes(2); // the current cache and the plain one of an older release (#357)
    expect(await withStore((s) => s.getOwner())).toBe('alice');
    await editOffline();
    goOnline();
    await drained();
    expect(puts).toHaveLength(1);
  });

  test('B signs in after A\'s session expired with nothing queued: B\'s offline edit is queued and replayed as B', async () => {
    await signInAs('bob');
    expect(await withStore((s) => s.getOwner())).toBe('bob');
    expect(await editOffline()).toMatchObject({ queued: true });
    expect(await withStore((s) => s.listOutbox())).toHaveLength(1);
    goOnline();
    await drained();
    expect(puts).toHaveLength(1);
    expect(await withStore((s) => s.getOwner())).toBe('bob');
  });

  test('A\'s unsynced edit is on the device when B signs in: nothing is sent as B, Keep leaves it, and B\'s offline edit is refused', async () => {
    await signInAs('alice');
    await editOffline('b.md'); // alice's unsynced edit
    sessionUser = 'bob';
    goOnline();
    await pressButton('Keep');
    await until(() => syncLog.some((m) => m.includes('changes of another account kept')) || global.__warns.some((m) => m.includes('belong to another account')), 'the engine halted on the other account');
    expect(puts).toEqual([]);
    expect(await withStore((s) => s.listOutbox())).toHaveLength(1);

    await goOffline();
    await expect(saveNote('nb', 'c.md', 'bob wrote c', { baseSha: 's1' })).rejects.toMatchObject({
      accountMismatch: true,
      message: 'Unsynced changes from another account are stored on this device. Resolve them before editing offline.',
    });
    expect(await withStore((s) => s.listOutbox())).toHaveLength(1);
    expect(puts).toEqual([]);
  });

  test('Keep, then the account that owns the stored changes signs in again: replay resumes by itself', async () => {
    sessionUser = 'alice';
    down = false;
    document.dispatchEvent(new Event('visibilitychange')); // back in the tab after signing in
    setOnline(true);
    await drained();
    expect(puts).toHaveLength(1);
    expect(puts[0].body).toBe('alice wrote b.md');
  });
});
