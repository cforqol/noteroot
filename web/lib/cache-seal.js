/**
 * Encryption of the service worker's read cache at rest (#357, follow-up of #158).
 *
 * The body of every response kept in Cache Storage (note text, tree, tags,
 * thumbnails) is sealed with the device key of the offline store
 * (device-codec.js): AES-GCM, a fresh IV per entry, stored as iv || ciphertext.
 * The headers stay readable (Last-Modified drives the cache dot, Content-Type
 * is needed to serve the entry) plus a marker header. What stays visible in
 * Cache Storage: the request URLs, so note names and sizes.
 *
 * A classic script on purpose: the service worker loads it with importScripts,
 * the page with a plain `import '/lib/cache-seal.js'`; both reach it as
 * globalThis.NoterootCacheSeal. Without WebCrypto, IndexedDB or a device key the
 * worker keeps nothing (a note that cannot be sealed is not cached); only the
 * page creates the key, the worker never does.
 */
(function (root) {
  'use strict';

  const KEY_DB = 'noteroot-offline-key';
  const KEY_STORE = 'keys';
  const KEY_ID = 'device-v1';
  const PASSPHRASE_ID = 'passphrase-v1';
  const SEALED_HEADER = 'X-Noteroot-Sealed';
  const IV_LEN = 12;

  const reqP = (rq) => new Promise((resolve, reject) => { rq.onsuccess = () => resolve(rq.result); rq.onerror = () => reject(rq.error); });

  function openKeyDb(idb) {
    return new Promise((resolve, reject) => {
      const r = idb.open(KEY_DB, 1);
      r.onupgradeneeded = () => r.result.createObjectStore(KEY_STORE);
      r.onsuccess = () => resolve(r.result);
      r.onerror = () => reject(r.error);
      r.onblocked = () => reject(new Error('key database blocked'));
    });
  }

  /** Where the key is kept: the database of device-codec.js. `add` fails when a key is already there. */
  function idbKeyStore(idb) {
    const withDb = async (fn) => {
      const db = await openKeyDb(idb);
      try {
        return await fn(db);
      } finally {
        db.close();
      }
    };
    return {
      read: () => withDb((db) => reqP(db.transaction(KEY_STORE, 'readonly').objectStore(KEY_STORE).get(KEY_ID))),
      add: (key) => withDb((db) => reqP(db.transaction(KEY_STORE, 'readwrite').objectStore(KEY_STORE).add(key, KEY_ID))),
      // A passphrase lock is set up (passphrase-lock.js): there is no device key, and none is made.
      locked: () => withDb((db) => reqP(db.transaction(KEY_STORE, 'readonly').objectStore(KEY_STORE).get(PASSPHRASE_ID))).then(Boolean),
    };
  }

  /** The device key, or null when there is none (and `create` is not set). Same rules as device-codec.js. */
  async function loadKey({ indexedDB, crypto, create, keyStore }) {
    const subtle = crypto && crypto.subtle;
    if (!subtle || !(keyStore || indexedDB)) return null;
    const store = keyStore || idbKeyStore(indexedDB);
    const existing = await store.read();
    if (existing || !create) return existing || null;
    if (store.locked && await store.locked()) return null;
    const fresh = await subtle.generateKey({ name: 'AES-GCM', length: 256 }, false, ['encrypt', 'decrypt']);
    try {
      await store.add(fresh);
      return fresh;
    } catch {
      return (await store.read()) || null; // another context added its key first
    }
  }

  function env(o) {
    return {
      indexedDB: (o && o.indexedDB) || root.indexedDB,
      crypto: (o && o.crypto) || root.crypto,
      create: !!(o && o.create),
      keyStore: o && o.keyStore,
    };
  }

  const isSealed = (response) => response.headers.get(SEALED_HEADER) === '1';

  /** A copy of `response` with its body sealed, or null when there is no key to seal with. Consumes `response`. */
  async function sealResponse(response, o) {
    const e = env(o);
    const key = await loadKey(e);
    if (!key) return null;
    const plain = await response.arrayBuffer();
    const iv = e.crypto.getRandomValues(new Uint8Array(IV_LEN));
    const ct = new Uint8Array(await e.crypto.subtle.encrypt({ name: 'AES-GCM', iv }, key, plain));
    const body = new Uint8Array(IV_LEN + ct.length);
    body.set(iv, 0);
    body.set(ct, IV_LEN);
    const headers = new Headers(response.headers);
    headers.set(SEALED_HEADER, '1');
    // fetch() already decoded the body; a kept gzip header would make the
    // browser decode it a second time and fail the load.
    headers.delete('Content-Encoding');
    headers.set('Content-Length', String(body.length));
    return new Response(body, { status: response.status, statusText: response.statusText, headers });
  }

  /**
   * The plain response for a cached one. An entry without the marker comes back
   * unchanged; a sealed one that cannot be opened (no key, a different key)
   * throws, and the caller treats it as not cached.
   */
  async function openResponse(response, o) {
    if (!isSealed(response)) return response;
    const e = env(o);
    const key = await loadKey(e);
    if (!key) throw new Error('no device key to open the cached copy');
    const sealed = new Uint8Array(await response.arrayBuffer());
    if (sealed.length <= IV_LEN) throw new Error('cached copy is truncated');
    const plain = await e.crypto.subtle.decrypt({ name: 'AES-GCM', iv: sealed.slice(0, IV_LEN) }, key, sealed.slice(IV_LEN));
    const headers = new Headers(response.headers);
    headers.delete(SEALED_HEADER);
    // entries sealed by 0.7.0 still carry the encoding of the wire body
    headers.delete('Content-Encoding');
    headers.set('Content-Length', String(plain.byteLength));
    return new Response(plain, { status: response.status, statusText: response.statusText, headers });
  }

  root.NoterootCacheSeal = { SEALED_HEADER, isSealed, sealResponse, openResponse };
})(typeof globalThis !== 'undefined' ? globalThis : self);
