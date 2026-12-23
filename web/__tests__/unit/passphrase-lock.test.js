/**
 * @jest-environment node
 *
 * The optional passphrase lock of the offline store (#356).
 */
import { webcrypto } from 'node:crypto';
import { jest } from '@jest/globals';
import { IDBFactory } from 'fake-indexeddb';
import {
  createLock, unlockWith, createKeyManager, readKeyState, effectiveMode,
  WrongPassphraseError, LockedError, PASSPHRASE_ID, TARGET_ID, MIN_LENGTH,
} from '../../lib/passphrase-lock.js';
import { createDeviceCodec, KEY_ID, openKeyDb, KEY_STORE, reqP } from '../../lib/device-codec.js';
import { openOfflineStore } from '../../lib/offline-store.js';
import { rekeyPads, createPadStore } from '../../lib/pad-store.js';

const FAST = 1000; // PBKDF2 rounds: the real count would only slow the tests
const quiet = { debug() {}, warn() {} };

test('a passphrase gives a key that seals and opens, and the record keeps no passphrase or key', async () => {
  const { record, codec } = await createLock('correct horse', { crypto: webcrypto, iterations: FAST });
  expect(record).toMatchObject({ v: 1, kdf: 'PBKDF2-SHA-256', iterations: FAST });
  expect(record.salt.byteLength).toBe(16);
  expect(JSON.stringify([...record.salt, Buffer.from(record.check.ct).toString('latin1')])).not.toContain('correct');
  expect(codec.protection).toBe('passphrase');
  expect(await codec.open(await codec.seal({ note: 'secret' }))).toEqual({ note: 'secret' });
});

test('the same passphrase opens again; a wrong one is a WrongPassphraseError', async () => {
  const { record, codec } = await createLock('correct horse', { crypto: webcrypto, iterations: FAST });
  const sealed = await codec.seal({ n: 1 });
  const again = await unlockWith('correct horse', record, { crypto: webcrypto });
  expect(await again.open(sealed)).toEqual({ n: 1 });
  await expect(unlockWith('wrong horse!', record, { crypto: webcrypto })).rejects.toBeInstanceOf(WrongPassphraseError);
});

test('unicode passphrases are normalised, so the same text typed two ways unlocks', async () => {
  const { record } = await createLock('caf\u00e9 au lait', { crypto: webcrypto, iterations: FAST });
  await expect(unlockWith('cafe\u0301 au lait', record, { crypto: webcrypto })).resolves.toBeTruthy();
});

test('a short passphrase is refused', async () => {
  await expect(createLock('x'.repeat(MIN_LENGTH - 1), { crypto: webcrypto, iterations: FAST })).rejects.toBeInstanceOf(RangeError);
});

test('two locks of one passphrase differ (random salt)', async () => {
  const a = await createLock('correct horse', { crypto: webcrypto, iterations: FAST });
  const b = await createLock('correct horse', { crypto: webcrypto, iterations: FAST });
  expect(Buffer.from(a.record.salt).equals(Buffer.from(b.record.salt))).toBe(false);
});

test('a check value that is damaged is a wrong passphrase, not a crash', async () => {
  const { record } = await createLock('correct horse', { crypto: webcrypto, iterations: FAST });
  const bad = { ...record, check: { ...record.check, ct: new Uint8Array(record.check.ct).map((x, i) => (i === 0 ? x ^ 1 : x)).buffer } };
  await expect(unlockWith('correct horse', bad, { crypto: webcrypto })).rejects.toBeInstanceOf(WrongPassphraseError);
});

function setup({ answers = [], keepCodecs = true } = {}) {
  const indexedDB = new IDBFactory();
  const asked = [];
  const queue = [...answers];
  const rekey = jest.fn(async () => {});
  const wipe = jest.fn(async () => {});
  const manager = createKeyManager({
    indexedDB, crypto: webcrypto, iterations: FAST, log: quiet,
    askPassphrase: async (o) => { asked.push(o); return queue.length ? queue.shift() : null; },
    local: { rekey, wipe },
  });
  return { indexedDB, manager, asked, rekey, wipe, keepCodecs };
}

test('with no lock the manager hands out the device codec and says it is in device mode', async () => {
  const { manager, indexedDB } = setup();
  expect(await manager.mode()).toBe('device');
  expect(await manager.isLocked()).toBe(false);
  const codec = await manager.codec();
  expect(codec.protection).toBe('device-key');
  expect(await manager.codec()).toBe(codec);
  expect(effectiveMode(await readKeyState({ indexedDB }))).toBe('device');
});

test('without WebCrypto there is no mode and no codec', async () => {
  const manager = createKeyManager({ indexedDB: new IDBFactory(), crypto: {}, askPassphrase: async () => null, local: {} });
  expect(await manager.mode()).toBeNull();
  expect(await manager.codec()).toBeNull();
  expect(await manager.isLocked()).toBe(false);
});

test('enable re-seals from the device key to the passphrase key, then drops the device key', async () => {
  const { manager, indexedDB, rekey } = setup();
  const device = await manager.codec();
  const codec = await manager.enable('correct horse');
  expect(codec.protection).toBe('passphrase');
  expect(rekey).toHaveBeenCalledWith(device, codec);
  const state = await readKeyState({ indexedDB });
  expect(state.device).toBe(false);
  expect(state.target).toBeUndefined();
  expect(state.record).toMatchObject({ iterations: FAST });
  expect(await manager.mode()).toBe('passphrase');
  expect(await manager.codec()).toBe(codec); // unlocked in this tab
  await expect(manager.enable('another one')).rejects.toThrow('already');
});

test('a locked tab: no codec without a prompt, a prompt asks again after a wrong passphrase, cancel is LockedError', async () => {
  const first = setup();
  await first.manager.enable('correct horse');
  // A new tab: same key database, no passphrase typed yet.
  const asked = [];
  const answers = ['wrong horse!', 'correct horse'];
  const tab = createKeyManager({
    indexedDB: first.indexedDB, crypto: webcrypto, iterations: FAST, log: quiet, local: { rekey: jest.fn(), wipe: jest.fn() },
    askPassphrase: async (o) => { asked.push(o); return answers.shift() ?? null; },
  });
  expect(await tab.isLocked()).toBe(true);
  await expect(tab.codec()).rejects.toBeInstanceOf(LockedError);
  expect(asked).toHaveLength(0);
  const codec = await tab.codec({ interactive: true });
  expect(codec.protection).toBe('passphrase');
  expect(asked.map((a) => a.wrong)).toEqual([false, true]);
  expect(await tab.isLocked()).toBe(false);

  const other = createKeyManager({ indexedDB: first.indexedDB, crypto: webcrypto, log: quiet, local: {}, askPassphrase: async () => null });
  await expect(other.codec({ interactive: true })).rejects.toBeInstanceOf(LockedError);
});

test('two prompts at once are one prompt', async () => {
  const first = setup();
  await first.manager.enable('correct horse');
  let calls = 0;
  const tab = createKeyManager({
    indexedDB: first.indexedDB, crypto: webcrypto, iterations: FAST, log: quiet, local: {},
    askPassphrase: async () => { calls += 1; await new Promise((r) => setTimeout(r, 5)); return 'correct horse'; },
  });
  const [a, b] = await Promise.all([tab.codec({ interactive: true }), tab.codec({ interactive: true })]);
  expect(a).toBe(b);
  expect(calls).toBe(1);
});

test('unlock from Settings takes a typed passphrase; lock forgets the key in this tab', async () => {
  const first = setup();
  await first.manager.enable('correct horse');
  const tab = createKeyManager({ indexedDB: first.indexedDB, crypto: webcrypto, iterations: FAST, log: quiet, local: {}, askPassphrase: async () => null });
  await expect(tab.unlock('wrong horse!')).rejects.toBeInstanceOf(WrongPassphraseError);
  expect((await tab.unlock('correct horse')).protection).toBe('passphrase');
  expect(await tab.isLocked()).toBe(false);
  tab.lock();
  expect(await tab.isLocked()).toBe(true);
  const none = setup();
  expect(await none.manager.unlock('whatever')).toBeNull(); // no lock set up
});

test('disable needs the passphrase, re-seals to a device key and removes the lock', async () => {
  const { manager, indexedDB, rekey } = setup();
  await manager.enable('correct horse');
  await expect(manager.disable('wrong horse!')).rejects.toBeInstanceOf(WrongPassphraseError);
  const codec = await manager.disable('correct horse');
  expect(codec.protection).toBe('device-key');
  expect(rekey).toHaveBeenLastCalledWith(expect.objectContaining({ protection: 'passphrase' }), codec);
  const state = await readKeyState({ indexedDB });
  expect(state.record).toBeNull();
  expect(state.device).toBe(true);
  expect(await manager.mode()).toBe('device');
  await expect(manager.disable('correct horse')).rejects.toThrow('no passphrase lock');
});

test('a switch cut short is finished at the next start: enable (device key still there) and disable', async () => {
  // enable, interrupted: both keys and the marker are there
  const a = setup();
  const device = await a.manager.codec();
  const { record } = await createLock('correct horse', { crypto: webcrypto, iterations: FAST });
  const db = await openKeyDb(a.indexedDB);
  await reqP(db.transaction(KEY_STORE, 'readwrite').objectStore(KEY_STORE).put(record, PASSPHRASE_ID));
  await reqP(db.transaction(KEY_STORE, 'readwrite').objectStore(KEY_STORE).put('passphrase', TARGET_ID));
  db.close();
  const rekey = jest.fn(async () => {});
  const tab = createKeyManager({ indexedDB: a.indexedDB, crypto: webcrypto, iterations: FAST, log: quiet, local: { rekey, wipe: jest.fn() }, askPassphrase: async () => 'correct horse' });
  expect(await tab.mode()).toBe('passphrase');
  const codec = await tab.codec({ interactive: true });
  expect(rekey).toHaveBeenCalledTimes(1);
  expect(rekey.mock.calls[0][1]).toBe(codec);
  expect(rekey.mock.calls[0][0].protection).toBe('device-key');
  const state = await readKeyState({ indexedDB: a.indexedDB });
  expect(state).toMatchObject({ device: false, target: undefined });
  expect(device).toBeTruthy();

  // disable, interrupted: passphrase record, device key and marker 'device'
  const b = setup();
  await b.manager.enable('correct horse');
  const dev = await createDeviceCodec({ indexedDB: b.indexedDB, crypto: webcrypto });
  const db2 = await openKeyDb(b.indexedDB);
  await reqP(db2.transaction(KEY_STORE, 'readwrite').objectStore(KEY_STORE).put('device', TARGET_ID));
  db2.close();
  const rekey2 = jest.fn(async () => {});
  const asked = [];
  const tab2 = createKeyManager({ indexedDB: b.indexedDB, crypto: webcrypto, iterations: FAST, log: quiet, local: { rekey: rekey2, wipe: jest.fn() }, askPassphrase: async (o) => { asked.push(o); return 'correct horse'; } });
  expect(await tab2.mode()).toBe('device');
  await expect(tab2.codec()).rejects.toBeInstanceOf(LockedError); // the passphrase is needed to finish, and no prompt was allowed
  const codec2 = await tab2.codec({ interactive: true });
  expect(codec2.protection).toBe('device-key');
  expect(rekey2).toHaveBeenCalledTimes(1);
  expect(rekey2.mock.calls[0][0].protection).toBe('passphrase');
  expect(await readKeyState({ indexedDB: b.indexedDB })).toMatchObject({ record: null, target: undefined });
  expect(dev).toBeTruthy();
});

test('forget wipes the local data and the lock and starts over with a device key', async () => {
  const { manager, indexedDB, wipe } = setup();
  await manager.enable('correct horse');
  const codec = await manager.forget();
  expect(wipe).toHaveBeenCalledTimes(1);
  expect(codec.protection).toBe('device-key');
  expect(codec.keyCreated).toBe(true);
  expect(await readKeyState({ indexedDB })).toMatchObject({ record: null, device: true, target: undefined });
  expect(await manager.mode()).toBe('device');
});

describe('re-sealing the store and the pads', () => {
  test('store.rekey moves every record from one key to the other and skips what is unreadable', async () => {
    const idb = new IDBFactory();
    const oldCodec = (await createLock('old passphrase', { crypto: webcrypto, iterations: FAST })).codec;
    const newCodec = (await createLock('new passphrase', { crypto: webcrypto, iterations: FAST })).codec;
    const store = await openOfflineStore({ indexedDB: idb, codec: oldCodec, storage: null, log: quiet });
    await store.putNote('work', 'a.md', { content: 'TOP SECRET', dirty: true });
    await store.putNote('work', 'b.md', { content: 'second', dirty: true });
    await store.putTreeData('work', { tags: ['t'] });
    store.close();

    const target = await openOfflineStore({ indexedDB: idb, codec: newCodec, storage: null, log: quiet });
    expect(await target.rekey(oldCodec)).toEqual({ resealed: 3, unreadable: 0, skipped: 0 });
    expect((await target.getNote('work', 'a.md')).content).toBe('TOP SECRET');
    expect((await target.getTreeData('work')).tags).toEqual(['t']);
    expect(await target.rekey(oldCodec)).toEqual({ resealed: 0, unreadable: 0, skipped: 0 }); // done: nothing left to move
    target.close();

    const stranger = (await createLock('somebody else', { crypto: webcrypto, iterations: FAST })).codec;
    const again = await openOfflineStore({ indexedDB: idb, codec: stranger, storage: null, log: quiet });
    expect((await again.rekey(oldCodec)).unreadable).toBe(3); // sealed under the new key, which neither of these has
    again.close();
  });

  test('rekeyPads moves sealed and plain pads, keeps tab and time, and leaves what neither key opens', async () => {
    const a = (await createLock('old passphrase', { crypto: webcrypto, iterations: FAST })).codec;
    const b = (await createLock('new passphrase', { crypto: webcrypto, iterations: FAST })).codec;
    const c = (await createLock('somebody else', { crypto: webcrypto, iterations: FAST })).codec;
    const m = new Map([
      ['nr.pad.w.sealed.md', await a.sealText({ baseSha: 's', content: 'SEALED TEXT' }, { tab: 't1', savedAt: 5 })],
      ['nr.pad.w.plain.md', JSON.stringify({ tab: 't2', savedAt: 6, baseSha: 's', content: 'PLAIN TEXT' })],
      ['nr.pad.w.done.md', await b.sealText({ baseSha: 's', content: 'DONE' }, { tab: 't3', savedAt: 7 })],
      ['nr.pad.w.alien.md', await c.sealText({ baseSha: 's', content: 'ALIEN' }, { tab: 't4', savedAt: 8 })],
      ['nr.pad.w.broken.md', '{not json'],
      ['other.key', 'untouched'],
    ]);
    const storage = {
      get length() { return m.size; }, key: (i) => [...m.keys()][i],
      getItem: (k) => m.get(k) ?? null, setItem: (k, v) => { m.set(k, v); },
    };
    expect(await rekeyPads(storage, a, b)).toEqual({ resealed: 2, unreadable: 2 });
    expect(await b.openText(m.get('nr.pad.w.sealed.md'))).toEqual({ tab: 't1', savedAt: 5, baseSha: 's', content: 'SEALED TEXT' });
    expect(await b.openText(m.get('nr.pad.w.plain.md'))).toMatchObject({ tab: 't2', content: 'PLAIN TEXT' });
    expect(m.get('nr.pad.w.plain.md')).not.toContain('PLAIN');
    expect(m.get('other.key')).toBe('untouched');
    const store = createPadStore({ storage, getCodec: async () => b, tab: () => 'x' });
    expect((await store.read('nr.pad.w.sealed.md')).content).toBe('SEALED TEXT');
  });
});

test('the read cache never makes a device key while a lock is set up', async () => {
  await import('../../lib/cache-seal.js');
  const seal = globalThis.NoterootCacheSeal;
  const { manager, indexedDB } = setup();
  await manager.enable('correct horse');
  const res = new Response('x');
  expect(await seal.sealResponse(res, { indexedDB, crypto: webcrypto, create: true })).toBeNull();
  expect((await readKeyState({ indexedDB })).device).toBe(false);
  expect(KEY_ID).toBe('device-v1');
});

test('an unexpected failure while unlocking is not taken for a wrong passphrase', async () => {
  const first = setup();
  await first.manager.enable('correct horse');
  const db = await openKeyDb(first.indexedDB);
  const rec = await reqP(db.transaction(KEY_STORE).objectStore(KEY_STORE).get(PASSPHRASE_ID));
  await reqP(db.transaction(KEY_STORE, 'readwrite').objectStore(KEY_STORE).put({ ...rec, salt: undefined }, PASSPHRASE_ID));
  db.close();
  const tab = createKeyManager({ indexedDB: first.indexedDB, crypto: webcrypto, log: quiet, local: {}, askPassphrase: async () => 'correct horse' });
  await expect(tab.codec({ interactive: true })).rejects.not.toBeInstanceOf(WrongPassphraseError);
});

describe('switches cut short at every step (#356)', () => {
  const put = async (idb, entries) => {
    const db = await openKeyDb(idb);
    const os = db.transaction(KEY_STORE, 'readwrite').objectStore(KEY_STORE);
    for (const [id, v] of Object.entries(entries)) await reqP(os.put(v, id));
    db.close();
  };
  const del = async (idb, id) => {
    const db = await openKeyDb(idb);
    await reqP(db.transaction(KEY_STORE, 'readwrite').objectStore(KEY_STORE).delete(id));
    db.close();
  };
  const tabOn = (idb, rekey = jest.fn(async () => {}), answer = 'correct horse') => createKeyManager({
    indexedDB: idb, crypto: webcrypto, iterations: FAST, log: quiet, local: { rekey, wipe: jest.fn() }, askPassphrase: async () => answer,
  });

  test('enable cut short between the lock record and the old key: a lock record next to the device key is finished, not read as a finished lock', async () => {
    const a = setup();
    await a.manager.codec(); // the device key
    const { record } = await createLock('correct horse', { crypto: webcrypto, iterations: FAST });
    await put(a.indexedDB, { [PASSPHRASE_ID]: record }); // no marker
    expect(effectiveMode(await readKeyState({ indexedDB: a.indexedDB }))).toBe('passphrase');
    const rekey = jest.fn(async () => {});
    const codec = await tabOn(a.indexedDB, rekey).codec({ interactive: true });
    expect(rekey).toHaveBeenCalledTimes(1);
    expect(rekey.mock.calls[0][0].protection).toBe('device-key');
    expect(codec.keyCreated).toBe(false);
    expect(await readKeyState({ indexedDB: a.indexedDB })).toMatchObject({ device: false, target: undefined });
  });

  test('enable cut short after the old key went: only the marker is left, and it is cleared without re-sealing again', async () => {
    const a = setup();
    await a.manager.enable('correct horse');
    await put(a.indexedDB, { [TARGET_ID]: 'passphrase' });
    const rekey = jest.fn(async () => {});
    await tabOn(a.indexedDB, rekey).codec({ interactive: true });
    expect(rekey).not.toHaveBeenCalled();
    expect((await readKeyState({ indexedDB: a.indexedDB })).target).toBeUndefined();
  });

  test('disable cut short after the lock record went: the marker is cleared and the device key is used', async () => {
    const a = setup();
    await a.manager.enable('correct horse');
    await a.manager.disable('correct horse');
    await put(a.indexedDB, { [TARGET_ID]: 'device' });
    const rekey = jest.fn(async () => {});
    const tab = tabOn(a.indexedDB, rekey);
    expect(await tab.mode()).toBe('device');
    const codec = await tab.codec(); // no prompt needed: nothing is left to re-seal
    expect(codec.protection).toBe('device-key');
    expect(rekey).not.toHaveBeenCalled();
    expect((await readKeyState({ indexedDB: a.indexedDB })).target).toBeUndefined();
  });

  test('a device codec made for a switch is never taken for a lost key', async () => {
    const a = setup();
    await a.manager.enable('correct horse');
    expect((await a.manager.disable('correct horse')).keyCreated).toBe(false);
  });

  test('onChanged fires when a switch is final, and reset forgets the keys of this tab', async () => {
    const onChanged = jest.fn();
    const indexedDB = new IDBFactory();
    const manager = createKeyManager({ indexedDB, crypto: webcrypto, iterations: FAST, log: quiet, onChanged, local: { rekey: async () => {}, wipe: async () => {} }, askPassphrase: async () => null });
    await manager.enable('correct horse');
    expect(onChanged).toHaveBeenCalledTimes(1);
    await manager.disable('correct horse');
    await manager.enable('correct horse');
    await manager.forget();
    expect(onChanged).toHaveBeenCalledTimes(4);
    await manager.enable('correct horse');
    manager.reset();
    expect(await manager.isLocked()).toBe(true); // the key typed before is gone from this tab
    await del(indexedDB, TARGET_ID);
  });
});

test('store.rekey counts a record that changed while it was re-sealed, so the caller goes on', async () => {
  const idb = new IDBFactory();
  const oldCodec = (await createLock('old passphrase', { crypto: webcrypto, iterations: FAST })).codec;
  const newCodec = (await createLock('new passphrase', { crypto: webcrypto, iterations: FAST })).codec;
  const store = await openOfflineStore({ indexedDB: idb, codec: oldCodec, storage: null, log: quiet });
  await store.putNote('work', 'a.md', { content: 'one', dirty: true });
  store.close();
  let writer;
  const racing = {
    ...newCodec,
    seal: async (v) => {
      // another tab writes the note while this one is sealing it
      writer ??= await openOfflineStore({ indexedDB: idb, codec: oldCodec, storage: null, log: quiet });
      await writer.putNote('work', 'a.md', { content: 'two', dirty: true });
      return newCodec.seal(v);
    },
  };
  const target = await openOfflineStore({ indexedDB: idb, codec: racing, storage: null, log: quiet });
  const first = await target.rekey(oldCodec);
  expect(first).toMatchObject({ resealed: 0, skipped: 1 });
  racing.seal = newCodec.seal;
  expect(await target.rekey(oldCodec)).toMatchObject({ resealed: 1, skipped: 0 });
  expect((await target.getNote('work', 'a.md')).content).toBe('two');
  writer.close();
  target.close();
});

describe('a switch that fails keeps the old key and can be finished (#356)', () => {
  test('enable whose re-sealing fails leaves both keys and the marker; the next unlock finishes it', async () => {
    const indexedDB = new IDBFactory();
    let fail = true;
    const rekey = jest.fn(async () => { if (fail) throw new Error('quota'); });
    const mk = () => createKeyManager({ indexedDB, crypto: webcrypto, iterations: FAST, log: quiet, local: { rekey, wipe: jest.fn() }, askPassphrase: async () => 'correct horse' });
    const first = mk();
    await first.codec();
    await expect(first.enable('correct horse')).rejects.toThrow('quota');
    expect(await readKeyState({ indexedDB })).toMatchObject({ device: true, target: 'passphrase' });
    const tab = mk();
    expect(await tab.isPending()).toBe(true);
    expect(await tab.isLocked()).toBe(true);
    fail = false;
    await tab.codec({ interactive: true });
    expect(await readKeyState({ indexedDB })).toMatchObject({ device: false, target: undefined });
    expect(await tab.isPending()).toBe(false);
  });

  test('a lock cannot be set up again while a change is pending, and a pending removal can still be finished', async () => {
    const a = setup();
    await a.manager.enable('correct horse');
    const db = await openKeyDb(a.indexedDB);
    await reqP(db.transaction(KEY_STORE, 'readwrite').objectStore(KEY_STORE).put('device', TARGET_ID));
    db.close();
    const tab = createKeyManager({ indexedDB: a.indexedDB, crypto: webcrypto, iterations: FAST, log: quiet, local: { rekey: jest.fn(), wipe: jest.fn() }, askPassphrase: async () => null });
    expect(await tab.mode()).toBe('device');
    expect(await tab.isPending()).toBe(true);
    await expect(tab.enable('another one!')).rejects.toThrow('pending');
    expect((await tab.disable('correct horse')).protection).toBe('device-key');
  });
});
