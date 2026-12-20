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

const KEY_DB = 'noteroot-offline-key';
const KEY_STORE = 'keys';
const KEY_ID = 'device-v1';
const MARK = 1;

import { UndecryptableError } from './offline-store.js';

export { UndecryptableError };

function openKeyDb(idb) {
  return new Promise((resolve, reject) => {
    const r = idb.open(KEY_DB, 1);
    r.onupgradeneeded = () => r.result.createObjectStore(KEY_STORE);
    r.onsuccess = () => resolve(r.result);
    r.onerror = () => reject(r.error);
    r.onblocked = () => reject(new Error('key database blocked'));
  });
}

const reqP = (rq) => new Promise((resolve, reject) => { rq.onsuccess = () => resolve(rq.result); rq.onerror = () => reject(rq.error); });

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
  const enc = new TextEncoder();
  const dec = new TextDecoder();
  return {
    protection: 'device-key',
    keyCreated: created, // a key made now cannot read records sealed under an earlier one
    isSealed,
    async seal(value) {
      const iv = crypto.getRandomValues(new Uint8Array(12));
      const ct = await subtle.encrypt({ name: 'AES-GCM', iv }, key, enc.encode(JSON.stringify(value)));
      return { nrEnc: MARK, iv, ct };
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
