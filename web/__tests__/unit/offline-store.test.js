/**
 * IndexedDB local note store and outbox (#150).
 */
import { jest } from '@jest/globals';
import { IDBFactory, IDBObjectStore, IDBDatabase } from 'fake-indexeddb';
import {
  openOfflineStore, tryOpenOfflineStore, MIGRATIONS, DB_NAME, LIVE_PAD_MS,
  OfflineStoreError, OfflineStoreQuotaError, OfflineStoreUnavailableError, identityCodec,
} from '../../lib/offline-store.js';

const quiet = { debug() {}, warn() {} };

function memStorage(init = {}) {
  const m = new Map(Object.entries(init));
  return {
    get length() { return m.size; },
    key: (i) => [...m.keys()][i] ?? null,
    getItem: (k) => (m.has(k) ? m.get(k) : null),
    setItem: (k, v) => m.set(k, String(v)),
    removeItem: (k) => m.delete(k),
    has: (k) => m.has(k),
  };
}

let idb;
let counter;
const open = (extra = {}) => openOfflineStore({
  indexedDB: idb, log: quiet, storage: memStorage(), newId: () => `id${++counter}`, ...extra,
});

beforeEach(() => {
  idb = new IDBFactory();
  counter = 0;
});

describe('schema', () => {
  test('an empty database gets the current schema and readable stores', async () => {
    const s = await open();
    expect(await s.schemaVersion()).toBe(3);
    expect(await s.listOutbox()).toEqual([]);
    expect(await s.listNotes('work')).toEqual([]);
    s.close();
  });

  test('an older database upgrades in place and keeps its records', async () => {
    const v4 = { ...MIGRATIONS, 4(db, tx) { tx.objectStore('notes').createIndex('extra', 'updatedAt'); } };
    const a = await open();
    await a.putNote('work', 'a.md', { content: 'one', dirty: true });
    a.close();
    const b = await open({ schema: { version: 4, migrations: v4 } });
    expect((await b.getNote('work', 'a.md')).content).toBe('one');
    b.close();
  });

  test('a failing upgrade step reports the store as unavailable', async () => {
    const bad = { 1() { throw new Error('boom'); } };
    await expect(open({ schema: { version: 1, migrations: bad } })).rejects.toBeInstanceOf(OfflineStoreUnavailableError);
  });

  test('an older code version against a newer schema is unavailable', async () => {
    const v4 = { ...MIGRATIONS, 4() {} };
    (await open({ schema: { version: 4, migrations: v4 } })).close();
    await expect(open()).rejects.toMatchObject({ kind: 'newer_schema' });
  });

  test('missing IndexedDB is unavailable', async () => {
    await expect(openOfflineStore({ indexedDB: null })).rejects.toMatchObject({ kind: 'no_indexeddb' });
  });

  test('an open() that throws is unavailable', async () => {
    const throwing = { open() { throw new Error('denied'); } };
    await expect(open({ indexedDB: throwing })).rejects.toMatchObject({ kind: 'open_failed' });
  });

  test('a blocked open is unavailable', async () => {
    const blocked = { open() { const r = {}; setTimeout(() => r.onblocked()); return r; } };
    await expect(open({ indexedDB: blocked })).rejects.toMatchObject({ kind: 'blocked' });
  });

  test('tryOpenOfflineStore degrades to null and informs once per call', async () => {
    const onUnavailable = jest.fn();
    const warn = jest.fn();
    expect(await tryOpenOfflineStore({ indexedDB: null, onUnavailable, log: { warn } })).toBeNull();
    expect(onUnavailable).toHaveBeenCalledWith('no_indexeddb');
    expect(warn).toHaveBeenCalled();
    expect(await tryOpenOfflineStore({ indexedDB: null })).toBeNull();
  });

  test('tryOpenOfflineStore opens normally and degrades to null when the crash pad cannot be imported', async () => {
    const s = await tryOpenOfflineStore({ indexedDB: idb, storage: memStorage(), log: quiet });
    expect(await s.schemaVersion()).toBe(3);
    s.close();
    const failing = { seal: async () => { throw new Error('seal'); }, open: async (v) => v };
    const storage = memStorage({ 'nr.pad.work.a.md': JSON.stringify({ content: 'x' }) });
    // A crash pad that cannot be imported is "unavailable", so the app goes on online-only (#317).
    expect(await tryOpenOfflineStore({ indexedDB: idb, storage, codec: failing, log: quiet })).toBeNull();
    await expect(openOfflineStore({ indexedDB: idb, storage, codec: failing, log: quiet })).rejects.toMatchObject({ kind: 'import_failed', cause: expect.objectContaining({ message: 'seal' }) });
  });
});

describe('queue edge cases (#317)', () => {
  test('a note copy queued without a path is refused, not stored with a null path', async () => {
    const s = await open();
    await expect(s.enqueue({ type: 'update', slug: 'work' }, { note: { content: 'x' } })).rejects.toThrow('needs a path');
    expect(await s.listOutbox()).toEqual([]);
    expect(await s.listNotes('work')).toEqual([]);
    s.close();
  });

  test('completing an operation that is gone stores no note copy and says so', async () => {
    const s = await open();
    expect(await s.completeOp(999, { note: { path: 'a.md', fields: { content: 'x' } } })).toBe(false);
    expect(await s.listNotes('work')).toEqual([]);
    const op = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' });
    expect(await s.completeOp(op.seq, { note: { path: 'a.md', fields: { content: 'done', dirty: false } } })).toBe(true);
    expect((await s.getNote('work', 'a.md')).content).toBe('done');
    const op2 = await s.enqueue({ type: 'update', slug: 'work', path: 'b.md' });
    expect(await s.completeOp(op2.seq)).toBe(true);
    s.close();
  });

  test('a duplicate operation id is a typed error, and nothing of the second is stored', async () => {
    const s = await open();
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', opId: 'same' });
    await expect(s.enqueue({ type: 'update', slug: 'work', path: 'b.md', opId: 'same' }, { note: { path: 'b.md', fields: { content: 'x' } } }))
      .rejects.toMatchObject({ name: 'OfflineStoreError', kind: 'duplicate_op' });
    expect((await s.listOutbox()).map((o) => o.path)).toEqual(['a.md']);
    expect(await s.getNote('work', 'b.md')).toBeNull();
    await expect(s.enqueue({ type: 'update', slug: 'work', path: 'c.md', opId: 'x' }, { note: { path: 'c.md', fields: { content: 'x' } } }).then(() => s.close())).resolves.toBeUndefined();
  });

  test('an open that succeeds after it was reported blocked closes its connection', async () => {
    const close = jest.fn();
    const blocked = { open() { const r = { result: { close } }; setTimeout(() => { r.onblocked(); r.onsuccess(); }); return r; } };
    await expect(open({ indexedDB: blocked })).rejects.toMatchObject({ kind: 'blocked' });
    await new Promise((r) => setTimeout(r, 5));
    expect(close).toHaveBeenCalledTimes(1);
  });
});

describe('notes', () => {
  test('put, get, list, replace and remove', async () => {
    const s = await open();
    const n = await s.putNote('work', 'a.md', { content: 'x', baseSha: 's1' });
    expect(n).toMatchObject({ slug: 'work', path: 'a.md', content: 'x', baseSha: 's1', dirty: false });
    await s.putNote('work', 'a.md', { content: 'y', dirty: true });
    const got = await s.getNote('work', 'a.md');
    expect(got).toMatchObject({ content: 'y', baseSha: 's1', dirty: true, id: n.id });
    await s.putNote('other', 'a.md', { content: 'z' });
    expect(await s.listNotes('work')).toHaveLength(1);
    expect(await s.getNote('work', 'nope.md')).toBeNull();
    expect(await s.removeNote('work', 'a.md')).toBe(true);
    expect(await s.removeNote('work', 'a.md')).toBe(false);
    s.close();
  });

  test('records keep paths and content inside the sealed field only', async () => {
    const s = await open();
    await s.putNote('work', 'secret/path.md', { content: 'TOP SECRET' });
    s.close();
    const raw = await new Promise((resolve) => {
      const r = idb.open(DB_NAME);
      r.onsuccess = () => {
        const g = r.result.transaction('notes').objectStore('notes').getAll();
        g.onsuccess = () => resolve(g.result);
      };
    });
    const clear = { ...raw[0] };
    delete clear.sealed;
    expect(JSON.stringify(clear)).not.toMatch(/TOP SECRET|path\.md/);
  });

  test('a codec seals and opens every payload', async () => {
    const codec = {
      seal: jest.fn(async (v) => ({ box: JSON.stringify(v) })),
      open: jest.fn(async (v) => JSON.parse(v.box)),
    };
    const s = await open({ codec });
    await s.putNote('work', 'a.md', { content: 'x' });
    expect((await s.getNote('work', 'a.md')).content).toBe('x');
    expect(codec.seal).toHaveBeenCalled();
    expect(await identityCodec.seal(1)).toBe(1);
    expect(await identityCodec.open(2)).toBe(2);
  });
});

describe('outbox', () => {
  test('operations come back in enqueue order with unique ids', async () => {
    const s = await open();
    for (const p of ['a', 'b', 'c']) await s.enqueue({ type: 'update', slug: 'work', path: `${p}.md`, baseSha: 's' });
    const ops = await s.listOutbox();
    expect(ops.map((o) => o.path)).toEqual(['a.md', 'b.md', 'c.md']);
    expect(new Set(ops.map((o) => o.opId)).size).toBe(3);
    expect(ops[0]).toMatchObject({ state: 'pending', attempts: 0, type: 'update', baseSha: 's' });
  });

  test('an operation may carry its note copy in the same transaction', async () => {
    const s = await open();
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' }, { note: { fields: { content: 'v', dirty: true } } });
    expect((await s.getNote('work', 'a.md')).content).toBe('v');
    await s.enqueue({ type: 'create', slug: 'work', path: 'b.md' }, { note: { path: 'b.md', content: 'w', dirty: true } });
    expect((await s.getNote('work', 'b.md')).content).toBe('w');
  });

  test('bad operations are rejected', async () => {
    const s = await open();
    await expect(s.enqueue({ type: 'zap', slug: 'w', path: 'a' })).rejects.toBeInstanceOf(TypeError);
    await expect(s.enqueue({ type: 'update', path: 'a' })).rejects.toBeInstanceOf(TypeError);
    await expect(s.enqueue(null)).rejects.toBeInstanceOf(TypeError);
  });

  test('updateOp changes state and fields, a missing op is null', async () => {
    const s = await open();
    const { seq } = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' });
    const next = await s.updateOp(seq, { state: 'failed', attempts: 2, lastError: { kind: 'http', status: 400 } });
    expect(next).toMatchObject({ state: 'failed', attempts: 2 });
    expect((await s.listOutbox())[0]).toMatchObject({ state: 'failed', lastError: { status: 400 }, seq });
    expect(await s.updateOp(999, { state: 'paused' })).toBeNull();
  });

  test('completeOp drops the op and stores the note result together', async () => {
    const s = await open();
    const { seq } = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' }, { note: { content: 'v', dirty: true } });
    await s.completeOp(seq, { note: { path: 'a.md', fields: { baseSha: 'new', dirty: false } } });
    expect(await s.listOutbox()).toEqual([]);
    expect(await s.getNote('work', 'a.md')).toMatchObject({ baseSha: 'new', dirty: false, content: 'v' });
    const b = await s.enqueue({ type: 'delete', slug: 'work', path: 'b.md' });
    await s.completeOp(b.seq);
    await s.completeOp(12345, { note: { path: 'x.md', content: 'ignored' } });
    expect(await s.listOutbox()).toEqual([]);
  });
});

describe('failures', () => {
  test('a quota error is typed and leaves nothing partial', async () => {
    const s = await open();
    await s.putNote('work', 'a.md', { content: 'old' });
    const proto = IDBObjectStore.prototype;
    const realAdd = proto.add;
    proto.add = function add() {
      throw Object.assign(new Error('full'), { name: 'QuotaExceededError' });
    };
    try {
      await expect(s.enqueue({ type: 'update', slug: 'work', path: 'a.md' }, { note: { content: 'new', dirty: true } }))
        .rejects.toBeInstanceOf(OfflineStoreQuotaError);
    } finally {
      proto.add = realAdd;
    }
    expect(await s.listOutbox()).toEqual([]);
    expect((await s.getNote('work', 'a.md')).content).toBe('old');
  });

  test('other errors pass through; a closed database is unavailable', async () => {
    const s = await open({ codec: { seal: async () => { throw new Error('seal'); }, open: async (v) => v } });
    await expect(s.putNote('work', 'a.md', { content: 'x' })).rejects.toThrow('seal');
    const t = await open();
    t.close();
    await expect(t.listOutbox()).rejects.toBeInstanceOf(OfflineStoreUnavailableError);
    expect(new OfflineStoreQuotaError() instanceof OfflineStoreError).toBe(true);
  });

  test('a transaction that aborts without an error still rejects', async () => {
    const s = await open();
    const spy = jest.spyOn(IDBObjectStore.prototype, 'put').mockImplementation(function put() {
      this.transaction.abort();
      return {};
    });
    try {
      await expect(s.putNote('work', 'a.md', { content: 'x' })).rejects.toBeDefined();
    } finally {
      spy.mockRestore();
    }
  });
});

describe('crash pad import', () => {
  const pad = (o) => JSON.stringify({ tab: 't', baseSha: 'sha', savedAt: 1, ...o });

  test('pads become dirty copies and their keys go only after the copy reads back', async () => {
    const storage = memStorage({
      'nr.pad.work.a.md': pad({ content: 'draft' }),
      'nr.pad.work.dir/b.md': pad({ content: 'two', baseSha: undefined }),
      'unrelated': 'x',
    });
    const s = await open({ storage });
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'draft', baseSha: 'sha', dirty: true });
    expect((await s.getNote('work', 'dir/b.md')).content).toBe('two');
    expect(storage.has('nr.pad.work.a.md')).toBe(false);
    expect(storage.has('unrelated')).toBe(true);
  });

  test('corrupt pads, pads without a path and notes already dirty are left in place', async () => {
    const storage = memStorage({
      'nr.pad.work.bad.md': '{',
      'nr.pad.work.nocontent.md': pad({ content: 5 }),
      'nr.pad.work': pad({ content: 'no path' }),
      'nr.pad.work.keep.md': pad({ content: 'pad' }),
    });
    const first = await open({ storage: memStorage() });
    await first.putNote('work', 'keep.md', { content: 'local', dirty: true });
    first.close();
    const s = await open({ storage });
    expect(storage.has('nr.pad.work.bad.md')).toBe(true);
    expect(storage.has('nr.pad.work.nocontent.md')).toBe(true);
    expect(storage.has('nr.pad.work')).toBe(true);
    expect(storage.has('nr.pad.work.keep.md')).toBe(true);
    expect((await s.getNote('work', 'keep.md')).content).toBe('local');
  });

  test('a pad is kept when the copy does not read back equal', async () => {
    const storage = memStorage({ 'nr.pad.work.a.md': pad({ content: 'draft' }) });
    const codec = { seal: async (v) => ({ ...v, content: 'altered' }), open: async (v) => v };
    const s = await open({ storage, codec });
    expect(storage.has('nr.pad.work.a.md')).toBe(true);
    expect(await s.importCrashPad(storage)).toEqual({ imported: 0, skipped: 1 });
  });

  test('a pad imported twice is not duplicated and storage-less opens skip the import', async () => {
    const s = await open({ storage: null });
    const storage = memStorage({ 'nr.pad.work.a.md': pad({ content: 'draft' }) });
    expect(await s.importCrashPad(storage)).toEqual({ imported: 1, skipped: 0 });
    expect(await s.importCrashPad(storage)).toEqual({ imported: 0, skipped: 0 });
    expect(await s.listNotes('work')).toHaveLength(1);
  });

  test('an accept filter keeps refused drafts in place and counts them as skipped', async () => {
    const storage = memStorage({
      'nr.pad.work.a.md': pad({ content: 'ok' }),
      'nr.pad.locked.b.md': pad({ content: 'protected' }),
    });
    const accept = jest.fn((slug) => slug === 'work');
    const s = await open({ storage, accept });
    expect(accept).toHaveBeenCalledWith('locked', 'b.md');
    expect((await s.getNote('work', 'a.md')).content).toBe('ok');
    expect(await s.getNote('locked', 'b.md')).toBeNull();
    expect(storage.has('nr.pad.locked.b.md')).toBe(true);
    expect(storage.has('nr.pad.work.a.md')).toBe(false);
  });

  describe('a live tab owns its pad (#326)', () => {
    const NOW = 1_000_000;
    const at = (age) => NOW - age;

    test('a pad of another tab written within the window stays, with its key', async () => {
      const storage = memStorage({ 'nr.pad.work.a.md': pad({ tab: 'other', content: 'live', savedAt: at(LIVE_PAD_MS - 1) }) });
      const s = await open({ storage, now: () => NOW, tabId: 'me' });
      expect(await s.getNote('work', 'a.md')).toBeNull();
      expect(storage.has('nr.pad.work.a.md')).toBe(true);
      expect(await s.importCrashPad(storage, { tabId: 'me' })).toEqual({ imported: 0, skipped: 1 });
    });

    test('a pad of another tab older than the window, or without a usable savedAt, is imported', async () => {
      const storage = memStorage({
        'nr.pad.work.old.md': pad({ tab: 'other', content: 'old', savedAt: at(LIVE_PAD_MS) }),
        'nr.pad.work.nodate.md': pad({ tab: 'other', content: 'nodate', savedAt: undefined }),
      });
      const s = await open({ storage, now: () => NOW, tabId: 'me' });
      expect((await s.getNote('work', 'old.md')).content).toBe('old');
      expect((await s.getNote('work', 'nodate.md')).content).toBe('nodate');
      expect(storage.has('nr.pad.work.old.md')).toBe(false);
    });

    test('a fresh pad of this tab (string or getter) or without a tab field is imported', async () => {
      const storage = memStorage({
        'nr.pad.work.mine.md': pad({ tab: 'me', content: 'mine', savedAt: at(1) }),
        'nr.pad.work.legacy.md': pad({ tab: undefined, content: 'legacy', savedAt: at(1) }),
      });
      const s = await open({ storage, now: () => NOW, tabId: () => 'me' });
      expect((await s.getNote('work', 'mine.md')).content).toBe('mine');
      expect((await s.getNote('work', 'legacy.md')).content).toBe('legacy');
      expect(storage.has('nr.pad.work.mine.md')).toBe(false);
    });

    test('without a tab id every fresh pad that names a tab is kept', async () => {
      const storage = memStorage({ 'nr.pad.work.a.md': pad({ tab: 'x', content: 'c', savedAt: at(5) }) });
      await open({ storage, now: () => NOW });
      expect(storage.has('nr.pad.work.a.md')).toBe(true);
    });

    test('the pad is imported once the other tab has been quiet for the window', async () => {
      let t = NOW;
      const storage = memStorage({ 'nr.pad.work.a.md': pad({ tab: 'other', content: 'x', savedAt: NOW }) });
      const s = await open({ storage, now: () => t, tabId: 'me' });
      expect(storage.has('nr.pad.work.a.md')).toBe(true);
      t = NOW + LIVE_PAD_MS;
      expect(await s.importCrashPad(storage, { tabId: 'me' })).toEqual({ imported: 1, skipped: 0 });
      expect(storage.has('nr.pad.work.a.md')).toBe(false);
    });
  });

  test('the default storage is localStorage', async () => {
    localStorage.setItem('nr.pad.work.ls.md', pad({ content: 'from ls' }));
    const s = await openOfflineStore({ indexedDB: idb, log: quiet, newId: () => `i${++counter}` });
    expect((await s.getNote('work', 'ls.md')).content).toBe('from ls');
    expect(localStorage.getItem('nr.pad.work.ls.md')).toBeNull();
  });
});

describe('listing dirty copies (#151)', () => {
  test('returns the unsynced copies of every notebook and no clean ones', async () => {
    const s = await open();
    await s.putNote('work', 'a.md', { content: 'a', dirty: true });
    await s.putNote('home', 'b.md', { content: 'b', dirty: true });
    await s.putNote('work', 'clean.md', { content: 'c' });
    const dirty = await s.listDirty();
    expect(dirty.map((n) => [n.slug, n.path, n.content]).sort()).toEqual([['home', 'b.md', 'b'], ['work', 'a.md', 'a']]);
    await s.putNote('work', 'a.md', { dirty: false });
    expect((await s.listDirty()).map((n) => n.path)).toEqual(['b.md']);
  });
});

describe('persistence', () => {
  test('pending operations and dirty copies survive a reopen', async () => {
    const a = await open();
    await a.enqueue({ type: 'update', slug: 'work', path: 'a.md' }, { note: { content: 'v', dirty: true } });
    a.close();
    const b = await open();
    expect(await b.listOutbox()).toHaveLength(1);
    expect((await b.getNote('work', 'a.md')).dirty).toBe(true);
  });

  test('default id and clock work without injection', async () => {
    const s = await openOfflineStore({ indexedDB: idb, storage: null, log: undefined });
    const n = await s.putNote('work', 'a.md', { content: 'x' });
    expect(n.id).toMatch(/^[0-9a-f]{32}$/);
    expect(n.updatedAt).toBeGreaterThan(0);
  });
});

describe('defaults', () => {
  test('the default log writes debug lines to the console', async () => {
    const dbg = jest.spyOn(console, 'debug').mockImplementation(() => {});
    const s = await openOfflineStore({ indexedDB: idb, storage: null });
    await s.enqueue({ type: 'delete', slug: 'work', path: 'a.md' });
    expect(dbg).toHaveBeenCalledWith('[offline-store]', 'operation queued', expect.not.objectContaining({ path: expect.anything() }));
    dbg.mockRestore();
  });

  test('a localStorage that throws on access means no crash-pad import', async () => {
    const desc = Object.getOwnPropertyDescriptor(globalThis, 'localStorage');
    Object.defineProperty(globalThis, 'localStorage', { configurable: true, get() { throw new Error('denied'); } });
    try {
      const s = await openOfflineStore({ indexedDB: idb, log: quiet });
      expect(await s.listNotes('work')).toEqual([]);
    } finally {
      if (desc) Object.defineProperty(globalThis, 'localStorage', desc);
      else delete globalThis.localStorage;
    }
  });

  test('the version change of another tab closes this connection', async () => {
    const s = await openOfflineStore({ indexedDB: idb, storage: null, log: quiet });
    const v4 = { ...MIGRATIONS, 4() {} };
    const t = await openOfflineStore({ indexedDB: idb, storage: null, log: quiet, schema: { version: 4, migrations: v4 } });
    await expect(s.listOutbox()).rejects.toBeInstanceOf(OfflineStoreUnavailableError);
    t.close();
  });
});

describe('edge cases', () => {
  test('a rejected request aborts the transaction and surfaces the error', async () => {
    const s = await open();
    const { seq } = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' });
    await expect(s.enqueue({ type: 'update', slug: 'work', path: 'b.md', seq })).rejects.toBeDefined();
    expect(await s.listOutbox()).toHaveLength(1);
  });

  test('completeOp stores a note given without a fields wrapper', async () => {
    const s = await open();
    const { seq } = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' });
    await s.completeOp(seq, { note: { path: 'a.md', content: 'q', baseSha: 'n' } });
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'q', baseSha: 'n' });
  });

  test('tryOpenOfflineStore without options reports missing IndexedDB', async () => {
    expect(await tryOpenOfflineStore()).toBeNull();
  });
});

describe('concurrency and uniqueness', () => {
  test('concurrent writes to one note keep a single record', async () => {
    const s = await open();
    await Promise.all([
      s.putNote('work', 'a.md', { content: 'one' }),
      s.putNote('work', 'a.md', { content: 'two', dirty: true }),
    ]);
    const all = await s.listNotes('work');
    expect(all).toHaveLength(1);
    expect(all[0]).toMatchObject({ content: 'two', dirty: true });
  });

  test('concurrent patches of one operation are all applied', async () => {
    const s = await open();
    const { seq } = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' });
    await Promise.all([s.updateOp(seq, { attempts: 5 }), s.updateOp(seq, { state: 'paused' })]);
    expect((await s.listOutbox())[0]).toMatchObject({ attempts: 5, state: 'paused' });
  });

  test('an update cannot revive an operation that completed meanwhile', async () => {
    const s = await open();
    const { seq } = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' });
    await Promise.all([s.completeOp(seq), s.updateOp(seq, { attempts: 1 })]);
    expect(await s.listOutbox()).toEqual([]);
  });

  test('a serialized write that fails does not block the next one', async () => {
    const s = await open();
    await expect(s.enqueue({ type: 'bad', slug: 'work', path: 'a.md' })).rejects.toBeInstanceOf(TypeError);
    await expect(s.enqueue({ type: 'delete', slug: 'work', path: 'a.md' })).resolves.toMatchObject({ seq: 1 });
  });

  test('a caller-supplied duplicate operation id is rejected', async () => {
    const s = await open();
    await s.enqueue({ type: 'delete', slug: 'work', path: 'a.md', opId: 'same' });
    await expect(s.enqueue({ type: 'delete', slug: 'work', path: 'b.md', opId: 'same' })).rejects.toBeDefined();
    expect(await s.listOutbox()).toHaveLength(1);
  });

  test('a failing crash-pad import closes the connection and is reported as unavailable', async () => {
    const storage = memStorage({ 'nr.pad.work.a.md': JSON.stringify({ content: 'x' }) });
    const failing = { seal: async () => { throw new Error('seal'); }, open: async (v) => v };
    const close = jest.spyOn(IDBDatabase.prototype, 'close');
    await expect(openOfflineStore({ indexedDB: idb, storage, codec: failing, log: quiet })).rejects.toMatchObject({ kind: 'import_failed' });
    expect(close).toHaveBeenCalled();
    close.mockRestore();
  });
});

// The tree snapshot and conflicts stores have no writers yet (#154, #156):
// the tests put records straight into the database.
function rawPut(storeName, rec) {
  return new Promise((resolve, reject) => {
    const o = idb.open(DB_NAME);
    o.onsuccess = () => {
      const db = o.result;
      const tx = db.transaction(storeName, 'readwrite');
      tx.objectStore(storeName).put(rec);
      tx.oncomplete = () => { db.close(); resolve(); };
      tx.onerror = () => reject(tx.error);
    };
    o.onerror = () => reject(o.error);
  });
}

async function seed(s) {
  for (const slug of ['work', 'home']) {
    await s.enqueue({ type: 'update', slug, path: 'a.md' }, { note: { content: `${slug} text`, dirty: true } });
    await s.putNote(slug, 'clean.md', { content: 'c' });
    await rawPut('tree', { slug, snapshot: {} });
    await rawPut('conflicts', { id: `c-${slug}`, slug });
  }
}

describe('countUnsynced and clear (#158)', () => {
  test('counts dirty copies, queued operations and conflicts, per notebook or overall', async () => {
    const s = await open();
    await seed(s);
    expect(await s.countUnsynced('work')).toEqual({ dirtyNotes: 1, outbox: 1, conflicts: 1, blobs: 0 });
    expect(await s.countUnsynced()).toEqual({ dirtyNotes: 2, outbox: 2, conflicts: 2, blobs: 0 });
    expect(await s.countUnsynced('nope')).toEqual({ dirtyNotes: 0, outbox: 0, conflicts: 0, blobs: 0 });
  });

  test('clear(slug) removes one notebook everywhere and leaves the others', async () => {
    const s = await open();
    await seed(s);
    await s.clear('work');
    expect(await s.listNotes('work')).toEqual([]);
    expect(await s.countUnsynced('work')).toEqual({ dirtyNotes: 0, outbox: 0, conflicts: 0, blobs: 0 });
    expect(await s.listNotes('home')).toHaveLength(2);
    expect((await s.listOutbox()).map((o) => o.slug)).toEqual(['home']);
    expect(await s.countUnsynced('home')).toEqual({ dirtyNotes: 1, outbox: 1, conflicts: 1, blobs: 0 });
  });

  test('clear() with no slug empties every store but keeps the schema version', async () => {
    const s = await open();
    await seed(s);
    await s.clear();
    expect(await s.countUnsynced()).toEqual({ dirtyNotes: 0, outbox: 0, conflicts: 0, blobs: 0 });
    expect(await s.listNotes('home')).toEqual([]);
    expect(await s.schemaVersion()).toBe(3);
  });

  test('clearing an empty notebook is a no-op', async () => {
    const s = await open();
    await expect(s.clear('work')).resolves.toBeUndefined();
  });
});

describe('completeUpdate and conflict fields (#153)', () => {
  const queue = (s, path, content, baseSha = 's0', slug = 'work') => s.enqueue(
    { type: 'update', slug, path, baseSha },
    { note: { path, fields: { content, dirty: true, baseSha } } },
  );

  test('drops the operation and makes the local copy clean at the response sha, in one go', async () => {
    const s = await open();
    const { seq } = await queue(s, 'a.md', 'text');
    expect(await s.completeUpdate(seq, { sha: 's1', sentContent: 'text' })).toEqual({ requeued: false });
    expect(await s.listOutbox()).toEqual([]);
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'text', baseSha: 's1', dirty: false });
    expect(await s.listDirty()).toEqual([]);
  });

  test('later updates of the note take the new sha as their base and the copy stays dirty', async () => {
    const s = await open();
    const first = await queue(s, 'a.md', 'one');
    await s.updateOp(first.seq, { state: 'inflight' });
    const second = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 's0' }, { note: { path: 'a.md', fields: { content: 'two', dirty: true } } });
    await queue(s, 'other.md', 'x');
    expect(await s.completeUpdate(first.seq, { sha: 's1', sentContent: 'one' })).toEqual({ requeued: false });
    const ops = await s.listOutbox();
    expect(ops.map((o) => [o.path, o.baseSha, o.seq])).toEqual([['a.md', 's1', second.seq], ['other.md', 's0', ops[1].seq]]);
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'two', baseSha: 's1', dirty: true });
  });

  test('text that changed after the send stays dirty and gets a successor update when none is queued', async () => {
    const s = await open();
    const { seq } = await queue(s, 'a.md', 'sent');
    await s.putNote('work', 'a.md', { content: 'edited meanwhile', dirty: true });
    expect(await s.completeUpdate(seq, { sha: 's1', sentContent: 'sent' })).toEqual({ requeued: true });
    const ops = await s.listOutbox();
    expect(ops).toHaveLength(1);
    expect(ops[0]).toMatchObject({ type: 'update', path: 'a.md', baseSha: 's1', state: 'pending', attempts: 0 });
    expect(ops[0].opId).not.toBe((await queue(s, 'z.md', 'z')).opId);
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'edited meanwhile', dirty: true, baseSha: 's1' });
  });

  test('an answer without a sha clears the base, leaves later updates alone and keeps the old base for a successor', async () => {
    const s = await open();
    const { seq } = await queue(s, 'a.md', 'sent');
    await s.putNote('work', 'a.md', { content: 'newer', dirty: true });
    await s.completeUpdate(seq, { sha: undefined, sentContent: 'sent' });
    expect((await s.listOutbox())[0].baseSha).toBe('s0');
    expect((await s.getNote('work', 'a.md')).baseSha).toBeNull();

    const t = await open({ name: 'other-db' });
    const a = await queue(t, 'a.md', 'one');
    await t.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 'stale' }, { note: { path: 'a.md', fields: { content: 'two', dirty: true } } });
    await t.completeUpdate(a.seq, { sentContent: 'one' });
    expect((await t.listOutbox())[0].baseSha).toBe('stale');
  });

  test('a merged send (#316) turns an untouched copy into the merged text, clean; later updates of a plain send lose the stale base text', async () => {
    const s = await open();
    const first = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 's0', baseContent: 'base' }, { note: { path: 'a.md', fields: { content: 'local', dirty: true, baseSha: 's0' } } });
    expect((await s.listOutbox())[0].baseContent).toBe('base');
    await s.updateOp(first.seq, { state: 'inflight' });
    expect(await s.completeUpdate(first.seq, { sha: 's2', sentContent: 'merged', replaces: 'local' })).toEqual({ requeued: false });
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'merged', baseSha: 's2', dirty: false });

    const t = await open({ name: 'merge-db' });
    const a = await t.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 's0', baseContent: 'base' }, { note: { path: 'a.md', fields: { content: 'one', dirty: true } } });
    await t.enqueue({ type: 'update', slug: 'work', path: 'b.md', baseSha: 's0', baseContent: 'x' });
    await t.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 's0', baseContent: 'stale' });
    await t.completeUpdate(a.seq, { sha: 's2', sentContent: 'one' });
    const ops = await t.listOutbox();
    expect(ops.find((o) => o.path === 'a.md')).toMatchObject({ baseSha: 's2' });
    expect(ops.find((o) => o.path === 'a.md').baseContent).toBeUndefined();
    expect(ops.find((o) => o.path === 'b.md').baseContent).toBe('x');
  });

  test('a merged send keeps text typed after the merge began, dirty, with a successor update', async () => {
    const s = await open();
    const { seq } = await queue(s, 'a.md', 'local');
    await s.putNote('work', 'a.md', { content: 'typed meanwhile', dirty: true });
    expect(await s.completeUpdate(seq, { sha: 's2', sentContent: 'merged', replaces: 'local' })).toEqual({ requeued: true });
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'typed meanwhile', dirty: true, baseSha: 's0' });
  });

  test('text typed during a merged send keeps the old base so it cannot overwrite the merged remote lines', async () => {
    const s = await open();
    const first = await queue(s, 'a.md', 'local');
    await s.updateOp(first.seq, { state: 'inflight' });
    const queued = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 's0' }, { note: { path: 'a.md', fields: { content: 'typed', dirty: true } } });
    expect(await s.completeUpdate(first.seq, { sha: 's2', sentContent: 'merged', replaces: 'local' })).toEqual({ requeued: false });
    expect((await s.listOutbox()).find((o) => o.seq === queued.seq).baseSha).toBe('s0');
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'typed', dirty: true, baseSha: 's0' });

    const t = await open({ name: 'merge-db-2' });
    const a = await queue(t, 'a.md', 'local');
    await t.putNote('work', 'a.md', { content: 'typed', dirty: true });
    expect(await t.completeUpdate(a.seq, { sha: 's2', sentContent: 'merged', replaces: 'local' })).toEqual({ requeued: true });
    expect((await t.listOutbox())[0]).toMatchObject({ baseSha: 's0' });
  });

  test('an operation that is gone (the store was cleared) resolves to null and writes nothing', async () => {
    const s = await open();
    const { seq } = await queue(s, 'a.md', 'text');
    await s.clear();
    expect(await s.completeUpdate(seq, { sha: 's1', sentContent: 'text' })).toBeNull();
    expect(await s.listNotes('work')).toEqual([]);
  });

  test('an operation whose local copy is missing still completes', async () => {
    const s = await open();
    const { seq } = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 's0' });
    expect(await s.completeUpdate(seq, { sha: 's1', sentContent: 'x' })).toEqual({ requeued: false });
    expect(await s.listOutbox()).toEqual([]);
    expect(await s.listNotes('work')).toEqual([]);
  });

  test('the server sha of a 412 is stored with the operation, readable after a reopen', async () => {
    const s = await open();
    const { seq } = await queue(s, 'a.md', 'text');
    await s.updateOp(seq, { state: 'conflict', currentSha: 'remote-sha', lastError: { kind: 'conflict', status: 412 } });
    s.close();
    const again = await open();
    expect((await again.listOutbox())[0]).toMatchObject({ state: 'conflict', currentSha: 'remote-sha', lastError: { kind: 'conflict', status: 412 } });
  });
});

describe('owner of the local data (#153)', () => {
  test('is null at first, can be set and changed, and survives reopening', async () => {
    const s = await open();
    expect(await s.getOwner()).toBeNull();
    await s.setOwner('alice');
    expect(await s.getOwner()).toBe('alice');
    await s.setOwner('bob');
    expect(await s.getOwner()).toBe('bob');
    s.close();
    const again = await open();
    expect(await again.getOwner()).toBe('bob');
    again.close();
  });

  test('clearing everything forgets the owner but keeps the schema version; clearing one notebook keeps it', async () => {
    const s = await open();
    await s.setOwner('alice');
    await s.clear('work');
    expect(await s.getOwner()).toBe('alice');
    await s.clear();
    expect(await s.getOwner()).toBeNull();
    expect(await s.schemaVersion()).toBe(3);
  });

  test('a rotated operation id is stored (the unique index sees the new one only)', async () => {
    const s = await open();
    const a = await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', opId: 'old-key' });
    await s.enqueue({ type: 'update', slug: 'work', path: 'b.md', opId: 'other' });
    await s.updateOp(a.seq, { opId: 'new-key' });
    expect((await s.listOutbox()).map((o) => o.opId)).toEqual(['new-key', 'other']);
    await s.enqueue({ type: 'update', slug: 'work', path: 'c.md', opId: 'old-key' }); // the old key is free again
    await expect(s.updateOp(a.seq, { opId: 'other' })).rejects.toBeTruthy(); // never a duplicate
    expect((await s.listOutbox()).map((o) => o.opId)).toEqual(['new-key', 'other', 'old-key']);
  });
});

describe('claimAccount (#153 QA-2.1)', () => {
  test('claims an unowned store, keeps the same user, and reports foreign data with unsynced work untouched', async () => {
    const s = await open();
    expect(await s.claimAccount('alice')).toBe('claimed');
    expect(await s.claimAccount('alice')).toBe('same');
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' }, { note: { path: 'a.md', fields: { content: 'x', dirty: true } } });
    expect(await s.claimAccount('bob')).toBe('foreign');
    expect(await s.getOwner()).toBe('alice');
    expect(await s.listOutbox()).toHaveLength(1);
  });

  test('replaces an owner that has nothing unsynced and clears that account\'s copies', async () => {
    const s = await open();
    await s.setOwner('alice');
    await s.putNote('work', 'clean.md', { content: 'alice clean', baseSha: 's' });
    expect(await s.claimAccount('bob')).toBe('replaced');
    expect(await s.getOwner()).toBe('bob');
    expect(await s.listNotes('work')).toEqual([]);
    expect(await s.schemaVersion()).toBe(3);
  });

  test('a dirty copy or a conflict also counts as unsynced work', async () => {
    const s = await open();
    await s.setOwner('alice');
    await s.putNote('work', 'd.md', { content: 'x', dirty: true });
    expect(await s.claimAccount('bob')).toBe('foreign');
    await s.removeNote('work', 'd.md');
    expect(await s.claimAccount('bob')).toBe('replaced');
  });
});

describe('claimAccount is atomic (#153 QA-3.2)', () => {
  test('the count, the clear and the owner are one readwrite transaction over every store involved', async () => {
    const s = await open();
    await s.setOwner('alice');
    await s.putNote('work', 'clean.md', { content: 'x', baseSha: 's' });
    const spy = jest.spyOn(IDBDatabase.prototype, 'transaction');
    try {
      expect(await s.claimAccount('bob')).toBe('replaced');
      expect(spy).toHaveBeenCalledTimes(1);
      expect(spy.mock.calls[0][0].slice().sort()).toEqual(['blobs', 'conflicts', 'meta', 'notes', 'outbox', 'tree']);
      expect(spy.mock.calls[0][1]).toBe('readwrite');
    } finally {
      spy.mockRestore();
    }
  });

  test('an edit another tab queues around the claim is never wiped: foreign, or kept after the clear', async () => {
    for (let delay = 0; delay < 6; delay += 1) {
      idb = new IDBFactory();
      const tab1 = await open();
      const tab2 = await open();
      await tab1.setOwner('alice');
      await tab1.putNote('work', 'clean.md', { content: 'x', baseSha: 's' });
      const claim = tab1.claimAccount('bob');
      for (let i = 0; i < delay; i += 1) await Promise.resolve();
      const queued = tab2.enqueue({ type: 'update', slug: 'work', path: 'e.md' }, { note: { path: 'e.md', fields: { content: 'edit', dirty: true } } });
      const [result] = await Promise.all([claim, queued]);
      expect(['foreign', 'replaced']).toContain(result);
      expect(await tab1.listOutbox()).toHaveLength(1);
      expect((await tab1.getNote('work', 'e.md'))?.content).toBe('edit');
      expect(await tab1.getOwner()).toBe(result === 'foreign' ? 'alice' : 'bob');
      tab1.close();
      tab2.close();
    }
  });

  test('an edit queued before the claim\'s transaction makes it foreign and nothing is cleared', async () => {
    const tab1 = await open();
    const tab2 = await open();
    await tab1.setOwner('alice');
    await tab2.enqueue({ type: 'update', slug: 'work', path: 'e.md' }, { note: { path: 'e.md', fields: { content: 'edit', dirty: true } } });
    expect(await tab1.claimAccount('bob')).toBe('foreign');
    expect(await tab1.countUnsynced()).toEqual({ dirtyNotes: 1, outbox: 1, conflicts: 0, blobs: 0 });
    expect(await tab1.getOwner()).toBe('alice');
    tab1.close();
    tab2.close();
  });
});

describe('conflicts store (#154)', () => {
  const entry = (extra = {}) => ({
    slug: 'work', path: 'a.md', copyPath: 'a (conflict 2026-01-01).md', kind: 'edit-edit',
    remoteSha: 'r1', localText: 'local', remoteText: 'remote', ...extra,
  });

  test('add, list, get, count and remove; the payload is sealed, the index fields are not', async () => {
    const sealed = [];
    const codec = { seal: async (v) => { sealed.push(v); return { box: JSON.stringify(v) }; }, open: async (b) => JSON.parse(b.box) };
    const s = await open({ codec, now: () => 5 });
    const id = await s.addConflict(entry());
    const other = await s.addConflict(entry({ slug: 'play', path: 'b.md' }));
    expect(await s.countConflicts()).toBe(2);
    expect(await s.countConflicts('work')).toBe(1);
    expect(await s.getConflict(id)).toEqual({ id, createdAt: 5, ...entry() });
    expect((await s.listConflicts()).map((c) => c.id)).toEqual([id, other]);
    expect((await s.listConflicts('play')).map((c) => c.path)).toEqual(['b.md']);
    expect(sealed[0]).toMatchObject({ localText: 'local', remoteText: 'remote', path: 'a.md' });
    expect(sealed[0].slug).toBeUndefined();
    expect(await s.removeConflict(id)).toBe(true);
    expect(await s.removeConflict(id)).toBe(false);
    expect(await s.getConflict(id)).toBeNull();
    expect(await s.countUnsynced()).toMatchObject({ conflicts: 1 });
    s.close();
  });

  test('updateConflict with an undefined field drops it from the stored entry (#330)', async () => {
    const s = await open();
    const id = await s.addConflict(entry({ remoteText: 'stale' }));
    await s.updateConflict(id, { remoteSha: null, remoteText: undefined });
    const got = await s.getConflict(id);
    expect(got.remoteSha).toBeNull();
    expect(got.remoteText).toBeUndefined();
    expect(got.localText).toBe('local');
    s.close();
  });

  test('updateConflict changes fields of an entry and keeps the rest sealed; a gone entry resolves null', async () => {
    const s = await open();
    const id = await s.addConflict(entry());
    expect(await s.updateConflict(id, { remoteSha: 'r2', remoteText: 'again' })).toMatchObject({ id, remoteSha: 'r2' });
    expect(await s.getConflict(id)).toMatchObject({ remoteSha: 'r2', remoteText: 'again', localText: 'local', slug: 'work' });
    expect(await s.updateConflict('nope', { remoteSha: 'x' })).toBeNull();
    s.close();
  });

  test('conflicts are listed oldest first, keep a given createdAt and survive reopening', async () => {
    const s = await open();
    await s.addConflict(entry({ path: 'late.md', createdAt: 20 }));
    await s.addConflict(entry({ path: 'early.md', createdAt: 10 }));
    s.close();
    const again = await open();
    expect((await again.listConflicts()).map((c) => c.path)).toEqual(['early.md', 'late.md']);
    await again.clear('work');
    expect(await again.countConflicts()).toBe(0);
    again.close();
  });

  test('settleConflict records the entry, drops the note\'s queued updates and makes the copy the remote text', async () => {
    const s = await open();
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 's0' }, { note: { path: 'a.md', fields: { content: 'local', dirty: true } } });
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 's0' });
    await s.enqueue({ type: 'update', slug: 'work', path: 'other.md', baseSha: 's0' });
    const [first] = await s.listOutbox();
    const id = await s.settleConflict(first.seq, { entry: entry(), sentContent: 'local', remote: { content: 'remote', sha: 'r1' } });
    expect((await s.listOutbox()).map((o) => o.path)).toEqual(['other.md']);
    expect(await s.getConflict(id)).toMatchObject({ kind: 'edit-edit', localText: 'local' });
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'remote', baseSha: 'r1', dirty: false });
    s.close();
  });

  test('without a remote text the local copy goes (the next read fetches it)', async () => {
    const s = await open();
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' }, { note: { path: 'a.md', fields: { content: 'local', dirty: true } } });
    const [op] = await s.listOutbox();
    expect(typeof (await s.settleConflict(op.seq, { entry: entry(), sentContent: 'local', remote: null }))).toBe('string');
    expect(await s.getNote('work', 'a.md')).toBeNull();
    s.close();
  });

  test('without a local copy only the operations and the entry change', async () => {
    const s = await open();
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' });
    const [op] = await s.listOutbox();
    expect(typeof (await s.settleConflict(op.seq, { entry: entry(), sentContent: 'x', remote: { content: 'r', sha: 's' } }))).toBe('string');
    expect(await s.getNote('work', 'a.md')).toBeNull();
    expect(await s.listOutbox()).toEqual([]);
    s.close();
  });

  test('text newer than what was sent is stale: nothing changes; a vanished operation resolves null', async () => {
    const s = await open();
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' }, { note: { path: 'a.md', fields: { content: 'newer', dirty: true } } });
    const [op] = await s.listOutbox();
    expect(await s.settleConflict(op.seq, { entry: entry(), sentContent: 'older', remote: null })).toBe('stale');
    expect(await s.listOutbox()).toHaveLength(1);
    expect(await s.countConflicts()).toBe(0);
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'newer', dirty: true });
    expect(await s.settleConflict(999, { entry: entry(), sentContent: 'x', remote: null })).toBeNull();
    s.close();
  });
});

describe('structure operations (#152)', () => {
  const entry = (extra = {}) => ({ slug: 'work', path: 'a.md', copyPath: 'a (conflict 2026-01-01).md', kind: 'create-create', remoteSha: 'r1', ...extra });
  const queueCreate = (s, path, content, extra = {}) => s.enqueue(
    { type: 'create', slug: 'work', path, tempId: 't1', createOnly: true, ...extra },
    { note: { path, fields: { content, dirty: true, tempId: 't1' } } },
  );

  test('the operation payload keeps the folder flag, the new path and the server id', async () => {
    const s = await open();
    await s.enqueue({ type: 'rename', slug: 'work', path: 'dir', newPath: 'dir2', folder: true });
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', tempId: 't9', serverId: 'U1' });
    expect(await s.listOutbox()).toMatchObject([
      { type: 'rename', path: 'dir', newPath: 'dir2', folder: true },
      { type: 'update', tempId: 't9', serverId: 'U1' },
    ]);
    s.close();
  });

  test('a created note: the server id replaces the temporary one on the copy, which becomes clean at the sha', async () => {
    const s = await open();
    const { seq } = await queueCreate(s, 'a.md', 'text');
    const withId = (t) => `id: U1\n${t}`;
    expect(await s.completeUpdate(seq, { sha: 's1', sentContent: 'text', id: 'U1', withId })).toEqual({ requeued: false });
    expect(await s.listOutbox()).toEqual([]);
    const copy = await s.getNote('work', 'a.md');
    expect(copy).toMatchObject({ content: 'id: U1\ntext', baseSha: 's1', dirty: false, serverId: 'U1' });
    expect(copy.tempId).toBeUndefined();
    s.close();
  });

  test('a created note without a text transform keeps its text; edits queued behind it get the id and the sha', async () => {
    const s = await open();
    const first = await queueCreate(s, 'a.md', 'one');
    await s.updateOp(first.seq, { state: 'inflight' });
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', tempId: 't1' }, { note: { path: 'a.md', fields: { content: 'two', dirty: true } } });
    await s.completeUpdate(first.seq, { sha: 's1', sentContent: 'one', id: 'U1' });
    const [follow] = await s.listOutbox();
    expect(follow).toMatchObject({ type: 'update', baseSha: 's1', serverId: 'U1' });
    expect(follow.tempId).toBeUndefined();
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'two', dirty: true, serverId: 'U1' });
    s.close();
  });

  test('an answer without a sha still reconciles the identity of what is queued behind', async () => {
    const s = await open();
    const first = await queueCreate(s, 'a.md', 'one');
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md', tempId: 't1', baseSha: 'keep' }, { note: { path: 'a.md', fields: { content: 'two', dirty: true } } });
    await s.completeUpdate(first.seq, { sentContent: 'one', id: 'U2' });
    expect((await s.listOutbox())[0]).toMatchObject({ baseSha: 'keep', serverId: 'U2' });
    s.close();
  });

  test('commit changes operations and copies together; an operation not pending stops all of it', async () => {
    const s = await open();
    const a = await s.enqueue({ type: 'rename', slug: 'work', path: 'a.md', newPath: 'b.md', baseSha: 's' });
    const b = await s.enqueue({ type: 'update', slug: 'work', path: 'x.md', baseSha: 's' }, { note: { path: 'x.md', fields: { content: 'x', dirty: true } } });
    await s.putNote('work', 'old.md', { content: 'moves', baseSha: 'so' });
    await s.putNote('work', 'stale.md', { content: 'in the way' });
    await s.putNote('work', 'gone.md', { content: 'removed' });
    const res = await s.commit({
      slug: 'work',
      patchOps: [{ seq: a.seq, fields: { newPath: 'c.md' } }],
      removeOps: [b.seq],
      addOps: [{ type: 'delete', path: 'z.md', baseSha: 'sz' }, { type: 'update', path: 'q.md', opId: 'kept-id' }],
      moveNotes: [{ from: 'old.md', to: 'stale.md' }, { from: 'missing.md', to: 'nowhere.md' }],
      removeNotes: ['gone.md', 'not-there.md'],
    });
    expect(res.added).toHaveLength(2);
    expect(res.added[1].opId).toBe('kept-id');
    const ops = await s.listOutbox();
    expect(ops.map((o) => [o.type, o.path, o.newPath, o.baseSha, o.state])).toEqual([
      ['rename', 'a.md', 'c.md', 's', 'pending'], ['delete', 'z.md', undefined, 'sz', 'pending'], ['update', 'q.md', undefined, undefined, 'pending'],
    ]);
    expect(ops[1].seq).toBe(res.added[0].seq);
    expect((await s.listNotes('work')).map((n) => [n.path, n.content]).sort()).toEqual([['stale.md', 'moves'], ['x.md', 'x']]);

    await s.updateOp(a.seq, { state: 'inflight' });
    expect(await s.commit({ slug: 'work', removeOps: [ops[1].seq], patchOps: [{ seq: a.seq, fields: { newPath: 'd.md' } }], addOps: [{ type: 'delete', path: 'late.md' }] })).toBeNull();
    expect(await s.commit({ slug: 'work', removeOps: [9999] })).toBeNull();
    expect(await s.listOutbox()).toHaveLength(3);
    s.close();
  });

  test('another tab sending the operation between the check and the write stops the commit (#152)', async () => {
    let other = null;
    let armed = false;
    const codec = { ...identityCodec, seal: async (p) => { if (armed) { armed = false; await other(); } return p; } };
    const s = await open({ codec });
    const s2 = await openOfflineStore({ indexedDB: idb, log: quiet, storage: memStorage(), codec });
    const a = await s.enqueue({ type: 'create', slug: 'work', path: 'a.md', baseSha: null });
    other = () => s2.updateOp(a.seq, { state: 'inflight' });
    armed = true;
    const res = await s.commit({ slug: 'work', removeOps: [a.seq], addOps: [{ type: 'delete', path: 'late.md' }] });
    expect(res).toBeNull();
    const ops = await s.listOutbox();
    expect(ops.map((o) => [o.type, o.state])).toEqual([['create', 'inflight']]);
    s.close();
    s2.close();
  });

  test('a patch keeps the attempts and backoff another tab set after the snapshot, unless it names them (#333)', async () => {
    let other = null;
    let armed = false;
    const codec = { ...identityCodec, seal: async (p) => { if (armed) { armed = false; await other(); } return p; } };
    const s = await open({ codec });
    const s2 = await openOfflineStore({ indexedDB: idb, log: quiet, storage: memStorage(), codec });
    const a = await s.enqueue({ type: 'rename', slug: 'work', path: 'a.md', newPath: 'b.md', baseSha: 's' });
    other = () => s2.updateOp(a.seq, { attempts: 4, nextAttemptAt: 99999 });
    armed = true;
    await s.commit({ slug: 'work', patchOps: [{ seq: a.seq, fields: { newPath: 'c.md' } }] });
    expect((await s.listOutbox())[0]).toMatchObject({ newPath: 'c.md', attempts: 4, nextAttemptAt: 99999 });
    armed = true;
    await s.commit({ slug: 'work', patchOps: [{ seq: a.seq, fields: { newPath: 'd.md', attempts: 0, nextAttemptAt: 0 } }] });
    expect((await s.listOutbox())[0]).toMatchObject({ newPath: 'd.md', attempts: 0, nextAttemptAt: 0 });
    s.close();
    s2.close();
  });

  test('commit with nothing to do changes nothing', async () => {
    const s = await open();
    expect(await s.commit({ slug: 'work' })).toEqual({ added: [] });
    s.close();
  });

  test('a conflict of a created note drops it with the updates behind it; the copy becomes the remote text', async () => {
    const s = await open();
    const { seq } = await queueCreate(s, 'a.md', 'mine');
    await s.enqueue({ type: 'update', slug: 'work', path: 'a.md' });
    await s.enqueue({ type: 'update', slug: 'work', path: 'other.md' });
    const id = await s.settleConflict(seq, { entry: entry({ kind: 'create-create' }), sentContent: 'mine', remote: { content: 'theirs', sha: 'r1' } });
    expect(typeof id).toBe('string');
    expect((await s.listOutbox()).map((o) => o.path)).toEqual(['other.md']);
    const copy = await s.getNote('work', 'a.md');
    expect(copy).toMatchObject({ content: 'theirs', baseSha: 'r1', dirty: false });
    expect(copy.tempId).toBeUndefined();
    s.close();
  });

  test('a conflict of a delete drops only the delete and leaves a copy of a later create alone', async () => {
    const s = await open();
    const del = await s.enqueue({ type: 'delete', slug: 'work', path: 'a.md', baseSha: 's' });
    await queueCreate(s, 'a.md', 'new life');
    const id = await s.settleConflict(del.seq, { entry: entry({ kind: 'delete-edit' }), remote: null });
    expect(typeof id).toBe('string');
    expect((await s.listOutbox()).map((o) => o.type)).toEqual(['create']);
    expect(await s.getNote('work', 'a.md')).toMatchObject({ content: 'new life', dirty: true });
    s.close();
  });
});

describe('discardOp (#155)', () => {
  const update = (path, extra = {}) => ({ type: 'update', slug: 'work', path, baseSha: 's', ...extra });

  test('an edit goes with the note copy and the note\'s other queued edits; other notes stay', async () => {
    const s = await open();
    const first = await s.enqueue(update('a.md'), { note: { content: 'one', dirty: true } });
    await s.enqueue(update('a.md'), { note: { content: 'two', dirty: true } });
    await s.enqueue(update('b.md'), { note: { content: 'bee', dirty: true } });
    await s.updateOp(first.seq, { state: 'failed', lastError: { kind: 'http', status: 400 } });
    expect(await s.discardOp(first.seq)).toEqual({ removed: 2 });
    expect((await s.listOutbox()).map((o) => o.path)).toEqual(['b.md']);
    expect(await s.getNote('work', 'a.md')).toBeNull();
    expect((await s.getNote('work', 'b.md')).content).toBe('bee');
    s.close();
  });

  test('a rename, a delete and a folder operation leave only the queue', async () => {
    const s = await open();
    await s.putNote('work', 'moved.md', { content: 'kept', dirty: false });
    const mv = await s.enqueue({ type: 'rename', slug: 'work', path: 'a.md', newPath: 'moved.md' });
    const del = await s.enqueue({ type: 'delete', slug: 'work', path: 'x.md' });
    const dir = await s.enqueue({ type: 'create', slug: 'work', path: 'dir', folder: true });
    expect(await s.discardOp(mv.seq)).toEqual({ removed: 1 });
    expect(await s.discardOp(del.seq)).toEqual({ removed: 1 });
    expect(await s.discardOp(dir.seq)).toEqual({ removed: 1 });
    expect(await s.listOutbox()).toEqual([]);
    expect((await s.getNote('work', 'moved.md')).content).toBe('kept');
    s.close();
  });

  test('a queued edit without a local copy is just removed', async () => {
    const s = await open();
    const q = await s.enqueue(update('a.md'));
    expect(await s.discardOp(q.seq)).toEqual({ removed: 1 });
    s.close();
  });

  test('an operation in flight is busy, one that is gone is null', async () => {
    const s = await open();
    const q = await s.enqueue(update('a.md'), { note: { content: 'one', dirty: true } });
    await s.updateOp(q.seq, { state: 'inflight' });
    expect(await s.discardOp(q.seq)).toBe('busy');
    expect(await s.listOutbox()).toHaveLength(1);
    expect(await s.discardOp(999)).toBeNull();
    s.close();
  });

  test('an operation another tab starts sending after it was read is busy, and nothing is removed', async () => {
    let hook = null;
    const codec = {
      seal: async (v) => ({ box: JSON.stringify(v) }),
      open: async (b) => { const h = hook; hook = null; if (h) await h(); return JSON.parse(b.box); },
    };
    const s = await open({ codec });
    const other = await open({ codec });
    const q = await s.enqueue(update('a.md'), { note: { content: 'one', dirty: true } });
    hook = () => other.updateOp(q.seq, { state: 'inflight' });
    expect(await s.discardOp(q.seq)).toBe('busy');
    expect(await s.listOutbox()).toHaveLength(1);
    expect((await s.getNote('work', 'a.md')).content).toBe('one');
    other.close();
    s.close();
  });
});

describe('discardOp dependents and holdOp (#155 QA)', () => {
  const update = (path, extra = {}) => ({ type: 'update', slug: 'work', path, baseSha: 's', ...extra });

  test('discarding a queued new note drops its renames, moves and deletes too, and nothing of other notes', async () => {
    const s = await open();
    const c = await s.enqueue({ type: 'create', slug: 'work', path: 'n.md', createOnly: true }, { note: { content: 'new', dirty: true } });
    await s.enqueue({ type: 'rename', slug: 'work', path: 'n.md', newPath: 'm.md' });
    await s.enqueue({ type: 'move', slug: 'work', path: 'n.md', newPath: 'd/n.md' });
    await s.enqueue({ type: 'delete', slug: 'work', path: 'n.md' });
    await s.enqueue({ type: 'delete', slug: 'work', path: 'other.md' });
    await s.enqueue({ type: 'delete', slug: 'play', path: 'n.md' });
    expect(await s.discardOp(c.seq)).toEqual({ removed: 4 });
    expect((await s.listOutbox()).map((o) => [o.slug, o.path])).toEqual([['work', 'other.md'], ['play', 'n.md']]);
    expect(await s.getNote('work', 'n.md')).toBeNull();
    s.close();
  });

  test('discarding an edit leaves the structure changes of that note', async () => {
    const s = await open();
    const u = await s.enqueue(update('a.md'), { note: { content: 'x', dirty: true } });
    await s.enqueue({ type: 'delete', slug: 'work', path: 'a.md' });
    expect(await s.discardOp(u.seq)).toEqual({ removed: 1 });
    expect((await s.listOutbox()).map((o) => o.type)).toEqual(['delete']);
    s.close();
  });

  test('a dependent that is in flight makes the discard busy and removes nothing', async () => {
    const s = await open();
    const c = await s.enqueue({ type: 'create', slug: 'work', path: 'n.md', createOnly: true }, { note: { content: 'new', dirty: true } });
    const d = await s.enqueue({ type: 'delete', slug: 'work', path: 'n.md' });
    await s.updateOp(d.seq, { state: 'inflight' });
    expect(await s.discardOp(c.seq)).toBe('busy');
    expect(await s.listOutbox()).toHaveLength(2);
    expect((await s.getNote('work', 'n.md')).content).toBe('new');
    s.close();
  });

  test('a dependent another tab starts sending after it was read is busy too', async () => {
    let hook = null;
    const codec = {
      seal: async (v) => ({ box: JSON.stringify(v) }),
      open: async (b) => { const h = hook; hook = null; if (h) await h(); return JSON.parse(b.box); },
    };
    const s = await open({ codec });
    const other = await open({ codec });
    const c = await s.enqueue({ type: 'create', slug: 'work', path: 'n.md', createOnly: true }, { note: { content: 'new', dirty: true } });
    const d = await s.enqueue({ type: 'delete', slug: 'work', path: 'n.md' });
    hook = null;
    // the hook fires while the dependents are decoded (after the create was read)
    let calls = 0;
    const open0 = codec.open;
    codec.open = async (b) => { calls += 1; if (calls === 2) hook = () => other.updateOp(d.seq, { state: 'inflight' }); return open0(b); };
    expect(await s.discardOp(c.seq)).toBe('busy');
    expect(await s.listOutbox()).toHaveLength(2);
    other.close();
    s.close();
  });

  test('expectText: other text in the copy than the caller kept means nothing is removed', async () => {
    const s = await open();
    const u = await s.enqueue(update('a.md'), { note: { content: 'kept', dirty: true } });
    await s.putNote('work', 'a.md', { content: 'typed meanwhile', dirty: true });
    expect(await s.discardOp(u.seq, { expectText: 'kept' })).toBe('changed');
    expect(await s.listOutbox()).toHaveLength(1);
    expect(await s.discardOp(u.seq, { expectText: 'typed meanwhile' })).toEqual({ removed: 1 });
    s.close();
  });

  test('holdOp pauses an operation so a replay does not send it, and says what it was', async () => {
    const s = await open();
    const u = await s.enqueue(update('a.md'), { note: { content: 'x', dirty: true } });
    await s.updateOp(u.seq, { state: 'failed' });
    expect(await s.holdOp(u.seq)).toEqual({ previous: 'failed', heldAt: expect.any(Number) });
    expect((await s.listOutbox())[0]).toMatchObject({ state: 'paused', path: 'a.md', baseSha: 's' });
    expect(await s.discardOp(u.seq)).toEqual({ removed: 1 });
    expect(await s.holdOp(u.seq)).toBeNull();
    s.close();
  });

  test('a second hold of the same operation is refused: two tabs keeping one text make one note (#337)', async () => {
    const s = await open();
    const u = await s.enqueue(update('a.md'), { note: { content: 'x', dirty: true } });
    const hold = await s.holdOp(u.seq);
    expect(hold).toEqual({ previous: 'pending', heldAt: expect.any(Number) });
    expect(await s.holdOp(u.seq)).toBe('busy');
    // Other changes to a held operation keep the hold.
    await s.updateOp(u.seq, { attempts: 1 });
    expect((await s.listOutbox())[0]).toMatchObject({ attempts: 1, held: 'pending' });
    // Taking it back (the keep failed) clears the hold, so it can be held again.
    expect(await s.releaseHold(u.seq, hold.heldAt)).toBe(true);
    expect((await s.listOutbox())[0]).toMatchObject({ state: 'pending' });
    expect((await s.listOutbox())[0]).not.toHaveProperty('held');
    expect(await s.holdOp(u.seq)).toMatchObject({ previous: 'pending' });
    s.close();
  });

  test('releaseHold gives back only its own hold: one undone as stale and taken again, or an operation gone, is left alone (#336 QA)', async () => {
    let t = 1000;
    const s = await open({ now: () => t });
    const u = await s.enqueue(update('a.md'), { note: { content: 'x', dirty: true } });
    const first = await s.holdOp(u.seq);
    t = 900_000;
    expect(await s.releaseStaleHolds(600_000)).toBe(1); // the first tab is slow: its hold was undone
    const second = await s.holdOp(u.seq);              // another tab holds it now
    expect(await s.releaseHold(u.seq, first.heldAt)).toBe(false);
    expect((await s.listOutbox())[0]).toMatchObject({ state: 'paused', held: 'pending', heldAt: second.heldAt });
    expect(await s.releaseHold(u.seq, second.heldAt)).toBe(true);
    expect(await s.releaseHold(u.seq, second.heldAt)).toBe(false); // not held any more
    expect(await s.releaseHold(9999, 1)).toBe(false); // gone
    s.close();
  });

  test('releaseStaleHolds undoes only the holds older than the limit and gives the operation its old state back (#336)', async () => {
    let t = 1000;
    const s = await open({ now: () => t });
    const old = await s.enqueue(update('a.md'), { note: { content: 'a', dirty: true } });
    const fresh = await s.enqueue(update('b.md'), { note: { content: 'b', dirty: true } });
    const plain = await s.enqueue(update('c.md'), { note: { content: 'c', dirty: true } });
    await s.updateOp(old.seq, { state: 'failed' });
    await s.holdOp(old.seq);
    t = 100_000;
    await s.holdOp(fresh.seq);
    t = 150_000;
    expect(await s.releaseStaleHolds(100_000)).toBe(1);
    const byPath = Object.fromEntries((await s.listOutbox()).map((o) => [o.path, o]));
    expect(byPath['a.md']).toMatchObject({ state: 'failed' });
    expect(byPath['a.md']).not.toHaveProperty('held');
    expect(byPath['b.md']).toMatchObject({ state: 'paused', held: 'pending' });
    expect(byPath['c.md']).toMatchObject({ state: 'pending' });
    expect(plain.seq).toBeDefined();
    expect(await s.releaseStaleHolds(100_000)).toBe(0);
    s.close();
  });

  test('holdOp refuses an operation in flight', async () => {
    const s = await open();
    const u = await s.enqueue(update('a.md'));
    await s.updateOp(u.seq, { state: 'inflight' });
    expect(await s.holdOp(u.seq)).toBe('busy');
    expect((await s.listOutbox())[0].state).toBe('inflight');
    s.close();
  });
});

describe('tree data, usage and clearClean (#156)', () => {
  test('updateTreeData changes the kept data in one step: not called without data, null leaves it, a write queued behind it is never overwritten (#338)', async () => {
    const s = await open();
    const change = jest.fn(() => null);
    await s.updateTreeData('work', change);
    expect(change).not.toHaveBeenCalled();
    await s.putTreeData('work', { tree: { name: 'old' }, tags: { a: ['x.md'] } });
    await s.updateTreeData('work', change);
    expect(change).toHaveBeenCalledWith(expect.objectContaining({ tree: { name: 'old' } }));
    expect((await s.getTreeData('work')).tree).toEqual({ name: 'old' });

    const trimmed = s.updateTreeData('work', (kept) => ({ tree: { name: `${kept.tree.name}-trimmed` } }));
    const newer = s.putTreeData('work', { tree: { name: 'newer' } });
    await Promise.all([trimmed, newer]);
    expect((await s.getTreeData('work')).tree).toEqual({ name: 'newer' });
    expect((await s.getTreeData('work')).tags).toEqual({ a: ['x.md'] });
    s.close();
  });

  test('tree and tags are kept per notebook and merged field by field', async () => {
    const s = await open();
    expect(await s.getTreeData('work')).toBeNull();
    await s.putTreeData('work', { tree: { name: '', children: [] } });
    await s.putTreeData('work', { tags: { a: ['x.md'] } });
    const got = await s.getTreeData('work');
    expect(got.tree).toEqual({ name: '', children: [] });
    expect(got.tags).toEqual({ a: ['x.md'] });
    expect(typeof got.updatedAt).toBe('number');
    expect(await s.getTreeData('home')).toBeNull();
    s.close();
  });

  test('a record without a sealed payload reads as no data', async () => {
    const s = await open();
    await rawPut('tree', { slug: 'work', snapshot: {} });
    expect(await s.getTreeData('work')).toBeNull();
    s.close();
  });

  test('usage sums the stored size of strings, buffers and objects', async () => {
    const codec = { seal: async (v) => v.content, open: async (v) => v };
    const s = await open({ codec });
    expect(await s.usage()).toBe(0);
    await s.putNote('work', 'a.md', { content: 'abc' });
    await rawPut('notes', { id: 'b', slug: 'work', sealed: new Uint8Array(5) });
    await rawPut('tree', { slug: 'work' });
    expect(await s.usage()).toBe(3 + 5);
    s.close();
    const t = await open({ codec: identityCodec });
    await t.putNote('home', 'x.md', { content: 'hello' });
    expect(await t.usage()).toBeGreaterThan('hello'.length);
    t.close();
  });

  test('usage counts bytes: multi-byte text, buffers nested in a sealed object, numbers and booleans', async () => {
    const sealed = { text: 'é€', buf: new ArrayBuffer(7), list: [true, 1, null] };
    const codec = { seal: async () => sealed, open: async (v) => v };
    const s = await open({ codec });
    await s.putNote('work', 'a.md', { content: 'x' });
    const keys = ['text', 'buf', 'list'].join('').length;
    expect(await s.usage()).toBe(keys + (2 + 3) + 7 + (1 + 8 + 0));
    s.close();
  });

  test('clearClean removes clean copies and tree data, and keeps unsynced work', async () => {
    const s = await open();
    await seed(s);
    await s.putTreeData('work', { tree: {} });
    expect(await s.clearClean()).toBe(2);
    expect(await s.listNotes('work')).toHaveLength(1);
    expect((await s.listNotes('work'))[0].dirty).toBe(true);
    expect(await s.getTreeData('work')).toBeNull();
    expect(await s.countUnsynced()).toEqual({ dirtyNotes: 2, outbox: 2, conflicts: 2, blobs: 0 });
    expect(await s.clearClean()).toBe(0);
    s.close();
  });
});

describe('schema 2 keeps the code from before encryption out (#158)', () => {
  test('a version 1 database upgrades in place with its records, and the old code then cannot open it', async () => {
    const idb = new IDBFactory();
    const v1 = { 1: MIGRATIONS[1] };
    const old = await openOfflineStore({ indexedDB: idb, storage: null, log: quiet, schema: { version: 1, migrations: v1 } });
    await old.putNote('work', 'a.md', { content: 'kept', dirty: true });
    expect(await old.schemaVersion()).toBe(1);
    old.close();
    const now = await openOfflineStore({ indexedDB: idb, storage: null, log: quiet });
    expect(await now.schemaVersion()).toBe(3);
    expect((await now.getNote('work', 'a.md')).content).toBe('kept');
    now.close();
    await expect(openOfflineStore({ indexedDB: idb, storage: null, log: quiet, schema: { version: 1, migrations: v1 } })).rejects.toMatchObject({ kind: 'newer_schema' });
  });
});
