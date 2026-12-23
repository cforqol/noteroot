// #157 review (SEC-1.1, QA-1.1): the online save path never sends a text that holds an
// `nr-upload:` token of an image kept on this device; the edit is queued for the sync
// engine, which sends it once the image is up. A token with no image record is plain text.
import { jest } from '@jest/globals';
import { webcrypto } from 'node:crypto';
import { IDBFactory } from 'fake-indexeddb';
import { createDeviceCodec } from '../../lib/device-codec.js';
import { openOfflineStore } from '../../lib/offline-store.js';
import { configureOfflineWrites, PLAIN_MARKER_KEY, discardHeldTokens, IMAGE_HELD_EVENT } from '../../lib/offline-writes.js';
import { resetExclusions } from '../../lib/offline-policy.js';
import { setOnline } from '../../lib/offline.js';
import { saveNote, createNote } from '../../lib/notes-api.js';
import { placeholderFor } from '../../lib/offline-attach.js';

const SHA = 'a'.repeat(64);
const OTHER = 'b'.repeat(64);
const text = (sha) => `hello ${placeholderFor('x.png', sha)}`;

const okFetch = () => jest.fn(async () => ({
  ok: true, status: 200, statusText: '', headers: { get: () => '' }, json: async () => ({ path: 'a.md', sha: 'n1' }), clone() { return this; },
}));

let store;
beforeEach(async () => {
  resetExclusions();
  setOnline(true);
  const m = new Map([[PLAIN_MARKER_KEY, JSON.stringify(['nb'])]]);
  const storage = { getItem: (k) => m.get(k) ?? null, setItem: (k, v) => m.set(k, v), removeItem: (k) => m.delete(k) };
  const codec = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
  store = await openOfflineStore({ indexedDB: new IDBFactory(), codec, storage: null, log: { debug() {}, warn() {} } });
  configureOfflineWrites({
    getStore: async () => store, storage, fetchEncryptionStatus: async () => ({ enabled: false }), log: { debug() {}, warn() {} },
  });
  await store.enqueueUpload({ slug: 'nb', path: 'a.md', sha: SHA, name: 'x.png', mime: 'image/png', bytes: new Uint8Array([1, 2, 3]).buffer });
});
afterEach(() => {
  configureOfflineWrites(null);
  store.close();
});

const updates = async () => (await store.listOutbox()).filter((o) => o.type === 'update');

test('an online save holding the token of a queued image sends nothing and is queued', async () => {
  const f = okFetch();
  const res = await saveNote('nb', 'a.md', text(SHA), { baseSha: 's0' }, f);
  expect(res).toEqual({ queued: true, path: 'a.md', sha: null });
  expect(f).not.toHaveBeenCalled();
  expect((await updates())[0]).toMatchObject({ path: 'a.md', baseSha: 's0' });
  expect((await store.getNote('nb', 'a.md')).content).toBe(text(SHA));
});

test('the same holds once the upload is done: the engine swaps the link, the page never sends the token', async () => {
  const op = (await store.listOutbox()).find((o) => o.type === 'upload');
  await store.completeUpload(op.seq, { sha: SHA });
  expect((await store.listBlobs('nb'))[0].state).toBe('done');
  const f = okFetch();
  expect(await saveNote('nb', 'a.md', text(SHA), { baseSha: 's0' }, f)).toMatchObject({ queued: true });
  expect(f).not.toHaveBeenCalled();
});

test('a token with no image record is plain text and goes to the server as before', async () => {
  const f = okFetch();
  expect(await saveNote('nb', 'a.md', text(OTHER), { baseSha: 's0' }, f)).toEqual({ path: 'a.md', sha: 'n1' });
  expect(f).toHaveBeenCalledTimes(1);
  expect(f.mock.calls[0][1].body).toBe(text(OTHER));
});

test('a text without any token is sent', async () => {
  const f = okFetch();
  await saveNote('nb', 'a.md', 'plain', { baseSha: 's0' }, f);
  expect(f).toHaveBeenCalledTimes(1);
});

test('a token in a notebook other than the image\'s is plain text', async () => {
  const f = okFetch();
  await saveNote('other', 'a.md', text(SHA), { baseSha: 's0' }, f);
  expect(f).toHaveBeenCalledTimes(1);
});

test.each([[{ force: true }], [{ createOnly: true }], [{ queueOffline: false }]])('%j: a write that cannot be queued is refused, never sent', async (opts) => {
  const f = okFetch();
  await expect(saveNote('nb', 'a.md', text(SHA), { baseSha: 's0', ...opts }, f)).rejects.toMatchObject({ offline: true, message: expect.stringMatching(/image/) });
  expect(f).not.toHaveBeenCalled();
  expect(await updates()).toEqual([]);
});

// #157 review r2 (SEC-2.1): createNote has the same guard as saveNote.
const creates = async () => (await store.listOutbox()).filter((o) => o.type === 'create');

test('a queued save or create announces itself so the engine can send it (SEC-2.3)', async () => {
  const heard = jest.fn();
  globalThis.addEventListener(IMAGE_HELD_EVENT, heard);
  const f = okFetch();
  await saveNote('nb', 'a.md', text(SHA), { baseSha: 's0' }, f);
  await createNote('nb', 'new.md', text(SHA), f);
  globalThis.removeEventListener(IMAGE_HELD_EVENT, heard);
  expect(heard).toHaveBeenCalledTimes(2);
});

test('createNote with the token of a queued image sends nothing and is queued as a create', async () => {
  const f = okFetch();
  const res = await createNote('nb', 'new.md', text(SHA), f);
  expect(res).toMatchObject({ queued: true, path: 'new.md' });
  expect(f).not.toHaveBeenCalled();
  expect((await creates())[0]).toMatchObject({ path: 'new.md' });
});

test('createNote that cannot be queued is refused when the text holds a queued image', async () => {
  const f = okFetch();
  await expect(createNote('nb', 'new.md', text(SHA), f, { queueOffline: false })).rejects.toMatchObject({ offline: true, message: expect.stringMatching(/image/) });
  expect(f).not.toHaveBeenCalled();
  expect(await creates()).toEqual([]);
});

test('createNote sends a text with no token, or a token with no image record', async () => {
  const f = okFetch();
  await createNote('nb', 'p.md', 'plain', f);
  await createNote('nb', 'q.md', text(OTHER), f);
  expect(f).toHaveBeenCalledTimes(2);
  expect(f.mock.calls[1][1].body).toBe(text(OTHER));
});

test('discardHeldTokens turns the tokens of held images into plain text and leaves the rest', async () => {
  const t = `${text(SHA)} ${placeholderFor('o.png', OTHER)}`;
  expect(await discardHeldTokens('nb', t)).toBe(`hello [image not uploaded: x.png] ${placeholderFor('o.png', OTHER)}`);
  expect(await discardHeldTokens('other', t)).toBe(t);
  expect(await discardHeldTokens('nb', 'plain')).toBe('plain');
  configureOfflineWrites(null);
  expect(await discardHeldTokens('nb', t)).toBe(t);
});

test('without the offline module wired the text is sent', async () => {
  configureOfflineWrites(null);
  const f = okFetch();
  await saveNote('nb', 'a.md', text(SHA), { baseSha: 's0' }, f);
  expect(f).toHaveBeenCalledTimes(1);
});
