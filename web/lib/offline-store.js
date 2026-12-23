/**
 * Local note store and outbox in IndexedDB (#150, ADR 0009).
 *
 * Holds what offline editing needs on this device: a per-note local copy
 * (`notes`), the ordered operations still to be replayed (`outbox`), and the
 * `tree`, `conflicts` and `meta` stores later tickets fill. It does no
 * network work (replay is #153) and has no UI (#155).
 *
 * Records keep only what lookups need in clear (random id, slug, dirty
 * flag, state, timestamps). Everything else (path, content, shas, names)
 * sits in a `sealed` field produced by an injectable codec. The default
 * codec is the identity; #158 supplies one that encrypts. Because sealing
 * is async, it always runs before a transaction opens: an IndexedDB
 * transaction commits as soon as the event loop turns on anything that is
 * not an IDB request.
 *
 * A write is one transaction, so a quota error leaves nothing partial and
 * surfaces as a typed {@link OfflineStoreQuotaError}. When IndexedDB is
 * missing or cannot be opened (private mode, blocked, newer schema than
 * this code) {@link tryOpenOfflineStore} returns null after one
 * informational callback and the app keeps today's online-only behaviour.
 *
 * Logs carry operation ids, types and counts only, never note content,
 * paths or tokens.
 */

import { listDrafts } from './prefs.js';
import { hasToken, resolveTokens, discardTokens, DONE_KEEP_MS } from './offline-attach.js';

export const DB_NAME = 'noteroot-offline';
export const DB_VERSION = 3;

/** A crash pad of another tab written this recently belongs to a live tab and is not imported (#326). */
export const LIVE_PAD_MS = 30000;

export const OP_TYPES = ['create', 'update', 'rename', 'move', 'delete', 'upload'];
export const OP_STATES = ['pending', 'inflight', 'paused', 'conflict', 'failed'];
/** The stores whose records carry a sealed payload. */
const RECORD_STORES = ['notes', 'outbox', 'conflicts', 'tree', 'blobs'];

/** Base class: callers can `instanceof` it to tell store problems apart. */
export class OfflineStoreError extends Error {
  constructor(message, kind, cause) {
    super(message);
    this.name = 'OfflineStoreError';
    this.kind = kind;
    if (cause) this.cause = cause;
  }
}

/** The browser refused a write for lack of space; nothing was stored. */
export class OfflineStoreQuotaError extends OfflineStoreError {
  constructor(cause) {
    super('Not enough browser storage for offline changes.', 'quota', cause);
    this.name = 'OfflineStoreQuotaError';
  }
}

/** IndexedDB is missing, blocked, or holds a newer schema than this code. */
export class OfflineStoreUnavailableError extends OfflineStoreError {
  constructor(reason, cause) {
    super('Offline storage is not available in this browser.', reason, cause);
    this.name = 'OfflineStoreUnavailableError';
  }
}

/** A stored payload this codec cannot read (sealed under a key that is gone or another one, or damaged). */
export class UndecryptableError extends Error {
  constructor(cause) {
    super('a stored offline record cannot be decrypted with this browser\'s key');
    this.name = 'UndecryptableError';
    if (cause) this.cause = cause;
  }
}

/**
 * Default codec: stores payloads as they are (a page without WebCrypto, tests).
 * It refuses a sealed payload instead of treating its fields as note data, so
 * a plain codec can never overwrite ciphertext with a record that looks empty.
 */
export const identityCodec = {
  seal: async (value) => value,
  open: async (value) => {
    if (value?.nrEnc === 1) throw new UndecryptableError();
    return value;
  },
  // Queued images (#157) stay raw bytes; a sealed buffer is refused like a sealed payload.
  sealBytes: async (bytes) => bytes,
  openBytes: async (value) => {
    if (value?.nrEnc === 1) throw new UndecryptableError();
    return value;
  },
};

/**
 * One function per schema version, run in order from the stored version up
 * (records of earlier versions are never touched unless a step does it).
 */
export const MIGRATIONS = {
  // Version 3 adds the queued image bytes (#157, ADR 0013). A tab on code from before it
  // fails to open the database (newer schema: online only), like for version 2.
  3(db, tx) {
    const blobs = db.createObjectStore('blobs', { keyPath: 'id' });
    blobs.createIndex('slug', 'slug');
    blobs.createIndex('state', 'state');
    tx.objectStore('meta').put({ name: 'schemaVersion', value: 3 });
  },
  // Version 2 has the same stores. It exists so that a tab still running code from before
  // the store could be encrypted (#158) fails to open it (a newer schema: online only)
  // instead of overwriting sealed records with plain ones.
  2(db, tx) {
    tx.objectStore('meta').put({ name: 'schemaVersion', value: 2 });
  },
  1(db) {
    const notes = db.createObjectStore('notes', { keyPath: 'id' });
    notes.createIndex('slug', 'slug');
    notes.createIndex('dirty', 'dirty');
    db.createObjectStore('tree', { keyPath: 'slug' });
    const outbox = db.createObjectStore('outbox', { keyPath: 'seq', autoIncrement: true });
    outbox.createIndex('state', 'state');
    // The Idempotency-Key must be unique. This index was part of v1 from the start
    // (no build with a v1 schema without it shipped), so there is no migration step
    // for it; an index added later needs its own version.
    outbox.createIndex('opId', 'opId', { unique: true });
    db.createObjectStore('conflicts', { keyPath: 'id' });
    const meta = db.createObjectStore('meta', { keyPath: 'name' });
    meta.put({ name: 'schemaVersion', value: 1 });
  },
};

function defaultLog() {
  return {
    debug: (...a) => console.debug('[offline-store]', ...a),
    warn: (...a) => console.warn('[offline-store]', ...a),
  };
}

function randomId() {
  const b = new Uint8Array(16);
  globalThis.crypto.getRandomValues(b);
  return Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
}

/**
 * Bytes a sealed payload takes: text as UTF-8, buffers by their length, objects
 * and arrays as the sum of their parts (keys included), a number as 8 and a
 * boolean as 1. A real codec's output (a buffer, possibly nested) counts right.
 */
function sizeOf(value) {
  if (typeof value === 'string') return new TextEncoder().encode(value).length;
  if (typeof value === 'number') return 8;
  if (typeof value === 'boolean') return 1;
  if (value === null || value === undefined) return 0;
  if (value.byteLength !== undefined) return value.byteLength;
  const entries = Array.isArray(value) ? value.map((v) => ['', v]) : Object.entries(value);
  return entries.reduce((sum, [k, v]) => sum + sizeOf(k) + sizeOf(v), 0);
}

function isQuota(e) {
  return e?.name === 'QuotaExceededError' || e?.code === 22;
}

function toStoreError(e) {
  return isQuota(e) ? new OfflineStoreQuotaError(e) : e;
}

/** Wrap an IDBRequest in a promise. */
function req(r) {
  return new Promise((resolve, reject) => {
    r.onsuccess = () => resolve(r.result);
    r.onerror = () => reject(r.error);
  });
}

function openDb(idb, name, schema) {
  return new Promise((resolve, reject) => {
    let r;
    try {
      r = idb.open(name, schema.version);
    } catch (e) {
      reject(new OfflineStoreUnavailableError('open_failed', e));
      return;
    }
    r.onupgradeneeded = (ev) => {
      const tx = r.transaction;
      try {
        for (let v = ev.oldVersion + 1; v <= schema.version; v++) schema.migrations[v](r.result, tx);
      } catch (e) {
        tx.abort();
        reject(new OfflineStoreUnavailableError('upgrade_failed', e));
      }
    };
    let failed = false;
    r.onsuccess = () => {
      // The open succeeded after it was reported blocked (#317): nobody holds this connection.
      if (failed) r.result.close();
      else resolve(r.result);
    };
    r.onblocked = () => {
      failed = true;
      reject(new OfflineStoreUnavailableError('blocked'));
    };
    r.onerror = () => {
      const e = r.error;
      reject(new OfflineStoreUnavailableError(e?.name === 'VersionError' ? 'newer_schema' : 'open_failed', e));
    };
  });
}

/**
 * Open (creating or upgrading) the store. `tabId` (a string or a function
 * returning it) names this tab: the crash-pad import leaves the live draft
 * of another tab alone (#326). Rejects with
 * {@link OfflineStoreUnavailableError} when IndexedDB cannot be used.
 */
export async function openOfflineStore({
  indexedDB = globalThis.indexedDB,
  name = DB_NAME,
  schema = { version: DB_VERSION, migrations: MIGRATIONS },
  codec = identityCodec,
  now = () => Date.now(),
  newId = randomId,
  storage,
  accept,
  tabId,
  log = defaultLog(),
} = {}) {
  if (!indexedDB) throw new OfflineStoreUnavailableError('no_indexeddb');
  const db = await openDb(indexedDB, name, schema);
  db.onversionchange = () => db.close(); // let a newer tab upgrade
  const store = makeStore({ db, codec, now, newId, log });
  const pads = storage === undefined ? defaultStorage() : storage;
  try {
    if (typeof codec.isSealed !== 'function' && await store.hasSealedRecords()) {
      // Sealed records and no codec that can read them (WebCrypto gone): leave them untouched.
      store.close();
      throw new OfflineStoreUnavailableError('sealed_without_key');
    }
  } catch (e) {
    if (e instanceof OfflineStoreUnavailableError) throw e;
    store.close();
    throw new OfflineStoreUnavailableError('open_failed', e);
  }
  try {
    // The key was lost while records exist: they can never be read again.
    store.unreadableRemoved = codec.keyCreated ? await store.dropUnreadable() : 0;
    await store.protect(); // records of an earlier plain store (#158)
    if (pads) await store.importCrashPad(pads, { accept, tabId });
  } catch (e) {
    store.close();
    throw new OfflineStoreUnavailableError('import_failed', e);
  }
  return store;
}

function defaultStorage() {
  try {
    return globalThis.localStorage;
  } catch {
    return null;
  }
}

/**
 * Like {@link openOfflineStore} but never rejects: returns null when the
 * store is unavailable, after calling `onUnavailable(reason)` once.
 */
export async function tryOpenOfflineStore(opts = {}) {
  try {
    return await openOfflineStore(opts);
  } catch (e) {
    (opts.log || defaultLog()).warn('offline storage unavailable', { reason: e.kind });
    opts.onUnavailable?.(e.kind);
    return null;
  }
}

function makeStore({ db, codec, now, newId, log }) {
  // A write reads (decoding the sealed payload, which cannot happen inside a
  // transaction) and then writes. Running writers one after another keeps two
  // calls from both seeing "no such note" or from losing each other's patch.
  let queue = Promise.resolve();
  function serial(fn) {
    const result = queue.then(fn);
    queue = result.catch(() => {});
    return result;
  }

  /** Run `fn(stores)` in one transaction; resolves when it commits. */
  function run(names, mode, fn) {
    return new Promise((resolve, reject) => {
      let tx;
      let value;
      try {
        tx = db.transaction(names, mode);
      } catch (e) {
        reject(new OfflineStoreUnavailableError('closed', e));
        return;
      }
      tx.oncomplete = () => resolve(value);
      tx.onabort = () => reject(toStoreError(tx.error || new Error('transaction aborted')));
      tx.onerror = () => {};
      const stores = Object.fromEntries(names.map((n) => [n, tx.objectStore(n)]));
      Promise.resolve()
        .then(() => fn(stores))
        .then((v) => { value = v; })
        .catch((e) => {
          try { tx.abort(); } catch { /* already finished */ }
          reject(toStoreError(e));
        });
    });
  }

  /** Decode records, leaving out those that cannot be decrypted (logged, never fatal for the list). */
  async function decodeAll(raw, decode) {
    let skipped = 0;
    const out = await Promise.all(raw.map(async (rec) => {
      try {
        return await decode(rec);
      } catch (e) {
        if (!(e instanceof UndecryptableError)) throw e;
        skipped += 1;
        return null;
      }
    }));
    if (skipped) log.warn('unreadable local records left out', { count: skipped });
    return out.filter(Boolean);
  }

  // A database still on schema 1 or 2 (a test of old code) has no blobs store.
  const recordStores = () => RECORD_STORES.filter((n) => db.objectStoreNames.contains(n));

  async function decodeNote(rec) {
    const p = await codec.open(rec.sealed);
    return { id: rec.id, slug: rec.slug, dirty: !!rec.dirty, updatedAt: rec.updatedAt, ...p };
  }

  async function decodeOp(rec) {
    const p = await codec.open(rec.sealed);
    return {
      seq: rec.seq, opId: rec.opId, type: rec.type, slug: rec.slug, state: rec.state,
      attempts: rec.attempts, nextAttemptAt: rec.nextAttemptAt, createdAt: rec.createdAt,
      ...(rec.held ? { held: rec.held, heldAt: rec.heldAt } : {}), ...p,
    };
  }

  const NOTE_PAYLOAD = ['path', 'content', 'baseSha', 'tempId', 'serverId'];
  const TREE_PAYLOAD = ['tree', 'tags'];
  const CONFLICT_PAYLOAD = ['path', 'copyPath', 'kind', 'remoteSha', 'localText', 'remoteText'];
  // `currentSha`: the server's sha a 412 reported (operations parked before #154).
  // `baseContent`: the text of an update's `baseSha`, for the three-way merge (#316).
  // `folder`: the operation is on a folder; `serverId`: the ULID that replaced `tempId` (#152).
  const OP_PAYLOAD = ['path', 'newPath', 'tempId', 'serverId', 'folder', 'baseSha', 'createOnly', 'lastError', 'currentSha', 'baseContent'];
  // An `upload` (#157): the blob it sends, the image's sha, name and size, and the id of the
  // chunked upload on the server, kept so a cut transfer resumes at the server's offset.
  const UPLOAD_PAYLOAD = ['blobId', 'sha', 'name', 'size', 'uploadId'];

  function pick(obj, keys) {
    const out = {};
    for (const k of keys) if (obj[k] !== undefined) out[k] = obj[k];
    return out;
  }

  async function sealNote(n) {
    return {
      id: n.id, slug: n.slug, dirty: n.dirty ? 1 : 0, updatedAt: n.updatedAt,
      sealed: await codec.seal(pick(n, NOTE_PAYLOAD)),
    };
  }

  async function sealConflict(c) {
    return { id: c.id, slug: c.slug, createdAt: c.createdAt, sealed: await codec.seal(pick(c, CONFLICT_PAYLOAD)) };
  }

  async function decodeConflict(rec) {
    const p = await codec.open(rec.sealed);
    return { id: rec.id, slug: rec.slug, createdAt: rec.createdAt, ...p };
  }

  async function sealOp(o) {
    const rec = {
      opId: o.opId, type: o.type, slug: o.slug, state: o.state,
      attempts: o.attempts, nextAttemptAt: o.nextAttemptAt, createdAt: o.createdAt,
      sealed: await codec.seal(pick(o, [...OP_PAYLOAD, ...UPLOAD_PAYLOAD])),
    };
    // A discard that holds the operation while its text is kept (#336, #337).
    if (o.held) Object.assign(rec, { held: o.held, heldAt: o.heldAt });
    if (o.seq !== undefined) rec.seq = o.seq;
    return rec;
  }

  /** All notes of a notebook, decoded (the path lookup is in memory, ADR 0009). */
  async function listNotes(slug) {
    const raw = await run(['notes'], 'readonly', ({ notes }) => req(notes.index('slug').getAll(slug)));
    return decodeAll(raw, decodeNote);
  }

  async function findNote(slug, path) {
    return (await listNotes(slug)).find((n) => n.path === path) || null;
  }

  /** Build the stored record for an upsert, reusing the id of an existing copy. */
  async function noteRecord(slug, path, fields) {
    const prev = await findNote(slug, path);
    const merged = {
      ...(prev || {}), ...fields, path, slug,
      id: prev?.id || newId(), updatedAt: now(),
      dirty: fields.dirty ?? prev?.dirty ?? false,
    };
    return { merged, rec: await sealNote(merged) };
  }

  function putNote(slug, path, fields) {
    return serial(() => putNoteLocked(slug, path, fields));
  }

  async function putNoteLocked(slug, path, fields) {
    const { merged, rec } = await noteRecord(slug, path, fields);
    await run(['notes'], 'readwrite', ({ notes }) => req(notes.put(rec)));
    return merged;
  }

  function removeNote(slug, path) {
    return serial(() => removeNoteLocked(slug, path));
  }

  async function removeNoteLocked(slug, path) {
    const prev = await findNote(slug, path);
    if (!prev) return false;
    await run(['notes'], 'readwrite', ({ notes }) => req(notes.delete(prev.id)));
    return true;
  }

  /**
   * Append an operation to the outbox, optionally with the note copy it
   * refers to, in one transaction. Returns `{seq, opId}`.
   */
  function enqueue(op, { note } = {}) {
    return serial(() => enqueueLocked(op, { note }));
  }

  async function enqueueLocked(op, { note } = {}) {
    if (!OP_TYPES.includes(op?.type)) throw new TypeError(`unknown outbox operation type: ${op?.type}`);
    if (!op.slug) throw new TypeError('an outbox operation needs a notebook slug');
    if (note && !(note.path ?? op.path)) throw new TypeError('a note copy queued with an operation needs a path');
    const rec = await sealOp({
      ...op, opId: op.opId || newId(), state: 'pending', attempts: 0, nextAttemptAt: 0, createdAt: now(),
    });
    let noteRec = null;
    if (note) noteRec = (await noteRecord(op.slug, note.path ?? op.path, note.fields ?? note)).rec;
    let seq;
    try {
      seq = await run(['outbox', 'notes'], 'readwrite', async ({ outbox, notes }) => {
        if (noteRec) await req(notes.put(noteRec));
        return req(outbox.add(rec));
      });
    } catch (e) {
      // The unique opId index refused it: say so with a type, not a raw DOM error (#317).
      if (e?.name === 'ConstraintError') throw new OfflineStoreError('An operation with that id is queued already.', 'duplicate_op', e);
      throw e;
    }
    log.debug('operation queued', { opId: rec.opId, type: rec.type, seq });
    return { seq, opId: rec.opId };
  }

  // --- queued images (#157, ADR 0013) ---

  async function decodeBlob(rec) {
    const p = await codec.open(rec.sealed);
    return {
      id: rec.id, slug: rec.slug, state: rec.state, size: rec.size, createdAt: rec.createdAt,
      ...(rec.doneAt ? { doneAt: rec.doneAt } : {}), ...p,
    };
  }

  /** The images of a notebook, queued and recently uploaded ones, without their bytes. */
  async function listBlobs(slug) {
    const raw = await run(['blobs'], 'readonly', ({ blobs }) => req(blobs.index('slug').getAll(slug)));
    return decodeAll(raw, decodeBlob);
  }

  /** One image record, or null; `bytes: true` also opens its bytes (an ArrayBuffer, absent once uploaded). Throws UndecryptableError when unreadable. */
  async function getBlob(id, { bytes = false } = {}) {
    const rec = await run(['blobs'], 'readonly', ({ blobs }) => req(blobs.get(id)));
    if (!rec) return null;
    const meta = await decodeBlob(rec);
    return bytes && rec.data !== undefined ? { ...meta, bytes: await codec.openBytes(rec.data) } : meta;
  }

  /** How many images wait to upload and how many bytes they take (read from the clear fields, nothing decoded). */
  function blobStats() {
    return run(['blobs'], 'readonly', async ({ blobs }) => {
      const queued = await req(blobs.index('state').getAll('queued'));
      return { count: queued.length, bytes: queued.reduce((sum, r) => sum + r.size, 0) };
    });
  }

  /**
   * Keep an image and queue its upload, in one transaction: the sealed bytes
   * and the `upload` operation are both stored or neither (a refused write is a
   * quota error and leaves nothing). The note text that holds the placeholder
   * is the caller's ordinary edit. Resolves to `{seq, opId, blobId}`, or to
   * `{deduped: true}` when this image (by sha) is kept for the notebook already.
   */
  function enqueueUpload(upload) {
    return serial(() => enqueueUploadLocked(upload));
  }

  async function enqueueUploadLocked({ slug, path, sha, name, mime, bytes }) {
    if (!slug) throw new TypeError('an image upload needs a notebook slug');
    if (!path) throw new TypeError('an image upload needs the path of its note');
    if ((await listBlobs(slug)).some((b) => b.sha === sha)) return { deduped: true };
    const size = bytes.byteLength;
    const blobRec = {
      id: newId(), slug, state: 'queued', size, createdAt: now(),
      sealed: await codec.seal({ sha, name, mime }), data: await codec.sealBytes(bytes),
    };
    const opRec = await sealOp({
      type: 'upload', slug, path, blobId: blobRec.id, sha, name, size,
      opId: newId(), state: 'pending', attempts: 0, nextAttemptAt: 0, createdAt: now(),
    });
    const seq = await run(['blobs', 'outbox'], 'readwrite', async ({ blobs, outbox }) => {
      await req(blobs.put(blobRec));
      return req(outbox.add(opRec));
    });
    log.debug('image queued', { opId: opRec.opId, blobId: blobRec.id, size });
    return { seq, opId: opRec.opId, blobId: blobRec.id };
  }

  /** Copies of a notebook whose text holds the token of `sha`, rewritten by `change(text)`, ready to be written back. */
  async function rewrittenCopies(slug, sha, change) {
    const copies = (await listNotes(slug)).filter((n) => hasToken(n.content, sha));
    return Promise.all(copies.map(async (n) => ({
      id: n.id, was: n.updatedAt, rec: await sealNote({ ...n, content: change(n.content), updatedAt: now() }),
    })));
  }

  /** Write rewritten copies that nobody changed since they were read; resolves to how many were written. */
  async function writeRewritten(notes, rewritten) {
    let written = 0;
    for (const r of rewritten) {
      const cur = await req(notes.get(r.id));
      if (cur && cur.updatedAt === r.was) {
        await req(notes.put(r.rec));
        written += 1;
      }
    }
    return written;
  }

  /**
   * An `upload` was stored on the server (#157), in one transaction: the
   * operation goes, the image becomes `done` (metadata kept for DONE_KEEP_MS so a
   * late autosave that still holds the token can be rewritten; the bytes are
   * freed) and every local copy of the notebook with the token gets the final
   * link, staying dirty and keeping its `baseSha`. A copy another tab saved since
   * it was read is left (the send-time substitution covers it). Done images past
   * their time are swept. Resolves to `{rewritten}`, or null when the operation
   * is gone.
   */
  function completeUpload(seq, { sha }) {
    return serial(() => completeUploadLocked(seq, { sha }));
  }

  async function completeUploadLocked(seq, { sha }) {
    const raw = await run(['outbox'], 'readonly', ({ outbox }) => req(outbox.get(seq)));
    if (!raw) return null;
    const op = await decodeOp(raw);
    const rewritten = await rewrittenCopies(op.slug, sha, (text) => resolveTokens(text, op.slug, [sha]));
    const blob = op.blobId ? await run(['blobs'], 'readonly', ({ blobs }) => req(blobs.get(op.blobId))) : null;
    const doneRec = blob && (({ data, ...rest }) => ({ ...rest, state: 'done', doneAt: now() }))(blob);
    const cutoff = now() - DONE_KEEP_MS;
    const count = await run(['outbox', 'notes', 'blobs'], 'readwrite', async ({ outbox, notes, blobs }) => {
      if (!(await req(outbox.get(seq)))) return null;
      const written = await writeRewritten(notes, rewritten);
      await req(outbox.delete(seq));
      if (doneRec) await req(blobs.put(doneRec));
      for (const b of await req(blobs.index('state').getAll('done'))) if (b.doneAt < cutoff) await req(blobs.delete(b.id));
      return written;
    });
    if (count === null) return null;
    log.debug('upload completed', { seq, rewritten: count });
    return { rewritten: count };
  }

  /**
   * Give up an upload (#157): the operation and the image go and every local
   * copy of the notebook gets plain text where the placeholder was, so nothing
   * dangles. Not one in flight (`'busy'`); null when it is gone.
   */
  async function discardUploadLocked(op) {
    const rewritten = await rewrittenCopies(op.slug, op.sha, (text) => discardTokens(text, op.sha, op.name));
    const done = await run(['outbox', 'notes', 'blobs'], 'readwrite', async ({ outbox, notes, blobs }) => {
      const cur = await req(outbox.get(op.seq));
      if (!cur || cur.state === 'inflight') return false;
      await writeRewritten(notes, rewritten);
      await req(outbox.delete(op.seq));
      if (op.blobId) await req(blobs.delete(op.blobId));
      return true;
    });
    if (!done) return 'busy';
    log.debug('upload discarded', { seq: op.seq });
    return { removed: 1 };
  }

  /** Every dirty note copy of every notebook, decoded (unsynced work, #151). */
  async function listDirty() {
    const raw = await run(['notes'], 'readonly', ({ notes }) => req(notes.index('dirty').getAll(1)));
    return decodeAll(raw, decodeNote);
  }

  /** Pending operations in enqueue order. */
  async function listOutbox() {
    const raw = await run(['outbox'], 'readonly', ({ outbox }) => req(outbox.getAll()));
    return decodeAll(raw, decodeOp);
  }

  /** Change fields of a queued operation (state, attempts, lastError, ...). */
  function updateOp(seq, patch) {
    return serial(() => updateOpLocked(seq, patch));
  }

  async function updateOpLocked(seq, patch) {
    const cur = await run(['outbox'], 'readonly', ({ outbox }) => req(outbox.get(seq)));
    if (!cur) return null;
    const next = { ...(await decodeOp(cur)), ...patch, seq };
    const rec = await sealOp(next);
    await run(['outbox'], 'readwrite', ({ outbox }) => req(outbox.put(rec)));
    return next;
  }

  /**
   * An operation finished: drop it and, in the same transaction, store the
   * note copy that records its result (e.g. the new `baseSha`).
   */
  function completeOp(seq, { note } = {}) {
    return serial(() => completeOpLocked(seq, { note }));
  }

  async function completeOpLocked(seq, { note } = {}) {
    let noteRec = null;
    if (note) {
      const cur = await run(['outbox'], 'readonly', ({ outbox }) => req(outbox.get(seq)));
      // A completion that names a note copy for an operation that is gone (another
      // tab finished it) stores nothing: it says so instead of dropping the note quietly (#317).
      if (!cur) {
        log.debug('operation to complete is gone, its note copy was not stored', { seq });
        return false;
      }
      noteRec = (await noteRecord(cur.slug, note.path, note.fields ?? note)).rec;
    }
    await run(['outbox', 'notes'], 'readwrite', async ({ outbox, notes }) => {
      if (noteRec) await req(notes.put(noteRec));
      await req(outbox.delete(seq));
    });
    log.debug('operation completed', { seq });
    return true;
  }

  /**
   * An `update` or `create` was applied on the server (#153, #152), in one
   * transaction: the operation is dropped; the note copy becomes clean at the
   * response `sha` unless it holds text newer than `sentContent`, in which case
   * it stays dirty and a successor update is queued when none is; later updates
   * of the same note take `sha` as their `baseSha` (they were queued while this
   * one was in flight, against the older sha). For a `create` the server's
   * ULID (`id`) replaces the temporary identity on the copy and on those later
   * updates, and `withId(text)` gives the copy's text that id (a text the
   * server minted an id for must not get another one on the next update).
   * `replaces` (a merged send, #316): the text the copy held when the merge
   * began; a copy that still holds it takes `sentContent` (the merged text)
   * and is clean, any other text is newer and stays dirty.
   * Resolves to `{requeued}`, or to null when the operation is gone (the store
   * was cleared meanwhile).
   */
  function completeUpdate(seq, { sha, sentContent, id, withId, replaces }) {
    return serial(() => completeUpdateLocked(seq, { sha, sentContent, id, withId, replaces }));
  }

  async function completeUpdateLocked(seq, { sha, sentContent, id, withId, replaces }) {
    const raw = await run(['outbox'], 'readonly', ({ outbox }) => req(outbox.get(seq)));
    if (!raw) return null;
    const op = await decodeOp(raw);
    const created = op.type === 'create';
    const later = (await listOutbox())
      .filter((o) => o.seq !== seq && o.type === 'update' && o.slug === op.slug && o.path === op.path);
    const note = await findNote(op.slug, op.path);
    const was = replaces ?? sentContent;
    const newer = !!note && note.content !== was;
    const requeue = newer && later.length === 0;
    const adopt = created ? { serverId: id, tempId: undefined } : {};
    if (replaces !== undefined && note && !newer) adopt.content = sentContent;
    if (created && note && withId) adopt.content = withId(note.content);
    // Text typed or queued while a merge was sent was built without the remote's
    // lines: it must not take the merged version as its base, or it would
    // overwrite them. With the old base it meets a 412 and a conflict copy.
    const unmerged = replaces !== undefined && (newer || later.length > 0);
    const noteRec = note
      ? (await noteRecord(op.slug, op.path, { ...(unmerged ? {} : { baseSha: sha ?? null }), dirty: newer || later.length > 0, ...adopt })).rec
      : null;
    const follow = (o) => ({ ...o, ...(sha && !unmerged ? { baseSha: sha, baseContent: undefined } : {}), ...(created ? { tempId: undefined, serverId: id } : {}) });
    const laterRecs = (sha || created) && !unmerged ? await Promise.all(later.map((o) => sealOp(follow(o)))) : [];
    const requeueRec = requeue
      ? await sealOp({
        type: 'update', slug: op.slug, path: op.path, baseSha: unmerged ? op.baseSha : sha ?? op.baseSha,
        opId: newId(), state: 'pending', attempts: 0, nextAttemptAt: 0, createdAt: now(),
      })
      : null;
    await run(['outbox', 'notes'], 'readwrite', async ({ outbox, notes }) => {
      await req(outbox.delete(seq));
      if (noteRec) await req(notes.put(noteRec));
      for (const rec of laterRecs) await req(outbox.put(rec));
      if (requeueRec) await req(outbox.add(requeueRec));
    });
    log.debug('update completed', { seq, requeued: requeue });
    return { requeued: requeue };
  }

  /**
   * Change the outbox and the note copies of one notebook together, in one
   * transaction (#152: folding a rename, a delete or an edit into what is
   * queued). `removeOps` (seqs) and `patchOps` (`{seq, fields}`) name operations
   * that must still be `pending`; when one is gone or already in flight nothing
   * is changed and the result is null. Then, in this order: patches, removals,
   * `addOps` (each `{type, path, ...}`, enqueued with this `slug`), `moveNotes`
   * (`{from, to}`: the local copy follows its note, a stale copy at `to` goes)
   * and `removeNotes` (paths). Resolves to `{added: [{seq, opId}]}`.
   */
  function commit(changes) {
    return serial(() => commitLocked(changes));
  }

  async function commitLocked({
    slug, removeOps = [], patchOps = [], addOps = [], moveNotes = [], removeNotes = [],
  }) {
    const raws = new Map();
    for (const seq of [...removeOps, ...patchOps.map((p) => p.seq)]) {
      const raw = await run(['outbox'], 'readonly', ({ outbox }) => req(outbox.get(seq)));
      if (!raw || raw.state !== 'pending') return null;
      raws.set(seq, raw);
    }
    const patched = [];
    for (const { seq, fields } of patchOps) {
      patched.push(await sealOp({ ...(await decodeOp(raws.get(seq))), ...fields, seq }));
    }
    const added = await Promise.all(addOps.map((o) => sealOp({
      ...o, slug, opId: o.opId || newId(), state: 'pending', attempts: 0, nextAttemptAt: 0, createdAt: now(),
    })));
    const known = moveNotes.length || removeNotes.length ? await listNotes(slug) : [];
    const moved = [];
    const gone = new Set();
    for (const { from, to } of moveNotes) {
      const prev = known.find((n) => n.path === from);
      if (!prev) continue;
      const stale = known.find((n) => n.path === to && n.id !== prev.id);
      if (stale) gone.add(stale.id);
      moved.push(await sealNote({ ...prev, path: to, updatedAt: now() }));
    }
    for (const path of removeNotes) {
      const prev = known.find((n) => n.path === path);
      if (prev) gone.add(prev.id);
    }
    const seqs = [];
    // Another tab's engine may have sent an operation since the check above:
    // it is checked again inside the write, and nothing is changed if it moved.
    const applied = await run(['outbox', 'notes'], 'readwrite', async ({ outbox, notes }) => {
      const fresh = new Map();
      for (const seq of raws.keys()) {
        const cur = await req(outbox.get(seq));
        if (!cur || cur.state !== 'pending') return false;
        fresh.set(seq, cur);
      }
      // What another tab changed since the snapshot (a failed replay's attempts
      // and backoff) stays unless the patch names it (#333).
      for (const [i, rec] of patched.entries()) {
        const { seq, fields } = patchOps[i];
        const cur = fresh.get(seq);
        await req(outbox.put({
          ...rec,
          attempts: 'attempts' in fields ? rec.attempts : cur.attempts,
          nextAttemptAt: 'nextAttemptAt' in fields ? rec.nextAttemptAt : cur.nextAttemptAt,
        }));
      }
      for (const seq of removeOps) await req(outbox.delete(seq));
      for (const rec of added) seqs.push(await req(outbox.add(rec)));
      for (const id of gone) await req(notes.delete(id));
      for (const rec of moved) await req(notes.put(rec));
      return true;
    });
    if (!applied) return null;
    log.debug('outbox changed', { removed: removeOps.length, patched: patched.length, added: added.length });
    return { added: added.map((r, i) => ({ seq: seqs[i], opId: r.opId })) };
  }

  /**
   * Take an operation out of the replay's reach before it is discarded
   * (#155): it becomes `paused`, which the engine never sends, so keeping its
   * text elsewhere cannot race a send. Resolves to `{previous}` (its state
   * before), `'busy'` when it is in flight or already held by a discard (a
   * second tab keeping the same text, #337), or null when it is gone. A hold
   * records the state it replaced and when, so a discard that never finished
   * (a crash, #336) can be undone by `releaseStaleHolds`.
   */
  function holdOp(seq) {
    return serial(async () => {
      const outcome = await run(['outbox'], 'readwrite', async ({ outbox }) => {
        const cur = await req(outbox.get(seq));
        if (!cur) return null;
        if (cur.state === 'inflight' || cur.held) return 'busy';
        const heldAt = now();
        await req(outbox.put({ ...cur, state: 'paused', held: cur.state, heldAt }));
        return { previous: cur.state, heldAt };
      });
      return outcome;
    });
  }

  /**
   * Give an operation back to the state a hold replaced, but only while the
   * hold is still the one set at `heldAt`: a hold that was undone meanwhile
   * (a stale one, #336) and taken again, or an operation sent since, is left
   * alone. Resolves to whether it was restored.
   */
  function releaseHold(seq, heldAt) {
    return serial(() => run(['outbox'], 'readwrite', async ({ outbox }) => {
      const cur = await req(outbox.get(seq));
      if (!cur?.held || cur.heldAt !== heldAt) return false;
      const { held, heldAt: _at, ...rest } = cur;
      await req(outbox.put({ ...rest, state: held }));
      return true;
    }));
  }

  /**
   * Undo the holds older than `maxAgeMs` (#336): the tab that set them is
   * gone, so the operation goes back to the state it had and replays again.
   * The text it was keeping stays in the operation. Resolves to how many.
   */
  function releaseStaleHolds(maxAgeMs) {
    return serial(() => run(['outbox'], 'readwrite', async ({ outbox }) => {
      const cutoff = now() - maxAgeMs;
      let n = 0;
      for (const cur of await req(outbox.getAll())) {
        if (!cur.held || cur.heldAt > cutoff) continue;
        const { held, heldAt: _at, ...rest } = cur;
        await req(outbox.put({ ...rest, state: held }));
        n += 1;
      }
      return n;
    }));
  }

  /**
   * Drop a queued operation the user gave up on (#155). Not one in flight
   * (`'busy'`: a replay is sending it). An edit or a new note takes its
   * note's other queued edits and the local copy with it (the copy is the
   * text they would send); a new note also takes the renames, moves and
   * deletes queued after it (they would fail without it). Other operations
   * only leave the queue. `expectText`: the local text the caller kept
   * elsewhere; when the copy holds other text now nothing is removed
   * (`'changed'`). Resolves to `{removed}` (operations dropped), `'busy'`,
   * `'changed'`, or null when it is gone.
   */
  function discardOp(seq, { expectText } = {}) {
    return serial(() => discardOpLocked(seq, { expectText }));
  }

  const DEPENDENT_TYPES = new Set(['rename', 'move', 'delete']);

  async function discardOpLocked(seq, { expectText } = {}) {
    const raw = await run(['outbox'], 'readonly', ({ outbox }) => req(outbox.get(seq)));
    if (!raw) return null;
    if (raw.state === 'inflight') return 'busy';
    const op = await decodeOp(raw);
    if (op.type === 'upload') return discardUploadLocked(op);
    const text = !op.folder && (op.type === 'update' || op.type === 'create');
    const related = text
      ? (await listOutbox()).filter((o) => o.seq !== seq && o.slug === op.slug && o.path === op.path
        && (o.type === 'update' || (op.type === 'create' && DEPENDENT_TYPES.has(o.type))))
      : [];
    if (related.some((o) => o.state === 'inflight')) return 'busy';
    const gone = [op, ...related];
    const note = text ? await findNote(op.slug, op.path) : null;
    if (note && expectText !== undefined && note.content !== expectText) return 'changed';
    const done = await run(['outbox', 'notes'], 'readwrite', async ({ outbox, notes }) => {
      // Another tab may have started sending one of them since they were read.
      for (const o of gone) {
        const cur = await req(outbox.get(o.seq));
        if (cur?.state === 'inflight' || (o.seq === seq && !cur)) return false;
      }
      for (const o of gone) await req(outbox.delete(o.seq));
      if (note) await req(notes.delete(note.id));
      return true;
    });
    if (!done) return 'busy';
    log.debug('operation discarded', { seq, removed: gone.length });
    return { removed: gone.length };
  }

  /** Unresolved conflicts (#154), oldest first; `slug` limits them to one notebook. */
  async function listConflicts(slug) {
    const raw = await run(['conflicts'], 'readonly', ({ conflicts }) => req(conflicts.getAll()));
    const mine = raw.filter((r) => slug === undefined || r.slug === slug);
    return (await decodeAll(mine, decodeConflict)).sort((a, b) => a.createdAt - b.createdAt);
  }

  async function getConflict(id) {
    const rec = await run(['conflicts'], 'readonly', ({ conflicts }) => req(conflicts.get(id)));
    return rec ? decodeConflict(rec) : null;
  }

  /** How many conflicts wait for a decision (no decoding), optionally of one notebook. */
  function countConflicts(slug) {
    return run(['conflicts'], 'readonly', async ({ conflicts }) => {
      if (slug === undefined) return req(conflicts.count());
      return (await req(conflicts.getAll())).filter((r) => r.slug === slug).length;
    });
  }

  function addConflict(entry) {
    return serial(() => addConflictLocked(entry));
  }

  async function addConflictLocked(entry) {
    const rec = await sealConflict({ ...entry, id: newId(), createdAt: entry.createdAt ?? now() });
    await run(['conflicts'], 'readwrite', ({ conflicts }) => req(conflicts.add(rec)));
    log.debug('conflict recorded', { id: rec.id });
    return rec.id;
  }

  /** Change fields of a conflict (the remote moved again). Resolves to the entry, or null when it is gone. */
  function updateConflict(id, fields) {
    return serial(async () => {
      const cur = await getConflict(id);
      if (!cur) return null;
      const next = { ...cur, ...fields, id };
      const rec = await sealConflict(next);
      await run(['conflicts'], 'readwrite', ({ conflicts }) => req(conflicts.put(rec)));
      return next;
    });
  }

  /** Remove a conflict (resolved or dismissed). Resolves to whether it existed. */
  function removeConflict(id) {
    return serial(async () => {
      const had = await run(['conflicts'], 'readwrite', async ({ conflicts }) => {
        const found = await req(conflicts.get(id));
        if (found) await req(conflicts.delete(id));
        return !!found;
      });
      if (had) log.debug('conflict removed', { id });
      return had;
    });
  }

  /**
   * A replayed update met a conflict (#154), settled in one transaction: the
   * conflict entry is recorded, every queued update of the note is dropped
   * (their text is the note copy's, and went into the conflict copy) and the
   * local copy either becomes the clean remote text (`remote`:
   * `{content, sha}`) or goes (the next read fetches it). Resolves to the
   * conflict id (a `create` goes with its queued updates; a `delete` goes alone
   * and leaves any copy at the path to a later create), `'stale'` when the copy
   * holds text newer than `sentContent`
   * (the caller goes again; nothing changed), or null when the operation is
   * gone (the store was cleared meanwhile).
   */
  function settleConflict(seq, { entry, sentContent, remote }) {
    return serial(() => settleConflictLocked(seq, { entry, sentContent, remote }));
  }

  async function settleConflictLocked(seq, { entry, sentContent, remote }) {
    const raw = await run(['outbox'], 'readonly', ({ outbox }) => req(outbox.get(seq)));
    if (!raw) return null;
    const op = await decodeOp(raw);
    // A delete has no text of its own: a copy at the path belongs to a later create.
    const note = op.type === 'delete' ? null : await findNote(op.slug, op.path);
    if (note && note.content !== sentContent) return 'stale';
    const same = (await listOutbox()).filter((o) => o.seq === seq
      || (op.type !== 'delete' && o.slug === op.slug && o.path === op.path && o.type === 'update'));
    const rec = await sealConflict({ ...entry, id: newId(), createdAt: entry.createdAt ?? now() });
    const noteRec = note && remote
      ? (await noteRecord(op.slug, op.path, { content: remote.content, baseSha: remote.sha, dirty: false, tempId: undefined })).rec
      : null;
    await run(['outbox', 'notes', 'conflicts'], 'readwrite', async ({ outbox, notes, conflicts }) => {
      await req(conflicts.add(rec));
      for (const o of same) await req(outbox.delete(o.seq));
      if (noteRec) await req(notes.put(noteRec));
      else if (note) await req(notes.delete(note.id));
    });
    log.debug('conflict settled', { seq, id: rec.id });
    return rec.id;
  }

  /**
   * Move crash-pad drafts (localStorage `nr.pad.<slug>.<path>`) into the
   * store as dirty local copies. A key is removed only after the copy is
   * read back equal. A draft whose note already has a dirty local copy, an
   * unreadable draft and one `accept(slug, path)` refuses (a locked or
   * encrypted notebook, #158) are left where they are. So is the pad of a
   * live tab: one written by another tab (`tab` differs from `tabId`) less
   * than LIVE_PAD_MS ago. A tab refreshes `savedAt` only while its user
   * types, so a tab idle for longer counts as gone and its pad is taken.
   */
  async function importCrashPad(pads, { accept, tabId } = {}) {
    const me = typeof tabId === 'function' ? tabId() : tabId;
    const out = { imported: 0, skipped: 0 };
    for (const d of listDrafts(pads)) {
      let pad;
      try {
        const raw = pads.getItem(d.key);
        // A pad sealed by the device codec (#357) opens here; a plain one parses.
        pad = typeof codec.openText === 'function' ? await codec.openText(raw) : JSON.parse(raw);
      } catch {
        pad = null;
      }
      if (!pad || typeof pad.content !== 'string' || !d.path || (accept && !accept(d.slug, d.path))) {
        out.skipped++;
        continue;
      }
      if (pad.tab && pad.tab !== me && now() - (Number(pad.savedAt) || 0) < LIVE_PAD_MS) {
        out.skipped++;
        continue;
      }
      const prev = await findNote(d.slug, d.path);
      if (prev?.dirty) {
        out.skipped++;
        continue;
      }
      await putNote(d.slug, d.path, { content: pad.content, baseSha: pad.baseSha ?? prev?.baseSha, dirty: true });
      const back = await findNote(d.slug, d.path);
      if (back?.dirty && back.content === pad.content) {
        pads.removeItem(d.key);
        out.imported++;
      } else {
        out.skipped++;
      }
    }
    if (out.imported || out.skipped) log.debug('crash pad import', out);
    return out;
  }

  /**
   * Unsynced work held locally, counted without decoding anything: dirty
   * note copies, queued operations, unresolved conflicts and queued images
   * (the images are also operations; they are named for the warning text). `slug`
   * limits the count to one notebook; omit it for the whole store.
   */
  function countUnsynced(slug) {
    const mine = (r) => slug === undefined || r.slug === slug;
    return run(['notes', 'outbox', 'conflicts', 'blobs'], 'readonly', async ({ notes, outbox, conflicts, blobs }) => {
      const [dirty, ops, conf, imgs] = await Promise.all([
        req(notes.index('dirty').getAll(1)), req(outbox.getAll()), req(conflicts.getAll()), req(blobs.index('state').getAll('queued')),
      ]);
      return {
        dirtyNotes: dirty.filter(mine).length, outbox: ops.filter(mine).length, conflicts: conf.filter(mine).length,
        blobs: imgs.filter(mine).length,
      };
    });
  }

  /**
   * Remove every local record of one notebook (notes, tree snapshot,
   * outbox operations, conflicts, queued images), or of all notebooks when `slug` is
   * omitted (sign-out, #158). One transaction: either all of it goes or
   * none. It asks nothing; callers warn about unsynced work first
   * (offline-policy.js).
   */
  function clear(slug) {
    return serial(() => clearLocked(slug));
  }

  async function clearLocked(slug) {
    await run(['notes', 'tree', 'outbox', 'conflicts', 'blobs', 'meta'], 'readwrite', async (st) => {
      if (slug === undefined) {
        // The schema version in `meta` stays; the account the data belongs to goes with it.
        await Promise.all([st.notes, st.tree, st.outbox, st.conflicts, st.blobs].map((s) => req(s.clear())));
        await req(st.meta.delete('owner'));
        return;
      }
      const [noteIds, ops, conf, blobIds] = await Promise.all([
        req(st.notes.index('slug').getAllKeys(slug)), req(st.outbox.getAll()), req(st.conflicts.getAll()),
        req(st.blobs.index('slug').getAllKeys(slug)),
      ]);
      await Promise.all([
        ...noteIds.map((id) => req(st.notes.delete(id))),
        ...blobIds.map((id) => req(st.blobs.delete(id))),
        req(st.tree.delete(slug)),
        ...ops.filter((o) => o.slug === slug).map((o) => req(st.outbox.delete(o.seq))),
        ...conf.filter((c) => c.slug === slug).map((c) => req(st.conflicts.delete(c.id))),
      ]);
    });
    log.debug('local records cleared', { scope: slug === undefined ? 'all' : 'notebook' });
  }

  /**
   * The account (session user name) the local data belongs to, or null
   * (#153): replay never sends one account's queued edits under another.
   */
  async function getOwner() {
    const rec = await run(['meta'], 'readonly', ({ meta }) => req(meta.get('owner')));
    return rec?.value ?? null;
  }

  function setOwner(user) {
    return serial(() => run(['meta'], 'readwrite', ({ meta }) => req(meta.put({ name: 'owner', value: user }))).then(() => undefined));
  }

  /**
   * Make `user` the account the local data belongs to (#153). Resolves to
   * `'same'` (already theirs), `'claimed'` (no owner was recorded),
   * `'replaced'` (another owner held no unsynced work: dirty copies, queued
   * operations, conflicts. Their clean copies are cleared with the owner, so
   * nothing of that account stays) or `'foreign'` (another owner has
   * unsynced work: nothing is changed).
   */
  function claimAccount(user) {
    // One readwrite transaction over every store involved, in the serialized
    // writer: the count of unsynced work and the clear cannot be separated by
    // an edit another tab queues (IndexedDB orders the two transactions).
    return serial(() => run(['notes', 'tree', 'outbox', 'conflicts', 'blobs', 'meta'], 'readwrite', async (st) => {
      const rec = await req(st.meta.get('owner'));
      const owner = rec?.value ?? null;
      if (owner === user) return 'same';
      if (!owner) {
        await req(st.meta.put({ name: 'owner', value: user }));
        return 'claimed';
      }
      const [dirtyNotes, outbox, conflicts] = await Promise.all([
        req(st.notes.index('dirty').count(1)), req(st.outbox.count()), req(st.conflicts.count()),
      ]);
      if (dirtyNotes || outbox || conflicts) return 'foreign';
      await Promise.all([st.notes, st.tree, st.outbox, st.conflicts, st.blobs].map((s) => req(s.clear())));
      await req(st.meta.put({ name: 'owner', value: user }));
      return 'replaced';
    }));
  }

  /**
   * The last tree and tags of a notebook as the server sent them (#156),
   * `{tree, tags, updatedAt}` (either may be missing), or null. Queued
   * structure changes are not in it: they are applied when it is shown.
   */
  async function getTreeData(slug) {
    const rec = await run(['tree'], 'readonly', ({ tree }) => req(tree.get(slug)));
    if (!rec?.sealed) return null;
    try {
      return { updatedAt: rec.updatedAt, ...(await codec.open(rec.sealed)) };
    } catch (e) {
      if (!(e instanceof UndecryptableError)) throw e;
      log.warn('an unreadable tree snapshot is ignored');
      return null; // the next put replaces it
    }
  }

  /** Keep `fields` (`tree` and/or `tags`) of a notebook; what is not given stays. */
  function putTreeData(slug, fields) {
    return serial(() => putTreeDataLocked(slug, fields));
  }

  async function putTreeDataLocked(slug, fields) {
    const prev = await getTreeData(slug);
    const sealed = await codec.seal(pick({ ...(prev || {}), ...fields }, TREE_PAYLOAD));
    await run(['tree'], 'readwrite', ({ tree }) => req(tree.put({ slug, updatedAt: now(), sealed })));
  }

  /**
   * Change what is kept of a notebook's tree and tags in one serialized step
   * (#338): `change(kept)` gets the kept data and returns the fields to store,
   * or null to leave it. Nothing kept: `change` is not called. A write that
   * lands between a separate read and write cannot be overwritten with it.
   */
  function updateTreeData(slug, change) {
    return serial(async () => {
      const kept = await getTreeData(slug);
      const fields = kept && change(kept);
      if (fields) await putTreeDataLocked(slug, fields);
    });
  }

  /** True when any record holds a sealed payload (the marker of device-codec.js). */
  async function hasSealedRecords() {
    for (const name of recordStores()) {
      const recs = await run([name], 'readonly', (st) => req(st[name].getAll()));
      if (recs.some((r) => r.sealed?.nrEnc === 1)) return true;
    }
    return false;
  }

  /**
   * Remove the records that cannot be decrypted (the browser's key was lost or is
   * another one, or a record is damaged): they cannot be recovered and would only
   * be skipped forever. Resolves to how many were removed. Only a codec that
   * recognises its payloads (`isSealed`) can say what is unreadable.
   */
  function dropUnreadable() {
    if (typeof codec.isSealed !== 'function') return Promise.resolve(0);
    return serial(async () => {
      let removed = 0;
      for (const name of recordStores()) {
        const recs = await run([name], 'readonly', (st) => req(st[name].getAll()));
        for (const rec of recs) {
          if (!rec.sealed || !codec.isSealed(rec.sealed)) continue;
          try {
            await codec.open(rec.sealed);
          } catch (e) {
            if (!(e instanceof UndecryptableError)) throw e;
            await run([name], 'readwrite', (st) => req(st[name].delete(rec[st[name].keyPath])));
            removed += 1;
          }
        }
      }
      if (removed) log.warn('unreadable local records removed', { count: removed });
      return removed;
    });
  }

  /**
   * Seal the records written before the codec encrypted anything (#158): each
   * payload the codec does not recognise as its own is decoded and written back
   * sealed. A record that changed while it was being sealed is left to the next
   * run; one that cannot be read is skipped. Resolves to how many were sealed.
   * Without `codec.isSealed` (the identity codec) there is nothing to do.
   */
  function protect() {
    if (typeof codec.isSealed !== 'function') return Promise.resolve(0);
    return serial(async () => {
      let sealedCount = 0;
      for (const name of recordStores()) {
        const recs = await run([name], 'readonly', (st) => req(st[name].getAll()));
        for (const rec of recs) {
          if (!rec.sealed || codec.isSealed(rec.sealed)) continue;
          let sealed;
          try {
            sealed = await codec.seal(await codec.open(rec.sealed));
          } catch (e) {
            log.warn('a local record could not be sealed', { store: name, error: e?.name });
            continue;
          }
          const was = JSON.stringify(rec.sealed);
          const done = await run([name], 'readwrite', async (st) => {
            const key = rec[st[name].keyPath];
            const cur = await req(st[name].get(key));
            if (!cur || JSON.stringify(cur.sealed) !== was) return false;
            await req(st[name].put({ ...cur, sealed }));
            return true;
          });
          if (done) sealedCount += 1;
        }
      }
      if (sealedCount) log.debug('local records sealed', { count: sealedCount });
      return sealedCount;
    });
  }

  /**
   * Re-seal under this store's codec what `from` (another codec) sealed (#356,
   * switching the passphrase lock on or off). A record this codec already opens is
   * left; one neither can open is skipped and counted. A record that changed while
   * it was being re-sealed is counted as `skipped` and needs another run.
   * Resolves to `{resealed, unreadable, skipped}`.
   */
  function rekey(from) {
    return serial(async () => {
      const out = { resealed: 0, unreadable: 0, skipped: 0 };
      for (const name of recordStores()) {
        const recs = await run([name], 'readonly', (st) => req(st[name].getAll()));
        for (const rec of recs) {
          if (!rec.sealed || !codec.isSealed(rec.sealed)) continue;
          let sealed;
          let data;
          try {
            await codec.open(rec.sealed);
            continue; // already under this codec's key
          } catch (e) {
            if (!(e instanceof UndecryptableError)) throw e;
          }
          try {
            sealed = await codec.seal(await from.open(rec.sealed));
            // A queued image's bytes (#157) are sealed apart from its metadata, in the same write.
            if (rec.data) data = await codec.sealBytes(await from.openBytes(rec.data));
          } catch (e) {
            if (!(e instanceof UndecryptableError)) throw e;
            out.unreadable += 1;
            continue;
          }
          const was = JSON.stringify(rec.sealed);
          const done = await run([name], 'readwrite', async (st) => {
            const cur = await req(st[name].get(rec[st[name].keyPath]));
            if (!cur) return 'gone';
            if (JSON.stringify(cur.sealed) !== was) return 'changed';
            await req(st[name].put({ ...cur, sealed, ...(data ? { data } : {}) }));
            return 'done';
          });
          if (done === 'done') out.resealed += 1;
          else if (done === 'changed') out.skipped += 1;
        }
      }
      log.debug('local records re-sealed', out);
      return out;
    });
  }

  /**
   * How much the local note, tree and queued image records take, in bytes (an
   * estimate: the size of what is stored, #156, #157). Nothing is decoded.
   */
  async function usage() {
    const [notes, trees, blobs] = await run(['notes', 'tree', 'blobs'], 'readonly', (st) => Promise.all([req(st.notes.getAll()), req(st.tree.getAll()), req(st.blobs.getAll())]));
    return [...notes, ...trees, ...blobs].reduce((sum, r) => sum + sizeOf(r.sealed) + sizeOf(r.data), 0);
  }

  /**
   * Remove what the server has again: clean note copies and the tree
   * snapshots (#156). Dirty copies, the outbox and conflicts stay. Resolves
   * to the number of note copies removed.
   */
  function clearClean() {
    return serial(() => run(['notes', 'tree'], 'readwrite', async ({ notes, tree }) => {
      const all = await req(notes.getAll());
      const clean = all.filter((r) => !r.dirty);
      await Promise.all(clean.map((r) => req(notes.delete(r.id))));
      await req(tree.clear());
      return clean.length;
    }));
  }

  async function schemaVersion() {
    const rec = await run(['meta'], 'readonly', ({ meta }) => req(meta.get('schemaVersion')));
    return rec?.value;
  }

  return {
    getNote: findNote, listNotes, listDirty, putNote, removeNote,
    enqueue, listOutbox, updateOp, holdOp, releaseHold, releaseStaleHolds, discardOp, completeOp, completeUpdate, commit,
    listConflicts, getConflict, countConflicts, addConflict, updateConflict, removeConflict, settleConflict,
    getTreeData, putTreeData, updateTreeData, usage, clearClean,
    listBlobs, getBlob, blobStats, enqueueUpload, completeUpload,
    importCrashPad, schemaVersion, countUnsynced, clear, getOwner, setOwner, claimAccount, protect, dropUnreadable, rekey,
    protection: codec.protection ?? 'none',
    hasSealedRecords,
    unreadableRemoved: 0,
    close: () => db.close(),
  };
}
