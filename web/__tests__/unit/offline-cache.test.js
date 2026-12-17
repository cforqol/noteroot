/**
 * Local note store in Settings > Offline: size and Clear cache (#156).
 */
import { jest } from '@jest/globals';
import { IDBFactory } from 'fake-indexeddb';
import { openOfflineStore } from '../../lib/offline-store.js';
import { localCacheSize, clearLocalCache, describeClearOutcome } from '../../lib/offline-cache.js';

let store;
beforeEach(async () => {
  store = await openOfflineStore({ indexedDB: new IDBFactory(), storage: null, log: { debug() {}, warn() {} } });
});
afterEach(() => store.close());

describe('localCacheSize', () => {
  test('is the stored size of notes and trees; 0 without a store or when it fails', async () => {
    expect(await localCacheSize(store)).toBe(0);
    await store.putNote('nb', 'a.md', { content: 'x'.repeat(500) });
    await store.putTreeData('nb', { tree: { name: 'n' } });
    expect(await localCacheSize(store)).toBeGreaterThan(500);
    expect(await localCacheSize(null)).toBe(0);
    expect(await localCacheSize({ usage: async () => { throw new Error('closed'); } })).toBe(0);
  });
});

describe('clearLocalCache', () => {
  const seed = async () => {
    await store.putNote('nb', 'clean.md', { content: 'c' });
    await store.putTreeData('nb', { tree: {} });
  };

  test('without a store nothing happens', async () => {
    expect(await clearLocalCache(null, { ask: jest.fn(), discardAll: jest.fn() })).toEqual({ removed: 0, kept: 0, discarded: false });
  });

  test('clean copies go without a question when nothing is unsynced', async () => {
    await seed();
    const ask = jest.fn();
    expect(await clearLocalCache(store, { ask, discardAll: jest.fn() })).toEqual({ removed: 1, kept: 0, discarded: false });
    expect(ask).not.toHaveBeenCalled();
    expect(await store.listNotes('nb')).toEqual([]);
    expect(await store.getTreeData('nb')).toBeNull();
  });

  test('unsynced work is asked about and kept when the answer is no', async () => {
    await seed();
    await store.enqueue({ type: 'update', slug: 'nb', path: 'd.md' }, { note: { content: 'mine', dirty: true } });
    const ask = jest.fn(async () => false);
    const discardAll = jest.fn();
    expect(await clearLocalCache(store, { ask, discardAll })).toEqual({ removed: 1, kept: 2, discarded: false });
    expect(ask.mock.calls[0][0]).toMatch(/1 unsaved note copy, 1 queued change/);
    expect(discardAll).not.toHaveBeenCalled();
    expect((await store.listNotes('nb')).map((n) => n.path)).toEqual(['d.md']);
    expect(await store.listOutbox()).toHaveLength(1);
  });

  test('a yes discards everything through the caller', async () => {
    await store.enqueue({ type: 'update', slug: 'nb', path: 'd.md' }, { note: { content: 'mine', dirty: true } });
    const discardAll = jest.fn(async () => store.clear());
    expect(await clearLocalCache(store, { ask: async () => true, discardAll })).toEqual({ removed: 0, kept: 0, discarded: true });
    expect(discardAll).toHaveBeenCalledTimes(1);
    expect(await store.listOutbox()).toEqual([]);
  });
});

describe('describeClearOutcome', () => {
  test('says what happened', () => {
    expect(describeClearOutcome({ removed: 1, kept: 0, discarded: false }, false)).toBe('Offline cache cleared.');
    expect(describeClearOutcome({ removed: 0, kept: 0, discarded: false }, true)).toBe('Offline cache cleared.');
    expect(describeClearOutcome({ removed: 0, kept: 0, discarded: false }, false)).toBe('Offline cache was already empty.');
    expect(describeClearOutcome({ removed: 0, kept: 1, discarded: false }, false)).toBe('Offline cache was already empty. 1 unsynced change was kept.');
    expect(describeClearOutcome({ removed: 2, kept: 3, discarded: false }, false)).toBe('Offline cache cleared. 3 unsynced changes were kept.');
    expect(describeClearOutcome({ removed: 2, kept: 0, discarded: true }, false)).toBe('Offline cache cleared. Unsynced changes were removed too.');
  });
});
