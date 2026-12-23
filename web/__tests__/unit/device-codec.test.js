/**
 * The offline store is sealed with a device key (#158).
 */
import { webcrypto } from 'node:crypto';
import { IDBFactory } from 'fake-indexeddb';
import { createDeviceCodec, codecFromKey, isSealed, UndecryptableError } from '../../lib/device-codec.js';
import { openOfflineStore, identityCodec, OfflineStoreUnavailableError } from '../../lib/offline-store.js';

const quiet = { debug() {}, warn() {} };

test('seal produces ciphertext that opens to the same value and shows no text', async () => {
  const codec = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
  const value = { path: 'secret/plan.md', content: 'TOP SECRET MERGER NOTES', baseSha: 's1' };
  const sealed = await codec.seal(value);
  expect(isSealed(sealed)).toBe(true);
  expect(codec.isSealed(sealed)).toBe(true);
  expect(sealed.iv.byteLength).toBe(12);
  const bytes = Buffer.from(sealed.ct).toString('latin1') + Buffer.from(sealed.iv).toString('latin1');
  expect(bytes).not.toContain('TOP SECRET');
  expect(await codec.open(sealed)).toEqual(value);
  expect(codec.protection).toBe('device-key');
});

test('every seal of the same value differs (fresh IV)', async () => {
  const codec = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
  const a = await codec.seal({ x: 1 });
  const b = await codec.seal({ x: 1 });
  expect(Buffer.from(a.ct).equals(Buffer.from(b.ct))).toBe(false);
});

test('a plain payload written before encryption opens as it is', async () => {
  const codec = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
  const plain = { path: 'a.md', content: 'old' };
  expect(isSealed(plain)).toBe(false);
  expect(await codec.open(plain)).toBe(plain);
  expect(isSealed(null)).toBe(false);
  expect(isSealed(undefined)).toBe(false);
});

// fake-indexeddb clones a Node CryptoKey into a plain object, so the persistence
// of the key itself is tested through the key store; real browsers clone CryptoKeys.
function memoryKeyStore(delayRead = 0) {
  let key;
  return {
    reads: 0,
    read() { this.reads += 1; return new Promise((r) => setTimeout(() => r(key), delayRead)); },
    async add(k) { if (key) throw new Error('exists'); key = k; },
  };
}

test('the key is kept: a second codec with the same key store opens what the first sealed', async () => {
  const keyStore = memoryKeyStore();
  const a = await createDeviceCodec({ keyStore, crypto: webcrypto });
  const b = await createDeviceCodec({ keyStore, crypto: webcrypto });
  expect(await b.open(await a.seal({ note: 'kept' }))).toEqual({ note: 'kept' });
});

test('two tabs creating the key at once end up with one key', async () => {
  const keyStore = memoryKeyStore(5);
  const [a, b] = await Promise.all([createDeviceCodec({ keyStore, crypto: webcrypto }), createDeviceCodec({ keyStore, crypto: webcrypto })]);
  expect(await b.open(await a.seal({ n: 1 }))).toEqual({ n: 1 });
  expect(await a.open(await b.seal({ n: 2 }))).toEqual({ n: 2 });
});

test('a key that cannot be stored and is not there either is an error', async () => {
  const keyStore = { read: async () => undefined, add: async () => { throw new Error('quota'); } };
  await expect(createDeviceCodec({ keyStore, crypto: webcrypto })).rejects.toThrow('device key could not be stored');
});

test('the key goes to its own IndexedDB database', async () => {
  const idb = new IDBFactory();
  await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
  const names = (await idb.databases()).map((d) => d.name);
  expect(names).toContain('noteroot-offline-key');
  const stored = await new Promise((resolve) => {
    const r = idb.open('noteroot-offline-key');
    r.onsuccess = () => { const g = r.result.transaction('keys').objectStore('keys').get('device-v1'); g.onsuccess = () => { r.result.close(); resolve(g.result); }; };
  });
  expect(stored).toBeTruthy();
});

test('the key cannot be exported', async () => {
  const idb = new IDBFactory();
  let seen;
  const spy = { ...webcrypto, subtle: new Proxy(webcrypto.subtle, { get: (t, p) => (p === 'generateKey' ? async (...args) => { seen = args; return t.generateKey(...args); } : t[p].bind?.(t) ?? t[p]) }), getRandomValues: (a) => webcrypto.getRandomValues(a) };
  await createDeviceCodec({ indexedDB: idb, crypto: spy });
  expect(seen[1]).toBe(false); // extractable: false
});

test('another browser profile (another key) cannot read the records', async () => {
  const mine = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
  const theirs = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
  const sealed = await mine.seal({ content: 'private' });
  await expect(theirs.open(sealed)).rejects.toBeInstanceOf(UndecryptableError);
  const tampered = { ...sealed, ct: new Uint8Array(sealed.ct).map((x, i) => (i === 0 ? x ^ 1 : x)).buffer };
  await expect(mine.open(tampered)).rejects.toMatchObject({ name: 'UndecryptableError' });
});

test('no WebCrypto (an http page) or no IndexedDB: null, the caller keeps the store plain', async () => {
  expect(await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: {} })).toBeNull();
  expect(await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: null })).toBeNull();
  expect(await createDeviceCodec({ indexedDB: null, crypto: webcrypto })).toBeNull();
});

test('a key database that cannot be opened rejects, and one whose key cannot be stored reports it', async () => {
  const broken = { open() { const r = {}; setTimeout(() => r.onerror?.(), 0); Object.defineProperty(r, 'error', { value: new Error('denied') }); return r; } };
  await expect(createDeviceCodec({ indexedDB: broken, crypto: webcrypto })).rejects.toThrow('denied');
  const blocked = { open() { const r = {}; setTimeout(() => r.onblocked?.(), 0); return r; } };
  await expect(createDeviceCodec({ indexedDB: blocked, crypto: webcrypto })).rejects.toThrow('blocked');
});

describe('in the offline store', () => {
  const raw = (idb, name) => new Promise((resolve, reject) => {
    const r = idb.open('noteroot-offline');
    r.onsuccess = () => {
      const tx = r.result.transaction(name, 'readonly');
      const g = tx.objectStore(name).getAll();
      g.onsuccess = () => { r.result.close(); resolve(g.result); };
      g.onerror = () => reject(g.error);
    };
  });

  test('note text, queued operations and the tree are stored sealed and read back', async () => {
    const idb = new IDBFactory();
    const codec = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    const store = await openOfflineStore({ indexedDB: idb, codec, storage: null, log: quiet });
    expect(store.protection).toBe('device-key');
    await store.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 's0', baseContent: 'BASE TEXT' },
      { note: { path: 'a.md', fields: { content: 'PLAINTEXT NOTE BODY', dirty: true, baseSha: 's0' } } });
    await store.putTreeData('work', { tree: { children: [{ path: 'SECRET-NAME.md' }] }, tags: ['t'] });
    const all = JSON.stringify([await raw(idb, 'notes'), await raw(idb, 'outbox'), await raw(idb, 'tree')], (k, v) => (v instanceof ArrayBuffer || ArrayBuffer.isView(v) ? '<bytes>' : v));
    for (const secret of ['PLAINTEXT NOTE BODY', 'BASE TEXT', 'SECRET-NAME', 'a.md']) expect(all).not.toContain(secret);
    expect((await store.getNote('work', 'a.md')).content).toBe('PLAINTEXT NOTE BODY');
    expect((await store.listOutbox())[0].baseContent).toBe('BASE TEXT');
    expect((await store.getTreeData('work')).tags).toEqual(['t']);
    expect(await store.usage()).toBeGreaterThan(0);
    store.close();
  });

  test('records of an earlier plain store are sealed when the encrypted store opens, nothing is lost', async () => {
    const idb = new IDBFactory();
    const plain = await openOfflineStore({ indexedDB: idb, storage: null, log: quiet });
    expect(plain.protection).toBe('none');
    expect(await plain.protect()).toBe(0);
    await plain.enqueue({ type: 'update', slug: 'work', path: 'old.md', baseSha: 's0' },
      { note: { path: 'old.md', fields: { content: 'WRITTEN BEFORE ENCRYPTION', dirty: true, baseSha: 's0' } } });
    await plain.putTreeData('work', { tree: { n: 'OLD TREE' } });
    plain.close();
    expect(JSON.stringify(await raw(idb, 'notes'))).toContain('WRITTEN BEFORE ENCRYPTION');

    const codec = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    const store = await openOfflineStore({ indexedDB: idb, codec, storage: null, log: quiet });
    const after = JSON.stringify([await raw(idb, 'notes'), await raw(idb, 'outbox'), await raw(idb, 'tree')], (k, v) => (ArrayBuffer.isView(v) || v instanceof ArrayBuffer ? '<bytes>' : v));
    expect(after).not.toContain('WRITTEN BEFORE ENCRYPTION');
    expect(after).not.toContain('OLD TREE');
    expect((await store.getNote('work', 'old.md')).content).toBe('WRITTEN BEFORE ENCRYPTION');
    expect((await store.listOutbox())[0]).toMatchObject({ path: 'old.md', type: 'update' });
    expect(await store.protect()).toBe(0); // nothing left to seal
    store.close();
  });

  test('a record that cannot be read is skipped by protect, not fatal', async () => {
    const idb = new IDBFactory();
    const plain = await openOfflineStore({ indexedDB: idb, storage: null, log: quiet });
    await plain.putNote('work', 'a.md', { content: 'ok', dirty: true });
    plain.close();
    const codec = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    const warnings = [];
    const failing = { ...codec, open: async () => { throw new Error('unreadable'); } };
    const store = await openOfflineStore({ indexedDB: idb, codec: failing, storage: null, log: { debug() {}, warn: (...a) => warnings.push(a) } });
    expect(warnings.length).toBeGreaterThan(0);
    store.close();
  });

  test('a record rewritten while it was being sealed is left for the next run', async () => {
    const idb = new IDBFactory();
    const plain = await openOfflineStore({ indexedDB: idb, storage: null, log: quiet });
    await plain.putNote('work', 'a.md', { content: 'first', dirty: true });
    plain.close();
    const codec = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    let store;
    const racing = {
      ...codec,
      seal: async (v) => {
        // another connection rewrites the record (still plain) between the read and the write
        const other = await openOfflineStore({ indexedDB: idb, storage: null, log: quiet });
        await other.putNote('work', 'a.md', { content: 'second', dirty: true });
        other.close();
        return codec.seal(v);
      },
    };
    store = await openOfflineStore({ indexedDB: idb, codec: racing, storage: null, log: quiet });
    store.close();
    const check = await openOfflineStore({ indexedDB: idb, codec, storage: null, log: quiet });
    expect((await check.getNote('work', 'a.md')).content).toBe('second');
    expect(await check.protect()).toBeGreaterThanOrEqual(0);
    expect((await check.getNote('work', 'a.md')).content).toBe('second');
    check.close();
  });

  test('an unreadable record is left out of the lists, the rest stays usable', async () => {
    const idb = new IDBFactory();
    const mine = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    const store = await openOfflineStore({ indexedDB: idb, codec: mine, storage: null, log: quiet });
    await store.putNote('work', 'good.md', { content: 'GOOD', dirty: true });
    await store.putNote('work', 'bad.md', { content: 'BAD', dirty: true });
    await store.enqueue({ type: 'update', slug: 'work', path: 'good.md', baseSha: 's0' });
    await store.enqueue({ type: 'update', slug: 'work', path: 'bad.md', baseSha: 's0' });
    // damage one note and one operation (a flipped byte)
    for (const name of ['notes', 'outbox']) {
      await new Promise((resolve) => {
        const r = idb.open('noteroot-offline');
        r.onsuccess = () => {
          const tx = r.result.transaction(name, 'readwrite');
          const os = tx.objectStore(name);
          os.getAll().onsuccess = (e) => {
            const rec = e.target.result.at(-1);
            const ct = new Uint8Array(rec.sealed.ct);
            ct[0] ^= 1;
            os.put({ ...rec, sealed: { ...rec.sealed, ct: ct.buffer } });
          };
          tx.oncomplete = () => { r.result.close(); resolve(); };
        };
      });
    }
    // one note and one operation are damaged (which one depends on the random record ids)
    expect(await store.listNotes('work')).toHaveLength(1);
    expect(await store.listDirty()).toHaveLength(1);
    expect(await store.listOutbox()).toHaveLength(1);
    await store.addConflict({ slug: 'work', path: 'c.md', kind: 'edit-edit', localText: 'L', remoteText: 'R', createdAt: 1 });
    expect(await store.listConflicts('work')).toHaveLength(1);
    store.close();
  });

  test('a sealed crash pad is imported as a dirty copy and removed; an unreadable or live-tab one stays (#357)', async () => {
    const idb = new IDBFactory();
    const codec = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    const other = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const items = new Map([
      ['nr.pad.work.mine.md', await codec.sealText({ baseSha: 'b1', content: 'unsaved text' }, { tab: 'gone', savedAt: 1 })],
      ['nr.pad.work.alien.md', await other.sealText({ baseSha: 'b2', content: 'under another key' }, { tab: 'gone', savedAt: 1 })],
      ['nr.pad.work.live.md', await codec.sealText({ baseSha: 'b3', content: 'being typed' }, { tab: 'other-tab', savedAt: Date.now() })],
    ]);
    const pads = {
      get length() { return items.size; },
      key: (i) => [...items.keys()][i],
      getItem: (k) => items.get(k) ?? null,
      removeItem: (k) => items.delete(k),
    };
    const store = await openOfflineStore({ indexedDB: idb, codec, storage: null, log: quiet });
    expect(await store.importCrashPad(pads, { tabId: 'me' })).toEqual({ imported: 1, skipped: 2 });
    expect(items.has('nr.pad.work.mine.md')).toBe(false);
    expect(items.has('nr.pad.work.alien.md')).toBe(true);
    expect(items.has('nr.pad.work.live.md')).toBe(true);
    expect(await store.getNote('work', 'mine.md')).toMatchObject({ content: 'unsaved text', baseSha: 'b1', dirty: true });
    store.close();
  });

  test('a damaged tree snapshot reads as none and the next put replaces it', async () => {
    const idb = new IDBFactory();
    const codec = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    const store = await openOfflineStore({ indexedDB: idb, codec, storage: null, log: quiet });
    await store.putTreeData('work', { tree: { n: 1 }, tags: ['a'] });
    await new Promise((resolve) => {
      const r = idb.open('noteroot-offline');
      r.onsuccess = () => {
        const tx = r.result.transaction('tree', 'readwrite');
        const os = tx.objectStore('tree');
        os.get('work').onsuccess = (e) => {
          const ct = new Uint8Array(e.target.result.sealed.ct);
          ct[0] ^= 1;
          os.put({ ...e.target.result, sealed: { ...e.target.result.sealed, ct: ct.buffer } });
        };
        tx.oncomplete = () => { r.result.close(); resolve(); };
      };
    });
    expect(await store.getTreeData('work')).toBeNull();
    await store.putTreeData('work', { tags: ['b'] });
    expect((await store.getTreeData('work')).tags).toEqual(['b']);
    store.close();
  });

  test('when the key is lost the unreadable records are removed and counted; a kept key removes nothing', async () => {
    const idb = new IDBFactory();
    const first = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    const s1 = await openOfflineStore({ indexedDB: idb, codec: first, storage: null, log: quiet });
    await s1.putNote('work', 'a.md', { content: 'LOST WITH THE KEY', dirty: true });
    await s1.enqueue({ type: 'update', slug: 'work', path: 'a.md', baseSha: 's0' });
    await s1.putTreeData('work', { tree: { n: 1 } });
    expect(s1.unreadableRemoved).toBe(0);
    s1.close();
    // the key database is wiped but the notes database survives: a new key is made
    await new Promise((resolve) => { const r = idb.deleteDatabase('noteroot-offline-key'); r.onsuccess = () => resolve(); });
    const second = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    expect(second.keyCreated).toBe(true);
    const s2 = await openOfflineStore({ indexedDB: idb, codec: second, storage: null, log: quiet });
    expect(s2.unreadableRemoved).toBe(3);
    expect(await s2.listNotes('work')).toEqual([]);
    expect(await s2.listOutbox()).toEqual([]);
    await s2.putNote('work', 'b.md', { content: 'new', dirty: true });
    s2.close();
    const third = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    expect(third.keyCreated).toBe(false);
    const s3 = await openOfflineStore({ indexedDB: idb, codec: third, storage: null, log: quiet });
    expect(s3.unreadableRemoved).toBe(0);
    s3.close();
  });

  test('a codec without WebCrypto never overwrites or reads sealed records: the store is unavailable', async () => {
    const idb = new IDBFactory();
    const codec = await createDeviceCodec({ indexedDB: idb, crypto: webcrypto });
    const s = await openOfflineStore({ indexedDB: idb, codec, storage: null, log: quiet });
    await s.putNote('work', 'a.md', { content: 'SEALED', dirty: true });
    s.close();
    await expect(openOfflineStore({ indexedDB: idb, storage: null, log: quiet })).rejects.toBeInstanceOf(OfflineStoreUnavailableError);
    await expect(openOfflineStore({ indexedDB: idb, storage: null, log: quiet })).rejects.toMatchObject({ kind: 'sealed_without_key' });
    // the records are still there for the next page that has a key
    const again = await openOfflineStore({ indexedDB: idb, codec, storage: null, log: quiet });
    expect((await again.getNote('work', 'a.md')).content).toBe('SEALED');
    again.close();
  });

  test('the plain codec refuses a sealed payload instead of reading its fields', async () => {
    await expect(identityCodec.open({ nrEnc: 1, iv: new Uint8Array(12), ct: new ArrayBuffer(16) })).rejects.toMatchObject({ name: 'UndecryptableError' });
    expect(await identityCodec.open({ path: 'a.md' })).toEqual({ path: 'a.md' });
  });

  test('dropUnreadable with the plain codec does nothing', async () => {
    const store = await openOfflineStore({ indexedDB: new IDBFactory(), storage: null, log: quiet });
    expect(await store.dropUnreadable()).toBe(0);
    store.close();
  });
});

describe('sealText and openText (crash pads, #357)', () => {
  test('a pad is one string with no text in it, its clear fields stay readable, and it opens to the same pad', async () => {
    const codec = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const text = await codec.sealText({ baseSha: 's1', content: 'TOP SECRET MERGER NOTES' }, { tab: 't1', savedAt: 5 });
    expect(typeof text).toBe('string');
    expect(text).not.toContain('SECRET');
    expect(JSON.parse(text)).toMatchObject({ tab: 't1', savedAt: 5, nrEnc: 1 });
    expect(JSON.parse(text).baseSha).toBeUndefined();
    expect(await codec.openText(text)).toEqual({ tab: 't1', savedAt: 5, baseSha: 's1', content: 'TOP SECRET MERGER NOTES' });
  });

  test('a plain pad written before comes back parsed', async () => {
    const codec = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const plain = { tab: 't', baseSha: 's', content: 'old', savedAt: 1 };
    expect(await codec.openText(JSON.stringify(plain))).toEqual(plain);
  });

  test('a pad under another key, or a damaged one, is undecryptable', async () => {
    const mine = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const theirs = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const text = await mine.sealText({ content: 'private' });
    await expect(theirs.openText(text)).rejects.toBeInstanceOf(UndecryptableError);
    const broken = JSON.stringify({ ...JSON.parse(text), iv: '!!!' });
    await expect(mine.openText(broken)).rejects.toBeInstanceOf(UndecryptableError);
    await expect(mine.openText('not json')).rejects.toThrow();
  });
});


describe('sealBytes and openBytes (queued images, #157)', () => {
  const pixels = () => new Uint8Array([0x89, 0x50, 0x4e, 0x47, 1, 2, 3, 4, 5, 6]);

  test('bytes round trip, show no plaintext, and every seal differs', async () => {
    const codec = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const sealed = await codec.sealBytes(pixels());
    expect(isSealed(sealed)).toBe(true);
    expect(sealed.iv.byteLength).toBe(12);
    expect(Buffer.from(sealed.ct).includes(Buffer.from(pixels()))).toBe(false);
    expect(Array.from(new Uint8Array(await codec.openBytes(sealed)))).toEqual(Array.from(pixels()));
    const again = await codec.sealBytes(pixels());
    expect(Buffer.from(again.ct).equals(Buffer.from(sealed.ct))).toBe(false);
  });

  test('another key, damaged bytes and an unsealed value are undecryptable', async () => {
    const mine = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const theirs = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const sealed = await mine.sealBytes(pixels());
    await expect(theirs.openBytes(sealed)).rejects.toBeInstanceOf(UndecryptableError);
    const damaged = { ...sealed, ct: new Uint8Array(sealed.ct).map((b, i) => (i === 0 ? b ^ 1 : b)).buffer };
    await expect(mine.openBytes(damaged)).rejects.toBeInstanceOf(UndecryptableError);
    await expect(mine.openBytes(pixels().buffer)).rejects.toBeInstanceOf(UndecryptableError);
    await expect(mine.openBytes(undefined)).rejects.toBeInstanceOf(UndecryptableError);
  });
});

describe('defaults (QA-1.3)', () => {
  test('createDeviceCodec() with no options uses the page\'s own crypto and answers null when there is no IndexedDB', async () => {
    const saved = Object.getOwnPropertyDescriptor(globalThis, 'indexedDB');
    Object.defineProperty(globalThis, 'indexedDB', { value: undefined, configurable: true, writable: true });
    try {
      expect(await createDeviceCodec()).toBeNull();
    } finally {
      if (saved) Object.defineProperty(globalThis, 'indexedDB', saved);
      else delete globalThis.indexedDB;
    }
  });

  test('createDeviceCodec() reads the global indexedDB and crypto', async () => {
    const saved = Object.getOwnPropertyDescriptor(globalThis, 'indexedDB');
    Object.defineProperty(globalThis, 'indexedDB', { value: new IDBFactory(), configurable: true, writable: true });
    try {
      const codec = await createDeviceCodec();
      expect(codec.protection).toBe('device-key');
      expect(await codec.open(await codec.seal({ a: 1 }))).toEqual({ a: 1 });
    } finally {
      if (saved) Object.defineProperty(globalThis, 'indexedDB', saved);
      else delete globalThis.indexedDB;
    }
  });

  test('codecFromKey with only a key: global crypto, device-key protection, key not freshly created', async () => {
    const key = await webcrypto.subtle.generateKey({ name: 'AES-GCM', length: 256 }, false, ['encrypt', 'decrypt']);
    const codec = codecFromKey({ key });
    expect(codec).toMatchObject({ protection: 'device-key', keyCreated: false });
    expect(await codec.open(await codec.seal('x'))).toBe('x');
  });
});
