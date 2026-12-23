/**
 * Offline note updates: the local side of `saveNote` (#151, ADR 0009).
 *
 * notes-api.js calls in here when a note save cannot reach the server
 * (the app is offline, or the request failed with a network error). The
 * edit is written to the local store as a dirty copy and queued as one
 * `update` operation that keeps the `baseSha` the edit started from;
 * further offline saves of the same note change only the copy, so the
 * outbox holds one pending update with the latest text and the original
 * `baseSha`. Replay is #153; creating, renaming and deleting are #152.
 *
 * The module is inert until `configureOfflineWrites` is called (app.js
 * does), so every other user of notes-api.js behaves as before.
 *
 * Protection (#158). Before anything is queued the note is checked
 * against the exclusion list (locked, encrypted and denied scopes are
 * refused) and the notebook must be *known* to be plain: an online check
 * of its lock and encryption state succeeded at some point and left a
 * marker (`nr.offline.plain`, a list of notebook slugs, never a path and
 * never a protected notebook). A notebook that cannot be vouched for
 * fails closed: no offline write, with an explanation. The marker is
 * dropped the moment a notebook-wide exclusion is learned. The marker has no
 * expiry: a notebook locked or encrypted elsewhere cannot be noticed while
 * offline, whatever the marker's age (accepted, ADR 0009).
 *
 * Logs carry operation ids and flags only, never content or paths.
 */

import { isOnline, OfflineError } from './offline.js';
import { findTokens, discardTokens } from './offline-attach.js';
import {
  assertOfflineEligible, isOfflineEligible, excludeScope, onExclusionChange, storeFetchedNote,
} from './offline-policy.js';

export const PLAIN_MARKER_KEY = 'nr.offline.plain';

/** Shown where an offline edit is refused because the notebook was never checked. */
export const UNKNOWN_PROTECTION_MESSAGE = 'This notebook has not been checked for a lock or encryption on this device yet, so changes cannot be kept offline. Open it again when you are back online.';

/** Fired on window when operations were queued outside a replay: the sync status recounts (#155). */
export const OUTBOX_CHANGED_EVENT = 'nr:outbox-changed';
/** A save or create was queued only because its text holds an image still on this device (#157): the sync engine sends it. */
export const IMAGE_HELD_EVENT = 'nr:image-held';
export const notifyImageHeld = () => globalThis.dispatchEvent(new CustomEvent(IMAGE_HELD_EVENT));
export const notifyOutboxChanged = (slug) => globalThis.dispatchEvent(new CustomEvent(OUTBOX_CHANGED_EVENT, { detail: { slug } }));

/** Result of a save that was kept on this device instead of being sent. */
export const queuedResult = (path) => ({ queued: true, path, sha: null });

let cfg = null;
let generation = 0;
let unsubscribe = null;
let readyPromise = null;
let readySettled = false;
let retryAt = null; // when a failed open may be retried
const dirty = new Set();

const keyOf = (slug, path) => `${slug}\n${path}`;

function newOpId() {
  const b = new Uint8Array(16);
  globalThis.crypto.getRandomValues(b);
  return Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
}

function defaultLog() {
  return { debug: (...a) => console.debug('[offline-writes]', ...a), warn: (...a) => console.warn('[offline-writes]', ...a) };
}

/**
 * Wire the module: `getStore()` resolves to the open local store or null,
 * `fetchEncryptionStatus(slug)` asks the server for `{enabled}`,
 * `storage` is a localStorage-like object for the plain-notebook marker,
 * `currentUser()` the session user last read (null: no accounts, no check) and
 * `onAccountMismatch()` is told when an edit is refused for another account's
 * unsynced changes, and `onAccountReplaced()` when another account took over an
 * empty store (the app deletes the offline read cache then).
 */
export function configureOfflineWrites(config) {
  generation += 1;
  unsubscribe?.();
  dirty.clear();
  readyPromise = null;
  readySettled = false;
  retryAt = null;
  cfg = config ? { log: defaultLog(), ...config } : null;
  unsubscribe = cfg
    ? onExclusionChange((c) => {
      if (c.type !== 'exclude') return;
      if (c.path === '') unmarkPlain(c.slug);
      else trimTree(c.slug);
    })
    : null;
}

// --- the marker for notebooks known to be neither locked nor encrypted ---

function readPlain() {
  try {
    const v = JSON.parse(cfg?.storage?.getItem(PLAIN_MARKER_KEY));
    return Array.isArray(v) ? v : [];
  } catch {
    return [];
  }
}

function writePlain(list) {
  try {
    cfg?.storage?.setItem(PLAIN_MARKER_KEY, JSON.stringify(list));
  } catch (e) {
    cfg?.log.warn('could not store the checked-notebooks marker', { error: e?.name });
  }
}

/** Whether an online check once found the notebook neither locked nor encrypted. */
export function isVerifiedPlain(slug) {
  return readPlain().includes(slug);
}

function markPlain(slug) {
  const list = readPlain();
  if (!list.includes(slug)) writePlain([...list, slug]);
}

function unmarkPlain(slug) {
  const list = readPlain();
  if (list.includes(slug)) writePlain(list.filter((s) => s !== slug));
}

/**
 * Forget what the marker knows: one notebook (it was locked, encrypted or
 * deleted) or, with `null`, all of them (sign-out). The notebooks are
 * checked again the next time they are opened online (#151, #158).
 */
export function forgetPlain(slug = null) {
  if (slug !== null) {
    unmarkPlain(slug);
    return;
  }
  try {
    cfg?.storage?.removeItem(PLAIN_MARKER_KEY);
  } catch (e) {
    cfg?.log.warn('could not clear the checked-notebooks marker', { error: e?.name });
  }
}

/**
 * Ask the server whether the notebook is encrypted (the lock state is on
 * the exclusion list already, from the notebook list) and remember a
 * plain answer. An unreachable server changes nothing. Resolves to whether
 * the notebook is now known to be plain.
 */
export async function verifyNotebook(slug) {
  if (!cfg) return false;
  if (!isOfflineEligible(slug, '')) {
    unmarkPlain(slug);
    return false;
  }
  try {
    const st = await cfg.fetchEncryptionStatus(slug);
    if (st?.enabled) {
      excludeScope(slug, '', 'encryption');
      unmarkPlain(slug);
      return false;
    }
    markPlain(slug);
    return true;
  } catch (e) {
    cfg.log.debug('notebook protection could not be checked', { status: e?.status });
    return isVerifiedPlain(slug);
  }
}

/**
 * Synchronous answer for the UI: why `path` of `slug` may not be edited
 * while offline, or null when it may. 'excluded' (locked, encrypted,
 * denied) and 'unknown' (never checked here) both refuse.
 */
export function offlineEditBlock(slug, path = '') {
  if (!isOfflineEligible(slug, path)) return 'excluded';
  return isVerifiedPlain(slug) ? null : 'unknown';
}

async function protectionKnown(slug) {
  if (isVerifiedPlain(slug)) return true;
  return isOnline() ? verifyNotebook(slug) : false;
}

// --- the local store ---

/** A failed open is not retried sooner than this: the next call after it reopens, none hammers (#326). */
export const STORE_RETRY_MS = 5000;

/**
 * Open the store once and learn which notes hold unsynced edits. A failed
 * open (no store, or an error) is remembered for STORE_RETRY_MS only; the
 * call after that reopens it.
 */
function ready() {
  if (readyPromise && retryAt !== null && Date.now() >= retryAt) {
    readyPromise = null;
    retryAt = null;
  }
  readyPromise ??= (async () => {
    const store = await cfg.getStore();
    if (!store) {
      retryAt = Date.now() + STORE_RETRY_MS;
      return null;
    }
    for (const n of await store.listDirty()) dirty.add(keyOf(n.slug, n.path));
    return store;
  })().catch((e) => {
    cfg.log.warn('local store not usable', { error: e?.name });
    retryAt = Date.now() + STORE_RETRY_MS;
    return null;
  }).finally(() => { readySettled = true; });
  return readyPromise;
}

/**
 * Cheap, synchronous guard for hot paths: false once the store has been
 * read and holds no unsynced edit of this note, so callers can skip the
 * async lookups (and their extra turns of the event loop) entirely.
 */
export function mayHaveLocalDraft(slug, path) {
  if (!cfg) return false;
  return !readySettled || dirty.has(keyOf(slug, path));
}

/**
 * Whether the local data may be read and written for the account working
 * here (#156): an owner other than the session user (unsynced work of
 * another account, kept on this device) is never shown and never changed.
 * No recorded owner (no accounts, or not claimed yet) is no restriction, and
 * neither is an unknown session user (a cold start offline, before any
 * session read succeeded): it is never taken for a different account. Once
 * the session names another user the data is blocked again, and the write
 * guard (guardAccount) decides what happens to it.
 */
async function ownedByCurrent(store) {
  const owner = await store.getOwner();
  const user = cfg.currentUser?.();
  return !owner || !user || user === owner;
}

/** A save that failed because the network did (not because the server said no). */
export function isNetworkError(e) {
  return e instanceof TypeError && e.status === undefined;
}

/** Shown where an offline edit is refused because another account's unsynced changes are stored here. */
export const ACCOUNT_MISMATCH_MESSAGE = 'Unsynced changes from another account are stored on this device. Resolve them before editing offline.';

/** Another account's unsynced changes are on this device (#153): nothing is queued. */
export class AccountMismatchError extends OfflineError {
  constructor() {
    super(ACCOUNT_MISMATCH_MESSAGE);
    this.name = 'AccountMismatchError';
    this.accountMismatch = true;
  }
}

/**
 * The local data must follow the account that works on this device. With
 * the session user known (`currentUser()`; null where there are no accounts
 * means no check): another account's data without unsynced work is replaced
 * silently (the store clears it and records the new owner); with unsynced
 * work the edit is refused and `onAccountMismatch` lets the app offer to
 * keep or discard it.
 */
async function guardAccount(store, slug) {
  const user = cfg.currentUser?.();
  if (!user) return;
  const claimed = await store.claimAccount(user);
  if (claimed === 'replaced') {
    // Nothing of the previous account may stay: its read cache goes (the app's
    // hook), the in-memory markers are dropped, and the notebook being edited
    // is known plain from the check that just passed.
    dirty.clear();
    await cfg.onAccountReplaced?.();
    forgetPlain(null);
    markPlain(slug);
  }
  if (claimed !== 'foreign') return;
  cfg.log.warn('offline edit refused, unsynced changes of another account are stored here');
  cfg.onAccountMismatch?.();
  throw new AccountMismatchError();
}

/**
 * Everything a queued change needs before it is kept (#151, #152): the
 * exclusion check for each path, the open store, a notebook known to be
 * plain and the account that owns the local data. Resolves to the store;
 * throws the exclusion error, an {@link OfflineError} (not configured, no
 * store, notebook not checked) or {@link AccountMismatchError}.
 */
export async function prepareQueue(slug, ...paths) {
  for (const p of paths) assertOfflineEligible(slug, p);
  if (!cfg) throw new OfflineError();
  const store = await ready();
  if (!store) throw new OfflineError();
  const known = await protectionKnown(slug);
  for (const p of paths) assertOfflineEligible(slug, p); // the check may just have found a protection
  if (!known) throw new OfflineError(UNKNOWN_PROTECTION_MESSAGE);
  await guardAccount(store, slug);
  return store;
}

/** Whether the module is wired (the app calls `configureOfflineWrites`). */
export const isConfigured = () => cfg !== null;

/** Changes with every `configureOfflineWrites`: what was learnt from an earlier store is stale then. */
export const configGeneration = () => generation;

/** The open local store (null: not wired, or no store), for reads that queue nothing. */
export const localStore = () => (cfg ? ready() : Promise.resolve(null));

/**
 * Whether the text holds the `nr-upload:` token of an image this device keeps for the
 * notebook (#157, SEC-1.1). Such a text must not be sent by the page: the sync engine
 * sends it once the image is up. A token with no image record is plain text.
 */
export async function holdsDeviceImage(slug, content) {
  const shas = findTokens(content);
  if (!shas.length) return false;
  const store = await localStore();
  if (!store) return false;
  const held = new Set((await store.listBlobs(slug)).map((b) => b.sha));
  return shas.some((sha) => held.has(sha));
}

/**
 * The text with the `nr-upload:` token of every image this device keeps for the notebook
 * turned into plain text (#157, SEC-2.1): for a text that leaves the sync engine's gate,
 * such as a discarded edit kept as a new note. Other tokens are left as they are.
 */
export async function discardHeldTokens(slug, content) {
  if (!findTokens(content).length) return content;
  const store = await localStore();
  if (!store) return content;
  return (await store.listBlobs(slug)).reduce((text, b) => discardTokens(text, b.sha, b.name), content);
}

/** The logger of the wired module (queued structure changes log through it). */
export const writesLog = () => cfg?.log;

/** A fresh random operation or identity id. */
export const newId = newOpId;

/** Keep `dirty` (the guard of reads) in step with a copy that gained or lost unsynced text. */
export function trackDirty(slug, path, isDirty) {
  if (isDirty) dirty.add(keyOf(slug, path));
  else dirty.delete(keyOf(slug, path));
}

/**
 * Keep an update on this device. Resolves to the "queued" result; throws
 * the exclusion error, an {@link OfflineError} (no store, notebook not
 * checked) or the store's own error (quota), and queues nothing then.
 */
export async function queueUpdate(slug, path, content, baseSha) {
  const store = await prepareQueue(slug, path);
  const sha = baseSha ? { baseSha } : {};
  const ops = await store.listOutbox();
  // The text this edit starts from, kept for a three-way merge (#316): only
  // the clean local copy of exactly that version is it.
  const was = baseSha ? await store.getNote(slug, path) : null;
  const baseContent = was && !was.dirty && was.baseSha === baseSha && typeof was.content === 'string' ? { baseContent: was.content } : {};
  const at = (o, type) => o.type === type && o.slug === slug && o.path === path && o.state === 'pending' && !o.folder;
  // An edit of a note that is still to be created changes that create (#152).
  let pending = ops.find((o) => at(o, 'create')) || ops.find((o) => at(o, 'update'));
  // An update that was tried before may have reached the server with its
  // response lost. New text under the same Idempotency-Key would be answered
  // 422, so the key changes; the baseSha stays the original one. If the first
  // send had landed, the replay ends in a 412 conflict (never a duplicate).
  // An operation that finished meanwhile (another tab replayed it) is gone:
  // the edit is then queued as a new operation.
  const rotated = pending?.attempts > 0 ? newOpId() : null;
  if (rotated && !(await store.updateOp(pending.seq, { opId: rotated }))) pending = null;
  if (pending) {
    await store.putNote(slug, path, { content, dirty: true });
    cfg.log.debug('update coalesced', { opId: rotated ?? pending.opId, rotated: !!rotated });
  } else {
    const { opId } = await store.enqueue(
      { type: 'update', slug, path, ...sha, ...baseContent },
      { note: { path, fields: { content, dirty: true, ...sha } } },
    );
    cfg.log.debug('update queued', { opId });
    notifyOutboxChanged(slug);
  }
  dirty.add(keyOf(slug, path));
  return queuedResult(path);
}

/**
 * The unsynced local copy of a note, or null: `{content, baseSha,
 * updatedAt}`. Reads prefer it to any server or cached copy.
 */
export async function getLocalDraft(slug, path) {
  if (!cfg) return null;
  const store = await ready();
  if (!store || !dirty.has(keyOf(slug, path)) || !(await ownedByCurrent(store))) return null;
  const n = await store.getNote(slug, path);
  if (!n?.dirty) {
    dirty.delete(keyOf(slug, path));
    return null;
  }
  return { content: n.content, baseSha: n.baseSha ?? null, updatedAt: n.updatedAt };
}

/**
 * Keep a freshly fetched note as a clean local copy so it can be edited
 * and read offline: only for notebooks known to be plain and not excluded
 * (the policy's `storeFetchedNote` does the rest). Resolves to whether a
 * copy was stored.
 */
export async function rememberFetched(slug, path, text, sha) {
  if (!cfg) return false;
  const store = await ready();
  if (!store || !(await ownedByCurrent(store)) || !(await protectionKnown(slug))) return false;
  const fields = { content: text };
  if (sha) fields.baseSha = sha;
  return storeFetchedNote(store, slug, path, { ok: true, status: 200 }, fields);
}

/**
 * An online save went through. When the note still had an unsynced local
 * edit, the saved text supersedes it: the queued update would only
 * conflict with what the server holds now, so it is dropped and the local
 * copy becomes a clean copy at the new sha.
 */
export async function settleOnlineSave(slug, path, content, sha) {
  if (!cfg) return;
  const store = await ready();
  if (!store || !dirty.has(keyOf(slug, path))) return;
  const fields = { content, dirty: false };
  if (sha) fields.baseSha = sha;
  const ops = (await store.listOutbox()).filter((o) => o.type === 'update' && o.slug === slug && o.path === path);
  if (!ops.length) {
    await store.putNote(slug, path, fields);
  } else {
    for (const o of ops.slice(0, -1)) await store.completeOp(o.seq);
    await store.completeOp(ops[ops.length - 1].seq, { note: { path, fields } });
  }
  dirty.delete(keyOf(slug, path));
  cfg.log.debug('local edit superseded by an online save', { operations: ops.length });
}

/** Throw away the unsynced edit of one note and its queued updates ("lose mine"). */
export async function discardLocalDraft(slug, path) {
  if (!cfg) return;
  const store = await ready();
  if (!store) return;
  for (const o of await store.listOutbox()) {
    if (o.type === 'update' && o.slug === slug && o.path === path) await store.completeOp(o.seq);
  }
  await store.removeNote(slug, path);
  dirty.delete(keyOf(slug, path));
}

// --- reads from the local store (#156) ---

/**
 * The local copy of a note, clean or not, for reading it without the
 * server: `{content, baseSha, updatedAt, dirty}` or null (no copy, no store,
 * an excluded scope, data of another account). `baseSha` is the sha the copy
 * was fetched or last synced at, the guard of a later write.
 */
export async function getLocalCopy(slug, path) {
  if (!cfg || !isOfflineEligible(slug, path)) return null;
  const store = await ready();
  const n = store && (await ownedByCurrent(store)) ? await store.getNote(slug, path) : null;
  if (!n) return null;
  return { content: n.content, baseSha: n.baseSha ?? null, updatedAt: n.updatedAt, dirty: n.dirty };
}

/** Every local copy of a notebook that may be read: `[{path, content, dirty}]` (for the offline search). */
export async function listLocalNotes(slug) {
  if (!cfg || !isOfflineEligible(slug, '')) return [];
  const store = await ready();
  if (!store || !(await ownedByCurrent(store))) return [];
  return (await store.listNotes(slug))
    .filter((n) => isOfflineEligible(slug, n.path))
    .map((n) => ({ path: n.path, content: n.content, dirty: n.dirty }));
}

/** The tree without the notes and folders (and what is below them) that are excluded. */
function visibleTree(slug, node) {
  if (!node.children) return node;
  const children = node.children.filter((c) => isOfflineEligible(slug, c.path)).map((c) => visibleTree(slug, c));
  return { ...node, children };
}

/** The tag map without excluded notes; a tag left with no note goes. */
function visibleTags(slug, tags) {
  const out = {};
  for (const [tag, paths] of Object.entries(tags)) {
    const shown = paths.filter((p) => isOfflineEligible(slug, p));
    if (shown.length) out[tag] = shown;
  }
  return out;
}

/** `{tree?, tags?}` of `data` with the excluded entries left out. */
function visibleData(slug, data) {
  const out = {};
  if (data.tree) out.tree = visibleTree(slug, data.tree);
  if (data.tags) out.tags = visibleTags(slug, data.tags);
  return out;
}

/**
 * Keep the server's tree and/or tags of a notebook (`fields`: `{tree}`,
 * `{tags}`) so the sidebar can be drawn offline. Only for a notebook known
 * to be plain and not excluded, like a note copy, and without entries inside
 * excluded folders or notes. Resolves to whether it was kept.
 */
export async function rememberTree(slug, fields) {
  if (!cfg || !isOfflineEligible(slug, '')) return false;
  const store = await ready();
  if (!store || !(await ownedByCurrent(store)) || !(await protectionKnown(slug))) return false;
  await store.putTreeData(slug, visibleData(slug, fields));
  return true;
}

/**
 * The kept tree and tags of a notebook, `{tree?, tags?}`, or null (nothing
 * kept, excluded, no store, data of another account). Entries excluded since
 * they were kept are left out.
 */
export async function readLocalTree(slug) {
  if (!cfg || !isOfflineEligible(slug, '')) return null;
  const store = await ready();
  if (!store || !(await ownedByCurrent(store))) return null;
  const kept = await store.getTreeData(slug);
  return kept && { ...kept, ...visibleData(slug, kept) };
}

/** A folder or note was excluded: what is kept of the notebook's tree loses it too (best effort). */
async function trimTree(slug) {
  const mine = generation;
  try {
    const store = await ready();
    // Read and write in one step: a tree remembered meanwhile is not overwritten (#338).
    if (store) await store.updateTreeData(slug, (kept) => (mine === generation ? visibleData(slug, kept) : null));
  } catch (e) {
    cfg?.log.warn('the kept tree could not be trimmed', { error: e?.name });
  }
}
