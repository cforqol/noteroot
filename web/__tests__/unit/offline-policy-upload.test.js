/**
 * Queued images and the places that clear or warn about local data (#157).
 */
import { IDBFactory } from 'fake-indexeddb';
import { openOfflineStore } from '../../lib/offline-store.js';
import {
  resetExclusions, unsyncedIn, unsyncedAll, describeUnsynced, clearScope,
} from '../../lib/offline-policy.js';

const quiet = { debug() {}, warn() {} };
const SHA = 'c'.repeat(64);
const pic = (extra = {}) => ({ slug: 'work', path: 'dir/a.md', sha: SHA, name: 'cat.png', mime: 'image/png', bytes: new Uint8Array([1, 2, 3]).buffer, ...extra });

let store;
beforeEach(async () => {
  resetExclusions();
  store = await openOfflineStore({ indexedDB: new IDBFactory(), log: quiet, storage: null });
});

test('queued images are counted for the warning and named in it, without changing the total', async () => {
  await store.enqueueUpload(pic());
  await store.enqueueUpload(pic({ sha: 'd'.repeat(64), path: 'top.md' }));
  expect(await unsyncedIn(store, 'work')).toMatchObject({ outbox: 2, blobs: 2, total: 2 });
  expect(await unsyncedIn(store, 'work', 'dir')).toMatchObject({ outbox: 1, blobs: 1, total: 1 });
  expect(await unsyncedAll(store)).toMatchObject({ blobs: 2 });
  expect(describeUnsynced({ dirtyNotes: 0, outbox: 1, conflicts: 0, blobs: 1 })).toBe('1 queued change, 1 queued image');
  expect(describeUnsynced({ dirtyNotes: 0, outbox: 2, conflicts: 0, blobs: 2 })).toBe('2 queued changes, 2 queued images');
});

test('clearing a folder discards the images queued under it with their bytes, and keeps the others', async () => {
  await store.enqueueUpload(pic());
  await store.enqueueUpload(pic({ sha: 'd'.repeat(64), path: 'top.md' }));
  await store.putNote('work', 'dir/a.md', { content: `![cat.png](nr-upload:${SHA})`, dirty: true });
  await clearScope(store, 'work', 'dir');
  expect((await store.listBlobs('work')).map((b) => b.sha)).toEqual(['d'.repeat(64)]);
  expect((await store.listOutbox()).map((o) => o.path)).toEqual(['top.md']);
});

test('clearing a whole notebook takes its images with it', async () => {
  await store.enqueueUpload(pic());
  await clearScope(store, 'work');
  expect(await store.listBlobs('work')).toEqual([]);
  expect(await store.blobStats()).toEqual({ count: 0, bytes: 0 });
});
