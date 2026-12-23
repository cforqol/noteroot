/**
 * Optional passphrase lock for the offline store (#356, option B of #158).
 *
 * By default the store, the read cache and the crash pads are sealed under a
 * device key the browser keeps (device-codec.js). For a shared computer the
 * owner can instead derive the key from a passphrase that is typed once per tab
 * and never stored: PBKDF2-SHA-256 (600 000 rounds, random salt) into a
 * non-extractable AES-GCM key. What is kept in the key database is the salt, the
 * round count and a sealed check value that tells a wrong passphrase from a right
 * one; the key itself exists in memory only while the tab is unlocked.
 *
 * While the lock is on there is no device key, so the service worker keeps
 * nothing in its read cache (cache-seal.js finds no key) and the page does not
 * make one. Records and pads are sealed under the passphrase key.
 *
 * Switching the lock on or off re-seals the store and the pads under the new key
 * (`rekey`). The old key stays until that has finished, and a `target` marker
 * names where the switch is heading, so a tab closed half way finishes it on the
 * next start. A forgotten passphrase cannot be recovered: `forget` removes the
 * local data and the lock (unsynced edits in it are lost).
 *
 * What it does not do: the passphrase protects the files of a profile that is
 * copied or inspected, as the device key does, and a script running in an
 * unlocked tab can use the key. A weak passphrase can be guessed offline against
 * the check value; the round count only slows that down.
 */

import { codecFromKey, createDeviceCodec, openKeyDb, reqP, KEY_STORE, KEY_ID, UndecryptableError } from './device-codec.js';

export const PASSPHRASE_ID = 'passphrase-v1';
export const TARGET_ID = 'target-v1';
export const ITERATIONS = 600000;
export const MIN_LENGTH = 8;
const CHECK_TEXT = 'noteroot-passphrase-check';

/** The passphrase is wrong (the check value does not open). */
export class WrongPassphraseError extends Error {
  constructor() {
    super('the passphrase is not the one that locks this browser\'s offline data');
    this.name = 'WrongPassphraseError';
  }
}

/** The data is locked and no passphrase has been entered in this tab. */
export class LockedError extends Error {
  constructor() {
    super('the offline data of this browser is locked with a passphrase');
    this.name = 'LockedError';
  }
}

async function withKeyDb(idb, fn, mode = 'readonly') {
  const db = await openKeyDb(idb);
  try {
    return await fn(db.transaction(KEY_STORE, mode).objectStore(KEY_STORE));
  } finally {
    db.close();
  }
}

const getRecord = (idb, id) => withKeyDb(idb, (os) => reqP(os.get(id)));
const putRecord = (idb, id, value) => withKeyDb(idb, (os) => reqP(os.put(value, id)), 'readwrite');
/** Several records in one transaction: all or none (a crash cannot leave half of a switch's markers). */
async function putRecords(idb, entries) {
  const db = await openKeyDb(idb);
  try {
    const os = db.transaction(KEY_STORE, 'readwrite').objectStore(KEY_STORE);
    await Promise.all(Object.entries(entries).map(([id, value]) => reqP(os.put(value, id))));
  } finally {
    db.close();
  }
}
const deleteRecord = (idb, id) => withKeyDb(idb, (os) => reqP(os.delete(id)), 'readwrite');

/**
 * What the key database says: whether a passphrase lock is set up (`record`),
 * whether a device key exists, and which of the two a half-finished switch is
 * heading for (`target`, undefined when no switch is pending).
 * @returns {Promise<{record: object|null, device: boolean, target: 'device'|'passphrase'|undefined}>}
 */
export async function readKeyState({ indexedDB = globalThis.indexedDB } = {}) {
  const [record, device, target] = await Promise.all([
    getRecord(indexedDB, PASSPHRASE_ID), getRecord(indexedDB, KEY_ID), getRecord(indexedDB, TARGET_ID),
  ]);
  // A lock record next to a device key with no marker is an enable that was cut short.
  return { record: record ?? null, device: Boolean(device), target: target ?? (record && device ? 'passphrase' : undefined) };
}

/** The mode in effect: the pending switch's target, else the lock when it is set up. */
export const effectiveMode = (state) => state.target ?? (state.record ? 'passphrase' : 'device');

async function deriveKey(passphrase, record, crypto) {
  const subtle = crypto.subtle;
  const base = await subtle.importKey('raw', new TextEncoder().encode(String(passphrase).normalize('NFC')), 'PBKDF2', false, ['deriveKey']);
  return subtle.deriveKey(
    { name: 'PBKDF2', salt: record.salt, iterations: record.iterations, hash: 'SHA-256' },
    base,
    { name: 'AES-GCM', length: 256 },
    false,
    ['encrypt', 'decrypt'],
  );
}

const asCodec = (key, crypto) => codecFromKey({ key, crypto, protection: 'passphrase' });

/** A fresh lock record for `passphrase` (nothing is stored) and the codec it gives. */
export async function createLock(passphrase, { crypto = globalThis.crypto, iterations = ITERATIONS } = {}) {
  if (String(passphrase).length < MIN_LENGTH) throw new RangeError(`the passphrase needs at least ${MIN_LENGTH} characters`);
  const record = { v: 1, kdf: 'PBKDF2-SHA-256', iterations, salt: crypto.getRandomValues(new Uint8Array(16)) };
  const codec = asCodec(await deriveKey(passphrase, record, crypto), crypto);
  record.check = await codec.seal(CHECK_TEXT);
  return { record, codec };
}

/** The codec for `passphrase`, or a WrongPassphraseError. */
export async function unlockWith(passphrase, record, { crypto = globalThis.crypto } = {}) {
  const codec = asCodec(await deriveKey(passphrase, record, crypto), crypto);
  try {
    if ((await codec.open(record.check)) !== CHECK_TEXT) throw new WrongPassphraseError();
  } catch (e) {
    throw e instanceof WrongPassphraseError || !(e instanceof UndecryptableError) ? e : new WrongPassphraseError();
  }
  return codec;
}

/**
 * Keeps the codec of this tab and runs the switches.
 *
 * @param {object} o
 * @param {IDBFactory} [o.indexedDB]
 * @param {Crypto} [o.crypto]
 * @param {(opts: {wrong: boolean}) => Promise<string|null>} o.askPassphrase  null when the user cancels
 * @param {{rekey: (from, to) => Promise<void>, wipe: () => Promise<void>}} o.local  what holds sealed data:
 *   `rekey` re-seals the store, the pads and drops the read cache; `wipe` removes them
 * @param {number} [o.iterations]
 * @param {() => void} [o.onChanged]  called when a switch has finished (the other tabs are told)
 */
export function createKeyManager({ indexedDB = globalThis.indexedDB, crypto = globalThis.crypto, askPassphrase, local, iterations = ITERATIONS, log = console, onChanged = () => {} }) {
  let unlocked = null; // the passphrase codec, once typed in this tab
  let deviceCodecPromise = null;
  let asking = null;

  const hasCrypto = () => Boolean(crypto?.subtle && indexedDB);

  function deviceCodec() {
    deviceCodecPromise ??= createDeviceCodec({ indexedDB, crypto }).catch((e) => { deviceCodecPromise = null; throw e; });
    return deviceCodecPromise;
  }

  /** Ask until the passphrase opens the check value or the user cancels. Resolves null on cancel. */
  async function promptUnlock(record) {
    let wrong = false;
    for (;;) {
      const typed = await askPassphrase({ wrong });
      if (typed === null || typed === undefined) return null;
      try {
        return await unlockWith(typed, record, { crypto });
      } catch (e) {
        if (!(e instanceof WrongPassphraseError)) throw e;
        wrong = true;
      }
    }
  }

  /** Finish a switch the last session left half done. Needs the codecs of both ends. */
  async function resume(state, targetCodec, interactive) {
    if (!state.target) return;
    // The source key is deleted last: when it is already gone the re-sealing is done.
    if (state.target === 'passphrase' && state.device) {
      await local.rekey(await deviceCodec(), targetCodec);
      await deleteRecord(indexedDB, KEY_ID);
    } else if (state.target === 'device' && state.record) {
      await local.rekey(await requireUnlocked(state.record, interactive), targetCodec);
      await deleteRecord(indexedDB, PASSPHRASE_ID);
    }
    await deleteRecord(indexedDB, TARGET_ID);
    targetCodec.keyCreated = false; // a key made for a switch is not a lost one: nothing is dropped for it
    log.debug?.('[lock] finished an interrupted switch', state.target);
    onChanged();
  }

  async function requireUnlocked(record, interactive) {
    if (unlocked) return unlocked;
    if (!interactive) throw new LockedError();
    asking ??= promptUnlock(record).finally(() => { asking = null; });
    unlocked = await asking;
    if (!unlocked) throw new LockedError();
    return unlocked;
  }

  return {
    /** 'device', 'passphrase', or null where there is no WebCrypto or IndexedDB. */
    async mode() {
      if (!hasCrypto()) return null;
      return effectiveMode(await readKeyState({ indexedDB }));
    },

    /** True while a lock record exists although a switch is heading elsewhere: the next `codec({interactive: true})` finishes it. */
    async isPending() {
      if (!hasCrypto()) return false;
      const state = await readKeyState({ indexedDB });
      return Boolean(state.target && (state.record || state.device) && !(state.target === 'passphrase' && !state.device) && !(state.target === 'device' && !state.record));
    },

    /** True while a passphrase lock is set up and this tab has not unlocked it. */
    async isLocked() {
      if (!hasCrypto()) return false;
      const state = await readKeyState({ indexedDB });
      return effectiveMode(state) === 'passphrase' && !unlocked;
    },

    /**
     * The codec to seal with: null without WebCrypto, the device codec in device
     * mode, the passphrase codec once unlocked. A locked tab asks for the passphrase
     * when `interactive` is set (once at a time) and otherwise, or on cancel, throws LockedError.
     */
    async codec({ interactive = false } = {}) {
      if (!hasCrypto()) return null;
      const state = await readKeyState({ indexedDB });
      const mode = effectiveMode(state);
      if (mode === 'device') {
        const codec = await deviceCodec();
        if (state.target === 'device') await resume(state, codec, interactive);
        return codec;
      }
      await requireUnlocked(state.record, interactive);
      if (state.target === 'passphrase') await resume(state, unlocked, interactive);
      return unlocked;
    },

    /** Unlock from a typed passphrase (Settings). Throws WrongPassphraseError. */
    async unlock(passphrase) {
      const state = await readKeyState({ indexedDB });
      if (effectiveMode(state) !== 'passphrase') return null;
      unlocked = await unlockWith(passphrase, state.record, { crypto });
      return unlocked;
    },

    /** Lock again in this tab (the key leaves memory; the store must be closed by the caller). */
    lock() {
      unlocked = null;
    },

    /** Turn the lock on: re-seal everything under a key derived from `passphrase`. Returns the new codec. */
    async enable(passphrase) {
      const state = await readKeyState({ indexedDB });
      // A lock record exists while a switch is pending too: a new one would overwrite what the old passphrase seals.
      if (state.record || state.target) throw new Error('a passphrase lock is already set up or a change is pending');
      const from = await deviceCodec();
      const { record, codec } = await createLock(passphrase, { crypto, iterations });
      await putRecords(indexedDB, { [PASSPHRASE_ID]: record, [TARGET_ID]: 'passphrase' });
      unlocked = codec;
      await local.rekey(from, codec);
      await deleteRecord(indexedDB, KEY_ID); // the worker and the page can seal no more with it
      await deleteRecord(indexedDB, TARGET_ID);
      deviceCodecPromise = null;
      onChanged();
      return codec;
    },

    /** Turn the lock off: re-seal under a (new) device key. Needs the current passphrase. Returns the device codec. */
    async disable(passphrase) {
      const state = await readKeyState({ indexedDB });
      if (!state.record) throw new Error('no passphrase lock is set up');
      const from = await unlockWith(passphrase, state.record, { crypto });
      unlocked = from;
      await putRecord(indexedDB, TARGET_ID, 'device');
      const codec = await deviceCodec();
      await local.rekey(from, codec);
      await deleteRecord(indexedDB, PASSPHRASE_ID);
      await deleteRecord(indexedDB, TARGET_ID);
      unlocked = null;
      codec.keyCreated = false; // made for this switch, not a lost key
      onChanged();
      return codec;
    },

    /** Forgotten passphrase: remove the lock and everything sealed under it, then start over with a device key. */
    async forget() {
      await local.wipe();
      await deleteRecord(indexedDB, PASSPHRASE_ID);
      await deleteRecord(indexedDB, TARGET_ID);
      await deleteRecord(indexedDB, KEY_ID); // a half-finished switch may have left one that sealed nothing of the wiped data
      unlocked = null;
      deviceCodecPromise = null;
      const fresh = await deviceCodec();
      onChanged();
      return fresh;
    },

    /** Another tab changed the lock: forget this tab's keys (they may be gone) and read the key database again. */
    reset() {
      unlocked = null;
      deviceCodecPromise = null;
    },
  };
}
