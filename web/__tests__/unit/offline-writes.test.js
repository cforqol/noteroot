/**
 * Offline note updates: queueing, coalescing, local reads and the
 * protection checks before anything is kept (#151).
 */
import { jest } from '@jest/globals';
import { IDBFactory } from 'fake-indexeddb';
import { openOfflineStore } from '../../lib/offline-store.js';
import { setOnline, OfflineError } from '../../lib/offline.js';
import { resetExclusions, excludeScope, releaseScope, OfflineExcludedError } from '../../lib/offline-policy.js';
import {
  configureOfflineWrites, queueUpdate, getLocalDraft, rememberFetched, settleOnlineSave, discardLocalDraft,
  getLocalCopy, listLocalNotes, rememberTree, readLocalTree,
  verifyNotebook, isVerifiedPlain, offlineEditBlock, isNetworkError, queuedResult,
  PLAIN_MARKER_KEY, STORE_RETRY_MS, UNKNOWN_PROTECTION_MESSAGE, forgetPlain, AccountMismatchError, ACCOUNT_MISMATCH_MESSAGE,
} from '../../lib/offline-writes.js';

const quiet = { debug: jest.fn(), warn: jest.fn() };

function memStorage(init = {}) {
  const m = new Map(Object.entries(init));
  return {
    getItem: (k) => (m.has(k) ? m.get(k) : null),
    setItem: (k, v) => m.set(k, String(v)),
    removeItem: (k) => m.delete(k),
  };
}

let store;
let storage;
let encryption;
let idb;

async function setup({ plain = ['work'], getStore, extra = {} } = {}) {
  idb = new IDBFactory();
  store = await openOfflineStore({ indexedDB: idb, storage: null, log: { debug() {}, warn() {} } });
  storage = memStorage({ [PLAIN_MARKER_KEY]: JSON.stringify(plain) });
  encryption = jest.fn(async () => ({ enabled: false }));
  configureOfflineWrites({
    getStore: getStore || (async () => store), storage, fetchEncryptionStatus: encryption, log: quiet, ...extra,
  });
}

beforeEach(async () => {
  resetExclusions();
  setOnline(false);
  jest.clearAllMocks();
  await setup();
});
afterEach(() => {
  setOnline(true);
  configureOfflineWrites(null);
  store?.close();
});

describe('queueing an update', () => {
  test('stores a dirty copy and one update operation that keeps the base sha', async () => {
    const res = await queueUpdate('work', 'a.md', 'v1', 'sha0');
    expect(res).toEqual({ queued: true, path: 'a.md', sha: null });
    expect(res).toEqual(queuedResult('a.md'));
    expect(await store.getNote('work', 'a.md')).toMatchObject({ content: 'v1', baseSha: 'sha0', dirty: true });
    const ops = await store.listOutbox();
    expect(ops).toHaveLength(1);
    expect(ops[0]).toMatchObject({ type: 'update', slug: 'work', path: 'a.md', baseSha: 'sha0', state: 'pending' });
  });

  test('keeps the text of the base version for a three-way merge, only when the clean copy is that version (#316)', async () => {
    await store.putNote('work', 'a.md', { content: 'base text', baseSha: 'sha0', dirty: false });
    await queueUpdate('work', 'a.md', 'edit 1', 'sha0');
    await queueUpdate('work', 'a.md', 'edit 2', 'sha0');
    expect((await store.listOutbox())[0].baseContent).toBe('base text');

    await store.putNote('work', 'b.md', { content: 'other version', baseSha: 'shaX', dirty: false });
    await queueUpdate('work', 'b.md', 'edit', 'sha0');
    await store.putNote('work', 'c.md', { content: 'unsynced', baseSha: 'sha0', dirty: true });
    await queueUpdate('work', 'c.md', 'edit', 'sha0');
    await queueUpdate('work', 'd.md', 'edit', 'sha0');
    await queueUpdate('work', 'e.md', 'new', null);
    const ops = await store.listOutbox();
    for (const p of ['b.md', 'c.md', 'd.md', 'e.md']) expect(ops.find((o) => o.path === p).baseContent).toBeUndefined();
  });

  test('later saves of the same note keep one update with the latest text and the first base sha', async () => {
    await queueUpdate('work', 'a.md', 'v1', 'sha0');
    await queueUpdate('work', 'a.md', 'v2', 'sha0');
    await queueUpdate('work', 'a.md', 'v3', 'sha0');
    const ops = await store.listOutbox();
    expect(ops).toHaveLength(1);
    expect(ops[0].baseSha).toBe('sha0');
    expect(await store.getNote('work', 'a.md')).toMatchObject({ content: 'v3', baseSha: 'sha0', dirty: true });
  });

  test('another note gets its own operation; an update that is not pending is not edited', async () => {
    await queueUpdate('work', 'a.md', 'a1', 'sA');
    await queueUpdate('work', 'b.md', 'b1', 'sB');
    expect(await store.listOutbox()).toHaveLength(2);
    const [first] = await store.listOutbox();
    await store.updateOp(first.seq, { state: 'inflight' });
    await queueUpdate('work', 'a.md', 'a2', 'sA2');
    const ops = (await store.listOutbox()).filter((o) => o.path === 'a.md');
    expect(ops.map((o) => [o.state, o.baseSha])).toEqual([['inflight', 'sA'], ['pending', 'sA2']]);
  });

  test('a note without a base sha is queued without one and keeps an earlier copy sha', async () => {
    await store.putNote('work', 'n.md', { content: 'old', baseSha: 'fetched' });
    await queueUpdate('work', 'n.md', 'new', null);
    expect((await store.listOutbox())[0].baseSha).toBeUndefined();
    expect((await store.getNote('work', 'n.md')).baseSha).toBe('fetched');
  });

  test('logs carry the operation id, never content or paths', async () => {
    await queueUpdate('work', 'secret-name.md', 'secret text', 's');
    await queueUpdate('work', 'secret-name.md', 'secret text 2', 's');
    const logged = JSON.stringify(quiet.debug.mock.calls);
    expect(logged).not.toContain('secret');
    expect(quiet.debug).toHaveBeenCalledWith('update queued', { opId: expect.any(String) });
    expect(quiet.debug).toHaveBeenCalledWith('update coalesced', { opId: expect.any(String), rotated: false });
  });

  test('an excluded note is refused with the explanation and nothing is stored', async () => {
    excludeScope('work', 'private', 'lock');
    await expect(queueUpdate('work', 'private/a.md', 'x', 's')).rejects.toBeInstanceOf(OfflineExcludedError);
    expect(await store.listOutbox()).toEqual([]);
    expect(await store.listNotes('work')).toEqual([]);
  });

  test('an excluded notebook is refused even before the store is looked at', async () => {
    excludeScope('work', '', 'encryption');
    const getStore = jest.fn();
    await setup({ getStore });
    await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toBeInstanceOf(OfflineExcludedError);
    expect(getStore).not.toHaveBeenCalled();
  });

  test('without configuration, or without a usable store, it is today\'s offline error', async () => {
    await setup({ getStore: async () => null });
    await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toMatchObject({ offline: true });
    await setup({ getStore: async () => { throw new Error('boom'); } });
    await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toMatchObject({ offline: true });
    expect(quiet.warn).toHaveBeenCalledWith('local store not usable', { error: 'Error' });
    configureOfflineWrites(null);
    await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toMatchObject({ offline: true });
  });

  test('a failed open is retried after the pause, not before, and a good one is kept (#326)', async () => {
    let t = 1_000_000;
    const spy = jest.spyOn(Date, 'now').mockImplementation(() => t);
    try {
      const results = [null, new Error('boom'), 'ok'];
      const getStore = jest.fn(async () => {
        const r = results.shift();
        if (r instanceof Error) throw r;
        return r === 'ok' ? store : r;
      });
      await setup({ getStore });
      await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toMatchObject({ offline: true });
      await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toMatchObject({ offline: true });
      expect(getStore).toHaveBeenCalledTimes(1); // inside the pause: no new open
      t += STORE_RETRY_MS;
      await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toMatchObject({ offline: true });
      expect(getStore).toHaveBeenCalledTimes(2); // the exception is retried as well
      t += STORE_RETRY_MS - 1;
      await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toMatchObject({ offline: true });
      expect(getStore).toHaveBeenCalledTimes(2);
      t += 1;
      await expect(queueUpdate('work', 'a.md', 'x', 's')).resolves.toMatchObject({ queued: true });
      t += 10 * STORE_RETRY_MS;
      await queueUpdate('work', 'a.md', 'y', 's');
      expect(getStore).toHaveBeenCalledTimes(3); // an open store is never reopened
    } finally {
      spy.mockRestore();
    }
  });

  test('a notebook never checked for a lock or encryption fails closed while offline', async () => {
    await setup({ plain: [] });
    const err = await queueUpdate('work', 'a.md', 'x', 's').catch((e) => e);
    expect(err).toMatchObject({ offline: true, message: UNKNOWN_PROTECTION_MESSAGE });
    expect(await store.listOutbox()).toEqual([]);
    expect(encryption).not.toHaveBeenCalled();
  });

  test('online with a network error, an unchecked notebook is checked first and then queued', async () => {
    await setup({ plain: [] });
    setOnline(true);
    await queueUpdate('work', 'a.md', 'x', 's');
    expect(encryption).toHaveBeenCalledWith('work');
    expect(isVerifiedPlain('work')).toBe(true);
    expect(await store.listOutbox()).toHaveLength(1);
  });

  test('a check that finds the notebook encrypted refuses the write', async () => {
    await setup({ plain: [] });
    setOnline(true);
    encryption.mockResolvedValue({ enabled: true });
    await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toBeInstanceOf(OfflineExcludedError);
    expect(await store.listOutbox()).toEqual([]);
    expect(isVerifiedPlain('work')).toBe(false);
  });

  test('a check that cannot reach the server leaves the notebook unknown and refuses', async () => {
    await setup({ plain: [] });
    setOnline(true);
    encryption.mockRejectedValue(Object.assign(new TypeError('network'), {}));
    await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toMatchObject({ message: UNKNOWN_PROTECTION_MESSAGE });
  });

  test('a storage failure is the store\'s own error and the draft is not marked', async () => {
    const quota = Object.assign(new Error('q'), { name: 'QuotaExceededError' });
    jest.spyOn(store, 'enqueue').mockRejectedValueOnce(quota);
    await expect(queueUpdate('work', 'a.md', 'x', 's')).rejects.toThrow('q');
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
  });
});

describe('the plain-notebook marker', () => {
  test('verifyNotebook records a plain notebook once and drops an excluded or encrypted one', async () => {
    await setup({ plain: [] });
    expect(await verifyNotebook('work')).toBe(true);
    expect(await verifyNotebook('work')).toBe(true);
    expect(JSON.parse(storage.getItem(PLAIN_MARKER_KEY))).toEqual(['work']);
    excludeScope('work', '', 'lock'); // learned elsewhere: the marker goes at once
    expect(isVerifiedPlain('work')).toBe(false);
    expect(await verifyNotebook('work')).toBe(false);
    expect(encryption).toHaveBeenCalledTimes(2);
  });

  test('a notebook found encrypted loses its marker and is excluded', async () => {
    encryption.mockResolvedValue({ enabled: true });
    expect(await verifyNotebook('work')).toBe(false);
    expect(isVerifiedPlain('work')).toBe(false);
    expect(offlineEditBlock('work', 'a.md')).toBe('excluded');
  });

  test('a failed check keeps whatever was known', async () => {
    encryption.mockRejectedValue(Object.assign(new Error('x'), { status: 500 }));
    expect(await verifyNotebook('work')).toBe(true);
    expect(await verifyNotebook('other')).toBe(false);
  });

  test('forgetPlain drops one notebook, or every notebook with null, and survives a failing storage (#158)', async () => {
    await setup({ plain: ['work', 'home'] });
    forgetPlain('work');
    expect(JSON.parse(storage.getItem(PLAIN_MARKER_KEY))).toEqual(['home']);
    forgetPlain(null);
    expect(storage.getItem(PLAIN_MARKER_KEY)).toBeNull();
    expect(isVerifiedPlain('home')).toBe(false);

    const failing = { ...memStorage({ [PLAIN_MARKER_KEY]: '["work"]' }), removeItem: () => { throw new DOMException('x', 'SecurityError'); } };
    configureOfflineWrites({ getStore: async () => store, storage: failing, fetchEncryptionStatus: encryption, log: quiet });
    expect(() => forgetPlain(null)).not.toThrow();
    expect(quiet.warn).toHaveBeenCalledWith('could not clear the checked-notebooks marker', { error: 'SecurityError' });
  });

  test('only a notebook-wide exclusion drops the marker', () => {
    excludeScope('work', 'folder', 'lock');
    expect(isVerifiedPlain('work')).toBe(true);
    excludeScope('work', '', 'encryption');
    expect(isVerifiedPlain('work')).toBe(false);
  });

  test('offlineEditBlock says why: excluded, unknown or nothing', () => {
    expect(offlineEditBlock('work', 'a.md')).toBeNull();
    expect(offlineEditBlock('work')).toBeNull();
    expect(offlineEditBlock('other', 'a.md')).toBe('unknown');
    excludeScope('work', 'priv', 'lock');
    expect(offlineEditBlock('work', 'priv/a.md')).toBe('excluded');
  });

  test('unreadable or odd markers mean unknown; a storage that refuses is survived', async () => {
    for (const bad of ['{', '{"a":1}', 'null']) {
      await setup({ extra: { storage: memStorage({ [PLAIN_MARKER_KEY]: bad }) } });
      expect(isVerifiedPlain('work')).toBe(false);
    }
    const refusing = { getItem: () => null, setItem: () => { throw new Error('full'); }, removeItem() {} };
    await setup({ plain: [], extra: { storage: refusing } });
    expect(await verifyNotebook('work')).toBe(true);
    expect(quiet.warn).toHaveBeenCalledWith('could not store the checked-notebooks marker', { error: 'Error' });
    await setup({ extra: { storage: undefined } });
    expect(isVerifiedPlain('work')).toBe(false);
  });

  test('verifyNotebook without configuration answers false', async () => {
    configureOfflineWrites(null);
    expect(await verifyNotebook('work')).toBe(false);
    expect(isVerifiedPlain('work')).toBe(false);
  });
});

describe('reading the local copy', () => {
  test('a queued edit is found, with the sha it started from', async () => {
    await queueUpdate('work', 'a.md', 'mine', 'sha0');
    expect(await getLocalDraft('work', 'a.md')).toEqual({ content: 'mine', baseSha: 'sha0', updatedAt: expect.any(Number) });
    expect(await getLocalDraft('work', 'other.md')).toBeNull();
  });

  test('a note edited before this page loaded is found after the store is read', async () => {
    await setup({}); // module state is fresh: nothing has read the store yet
    await store.putNote('work', 'pad.md', { content: 'from a crash pad', dirty: true });
    expect((await getLocalDraft('work', 'pad.md')).content).toBe('from a crash pad');
    expect((await getLocalDraft('work', 'pad.md')).baseSha).toBeNull();
  });

  test('a copy that is no longer dirty is not a draft', async () => {
    await queueUpdate('work', 'a.md', 'mine', 's');
    await store.putNote('work', 'a.md', { dirty: false });
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
  });

  test('no configuration or no store means no draft', async () => {
    await setup({ getStore: async () => null });
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
    configureOfflineWrites(null);
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
  });
});

describe('keeping fetched notes', () => {
  test('a note of a checked notebook is kept as a clean copy', async () => {
    expect(await rememberFetched('work', 'a.md', 'text', 'sha1')).toBe(true);
    expect(await store.getNote('work', 'a.md')).toMatchObject({ content: 'text', baseSha: 'sha1', dirty: false });
    expect(await rememberFetched('work', 'b.md', 'no sha', null)).toBe(true);
    expect((await store.getNote('work', 'b.md')).baseSha).toBeUndefined();
  });

  test('it never replaces an unsynced edit', async () => {
    await queueUpdate('work', 'a.md', 'mine', 'sha0');
    expect(await rememberFetched('work', 'a.md', 'server text', 'sha9')).toBe(false);
    expect((await store.getNote('work', 'a.md')).content).toBe('mine');
  });

  test('nothing is kept for an unchecked, excluded or encrypted notebook', async () => {
    setOnline(true);
    await setup({ plain: [] });
    encryption.mockResolvedValue({ enabled: true });
    expect(await rememberFetched('work', 'a.md', 'secret', 's')).toBe(false);
    setOnline(false);
    await setup({ plain: [] });
    expect(await rememberFetched('work', 'a.md', 'unknown', 's')).toBe(false);
    excludeScope('work', '', 'lock');
    await setup({});
    expect(await rememberFetched('work', 'a.md', 'locked', 's')).toBe(false);
    expect(await store.listNotes('work')).toEqual([]);
  });

  test('without configuration or a store nothing is kept', async () => {
    await setup({ getStore: async () => null });
    expect(await rememberFetched('work', 'a.md', 'x', 's')).toBe(false);
    configureOfflineWrites(null);
    expect(await rememberFetched('work', 'a.md', 'x', 's')).toBe(false);
  });
});

describe('an online save after an offline edit', () => {
  test('supersedes every queued update and leaves a clean copy at the new sha', async () => {
    await queueUpdate('work', 'a.md', 'v1', 's0');
    const [op] = await store.listOutbox();
    await store.updateOp(op.seq, { state: 'inflight' });
    await queueUpdate('work', 'a.md', 'v2', 's0');
    await settleOnlineSave('work', 'a.md', 'v3', 's1');
    expect(await store.listOutbox()).toEqual([]);
    expect(await store.getNote('work', 'a.md')).toMatchObject({ content: 'v3', baseSha: 's1', dirty: false });
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
  });

  test('a dirty copy without an operation becomes clean; a missing sha is tolerated', async () => {
    await setup({});
    await store.putNote('work', 'pad.md', { content: 'x', dirty: true });
    await getLocalDraft('work', 'pad.md');
    await settleOnlineSave('work', 'pad.md', 'saved', undefined);
    expect(await store.getNote('work', 'pad.md')).toMatchObject({ content: 'saved', dirty: false });
  });

  test('a note without unsynced work is left alone, as is a missing configuration or store', async () => {
    const put = jest.spyOn(store, 'putNote');
    await settleOnlineSave('work', 'clean.md', 'x', 's');
    expect(put).not.toHaveBeenCalled();
    await setup({ getStore: async () => null });
    await settleOnlineSave('work', 'a.md', 'x', 's');
    configureOfflineWrites(null);
    await settleOnlineSave('work', 'a.md', 'x', 's');
  });
});

describe('discarding the local edit', () => {
  test('removes the copy and its queued updates only', async () => {
    await queueUpdate('work', 'a.md', 'mine', 's');
    await queueUpdate('work', 'b.md', 'other', 's');
    await discardLocalDraft('work', 'a.md');
    expect((await store.listNotes('work')).map((n) => n.path)).toEqual(['b.md']);
    expect((await store.listOutbox()).map((o) => o.path)).toEqual(['b.md']);
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
  });

  test('is harmless without configuration or a store', async () => {
    await setup({ getStore: async () => null });
    await discardLocalDraft('work', 'a.md');
    configureOfflineWrites(null);
    await discardLocalDraft('work', 'a.md');
  });
});

test('only a fetch failure without an HTTP status counts as a network error', () => {
  expect(isNetworkError(new TypeError('Failed to fetch'))).toBe(true);
  expect(isNetworkError(Object.assign(new TypeError('x'), { status: 500 }))).toBe(false);
  expect(isNetworkError(Object.assign(new Error('x'), { status: 412 }))).toBe(false);
  expect(isNetworkError(null)).toBe(false);
});

test('the default log writes to the console without content', async () => {
  const dbg = jest.spyOn(console, 'debug').mockImplementation(() => {});
  const warn = jest.spyOn(console, 'warn').mockImplementation(() => {});
  configureOfflineWrites({ getStore: async () => store, storage, fetchEncryptionStatus: encryption });
  await queueUpdate('work', 'a.md', 'text', 's');
  expect(dbg).toHaveBeenCalledWith('[offline-writes]', 'update queued', { opId: expect.any(String) });
  configureOfflineWrites({ getStore: async () => { throw new Error('x'); }, storage });
  await expect(queueUpdate('work', 'b.md', 'text', 's')).rejects.toBeDefined();
  expect(warn).toHaveBeenCalledWith('[offline-writes]', 'local store not usable', { error: 'Error' });
  dbg.mockRestore();
  warn.mockRestore();
});

describe('coalescing into an update that may have been sent (#153 QA-1.1)', () => {
  test('a pending update that was already tried gets a new operation id and keeps its original base sha', async () => {
    await queueUpdate('work', 'a.md', 'v1', 'sha0');
    const [first] = await store.listOutbox();
    await store.updateOp(first.seq, { attempts: 2, nextAttemptAt: 99, state: 'pending' }); // a send whose answer was lost
    await queueUpdate('work', 'a.md', 'v2', 'sha-other');
    const ops = await store.listOutbox();
    expect(ops).toHaveLength(1);
    expect(ops[0].opId).not.toBe(first.opId);
    expect(ops[0]).toMatchObject({ seq: first.seq, baseSha: 'sha0', attempts: 2, state: 'pending' });
    expect(await store.getNote('work', 'a.md')).toMatchObject({ content: 'v2', dirty: true });
    expect(quiet.debug).toHaveBeenCalledWith('update coalesced', { opId: ops[0].opId, rotated: true });
  });

  test('a pending update that was never tried keeps its operation id', async () => {
    await queueUpdate('work', 'a.md', 'v1', 'sha0');
    const [first] = await store.listOutbox();
    await queueUpdate('work', 'a.md', 'v2', 'sha0');
    expect((await store.listOutbox())[0].opId).toBe(first.opId);
  });
});

describe('the account behind an offline edit (#153 QA-2.1)', () => {
  const withUser = async (user, onAccountMismatch = jest.fn()) => {
    configureOfflineWrites({
      getStore: async () => store, storage, fetchEncryptionStatus: encryption, log: quiet, currentUser: () => user, onAccountMismatch,
    });
    return onAccountMismatch;
  };

  test('the first user becomes the owner; no user (no accounts) means no check at all', async () => {
    await withUser('alice');
    await queueUpdate('work', 'a.md', 'v1', 's0');
    expect(await store.getOwner()).toBe('alice');
    await store.clear();
    await withUser(null);
    await queueUpdate('work', 'b.md', 'v1', 's0');
    expect(await store.getOwner()).toBeNull();
  });

  test('B after A, with nothing of A unsynced: the data is replaced silently and B\'s edit is queued as B', async () => {
    await store.setOwner('alice');
    await store.putNote('work', 'alice-clean.md', { content: 'alice private', baseSha: 's' });
    const told = await withUser('bob');
    const res = await queueUpdate('work', 'b.md', 'bob edit', 's9');
    expect(res.queued).toBe(true);
    expect(told).not.toHaveBeenCalled();
    expect(await store.getOwner()).toBe('bob');
    expect(await store.getNote('work', 'alice-clean.md')).toBeNull();
    expect((await store.listOutbox()).map((o) => o.path)).toEqual(['b.md']);
  });

  test('B after A with A\'s unsynced edit stored: refused with a typed error, nothing queued, the app is told', async () => {
    await withUser('alice');
    await queueUpdate('work', 'a.md', 'alice edit', 's0');
    const told = await withUser('bob');
    const err = await queueUpdate('work', 'b.md', 'bob edit', 's1').catch((e) => e);
    expect(err).toBeInstanceOf(AccountMismatchError);
    expect(err).toBeInstanceOf(OfflineError);
    expect(err).toMatchObject({ offline: true, accountMismatch: true, message: ACCOUNT_MISMATCH_MESSAGE });
    expect(ACCOUNT_MISMATCH_MESSAGE).toBe('Unsynced changes from another account are stored on this device. Resolve them before editing offline.');
    expect(told).toHaveBeenCalledTimes(1);
    expect((await store.listOutbox()).map((o) => o.path)).toEqual(['a.md']);
    expect(await store.getOwner()).toBe('alice');
    expect(await store.getNote('work', 'b.md')).toBeNull();
  });

  test('a replaced store: the hook runs, per-account markers are reset, the edited notebook stays checked (#153 QA-3.1, QA-3.5)', async () => {
    await store.setOwner('alice');
    storage.setItem(PLAIN_MARKER_KEY, JSON.stringify(['work', 'other']));
    const seen = [];
    configureOfflineWrites({
      getStore: async () => store, storage, fetchEncryptionStatus: encryption, log: quiet, currentUser: () => 'bob',
      onAccountReplaced: async () => { seen.push(JSON.parse(storage.getItem(PLAIN_MARKER_KEY))); },
    });
    await queueUpdate('work', 'a.md', 'bob edit', 's0');
    expect(seen).toEqual([['work', 'other']]); // the hook ran before the markers were reset
    expect(JSON.parse(storage.getItem(PLAIN_MARKER_KEY))).toEqual(['work']);
    expect(isVerifiedPlain('other')).toBe(false);
    expect(await store.getOwner()).toBe('bob');
  });

  test('a replace without a hook, and a same-user edit, change no markers', async () => {
    await store.setOwner('alice');
    configureOfflineWrites({ getStore: async () => store, storage, fetchEncryptionStatus: encryption, log: quiet, currentUser: () => 'bob' });
    await queueUpdate('work', 'a.md', 'x', 's0');
    const hook = jest.fn();
    configureOfflineWrites({
      getStore: async () => store, storage, fetchEncryptionStatus: encryption, log: quiet, currentUser: () => 'bob', onAccountReplaced: hook,
    });
    await queueUpdate('work', 'a.md', 'y', 's0');
    expect(hook).not.toHaveBeenCalled();
  });

  test('the refusal also works when the app gave no callback', async () => {
    await store.setOwner('alice');
    await store.putNote('work', 'a.md', { content: 'x', dirty: true });
    configureOfflineWrites({ getStore: async () => store, storage, fetchEncryptionStatus: encryption, log: quiet, currentUser: () => 'bob' });
    await expect(queueUpdate('work', 'b.md', 'y', 's')).rejects.toMatchObject({ accountMismatch: true });
  });
});

describe('an operation that finished while a coalescing save was in progress (#153 QA-2.7)', () => {
  test('is queued as a new operation instead of leaving the dirty copy without one', async () => {
    await queueUpdate('work', 'a.md', 'v1', 'sha0');
    const [first] = await store.listOutbox();
    await store.updateOp(first.seq, { attempts: 1, state: 'pending' });
    const real = store.updateOp;
    store.updateOp = async () => null; // the other tab's replay completed it between our read and our write
    await queueUpdate('work', 'a.md', 'v2', 'sha1');
    store.updateOp = real;
    const ops = await store.listOutbox();
    expect(ops).toHaveLength(2);
    expect(ops[1]).toMatchObject({ path: 'a.md', baseSha: 'sha1', state: 'pending' });
    expect(ops[1].opId).not.toBe(first.opId);
    expect(await store.getNote('work', 'a.md')).toMatchObject({ content: 'v2', dirty: true });
  });
});

describe('reads from the local store (#156)', () => {
  test('getLocalCopy gives a clean or dirty copy with the sha it was fetched at', async () => {
    await rememberFetched('work', 'a.md', 'text', 'sha1');
    expect(await getLocalCopy('work', 'a.md')).toMatchObject({ content: 'text', baseSha: 'sha1', dirty: false });
    await queueUpdate('work', 'a.md', 'edited', 'sha1');
    expect(await getLocalCopy('work', 'a.md')).toMatchObject({ content: 'edited', baseSha: 'sha1', dirty: true });
  });

  test('getLocalCopy has a null sha for a copy without one, and null for no copy', async () => {
    await rememberFetched('work', 'b.md', 'no sha', null);
    expect((await getLocalCopy('work', 'b.md')).baseSha).toBeNull();
    expect(await getLocalCopy('work', 'missing.md')).toBeNull();
  });

  test('nothing is read for an excluded scope, an unwired module or a missing store', async () => {
    await store.putNote('work', 'a.md', { content: 'x' });
    excludeScope('work', 'a.md');
    expect(await getLocalCopy('work', 'a.md')).toBeNull();
    resetExclusions();
    await setup({ getStore: async () => null });
    expect(await getLocalCopy('work', 'a.md')).toBeNull();
    expect(await listLocalNotes('work')).toEqual([]);
    expect(await readLocalTree('work')).toBeNull();
    expect(await rememberTree('work', { tree: {} })).toBe(false);
    configureOfflineWrites(null);
    expect(await getLocalCopy('work', 'a.md')).toBeNull();
    expect(await listLocalNotes('work')).toEqual([]);
    expect(await readLocalTree('work')).toBeNull();
    expect(await rememberTree('work', { tree: {} })).toBe(false);
  });

  test('listLocalNotes lists the readable copies of a notebook', async () => {
    await store.putNote('work', 'a.md', { content: 'A', dirty: true });
    await store.putNote('work', 'private/b.md', { content: 'B' });
    await store.putNote('home', 'c.md', { content: 'C' });
    excludeScope('work', 'private');
    expect(await listLocalNotes('work')).toEqual([{ path: 'a.md', content: 'A', dirty: true }]);
    excludeScope('work', '');
    expect(await listLocalNotes('work')).toEqual([]);
  });

  test('the tree and tags are kept for a plain notebook and read back', async () => {
    expect(await readLocalTree('work')).toBeNull();
    expect(await rememberTree('work', { tree: { name: 't' } })).toBe(true);
    expect(await rememberTree('work', { tags: { x: ['a.md'] } })).toBe(true);
    expect(await readLocalTree('work')).toMatchObject({ tree: { name: 't' }, tags: { x: ['a.md'] } });
  });

  test('the tree of an excluded or unchecked notebook is neither kept nor read', async () => {
    expect(await rememberTree('other', { tree: {} })).toBe(false); // never checked, offline
    await store.putTreeData('work', { tree: {} });
    excludeScope('work', '');
    expect(await rememberTree('work', { tree: {} })).toBe(false);
    expect(await readLocalTree('work')).toBeNull();
  });
});

const TREE = {
  name: '', path: '', isDir: true,
  children: [
    { name: 'a.md', path: 'a.md', isDir: false },
    { name: 'priv', path: 'priv', isDir: true, children: [{ name: 'x.md', path: 'priv/x.md', isDir: false }] },
    { name: 'locked.md', path: 'locked.md', isDir: false },
  ],
};
const TAGS = { open: ['a.md'], mixed: ['a.md', 'priv/x.md'], hidden: ['priv/x.md', 'locked.md'] };
const names = (t) => t.children.map((c) => c.path);
// A trim runs in the background after an exclusion: poll for its effect.
async function eventually(check) {
  let last;
  for (let i = 0; i < 300; i += 1) {
    try {
      return await check();
    } catch (e) {
      last = e;
      await new Promise((r) => setTimeout(r, 10));
    }
  }
  throw last;
}
const quietPeriod = () => new Promise((r) => setTimeout(r, 150));

describe('account owner of the local data (#156)', () => {
  const asUser = async (user, owner) => {
    await setup({ extra: { currentUser: () => user } });
    if (owner) await store.claimAccount(owner);
  };

  test('data of another account is neither read nor overwritten', async () => {
    await asUser('b', 'a');
    await store.putNote('work', 'a.md', { content: 'A secret', baseSha: 's1', dirty: true });
    await store.putTreeData('work', { tree: TREE, tags: TAGS });
    expect(await getLocalCopy('work', 'a.md')).toBeNull();
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
    expect(await listLocalNotes('work')).toEqual([]);
    expect(await readLocalTree('work')).toBeNull();
    expect(await rememberTree('work', { tree: { name: 'b tree' } })).toBe(false);
    expect(await rememberFetched('work', 'a.md', 'B text', 's2')).toBe(false);
    expect((await store.getTreeData('work')).tree).toEqual(TREE);
    expect((await store.getNote('work', 'a.md')).content).toBe('A secret');
  });

  test('an unknown session user (cold start offline) still reads the data of the stored owner', async () => {
    await asUser(null, 'a');
    await store.putNote('work', 'a.md', { content: 'mine', baseSha: 's1', dirty: true });
    await store.putTreeData('work', { tree: TREE, tags: TAGS });
    expect((await getLocalCopy('work', 'a.md')).content).toBe('mine');
    expect(await listLocalNotes('work')).toHaveLength(1);
    expect(await readLocalTree('work')).not.toBeNull();
    expect(await getLocalDraft('work', 'a.md')).not.toBeNull();
    expect(await rememberTree('work', { tree: TREE })).toBe(true);
  });

  test('once the session names another user the data is blocked again', async () => {
    let user = null;
    await setup({ extra: { currentUser: () => user } });
    await store.claimAccount('a');
    await store.putNote('work', 'a.md', { content: 'A secret' });
    expect(await getLocalCopy('work', 'a.md')).not.toBeNull();
    user = 'b';
    expect(await getLocalCopy('work', 'a.md')).toBeNull();
    expect(await listLocalNotes('work')).toEqual([]);
  });

  test('the owner itself, an unowned store and a setup without accounts read as before', async () => {
    await asUser('a', 'a');
    await store.putNote('work', 'a.md', { content: 'mine' });
    expect((await getLocalCopy('work', 'a.md')).content).toBe('mine');
    expect(await listLocalNotes('work')).toHaveLength(1);
    await asUser('b', null);
    await store.putNote('work', 'a.md', { content: 'unowned' });
    expect((await getLocalCopy('work', 'a.md')).content).toBe('unowned');
    await asUser(null, null);
    await store.putNote('work', 'a.md', { content: 'unowned' });
    expect((await getLocalCopy('work', 'a.md')).content).toBe('unowned');
  });
});

describe('folder and note exclusions in the kept tree and tags (#156)', () => {
  test('excluded entries are not stored', async () => {
    excludeScope('work', 'priv');
    excludeScope('work', 'locked.md');
    await rememberTree('work', { tree: TREE, tags: TAGS });
    const kept = await store.getTreeData('work');
    expect(names(kept.tree)).toEqual(['a.md']);
    expect(kept.tags).toEqual({ open: ['a.md'], mixed: ['a.md'] });
  });

  test('an exclusion that arrives later hides what is already stored, and trims it', async () => {
    await rememberTree('work', { tree: TREE, tags: TAGS });
    expect(names((await readLocalTree('work')).tree)).toHaveLength(3);
    excludeScope('work', 'priv');
    expect(names((await readLocalTree('work')).tree)).toEqual(['a.md', 'locked.md']);
    expect((await readLocalTree('work')).tags).toEqual({ open: ['a.md'], mixed: ['a.md'], hidden: ['locked.md'] });
    const stored = await eventually(async () => {
      const k = await store.getTreeData('work');
      expect(k.tags.mixed).toEqual(['a.md']);
      return k;
    });
    expect(names(stored.tree)).toEqual(['a.md', 'locked.md']);
  });

  test('a snapshot with only a tree or only tags, and a trim with nothing stored, work', async () => {
    await rememberTree('work', { tags: TAGS });
    excludeScope('work', 'priv');
    await eventually(async () => expect((await store.getTreeData('work')).tags.mixed).toEqual(['a.md']));
    expect((await store.getTreeData('work')).tree).toBeUndefined();
    await store.clear('work');
    excludeScope('work', 'locked.md'); // nothing stored: nothing to trim
    await quietPeriod();
    expect(await store.getTreeData('work')).toBeNull();
  });

  test('a failing trim and a release or a whole-notebook exclusion are harmless', async () => {
    await rememberTree('work', { tree: TREE });
    store.updateTreeData = async () => { throw new Error('closed'); };
    excludeScope('work', 'priv');
    await eventually(async () => expect(quiet.warn).toHaveBeenCalledWith('the kept tree could not be trimmed', { error: 'Error' }));
    excludeScope('other', '');
    releaseScope('work', 'priv');
  });

  test('search copies under an excluded folder are not listed, locked notes too', async () => {
    await store.putNote('work', 'a.md', { content: 'A' });
    await store.putNote('work', 'priv/x.md', { content: 'X' });
    excludeScope('work', 'priv');
    expect((await listLocalNotes('work')).map((n) => n.path)).toEqual(['a.md']);
  });
});
