/**
 * The crash pad is sealed at rest (#357).
 */
import { webcrypto } from 'node:crypto';
import { jest } from '@jest/globals';
import { IDBFactory } from 'fake-indexeddb';
import { createDeviceCodec } from '../../lib/device-codec.js';
import { createPadStore } from '../../lib/pad-store.js';

const KEY = 'nr.pad.work.plan.md';

function memStorage() {
  const m = new Map();
  return { m, getItem: (k) => m.get(k) ?? null, setItem: (k, v) => { m.set(k, v); }, removeItem: (k) => { m.delete(k); } };
}

const setup = async ({ codec, ...rest } = {}) => {
  const storage = memStorage();
  const log = { warn: jest.fn() };
  const real = codec === undefined ? await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto }) : codec;
  const store = createPadStore({ storage, getCodec: async () => real, tab: () => 'tab-1', now: () => 42, log, ...rest });
  return { storage, log, store, codec: real };
};

test('a pad is stored sealed: no text in localStorage, tab and time in the clear, and it reads back', async () => {
  const { storage, store } = await setup();
  expect(await store.write(KEY, { baseSha: 'base-sha-0123456789', content: 'TOP SECRET MERGER NOTES' })).toBe(true);
  const raw = storage.m.get(KEY);
  expect(raw).not.toContain('SECRET');
  expect(raw).not.toContain('base-sha-0123456789');
  expect(JSON.parse(raw)).toMatchObject({ tab: 'tab-1', savedAt: 42, nrEnc: 1 });
  expect(await store.read(KEY)).toEqual({ tab: 'tab-1', savedAt: 42, baseSha: 'base-sha-0123456789', content: 'TOP SECRET MERGER NOTES' });
});

test('where there is no WebCrypto the pad stays plain, as the offline store does', async () => {
  const { storage, store } = await setup({ codec: null });
  await store.write(KEY, { baseSha: 's1', content: 'text' });
  expect(JSON.parse(storage.m.get(KEY))).toEqual({ tab: 'tab-1', savedAt: 42, baseSha: 's1', content: 'text' });
  expect(await store.read(KEY)).toMatchObject({ content: 'text' });
});

test('a plain pad written by an earlier version still reads', async () => {
  const { storage, store } = await setup();
  storage.m.set(KEY, JSON.stringify({ tab: 'old', baseSha: 'b', content: 'old text', savedAt: 1 }));
  expect(await store.read(KEY)).toMatchObject({ content: 'old text' });
});

test('when the device key cannot be set up no pad is written, not a plain one', async () => {
  const { storage, store, log } = await setup({ getCodec: async () => { throw new Error('blocked'); } });
  expect(await store.write(KEY, { baseSha: 's', content: 'x' })).toBe(false);
  expect(storage.m.size).toBe(0);
  expect(log.warn).toHaveBeenCalled();
  expect(await store.read(KEY)).toBeNull();
});

test('a clear that comes while the write is sealing wins', async () => {
  const { storage, store, codec } = await setup();
  const seal = codec.sealText.bind(codec);
  let release;
  const held = new Promise((r) => { release = r; });
  codec.sealText = async (...a) => { await held; return seal(...a); };
  const writing = store.write(KEY, { baseSha: 's', content: 'late' });
  store.clear(KEY);
  release();
  expect(await writing).toBe(false);
  expect(storage.m.has(KEY)).toBe(false);
});

test('an older write that finishes sealing last does not overwrite the newer one', async () => {
  const { storage, store, codec } = await setup();
  const seal = codec.sealText.bind(codec);
  let releaseFirst;
  const held = new Promise((r) => { releaseFirst = r; });
  let calls = 0;
  codec.sealText = async (...a) => { calls += 1; if (calls === 1) await held; return seal(...a); };
  const first = store.write(KEY, { baseSha: 's', content: 'older text' });
  const second = store.write(KEY, { baseSha: 's', content: 'newer text' });
  expect(await second).toBe(true);
  releaseFirst();
  expect(await first).toBe(false);
  expect((await store.read(KEY)).content).toBe('newer text');
  expect(storage.m.size).toBe(1);
});

test('a write after a clear is kept', async () => {
  const { storage, store } = await setup();
  store.clear(KEY);
  expect(await store.write(KEY, { baseSha: 's', content: 'new' })).toBe(true);
  expect(storage.m.has(KEY)).toBe(true);
  store.clear(KEY);
  expect(storage.m.has(KEY)).toBe(false);
});

test('a pad that cannot be read is null with a warning; none at all is null quietly', async () => {
  const { storage, store, log } = await setup();
  expect(await store.read(KEY)).toBeNull();
  expect(log.warn).not.toHaveBeenCalled();
  storage.m.set(KEY, '{not json');
  expect(await store.read(KEY)).toBeNull();
  expect(log.warn).toHaveBeenCalledTimes(1);
});

test('a sealed pad whose key is gone is unreadable, not an error', async () => {
  const { storage, store } = await setup();
  await store.write(KEY, { baseSha: 's', content: 'x' });
  const log = { warn: jest.fn() };
  const stranger = createPadStore({ storage, getCodec: async () => createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto }), tab: () => 't', log });
  expect(await stranger.read(KEY)).toBeNull();
  expect(log.warn).toHaveBeenCalled();
});

test('a failing localStorage is swallowed: a full quota loses the pad with a warning, a failing remove is ignored', async () => {
  const log = { warn: jest.fn() };
  const storage = { getItem: () => null, setItem: () => { throw new Error('quota'); }, removeItem: () => { throw new Error('denied'); } };
  const store = createPadStore({ storage, getCodec: async () => null, tab: () => 't', log });
  expect(await store.write(KEY, { baseSha: 's', content: 'x' })).toBe(false);
  expect(log.warn).toHaveBeenCalled();
  expect(() => store.clear(KEY)).not.toThrow();
});
