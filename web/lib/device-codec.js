/**
 * Encryption of the local offline store at rest (#158, ADR 0009).
 *
 * The payload of every record of the offline store (note text, paths, shas,
 * queued operations) is sealed with AES-GCM before it is written to IndexedDB,
 * so the browser's storage files hold no readable note text. The key is a
 * non-extractable CryptoKey kept in a small database of its own: script cannot
 * read its bytes, and a copy of the storage files without the browser's key
 * handling shows ciphertext only.
 *
 * What it does not do: a script running in the page (an injected one) can use
 * the key like the app does, and malware that can run the live profile can too.
 * Needs a secure context (https or localhost); elsewhere there is no WebCrypto
 * and the store stays plain, which the Settings page says.
 */

export const KEY_DB = 'noteroot-offline-key';
export const KEY_STORE = 'keys';
export const KEY_ID = 'device-v1';
const MARK = 1;

import { UndecryptableError } from './offline-store.js';

export { UndecryptableError };

export function openKeyDb(idb) {
  return new Promise((resolve, reject) => {
    const r = idb.open(KEY_DB, 1);
    r.onupgradeneeded = () => r.result.createObjectStore(KEY_STORE);
    r.onsuccess = () => resolve(r.result);
    r.onerror = () => reject(r.error);
    r.onblocked = () => reject(new Error('key database blocked'));
  });
}

export const reqP = (rq) => new Promise((resolve, reject) => { rq.onsuccess = () => resolve(rq.result); rq.onerror = () => reject(rq.error); });

/** Where the key is kept: a small IndexedDB of its own. `add` fails when a key is already there. */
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
  };
}

/** The device key, created on first use. Two tabs creating it at once end up with the same one. */
async function loadOrCreateKey(keyStore, subtle) {
  const existing = await keyStore.read();
  if (existing) return { key: existing, created: false };
  const fresh = await subtle.generateKey({ name: 'AES-GCM', length: 256 }, false, ['encrypt', 'decrypt']);
  try {
    await keyStore.add(fresh);
    return { key: fresh, created: true };
  } catch {
    const winner = await keyStore.read(); // another tab added its key first
    if (winner) return { key: winner, created: false };
    throw new Error('device key could not be stored');
  }
}

const toB64 = (bytes) => {
  let bin = '';
  for (const b of new Uint8Array(bytes)) bin += String.fromCharCode(b);
  return btoa(bin);
};
const fromB64 = (text) => Uint8Array.from(atob(text), (c) => c.charCodeAt(0));

/** True for a payload this codec sealed (the marker field), false for a plain one written before. */
export const isSealed = (value) => value?.nrEnc === MARK;

/**
 * @param {object} [o]
 * @param {IDBFactory} [o.indexedDB]
 * @param {Crypto} [o.crypto]
 * @param {{read:()=>Promise<CryptoKey|undefined>, add:(k:CryptoKey)=>Promise<void>}} [o.keyStore]  for tests
 * @returns {Promise<null | {seal, open, isSealed, protection: 'device-key'}>} null: no WebCrypto or
 *   no IndexedDB here (the caller keeps the store plain and says so)
 */
export async function createDeviceCodec({ indexedDB = globalThis.indexedDB, crypto = globalThis.crypto, keyStore } = {}) {
  const subtle = crypto?.subtle;
  if (!subtle || !(keyStore || indexedDB)) return null;
  const { key, created } = await loadOrCreateKey(keyStore ?? idbKeyStore(indexedDB), subtle);
  return codecFromKey({ key, crypto, keyCreated: created });
}

/**
 * The codec for a key already in hand: the device key above, or the key derived
 * from a passphrase (passphrase-lock.js, which passes `protection: 'passphrase'`).
 */
export function codecFromKey({ key, crypto = globalThis.crypto, keyCreated = false, protection = 'device-key' }) {
  const subtle = crypto.subtle;
  const enc = new TextEncoder();
  const dec = new TextDecoder();
  return {
    protection,
    keyCreated,  // a key made now cannot read records sealed under an earlier one
    isSealed,
    async seal(value) {
      const iv = crypto.getRandomValues(new Uint8Array(12));
      const ct = await subtle.encrypt({ name: 'AES-GCM', iv }, key, enc.encode(JSON.stringify(value)));
      return { nrEnc: MARK, iv, ct };
    },
    /**
     * `value` sealed into one string for a text-only store (the crash pads in
     * localStorage, #357). `clear` stays readable beside it: small metadata the
     * reader needs without the key (a timestamp, the tab).
     */
    async sealText(value, clear = {}) {
      const { iv, ct } = await this.seal(value);
      return JSON.stringify({ ...clear, nrEnc: MARK, iv: toB64(iv), ct: toB64(ct) });
    },
    /** Reverse of sealText: the sealed value merged over its clear fields. A plain JSON text comes back parsed as it is. */
    async openText(text) {
      const parsed = JSON.parse(text);
      if (!isSealed(parsed)) return parsed;
      const { nrEnc, iv, ct, ...clear } = parsed;
      let inner;
      try {
        inner = await this.open({ nrEnc, iv: fromB64(iv), ct: fromB64(ct) });
      } catch (e) {
        throw e instanceof UndecryptableError ? e : new UndecryptableError(e);
      }
      return { ...clear, ...inner };
    },
    // Raw bytes (a queued image, #157) sealed as {nrEnc, iv, ct} without the JSON and base64
    // detour of `seal`: `ct` is the AES-GCM output, an ArrayBuffer.
    async sealBytes(bytes) {
      const iv = crypto.getRandomValues(new Uint8Array(12));
      const ct = await subtle.encrypt({ name: 'AES-GCM', iv }, key, bytes);
      return { nrEnc: MARK, iv, ct };
    },
    // Reverse of sealBytes: the bytes as an ArrayBuffer. Anything this key did not seal is undecryptable.
    async openBytes(value) {
      if (!isSealed(value)) throw new UndecryptableError();
      try {
        return await subtle.decrypt({ name: 'AES-GCM', iv: value.iv }, key, value.ct);
      } catch (e) {
        throw new UndecryptableError(e);
      }
    },
    async open(value) {
      if (!isSealed(value)) return value; // written before the store was encrypted; protect() rewrites it
      try {
        return JSON.parse(dec.decode(await subtle.decrypt({ name: 'AES-GCM', iv: value.iv }, key, value.ct)));
      } catch (e) {
        throw new UndecryptableError(e);
      }
    },
  };
}
