/**
 * @jest-environment node
 *
 * The read cache is sealed with the device key (#357).
 */
import { webcrypto } from 'node:crypto';
import { IDBFactory } from 'fake-indexeddb';
import '../../lib/cache-seal.js';

const seal = globalThis.NoterootCacheSeal;

// fake-indexeddb clones a Node CryptoKey into a plain object, so the key is kept
// in memory here; the database path is covered where no key has to survive.
function memoryKeyStore({ failAdd = false, winner } = {}) {
  let key;
  return {
    reads: 0,
    async read() { this.reads += 1; return key ?? (this.reads > 1 ? winner : undefined); },
    async add(k) { if (failAdd) throw new Error('exists'); key = k; },
  };
}

const keyed = async () => {
  const keyStore = memoryKeyStore();
  await seal.sealResponse(new Response('x'), { keyStore, crypto: webcrypto, create: true });
  return { keyStore, crypto: webcrypto };
};

const textResponse = (text, init = {}) => new Response(text, { headers: { 'Content-Type': 'text/markdown', 'Last-Modified': 'Wed, 01 Jan 2025 00:00:00 GMT' }, ...init });

test('a sealed response shows no text, keeps its headers and opens to the same body', async () => {
  const o = await keyed();
  const sealed = await seal.sealResponse(textResponse('TOP SECRET MERGER NOTES'), o);
  expect(seal.isSealed(sealed)).toBe(true);
  expect(sealed.headers.get('Content-Type')).toBe('text/markdown');
  expect(sealed.headers.get('Last-Modified')).toBe('Wed, 01 Jan 2025 00:00:00 GMT');
  const bytes = Buffer.from(await sealed.clone().arrayBuffer());
  expect(sealed.headers.get('Content-Length')).toBe(String(bytes.length));
  expect(bytes.toString('latin1')).not.toContain('SECRET');
  const opened = await seal.openResponse(sealed, o);
  expect(seal.isSealed(opened)).toBe(false);
  expect(opened.headers.get('Content-Length')).toBe('23');
  expect(await opened.text()).toBe('TOP SECRET MERGER NOTES');
});

test('a gzip header from the network does not outlive the body it described', async () => {
  // fetch() hands the worker an already decoded body that still carries
  // Content-Encoding: gzip; kept on a sealed or reopened body, Firefox fails
  // the load with NS_ERROR_CORRUPTED_CONTENT.
  const o = await keyed();
  const live = textResponse('# note', { headers: { 'Content-Type': 'text/markdown', 'Content-Encoding': 'gzip' } });
  const sealed = await seal.sealResponse(live, o);
  expect(sealed.headers.get('Content-Encoding')).toBeNull();
  const opened = await seal.openResponse(sealed, o);
  expect(opened.headers.get('Content-Encoding')).toBeNull();
  expect(await opened.text()).toBe('# note');
  // an entry sealed by 0.7.0 still carries the stale header
  const again = await seal.sealResponse(textResponse('# note'), o);
  const old = new Response(await again.arrayBuffer(), { headers: { 'Content-Encoding': 'gzip', [seal.SEALED_HEADER]: '1' } });
  expect((await seal.openResponse(old, o)).headers.get('Content-Encoding')).toBeNull();
});

test('binary bodies round trip and every seal differs (fresh IV)', async () => {
  const o = await keyed();
  const png = new Uint8Array([137, 80, 78, 71, 0, 255, 1, 2]);
  const a = await seal.sealResponse(new Response(png), o);
  const b = await seal.sealResponse(new Response(png), o);
  expect(Buffer.from(await a.clone().arrayBuffer()).equals(Buffer.from(await b.clone().arrayBuffer()))).toBe(false);
  expect(new Uint8Array(await (await seal.openResponse(a, o)).arrayBuffer())).toEqual(png);
});

test('an entry without the marker is returned as it is', async () => {
  const plain = textResponse('old');
  expect(await seal.openResponse(plain, {})).toBe(plain);
});

test('without a key nothing is sealed, and a sealed copy cannot be opened', async () => {
  const o = await keyed();
  const sealed = await seal.sealResponse(textResponse('x'), o);
  const none = { keyStore: memoryKeyStore(), crypto: webcrypto };
  expect(await seal.sealResponse(textResponse('x'), none)).toBeNull();
  await expect(seal.openResponse(sealed.clone(), none)).rejects.toThrow('no device key');
});

test('a sealed copy under another key, or a truncated one, does not open', async () => {
  const o = await keyed();
  const other = await keyed();
  const sealed = await seal.sealResponse(textResponse('x'), o);
  await expect(seal.openResponse(sealed, other)).rejects.toThrow();
  const short = new Response(new Uint8Array(5), { headers: { 'X-Noteroot-Sealed': '1' } });
  await expect(seal.openResponse(short, o)).rejects.toThrow('truncated');
});

test('without WebCrypto or any key storage there is nothing to seal with', async () => {
  expect(await seal.sealResponse(textResponse('x'), { crypto: {}, indexedDB: new IDBFactory() })).toBeNull();
  expect(await seal.sealResponse(textResponse('x'), { crypto: webcrypto, indexedDB: null, keyStore: undefined })).toBeNull();
});

test('the key lives in the shared database: absent until created, and the worker never creates it', async () => {
  const indexedDB = new IDBFactory();
  expect(await seal.sealResponse(textResponse('x'), { indexedDB, crypto: webcrypto })).toBeNull();
  const made = await seal.sealResponse(textResponse('x'), { indexedDB, crypto: webcrypto, create: true });
  expect(seal.isSealed(made)).toBe(true);
  // Present from now on (a later seal finds it and needs no create).
  expect(seal.isSealed(await seal.sealResponse(textResponse('y'), { indexedDB, crypto: webcrypto }))).toBe(true);
});

test('two contexts creating the key at once end up with the key that was stored first', async () => {
  const keyStore = memoryKeyStore({ failAdd: true, winner: await webcrypto.subtle.generateKey({ name: 'AES-GCM', length: 256 }, false, ['encrypt', 'decrypt']) });
  const sealed = await seal.sealResponse(textResponse('x'), { keyStore, crypto: webcrypto, create: true });
  expect(seal.isSealed(sealed)).toBe(true);
  const lost = memoryKeyStore({ failAdd: true });
  expect(await seal.sealResponse(textResponse('x'), { keyStore: lost, crypto: webcrypto, create: true })).toBeNull();
});
