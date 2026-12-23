/**
 * Queued image uploads in the local store (#157): schema 3, the blobs store,
 * the upload operation, completion, discard, clearing and re-keying.
 */
import { jest } from '@jest/globals';
import { webcrypto } from 'node:crypto';
import { IDBFactory, IDBObjectStore } from 'fake-indexeddb';
import { createDeviceCodec } from '../../lib/device-codec.js';
import {
  openOfflineStore, MIGRATIONS, OP_TYPES, OfflineStoreQuotaError, identityCodec,
} from '../../lib/offline-store.js';

const quiet = { debug() {}, warn() {} };
const SHA = 'c'.repeat(64);
const SHA2 = 'd'.repeat(64);
const SHA3 = 'e'.repeat(64);
const bytesOf = (...n) => new Uint8Array(n).buffer;
const plain = (b) => Array.from(new Uint8Array(b));

let idb;
let counter;
let t;
const open = (extra = {}) => openOfflineStore({
  indexedDB: idb, log: quiet, storage: null, newId: () => `id${++counter}`, now: () => t, ...extra,
});
const pic = (extra = {}) => ({ slug: 'work', path: 'a.md', sha: SHA, name: 'cat.png', mime: 'image/png', bytes: bytesOf(1, 2, 3, 4), ...extra });

beforeEach(() => {
  idb = new IDBFactory();
  counter = 0;
  t = 1000;
});

describe('schema 3: blobs', () => {
  test('a version 2 database upgrades in place, keeps its records and gets the blobs store', async () => {
    const v2 = { 1: MIGRATIONS[1], 2: MIGRATIONS[2] };
    const old = await open({ schema: { version: 2, migrations: v2 } });
    await old.putNote('work', 'a.md', { content: 'kept', dirty: true });
    await old.enqueue({ type: 'update', slug: 'work', path: 'a.md' });
    expect(await old.schemaVersion()).toBe(2);
    old.close();
    const now = await open();
    expect(await now.schemaVersion()).toBe(3);
    expect((await now.getNote('work', 'a.md')).content).toBe('kept');
    expect(await now.listOutbox()).toHaveLength(1);
    expect(await now.listBlobs('work')).toEqual([]);
    expect(await now.blobStats()).toEqual({ count: 0, bytes: 0 });
    now.close();
    await expect(open({ schema: { version: 2, migrations: v2 } })).rejects.toMatchObject({ kind: 'newer_schema' });
  });

  test('"upload" is an outbox type', () => {
    expect(OP_TYPES).toContain('upload');
  });
});

describe('queued images', () => {
  let dev;
  let ns;

  beforeEach(async () => {
    dev = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    ns = await open({ codec: dev });
  });
  afterEach(() => ns.close());

  test('enqueueUpload writes the blob and the upload operation together; bytes come back, metadata is listed', async () => {
    const r = await ns.enqueueUpload(pic());
    expect(r).toMatchObject({ seq: expect.any(Number), opId: expect.any(String), blobId: expect.any(String) });
    const [o] = await ns.listOutbox();
    expect(o).toMatchObject({ type: 'upload', slug: 'work', path: 'a.md', blobId: r.blobId, sha: SHA, name: 'cat.png', size: 4, state: 'pending' });
    expect(await ns.listBlobs('work')).toEqual([{
      id: r.blobId, slug: 'work', state: 'queued', size: 4, createdAt: 1000, sha: SHA, name: 'cat.png', mime: 'image/png',
    }]);
    expect(await ns.listBlobs('other')).toEqual([]);
    expect(plain((await ns.getBlob(r.blobId, { bytes: true })).bytes)).toEqual([1, 2, 3, 4]);
    expect((await ns.getBlob(r.blobId)).bytes).toBeUndefined();
    expect(await ns.getBlob('nope')).toBeNull();
    expect(await ns.blobStats()).toEqual({ count: 1, bytes: 4 });
  });

  test('a blob record carries no name, sha or readable bytes in clear', async () => {
    const r = await ns.enqueueUpload(pic({ bytes: new TextEncoder().encode('PLAINTEXT-MARKER').buffer }));
    const rec = await new Promise((resolve, reject) => {
      const q = idb.open('noteroot-offline');
      q.onerror = () => reject(q.error);
      q.onsuccess = () => {
        const g = q.result.transaction('blobs').objectStore('blobs').get(r.blobId);
        g.onsuccess = () => { q.result.close(); resolve(g.result); };
      };
    });
    expect(Object.keys(rec).sort()).toEqual(['createdAt', 'data', 'id', 'sealed', 'size', 'slug', 'state']);
    const text = JSON.stringify(rec.sealed) + Buffer.from(rec.data.ct).toString('latin1');
    expect(text).not.toContain('cat.png');
    expect(text).not.toContain(SHA);
    expect(text).not.toContain('PLAINTEXT-MARKER');
  });

  test('the same image again is not stored twice; another notebook has its own', async () => {
    await ns.enqueueUpload(pic());
    expect(await ns.enqueueUpload(pic({ path: 'b.md' }))).toEqual({ deduped: true });
    expect(await ns.listOutbox()).toHaveLength(1);
    expect((await ns.enqueueUpload(pic({ slug: 'home' }))).blobId).toBeDefined();
    expect(await ns.blobStats()).toEqual({ count: 2, bytes: 8 });
  });

  test('a write the browser refuses leaves neither blob nor operation, as a quota error', async () => {
    const spy = jest.spyOn(IDBObjectStore.prototype, 'put').mockImplementation(() => {
      throw Object.assign(new Error('full'), { name: 'QuotaExceededError' });
    });
    await expect(ns.enqueueUpload(pic())).rejects.toBeInstanceOf(OfflineStoreQuotaError);
    spy.mockRestore();
    expect(await ns.listOutbox()).toEqual([]);
    expect(await ns.listBlobs('work')).toEqual([]);
  });

  test('a notebook and a path are required', async () => {
    await expect(ns.enqueueUpload(pic({ slug: '' }))).rejects.toThrow(TypeError);
    await expect(ns.enqueueUpload(pic({ path: '' }))).rejects.toThrow(TypeError);
  });

  test('completeUpload drops the op, keeps metadata, frees the bytes and rewrites every copy of the notebook keeping dirty and baseSha', async () => {
    const { seq, blobId } = await ns.enqueueUpload(pic());
    await ns.putNote('work', 'a.md', { content: `x ![c](nr-upload:${SHA}) y`, dirty: true, baseSha: 's1' });
    await ns.putNote('work', 'b.md', { content: `![c](nr-upload:${SHA}) and nr-upload:${SHA2}`, dirty: false, baseSha: 's2' });
    await ns.putNote('work', 'c.md', { content: 'no image', dirty: false });
    await ns.putNote('home', 'a.md', { content: `![c](nr-upload:${SHA})`, dirty: true });
    t = 2000;
    expect(await ns.completeUpload(seq, { sha: SHA })).toEqual({ rewritten: 2 });
    expect(await ns.listOutbox()).toEqual([]);
    expect(await ns.getNote('work', 'a.md')).toMatchObject({ content: `x ![c](/n/work/resources/${SHA}) y`, dirty: true, baseSha: 's1' });
    expect(await ns.getNote('work', 'b.md')).toMatchObject({ content: `![c](/n/work/resources/${SHA}) and nr-upload:${SHA2}`, dirty: false, baseSha: 's2' });
    expect((await ns.getNote('work', 'c.md')).content).toBe('no image');
    expect((await ns.getNote('home', 'a.md')).content).toBe(`![c](nr-upload:${SHA})`);
    expect(await ns.listBlobs('work')).toEqual([expect.objectContaining({ id: blobId, state: 'done', sha: SHA, doneAt: 2000 })]);
    expect((await ns.getBlob(blobId, { bytes: true })).bytes).toBeUndefined();
    expect(await ns.blobStats()).toEqual({ count: 0, bytes: 0 });
  });

  test('completeUpload of a gone operation changes nothing', async () => {
    expect(await ns.completeUpload(99, { sha: SHA })).toBeNull();
  });

  test('a copy another tab saved after it was read is not overwritten', async () => {
    const { seq } = await ns.enqueueUpload(pic());
    await ns.putNote('work', 'a.md', { content: `![c](nr-upload:${SHA})`, dirty: true });
    const get = IDBObjectStore.prototype.get;
    const spy = jest.spyOn(IDBObjectStore.prototype, 'get').mockImplementation(function g(key) {
      const r = get.call(this, key);
      if (this.name === 'notes') r.addEventListener('success', () => { if (r.result) r.result.updatedAt = -1; });
      return r;
    });
    const out = await ns.completeUpload(seq, { sha: SHA });
    spy.mockRestore();
    expect(out).toEqual({ rewritten: 0 });
    expect((await ns.getNote('work', 'a.md')).content).toBe(`![c](nr-upload:${SHA})`);
    expect(await ns.listOutbox()).toEqual([]);
  });

  test('an operation another tab finished while this one completed it is left alone', async () => {
    const { seq } = await ns.enqueueUpload(pic());
    const get = IDBObjectStore.prototype.get;
    let n = 0;
    // The first read (outside the transaction) works; the recheck inside it finds the operation gone.
    const real = jest.spyOn(IDBObjectStore.prototype, 'get').mockImplementation(function g(key) {
      if (this.name === 'outbox') { n += 1; return get.call(this, n >= 2 ? 999999 : key); }
      return get.call(this, key);
    });
    const out = await ns.completeUpload(seq, { sha: SHA });
    real.mockRestore();
    expect(out).toBeNull();
    expect(await ns.listOutbox()).toHaveLength(1);
  });

  test('done metadata older than seven days goes at the next completion', async () => {
    const a = await ns.enqueueUpload(pic());
    await ns.completeUpload(a.seq, { sha: SHA });
    t += 7 * 24 * 3600 * 1000 - 1;
    const b = await ns.enqueueUpload(pic({ sha: SHA2 }));
    await ns.completeUpload(b.seq, { sha: SHA2 });
    expect((await ns.listBlobs('work')).map((x) => x.sha).sort()).toEqual([SHA, SHA2]);
    t += 2;
    const c = await ns.enqueueUpload(pic({ sha: SHA3 }));
    await ns.completeUpload(c.seq, { sha: SHA3 });
    expect((await ns.listBlobs('work')).map((x) => x.sha).sort()).toEqual([SHA2, SHA3]);
  });

  test('discarding an upload deletes the blob and turns its token into plain text in every copy', async () => {
    const { seq } = await ns.enqueueUpload(pic());
    await ns.putNote('work', 'a.md', { content: `x ![cat.png](nr-upload:${SHA}) y`, dirty: true });
    await ns.putNote('work', 'b.md', { content: 'untouched', dirty: true });
    expect(await ns.discardOp(seq)).toEqual({ removed: 1 });
    expect(await ns.listOutbox()).toEqual([]);
    expect(await ns.listBlobs('work')).toEqual([]);
    expect((await ns.getNote('work', 'a.md')).content).toBe('x [image not uploaded: cat.png] y');
    expect((await ns.getNote('work', 'b.md')).content).toBe('untouched');
    expect(await ns.discardOp(seq)).toBeNull();
  });

  test('an upload in flight is not discarded', async () => {
    const { seq } = await ns.enqueueUpload(pic());
    await ns.updateOp(seq, { state: 'inflight' });
    expect(await ns.discardOp(seq)).toBe('busy');
    expect(await ns.listBlobs('work')).toHaveLength(1);
  });

  test('an upload that went in flight in another tab during the discard stays', async () => {
    const { seq } = await ns.enqueueUpload(pic());
    const get = IDBObjectStore.prototype.get;
    let n = 0;
    const spy = jest.spyOn(IDBObjectStore.prototype, 'get').mockImplementation(function g(key) {
      const r = get.call(this, key);
      if (this.name === 'outbox') {
        n += 1;
        if (n >= 2) r.addEventListener('success', () => { if (r.result) r.result.state = 'inflight'; });
      }
      return r;
    });
    const out = await ns.discardOp(seq);
    spy.mockRestore();
    expect(out).toBe('busy');
    expect(await ns.listBlobs('work')).toHaveLength(1);
  });

  test('updateOp keeps the upload id the resume needs, and removes it when asked', async () => {
    const { seq } = await ns.enqueueUpload(pic());
    await ns.updateOp(seq, { uploadId: 'u1' });
    expect((await ns.listOutbox())[0]).toMatchObject({ uploadId: 'u1', blobId: expect.any(String), sha: SHA, size: 4 });
    await ns.updateOp(seq, { uploadId: undefined });
    expect((await ns.listOutbox())[0].uploadId).toBeUndefined();
  });

  test('countUnsynced counts queued images; usage includes their bytes', async () => {
    const before = await ns.usage();
    const { seq } = await ns.enqueueUpload(pic({ bytes: new Uint8Array(1000).buffer }));
    expect(await ns.countUnsynced()).toMatchObject({ outbox: 1, blobs: 1 });
    expect(await ns.countUnsynced('work')).toMatchObject({ blobs: 1 });
    expect(await ns.countUnsynced('home')).toMatchObject({ blobs: 0 });
    expect((await ns.usage()) - before).toBeGreaterThanOrEqual(1000);
    await ns.completeUpload(seq, { sha: SHA });
    expect(await ns.countUnsynced()).toMatchObject({ blobs: 0 });
  });

  test('clear(slug) and clear() remove blobs with everything else', async () => {
    await ns.enqueueUpload(pic());
    await ns.enqueueUpload(pic({ slug: 'home' }));
    await ns.clear('work');
    expect(await ns.listBlobs('work')).toEqual([]);
    expect(await ns.listBlobs('home')).toHaveLength(1);
    await ns.clear();
    expect(await ns.listBlobs('home')).toEqual([]);
    expect(await ns.blobStats()).toEqual({ count: 0, bytes: 0 });
  });

  test('an account taking over: unsynced work is foreign, an empty store (done blobs only) is replaced and its blobs go', async () => {
    await ns.claimAccount('ann');
    const { seq } = await ns.enqueueUpload(pic());
    expect(await ns.claimAccount('bob')).toBe('foreign');
    expect(await ns.listBlobs('work')).toHaveLength(1);
    await ns.completeUpload(seq, { sha: SHA });
    expect(await ns.claimAccount('bob')).toBe('replaced');
    expect(await ns.listBlobs('work')).toEqual([]);
  });

  test('rekey re-seals the blob metadata and bytes under the new key, and leaves what it already opens', async () => {
    const { blobId } = await ns.enqueueUpload(pic());
    ns.close();
    const next = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const s2 = await open({ codec: { ...next, keyCreated: false } });
    expect(await s2.listBlobs('work')).toEqual([]);
    const out = await s2.rekey(dev);
    expect(out).toMatchObject({ unreadable: 0, skipped: 0 });
    expect(out.resealed).toBeGreaterThanOrEqual(2); // the operation and the blob
    expect((await s2.listBlobs('work'))[0]).toMatchObject({ sha: SHA, name: 'cat.png' });
    expect(plain((await s2.getBlob(blobId, { bytes: true })).bytes)).toEqual([1, 2, 3, 4]);
    expect((await s2.rekey(dev)).resealed).toBe(0);
    s2.close();
    ns = await open({ codec: dev });
  });

  test('a blob neither key opens is counted as unreadable by rekey', async () => {
    await ns.enqueueUpload(pic());
    ns.close();
    const a = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const b = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const s2 = await open({ codec: { ...a, keyCreated: false } });
    const out = await s2.rekey(b);
    expect(out.unreadable).toBeGreaterThanOrEqual(2);
    s2.close();
    ns = await open({ codec: dev });
  });

  test('a blob changed during its re-seal is skipped and reported', async () => {
    await ns.enqueueUpload(pic());
    ns.close();
    const next = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const s2 = await open({ codec: { ...next, keyCreated: false } });
    const get = IDBObjectStore.prototype.get;
    const spy = jest.spyOn(IDBObjectStore.prototype, 'get').mockImplementation(function g(key) {
      const r = get.call(this, key);
      if (this.name === 'blobs') r.addEventListener('success', () => { if (r.result) r.result.sealed = { ...r.result.sealed, extra: 1 }; });
      return r;
    });
    const out = await s2.rekey(dev);
    spy.mockRestore();
    expect(out.skipped).toBe(1);
    s2.close();
    ns = await open({ codec: dev });
  });

  test('blobs of a lost key are dropped on open, and not listed', async () => {
    await ns.enqueueUpload(pic());
    ns.close();
    const other = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const lost = await open({ codec: { ...other, keyCreated: true } });
    expect(lost.unreadableRemoved).toBeGreaterThanOrEqual(2);
    expect(await lost.listBlobs('work')).toEqual([]);
    expect(await lost.blobStats()).toEqual({ count: 0, bytes: 0 });
    lost.close();
    ns = await open({ codec: dev });
  });

  test('an unreadable blob is skipped by listBlobs and reported by getBlob', async () => {
    const { blobId } = await ns.enqueueUpload(pic());
    ns.close();
    const other = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
    const foreign = await open({ codec: { ...other, keyCreated: false } });
    expect(await foreign.listBlobs('work')).toEqual([]);
    await expect(foreign.getBlob(blobId)).rejects.toThrow(/cannot be decrypted/);
    foreign.close();
    ns = await open({ codec: dev });
  });

  test('a codec that cannot read sealed blobs refuses to open over them', async () => {
    await ns.enqueueUpload(pic());
    ns.close();
    await expect(open({ codec: identityCodec })).rejects.toMatchObject({ kind: 'sealed_without_key' });
    ns = await open({ codec: dev });
  });
});

describe('the identity codec and bytes', () => {
  test('it keeps bytes as they are and refuses sealed ones', async () => {
    const b = bytesOf(9, 9);
    expect(await identityCodec.sealBytes(b)).toBe(b);
    expect(await identityCodec.openBytes(b)).toBe(b);
    await expect(identityCodec.openBytes({ nrEnc: 1 })).rejects.toThrow(/cannot be decrypted/);
  });
});
