/**
 * The sync engine: replays the offline outbox when the app can reach the
 * server again (#153, ADR 0009 "Sync engine rules" and "Tab safety").
 *
 * It sends each queued `update` through `replayUpdate` (notes-api.js: the
 * same PUT, headers and `If-Match` baseSha as an online save) with the
 * operation id as `Idempotency-Key`, so a retry after a lost response has
 * its effect once. An operation leaves the outbox only after the server
 * answered it (the server's replayed answer counts as that answer), and is
 * never dropped on an error.
 *
 * Triggers: connectivity coming back (`whenOnline`, which the heartbeat
 * #127 and the browser events feed), app start, a retry timer, the manual
 * `replayNow()` and `resume()`. Background Sync is not used: the engine
 * needs the page for its store and auth, and the triggers above cover every
 * open-app case, so a missing API never matters.
 *
 * Order: the outbox is walked in `seq` order. A note whose operation needs
 * attention (conflict, failed, waiting out a backoff) holds back that note's
 * later operations only; other notes continue. Outcomes of one send:
 *
 * - success: removed, local copy made clean (`store.completeUpdate`).
 * - network error: back off, end the run (the connection is likely gone).
 * - 429 / 5xx: back off (`Retry-After` honoured), other notes continue.
 * - login redirect, HTML answer, 401: the engine stops in `needs-sign-in`,
 *   the operation stays as it was; `resume()` continues from it.
 * - 412 on an update (edit-edit): when the queued edit kept the text it
 *   started from (`baseContent`) and the remote changed other lines, the
 *   three-way merge (`merge3.js`) is sent on top of the remote version and
 *   `nr:note-merged` fires (#316). Otherwise, and for 404 (the note was
 *   deleted or renamed remotely): the remote stays and the local text is
 *   saved as a conflict copy (`conflicts.js`), a `conflicts` store entry
 *   holds both versions and the note's queued updates are dropped in the same
 *   transaction. Nothing is forced and no text is dropped; the user decides
 *   later (#154, ADR 0009 "Conflict handling"). `counts.conflict` counts
 *   these entries too, and `nr:conflicts-changed` fires when they change.
 *   Should the copy itself fail, the operation is handled like any other
 *   failure of that kind.
 * - 422 "Idempotency-Key was already used for a different request": the first
 *   send of that key may have landed with other text. The op takes a new
 *   key once and goes again (its unchanged baseSha then yields 412 if it
 *   had landed); a second 422 is `failed`.
 * - other 4xx: state `failed`, the note's queue stops.
 *
 * Queued images (#157, ADR 0013): an `upload` operation sends the bytes the
 * store keeps, and is offered before the other operations of a run whatever
 * its `seq` (the note edit that holds its placeholder may be older). A text
 * holding an `nr-upload:<sha>` placeholder is never sent: the edit waits until
 * that image is stored (a failed upload holds it, the text stays safe on this
 * device); a token with no image record behind it is ordinary text and goes
 * as it is (SEC-1.4). Refusals of an upload fail it with a reason code
 * (never the server's text); a cut transfer keeps its upload id in the sealed
 * operation and resumes at the server's offset.
 *
 * Accounts: the store records the account (session user) its data belongs
 * to. Before a run with queued ops `getIdentity()` is asked; when it names
 * another account than the recorded one nothing is sent, the engine stops
 * in `account-mismatch` (outbox untouched, finished event fired) until the
 * data is discarded or the owner signs in again. No identity, no check.
 *
 * In-flight recovery rule: an operation is marked `inflight` before its
 * request. Only the tab holding the run lock replays, so an `inflight`
 * operation found at the start of a run belongs to a run that died (closed
 * tab, crash) or lost its answer. It is simply sent again with the same
 * Idempotency-Key: if the first request landed the server answers with the
 * stored result, if not it is applied now. Past the server's retention
 * window the `If-Match` precondition still keeps a second apply from
 * happening (a 412, i.e. a visible conflict, never a duplicate).
 *
 * Tabs: one run at a time, across tabs, through `sync-lock.js` (Web Locks,
 * BroadcastChannel election as fallback). The run lock is held for the whole
 * run, which is what `isReplaying()` reports to the service worker updater
 * (#160). Other tabs follow the state over a BroadcastChannel (counts only,
 * no note content, paths or slugs), and every tab fires `nr:replay-finished`
 * on its window when any tab's run ends.
 *
 * Retry schedule: `attempts` and `nextAttemptAt` are stored on the operation,
 * so a reload keeps them. Delay = min(CAP, BASE * 2^(attempt-1)) with "equal
 * jitter" (half fixed, half random); a longer `Retry-After` wins. A run that
 * only has operations waiting for their time ends and sets one timer; the
 * lock is not held while waiting.
 *
 * Logs carry a run id, operation ids, types, statuses and counts only.
 */

import { isOnline as defaultIsOnline, whenOnline as defaultWhenOnline, onOfflineChange as defaultOnOfflineChange } from './offline.js';
import { replayUpdate, replayCreate, replayStructure, getSource } from './notes-api.js';
import { saveConflictCopy, conflictDate, CONFLICTS_CHANGED_EVENT } from './conflicts.js';
import { merge3 } from './merge3.js';
import { OUTBOX_CHANGED_EVENT, IMAGE_HELD_EVENT } from './offline-writes.js';
import { createRunLock } from './sync-lock.js';
import { isValidId, readFrontmatter, normalizeNote } from './frontmatter.js';
import { isWithin } from './tree.js';
import { uploadBlob, sha256Hex } from './upload.js';
import { findTokens, hasToken, resolveTokens } from './offline-attach.js';

export const BACKOFF_BASE_MS = 2000;
export const BACKOFF_CAP_MS = 5 * 60 * 1000;
export const RETRY_AFTER_MAX_MS = 60 * 60 * 1000;
export const CHANNEL_NAME = 'noteroot-sync';
export const REPLAY_FINISHED_EVENT = 'nr:replay-finished';
export const STATES = ['idle', 'running', 'paused', 'needs-sign-in', 'account-mismatch', 'offline'];
const IDENTITY_CHECKS = 3; // claims of the account while the session user keeps changing
const HOLD_MAX_AGE_MS = 600_000; // a discard that keeps text takes seconds; a hold this old is a crashed one (#336)
const SUPPORTED_TYPES = new Set(['create', 'update', 'rename', 'move', 'delete', 'upload']);
/** An image whose placeholder no note holds is only dropped once it is this old: the autosave of the text may be on its way. */
const UNREFERENCED_GRACE_MS = 5 * 60 * 1000;
/** What an upload's refusal means, as a code the list can explain (never the server's own text). */
const UPLOAD_REASONS = { 413: 'too-large', 415: 'type', 507: 'quota', 422: 'checksum', 423: 'locked', 400: 'rejected' };
/** Fired on the engine's target when an image was stored and its placeholders became real links: `{slug, sha}`. */
export const ATTACHMENT_RESOLVED_EVENT = 'nr:attachment-resolved';
/** Fired on the engine's target when an edit was merged into a newer remote text (#316). */
export const NOTE_MERGED_EVENT = 'nr:note-merged';
// Fired on the engine's target when the server applied a queued edit as sent: `{slug, path, sha}`.
// An editor still open on that note takes `sha` as the version it saves on top of (#393); without
// it, its next save carries the old `If-Match` and is refused as a change made elsewhere.
export const NOTE_SYNCED_EVENT = 'nr:note-synced';

const COUNT_KEYS = ['total', 'pending', 'inflight', 'conflict', 'failed', 'paused'];

/** Delay before attempt number `attempts + 1`, `attempts >= 1` already made. */
export function backoffDelay(attempts, random = Math.random) {
  const ceiling = Math.min(BACKOFF_CAP_MS, BACKOFF_BASE_MS * 2 ** (attempts - 1));
  return Math.round(ceiling / 2 + random() * (ceiling / 2));
}

/** A `Retry-After` header (seconds or an HTTP date) in ms, clamped; null when unusable. */
export function parseRetryAfter(value, nowMs) {
  if (value === undefined || value === null || value === '') return null;
  const secs = Number(value);
  const ms = Number.isFinite(secs) ? secs * 1000 : Date.parse(value) - nowMs;
  if (!Number.isFinite(ms)) return null;
  return Math.min(RETRY_AFTER_MAX_MS, Math.max(0, ms));
}

/** What a failed send means: auth | offline | network | conflict | missing | transient | failed. */
export function classifyFailure(e) {
  if (e?.authRequired || e?.status === 401) return 'auth';
  if (e?.offline) return 'offline';
  if (e?.status === undefined) return 'network';
  if (e?.status === 412) return 'conflict';
  // A 404 page of a proxy is not "the note is gone": it must never complete a delete.
  if (e?.status === 404) return e.nonApi ? 'failed' : 'missing';
  // The server saw this Idempotency-Key with a different request (idempotency.go).
  if (e?.status === 422 && /Idempotency-Key/i.test(e.message)) return 'key-reused';
  // "Insufficient storage": the server will not take it until space is freed, so no automatic retry (#157).
  if (e.status === 507) return 'failed';
  if (e.status === 429 || e.status >= 500) return 'transient';
  return 'failed';
}

/**
 * The operations' counts by state; the only thing other tabs and the UI get.
 * `conflicts` (unresolved conflict entries, #154) is added to `conflict`.
 */
export function countOps(ops, conflicts = 0) {
  const c = Object.fromEntries(COUNT_KEYS.map((k) => [k, 0]));
  c.total = ops.length;
  c.conflict = conflicts;
  for (const o of ops) if (o.state in c) c[o.state] += 1;
  return c;
}

const noteKey = (o) => `${o.slug}\n${o.path}`;
const newPathKey = (o) => `${o.slug}\n${o.newPath}`;

/**
 * The items a run does not touch because an earlier operation on them needs
 * attention: a note by its path (and the path it moves to), a folder with
 * everything beneath it (a folder's create comes before its children, so a
 * failed one holds them back).
 */
function newBlocker() {
  const keys = new Set();
  const dirs = [];
  return {
    block(o) {
      keys.add(noteKey(o));
      if (o.newPath !== undefined) keys.add(newPathKey(o));
      if (o.folder) dirs.push([o.slug, o.path], ...(o.newPath === undefined ? [] : [[o.slug, o.newPath]]));
    },
    has(o) {
      return keys.has(noteKey(o)) || (o.newPath !== undefined && keys.has(newPathKey(o)))
        || dirs.some(([slug, dir]) => slug === o.slug && (isWithin(o.path, dir) || (o.newPath !== undefined && isWithin(o.newPath, dir))));
    },
  };
}

/** The note's text with the server's id in its frontmatter, unless it has one (the server mints one for a text without). */
const withServerId = (path, id) => (text) => (isValidId(readFrontmatter(text).id) ? text : normalizeNote(text, { path, id }).content);
const emptyCounts = () => countOps([]);

function cleanCounts(c) {
  const out = emptyCounts();
  if (c && typeof c === 'object') for (const k of COUNT_KEYS) if (Number.isFinite(c[k])) out[k] = c[k];
  return out;
}

function defaultTimer(fn, ms) {
  const t = setTimeout(fn, ms);
  return () => clearTimeout(t);
}

function defaultId() {
  const b = new Uint8Array(8);
  globalThis.crypto.getRandomValues(b);
  return Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
}

function defaultChannel(name) {
  return typeof BroadcastChannel === 'function' ? new BroadcastChannel(name) : null;
}

const defaultLog = {
  debug: (...a) => console.debug('[sync]', ...a),
  info: (...a) => console.info('[sync]', ...a),
  warn: (...a) => console.warn('[sync]', ...a),
  error: (...a) => console.error('[sync]', ...a),
};

/**
 * @param {object} o
 * @param {() => Promise<object|null>} o.getStore  the open offline store
 * @param {() => Promise<string|null>} [o.getIdentity]  the session user (null: no check)
 * @param {() => Promise<void>} [o.onAccountReplaced]  clears the previous account's other local data
 * @param {(op:object, content:string) => Promise<{sha?:string}>} [o.send]
 * @param {(slug:string, path:string, content:string, key:string) => Promise<{sha?:string}>} [o.createCopy]  create-only PUT of a conflict copy (412: name taken)
 * @param {(op:object, content:string) => Promise<{sha?:string, id?:string}>} [o.create]  create-only PUT of a queued new note (412: the path is taken)
 * @param {(op:object) => Promise<object>} [o.sendStructure]  the rename, move, delete and folder operations
 * @param {(slug:string, path:string) => Promise<{text:string, sha:string|null}>} [o.fetchRemote]  the remote text for the conflict entry
 * @param {(slug:string, file:File, opts:object, deps:object) => Promise<{sha:string}>} [o.uploadFile]  sends a queued image (uploadBlob)
 * @param {(bytes:ArrayBuffer, name:string, type:string) => File} [o.makeFile]
 * @param {() => boolean} [o.isOnline]
 * @param {() => Promise<void>} [o.whenOnline]
 * @param {(cb:(online:boolean)=>void) => (()=>void)} [o.onOfflineChange]
 * @param {LockManager|null} [o.locks]            navigator.locks
 * @param {(name:string) => BroadcastChannel|null} [o.createChannel]
 * @param {EventTarget} [o.target]                gets `nr:replay-finished`
 * @param {() => number} [o.now]
 * @param {(fn:()=>void, ms:number) => (()=>void)} [o.setTimer]  returns a canceller
 * @param {() => number} [o.random]
 * @param {() => string} [o.newId]
 * @param {{debug:Function, info:Function, warn:Function, error:Function}} [o.log]
 */
export function createSyncEngine({
  getStore,
  getIdentity = async () => null,
  onAccountReplaced = async () => {},
  send = (op, content) => replayUpdate(op.slug, op.path, content, { baseSha: op.baseSha, idempotencyKey: op.opId }),
  createCopy = (slug, path, content, key) => replayCreate(slug, path, content, { idempotencyKey: key }),
  create = (op, content) => replayCreate(op.slug, op.path, content, { idempotencyKey: op.opId }),
  sendStructure = (op) => replayStructure(op),
  fetchRemote = (slug, path) => getSource(slug, path, undefined, { preferLocal: false }),
  uploadFile = (slug, file, opts, deps) => uploadBlob(slug, file, opts, deps),
  makeFile = (bytes, name, type) => new File([bytes], name, { type }),
  isOnline = defaultIsOnline,
  whenOnline = defaultWhenOnline,
  onOfflineChange = defaultOnOfflineChange,
  locks = globalThis.navigator?.locks,
  createChannel = defaultChannel,
  target = globalThis,
  now = () => Date.now(),
  setTimer = defaultTimer,
  random = Math.random,
  newId = defaultId,
  log = defaultLog,
}) {
  const id = newId();
  const subscribers = new Set();
  const handlers = new Set();
  const channel = createChannel(CHANNEL_NAME);
  if (channel) channel.onmessage = (ev) => handlers.forEach((h) => h(ev?.data));
  const bus = channel
    ? { post: (m) => channel.postMessage(m), subscribe: (cb) => { handlers.add(cb); return () => handlers.delete(cb); } }
    : null;
  const lock = createRunLock({ locks, bus, id, now, setTimer, random, log });

  let halt = null; // 'paused' | 'needs-sign-in': set by this tab or learnt from another
  let localRunning = false;
  let remoteRunning = false;
  let remoteRuns = 0; // runs of other tabs that ended (a forced online run need not be repeated behind them)
  let runId = null;
  let counts = emptyCounts();
  let conflictCount = 0; // unresolved conflict entries in the store (#154)
  let nextAttemptAt = null;
  let active = null; // this tab's pending or running request for a run
  let rerun = null; // a trigger that arrived meanwhile: {force}
  let parked = false;
  let cancelRetry = null;
  let abortGen = 0;
  let identityFailures = 0; // consecutive runs that could not read the session
  let identityPending = false; // a run waits for the session: the next online event retries it
  let cancelIdentityRetry = null;
  let drainPromise = null; // this tab's run in progress, for stop() to wait on
  let uploadCtl = null; // aborts the image upload in flight (stop())
  let progress = null; // {seq, pct} of the image being sent
  let destroyed = false;
  let last = '';
  let snapshot = null;

  // --- state ---

  function derive() {
    if (localRunning) return 'running';
    if (halt) return halt;
    if (!isOnline()) return 'offline';
    return remoteRunning ? 'running' : 'idle';
  }

  function read() {
    return Object.freeze({
      state: derive(), leader: localRunning, runId, counts: Object.freeze({ ...counts }), nextAttemptAt,
      coordination: lock.mode, progress,
    });
  }

  /** Recompute the state; tell subscribers when it changed. */
  function refresh() {
    snapshot = read();
    const key = JSON.stringify(snapshot);
    if (key === last) return;
    last = key;
    for (const cb of [...subscribers]) {
      try {
        cb(snapshot);
      } catch (e) {
        log.warn('a state subscriber failed', { error: e?.name });
      }
    }
  }

  /** Tell the other tabs what this one is doing (counts and state only). */
  function announce() {
    bus?.post({ type: 'sync:state', from: id, state: localRunning ? 'running' : (halt || 'idle'), counts, conflicts: conflictCount });
  }

  function setCounts(ops) {
    counts = countOps(ops, conflictCount);
    refresh();
    announce();
  }

  /** Re-read how many conflicts wait (they change outside runs too: resolved by the user). */
  async function refreshConflicts() {
    if (destroyed) return;
    const store = await getStore();
    if (!store) return;
    const n = await store.countConflicts();
    counts = { ...counts, conflict: counts.conflict - conflictCount + n };
    conflictCount = n;
    refresh();
    announce();
  }

  // --- retry timer and connectivity ---

  function scheduleRetry(ops) {
    cancelRetry?.();
    cancelRetry = null;
    const t = now();
    const due = ops
      .filter((o) => (o.state === 'pending' || o.state === 'inflight') && o.nextAttemptAt > t)
      .map((o) => o.nextAttemptAt);
    nextAttemptAt = due.length ? Math.min(...due) : null;
    if (nextAttemptAt === null || destroyed) return;
    cancelRetry = setTimer(() => {
      cancelRetry = null;
      requestRun('retry');
    }, Math.max(0, nextAttemptAt - t));
  }

  /** Wait for connectivity once, then run: the `whenOnline` trigger. */
  function parkUntilOnline() {
    if (parked || destroyed) return;
    parked = true;
    whenOnline().then(() => {
      parked = false;
      requestRun('online', { force: true });
    });
  }

  // --- one send ---

  const patch = async (store, op, fields, result) => ((await store.updateOp(op.seq, fields)) ? result : 'cleared');

  /**
   * Keep the local text of a conflicted update (#154): the remote stays, the
   * text becomes a conflict copy next to it and a store entry records both.
   * `reason` is 'edit-edit' (412), 'edit-delete' (404) or, for a queued new
   * note whose path the server has (412), 'create-create': the remote stays
   * untouched and the new note is saved under the copy's name (#152). Resolves
   * like `replayOne`: 'conflict' (settled), 'rotated' (the note changed
   * meanwhile: go again), 'cleared', or what the failure of the copy itself
   * means.
   */
  async function keepAsCopy(store, op, e, run, content, reason) {
    let remote = null;
    if (reason !== 'edit-delete') {
      try {
        remote = await fetchRemote(op.slug, op.path);
      } catch (err) {
        // The server answers 412 for an update of a note that is gone, so
        // only reading the remote tells the two apart.
        if (err?.status === 404 && reason === 'edit-edit') reason = 'edit-delete';
        else log.debug('the remote text could not be read for a conflict entry', { run, opId: op.opId });
      }
    }
    if (reason === 'edit-edit' && remote && typeof op.baseContent === 'string') {
      const merged = await mergeEdit(store, op, remote, content, run);
      if (merged) return merged;
    }
    let copy;
    try {
      copy = await saveConflictCopy({
        path: op.path,
        // The day the edit was queued, not today: a replay after a crash (or on
        // another day) asks for the same name and key, so the server hands back
        // the copy it made before instead of a second one (#328).
        date: conflictDate(new Date(op.createdAt ?? now())),
        create: (copyPath, n) => createCopy(op.slug, copyPath, content, `${op.opId}:copy:${n}`),
      });
    } catch (err) {
      return handleFailure(store, op, err, run, content, true);
    }
    const remoteSha = remote?.sha || e?.currentSha || null;
    const entry = {
      slug: op.slug, path: op.path, copyPath: copy.copyPath, kind: reason, remoteSha, localText: content, createdAt: now(),
    };
    if (remote) entry.remoteText = remote.text;
    const settled = await store.settleConflict(op.seq, {
      entry, sentContent: content, remote: remote ? { content: remote.text, sha: remoteSha } : null,
    });
    if (settled === null) return 'cleared';
    if (settled === 'stale') {
      log.warn('the note changed while its conflict was being kept, going again', { run, opId: op.opId });
      return patch(store, op, { state: 'pending' }, 'rotated');
    }
    log.warn('operation conflicted, the local text was kept as a conflict copy', { run, opId: op.opId, type: op.type, kind: reason });
    return announceConflict();
  }

  /**
   * An edit that met a newer remote text (#316): when it and the remote text
   * changed different parts of the text the edit started from, the two
   * edits merge and the result is sent on top of the remote version. Resolves like
   * `replayOne`, or to null when a conflict copy must be kept instead
   * (overlapping changes, a remote that changed again meanwhile).
   */
  async function mergeEdit(store, op, remote, content, run) {
    if (!remote.sha || typeof remote.text !== 'string') return null;
    const m = merge3(op.baseContent, content, remote.text);
    if (!m.ok) return null;
    let res;
    try {
      res = await send({ ...op, baseSha: remote.sha, opId: `${op.opId}:merge` }, m.text);
    } catch (err) {
      const kind = classifyFailure(err);
      if (kind === 'conflict' || kind === 'missing') return null;
      return handleFailure(store, op, err, run, content, true);
    }
    const sha = res?.sha || await shaOfSent(op, m.text, run);
    if (!(await store.completeUpdate(op.seq, { sha, sentContent: m.text, replaces: content }))) return 'cleared';
    log.info('an edit was merged with a newer remote text', { run, opId: op.opId });
    target.dispatchEvent(new CustomEvent(NOTE_MERGED_EVENT, { detail: { slug: op.slug, path: op.path } }));
    return 'sent';
  }

  async function announceConflict() {
    await refreshConflicts();
    target.dispatchEvent(new CustomEvent(CONFLICTS_CHANGED_EVENT, { detail: { count: conflictCount } }));
    return 'conflict';
  }

  /** The operation has no more to do: the server is already in the state it asked for. */
  async function alreadyDone(store, op, run, why) {
    await store.completeOp(op.seq);
    log.info('operation found its result in place', { run, opId: op.opId, type: op.type, why });
    return 'sent';
  }

  /**
   * A queued delete met a note that changed since the user deleted it (412):
   * the delete is not applied, the note stays and an entry asks the user
   * ("delete anyway" or "keep", #154). A note that is gone meanwhile is simply
   * deleted.
   */
  async function keepAfterDeleteConflict(store, op, e, run) {
    let remote = null;
    try {
      remote = await fetchRemote(op.slug, op.path);
    } catch (err) {
      if (err?.status === 404) return alreadyDone(store, op, run, 'gone');
      log.debug('the remote text could not be read for a conflict entry', { run, opId: op.opId });
    }
    const entry = {
      slug: op.slug, path: op.path, kind: 'delete-edit', remoteSha: remote?.sha || e?.currentSha || null, createdAt: now(),
    };
    if (remote) entry.remoteText = remote.text;
    if ((await store.settleConflict(op.seq, { entry, remote: null })) === null) return 'cleared';
    log.warn('a queued delete was not applied, the note changed meanwhile', { run, opId: op.opId });
    return announceConflict();
  }

  /**
   * What an answer means for this kind of operation, when it is not the usual
   * (null: nothing special). Update: 412 edit-edit, 404 edit-delete. New note:
   * 412 create-create. Delete: 412 delete-edit, 404 done. Folder create: 409
   * (exists, unless a file has that name) is done; folder delete: 404 is done. Anything else of a rename,
   * move or folder change that is refused is a plain `failed` operation (the
   * target exists, the source is gone).
   */
  function specialOutcome(store, op, e, run, content, kind) {
    const folder = !!op.folder;
    if (op.type === 'update' && kind === 'conflict') return keepAsCopy(store, op, e, run, content, 'edit-edit');
    if (op.type === 'update' && kind === 'missing') return keepAsCopy(store, op, e, run, content, 'edit-delete');
    if (op.type === 'create' && !folder && kind === 'conflict') return keepAsCopy(store, op, e, run, content, 'create-create');
    if (op.type === 'delete' && !folder && kind === 'conflict') return keepAfterDeleteConflict(store, op, e, run);
    if (op.type === 'delete' && kind === 'missing') return alreadyDone(store, op, run, 'gone');
    // A file of that name is a clash, not the folder (#334): it stays a failed operation.
    if (op.type === 'create' && folder && e?.status === 409 && e.code !== 'exists_as_file') return alreadyDone(store, op, run, 'exists');
    return null;
  }

  async function handleFailure(store, op, e, run, content, fromCopy = false) {
    let kind = classifyFailure(e);
    // A refusal of the conflict copy itself is not another conflict: it must not loop.
    if (fromCopy && (kind === 'conflict' || kind === 'missing')) kind = 'failed';
    const status = e?.status;
    if (kind === 'auth') {
      log.warn('replay needs a sign-in', { run, opId: op.opId, reason: e?.reason ?? status });
      return patch(store, op, { state: 'pending' }, 'auth');
    }
    // Refused for being offline: wait for connectivity. Should the app think
    // it is online after all, it is an ordinary transient failure (backoff).
    if (kind === 'offline' && !isOnline()) return patch(store, op, { state: 'pending' }, 'offline');
    const special = await specialOutcome(store, op, e, run, content, kind);
    if (special) return special;
    if (kind === 'conflict' || kind === 'missing') kind = 'failed'; // no meaning for this operation
    // The key was used for different text (a retry after a lost answer, with
    // newer text meanwhile): the first send may have landed. Take a new key once;
    // the unchanged baseSha then makes the server say 412 if it did, never apply twice.
    if (kind === 'key-reused' && op.lastError?.kind !== 'key-reused') {
      log.warn('the server saw this operation id with other text, sending under a new one', { run, opId: op.opId });
      return patch(store, op, { state: 'pending', opId: newId(), lastError: { kind: 'key-reused', status } }, 'rotated');
    }
    if (kind === 'failed' || kind === 'key-reused') {
      log.error('operation was refused by the server and stays queued', { run, opId: op.opId, type: op.type, status });
      const reason = op.type === 'upload' ? UPLOAD_REASONS[status] : undefined;
      return patch(store, op, { state: 'failed', lastError: { kind: 'http', status, ...(reason ? { reason } : {}) } }, 'failed');
    }
    const attempts = op.attempts + 1;
    const retryAfter = parseRetryAfter(e?.retryAfter, now());
    const delay = Math.max(backoffDelay(attempts, random), retryAfter ?? 0);
    log.warn('replay will retry', { run, opId: op.opId, type: op.type, kind, status, attempt: attempts, delay_ms: delay });
    return patch(
      store, op,
      { state: 'pending', attempts, nextAttemptAt: now() + delay, lastError: { kind, status } },
      kind === 'transient' ? 'transient' : 'network',
    );
  }

  /**
   * A 2xx answer without a `sha` (a proxy rewrote it): the version of the text
   * just sent is read back, and only trusted when it is that text. Otherwise
   * `undefined`: a sha of someone else's version would hide a conflict.
   */
  async function shaOfSent(op, content, run) {
    try {
      const remote = await fetchRemote(op.slug, op.path);
      if (remote?.sha && remote.text === content) return remote.sha;
    } catch (e) {
      log.debug('the version of a replayed note could not be read back', { run, opId: op.opId, error: e?.name });
    }
    log.warn('the answer to a replay carried no version', { run, opId: op.opId });
    return undefined;
  }

  /** Settle an operation the server applied; null when it is gone (the store was cleared meanwhile). */
  async function complete(store, op, res, content, run, replaces) {
    if (op.folder || !(op.type === 'update' || op.type === 'create')) {
      await store.completeOp(op.seq);
      return true;
    }
    const created = op.type === 'create';
    const sha = res?.sha || await shaOfSent(op, content, run);
    const done = !!(await store.completeUpdate(op.seq, {
      sha, sentContent: content, ...(replaces === undefined ? {} : { replaces }),
      ...(created ? { id: res?.id, withId: withServerId(op.path, res?.id) } : {}),
    }));
    if (done && sha && !created) target.dispatchEvent(new CustomEvent(NOTE_SYNCED_EVENT, { detail: { slug: op.slug, path: op.path, sha } }));
    return done;
  }

  /**
   * The placeholders of a text about to be sent (#157). Resolves to `{text, replaces}` when it
   * may go (resolved links substituted, `replaces` the text as stored), or `{result}`: the
   * operation waits for an image still queued, or fails for one that does not exist.
   */
  async function gateAttachments(store, op, content, run) {
    if (!findTokens(content).length) return { text: content };
    const states = new Map((await store.listBlobs(op.slug)).map((b) => [b.sha, b.state]));
    // A token with no image record is ordinary text (a note may quote the syntax): it goes as it is.
    const shas = findTokens(content).filter((sha) => states.has(sha));
    if (!shas.length) return { text: content };
    if (shas.some((sha) => states.get(sha) !== 'done')) {
      log.debug('an edit waits for its images to upload', { run, opId: op.opId });
      return { result: await patch(store, op, { state: 'pending', lastError: { kind: 'waiting-upload' } }, 'waiting') };
    }
    return { text: resolveTokens(content, op.slug, shas), replaces: content };
  }

  /** Mirror an upload id the transfer learns into the sealed operation, so a cut transfer resumes (#157). */
  function uploadIdMemory(store, op, run) {
    let id = op.uploadId || '';
    const writes = [];
    const persist = (uploadId) => writes.push(store.updateOp(op.seq, { uploadId }).catch((e) => {
      log.warn('the upload id could not be kept', { run, opId: op.opId, error: e?.name });
    }));
    return {
      storage: {
        getItem: () => id || null,
        setItem: (_key, value) => { id = value; persist(value); },
        removeItem: () => { id = ''; persist(undefined); },
      },
      settled: () => Promise.all(writes),
    };
  }

  /** Send one queued image (#157); resolves like `replayOne`, or 'dropped' for an image nothing refers to. */
  async function replayUpload(store, op, run, gen) {
    const broken = (kind) => {
      log.error('the local image of an upload is unusable, it stays queued', { run, opId: op.opId, kind });
      return patch(store, op, { state: 'failed', lastError: { kind } }, 'failed');
    };
    let blob;
    try {
      blob = await store.getBlob(op.blobId, { bytes: true });
    } catch (e) {
      if (e?.name !== 'UndecryptableError') throw e;
      return broken('local-corrupt');
    }
    if (!blob || blob.bytes === undefined) return broken('local-missing');
    // The placeholder was deleted or undone: there is nothing to upload for. A brand new
    // image is kept, though: the autosave of the text that holds it may not have run yet.
    if (now() - blob.createdAt > UNREFERENCED_GRACE_MS) {
      const copies = await store.listNotes(op.slug);
      if (!copies.some((n) => hasToken(n.content, op.sha))) {
        if ((await store.discardOp(op.seq)) === null) return 'cleared';
        log.info('an image no note refers to was dropped without sending it', { run, opId: op.opId });
        return 'dropped';
      }
    }
    if ((await sha256Hex(blob.bytes)) !== op.sha) return broken('local-corrupt');
    if (!(await store.updateOp(op.seq, { state: 'inflight' }))) return 'cleared';
    // stop() arrived while this operation was being prepared: nothing leaves now.
    if (gen !== abortGen) return patch(store, op, { state: 'pending' }, 'stopped');
    const memory = uploadIdMemory(store, op, run);
    const ctl = new AbortController();
    uploadCtl = ctl;
    progress = { seq: op.seq, pct: 0 };
    let res;
    try {
      res = await uploadFile(op.slug, makeFile(blob.bytes, blob.name, blob.mime), {
        sha: op.sha,
        signal: ctl.signal,
        onProgress: (sent, total) => {
          const pct = total > 0 ? Math.min(100, Math.floor((sent / total) * 100)) : 0;
          if (pct !== progress?.pct) {
            progress = { seq: op.seq, pct };
            refresh();
          }
        },
      }, { storage: memory.storage });
    } catch (e) {
      await memory.settled();
      if (gen !== abortGen) return patch(store, op, { state: 'pending' }, 'stopped');
      return handleFailure(store, op, e, run);
    } finally {
      uploadCtl = null;
      progress = null;
    }
    await memory.settled();
    if (!(await store.completeUpload(op.seq, { sha: op.sha }))) return 'cleared';
    log.info('image uploaded', { run, opId: op.opId, created: res?.created });
    target.dispatchEvent(new CustomEvent(ATTACHMENT_RESOLVED_EVENT, { detail: { slug: op.slug, sha: op.sha } }));
    return 'sent';
  }

  async function replayOne(store, op, run, gen) {
    if (op.type === 'upload') return replayUpload(store, op, run, gen);
    if (!(await store.updateOp(op.seq, { state: 'inflight' }))) return 'cleared';
    // An edit and a new note send the local text of their note copy.
    const hasText = !op.folder && (op.type === 'update' || op.type === 'create');
    let content;
    if (hasText) {
      const note = await store.getNote(op.slug, op.path);
      if (typeof note?.content !== 'string') {
        log.error('the local copy of an operation is missing, it stays queued', { run, opId: op.opId });
        return patch(store, op, { state: 'failed', lastError: { kind: 'local-missing' } }, 'failed');
      }
      content = note.content;
    }
    let replaces;
    if (hasText) {
      const gate = await gateAttachments(store, op, content, run);
      if (gate.result) return gate.result;
      ({ text: content, replaces } = gate);
    }
    // stop() arrived while this operation was being prepared: nothing leaves now.
    if (gen !== abortGen) return patch(store, op, { state: 'pending' }, 'stopped');
    let res;
    try {
      if (!hasText) res = await sendStructure(op);
      else res = await (op.type === 'create' ? create(op, content) : send(op, content));
    } catch (e) {
      return handleFailure(store, op, e, run, content);
    }
    if (!(await complete(store, op, res, content, run, replaces))) return 'cleared';
    log.info('operation replayed', { run, opId: op.opId, type: op.type, attempts: op.attempts });
    return 'sent';
  }

  /** The first operation that may go now, holding back notes that need attention. */
  function pick(ops, blocked, force, unsupported) {
    const t = now();
    // Images go first whatever their place in the queue: the edit holding a placeholder may be older (#157).
    const ordered = [...ops.filter((o) => o.type === 'upload'), ...ops.filter((o) => o.type !== 'upload')];
    for (const op of ordered) {
      if (blocked.has(op)) continue;
      if (!SUPPORTED_TYPES.has(op.type)) {
        unsupported.add(op.opId);
        blocked.block(op);
      } else if (op.state === 'conflict' || op.state === 'failed' || op.state === 'paused') {
        blocked.block(op);
      } else if (!force && op.nextAttemptAt > t) {
        blocked.block(op);
      } else {
        return op;
      }
    }
    return null;
  }

  // --- the account the queued edits belong to ---

  /**
   * Make the session's account the owner of the local data (store.claimAccount):
   * 'same' | 'claimed' | 'replaced' (the old owner had nothing unsynced) |
   * 'foreign' (it has: nothing changes). No identity (modes without accounts,
   * signed out) means no check ('skipped'). `getIdentity` failing, or a session
   * that keeps changing, throws.
   */
  async function claimAccount(store) {
    // The session can change while this runs (a sign-in, another read of it
    // finishing late), so a verdict other than 'same' is only final when the
    // session still names the user it was reached for: a stale one would halt
    // the engine for an account that is not the signed-in one, or hand the
    // data to it. A session that keeps changing is not followed forever: after
    // IDENTITY_CHECKS claims it throws, like a session that cannot be read.
    for (let attempt = 0; attempt < IDENTITY_CHECKS; attempt += 1) {
      const user = await getIdentity();
      if (!user) return 'skipped';
      const result = await store.claimAccount(user);
      if (result === 'same') return result;
      // Another account took over an empty store: what the previous one left
      // elsewhere on the device (the offline read cache) goes too. The store is
      // the new account's by now, so a failing hook is not tried again: it is
      // logged and the claim goes on (#327).
      if (result === 'replaced') {
        try {
          await onAccountReplaced();
        } catch (e) {
          log.warn('the previous account\'s other local data could not be cleared', { error: e?.name });
        }
      }
      if ((await getIdentity()) === user) return result;
    }
    // Every verdict was for a user who had stopped being the session user: none
    // is final, so none is acted on.
    throw new Error('the session user keeps changing');
  }

  /** Record the signed-in account as the owner of the local data (the store just opened). */
  async function claimOwner() {
    try {
      const store = await getStore();
      if (store) await claimAccount(store);
    } catch (e) {
      log.warn('could not record the account of the local data', { error: e?.name });
    }
  }

  /**
   * The session could not be read: nothing is sent and nothing is lost. The run
   * is tried again with a backoff timer and at the next online event.
   */
  function waitForIdentity(e, trigger) {
    identityFailures += 1;
    const delay = backoffDelay(identityFailures, random);
    log.warn('the session could not be read, nothing is sent for now', { trigger, error: e?.name, attempt: identityFailures, delay_ms: delay });
    identityPending = true;
    cancelIdentityRetry?.();
    nextAttemptAt = now() + delay;
    cancelIdentityRetry = setTimer(() => {
      cancelIdentityRetry = null;
      requestRun('retry');
    }, delay);
    refresh();
  }

  // --- a run (holds the run lock) ---

  async function drain(trigger, force) {
    const gen = abortGen;
    const store = await getStore();
    if (!store) {
      log.debug('replay skipped, no local store', { trigger });
      return { outcome: 'no-store', sent: 0 };
    }
    let ops = await store.listOutbox();
    conflictCount = await store.countConflicts();
    if (halt) return { outcome: halt, sent: 0 };
    // Queued edits are sent under the account they were made in, never another.
    let account;
    try {
      account = await claimAccount(store);
      identityFailures = 0;
      identityPending = false;
      cancelIdentityRetry?.();
      cancelIdentityRetry = null;
      nextAttemptAt = null;
    } catch (e) {
      setCounts(ops);
      if (!ops.length) return { outcome: 'empty', sent: 0 };
      waitForIdentity(e, trigger);
      return { outcome: 'identity-unknown', sent: 0 };
    }
    if (account === 'replaced') {
      log.info('the local data of another account held nothing unsynced and was replaced', { trigger });
      ops = await store.listOutbox();
    }
    if (account === 'foreign') {
      halt = 'account-mismatch';
      setCounts(ops);
      log.warn('queued changes belong to another account, nothing is sent', { trigger });
      return { outcome: halt, sent: 0 };
    }
    // A discard that kept text and never finished (its tab is gone) is undone (#336).
    const released = await store.releaseStaleHolds(HOLD_MAX_AGE_MS);
    if (released) {
      log.info('interrupted discards were undone', { trigger, operations: released });
      ops = await store.listOutbox();
    }
    if (!ops.length) {
      setCounts(ops);
      return { outcome: 'empty', sent: 0 };
    }
    const run = newId();
    const sum = { outcome: 'drained', sent: 0, conflicts: 0, failed: 0, retried: 0 };
    const unsupported = new Set();
    const blocked = newBlocker();
    const started = now();
    runId = run;
    localRunning = true;
    remoteRunning = false;
    setCounts(ops);
    log.info('replay started', { run, trigger, operations: ops.length, recovered: ops.filter((o) => o.state === 'inflight').length });
    try {
      for (;;) {
        if (gen !== abortGen) { sum.outcome = 'stopped'; break; }
        if (halt) { sum.outcome = halt; break; }
        if (!isOnline()) { sum.outcome = 'offline'; break; }
        ops = await store.listOutbox();
        const op = pick(ops, blocked, force, unsupported);
        if (!op) break;
        const result = await replayOne(store, op, run, gen);
        if (result === 'sent') sum.sent += 1;
        else if (result === 'rotated') continue; // the same operation, under a new key
        else if (result === 'stopped') { sum.outcome = 'stopped'; break; }
        else if (result === 'cleared') { sum.outcome = 'cleared'; break; }
        else if (result === 'auth') { halt = 'needs-sign-in'; sum.outcome = halt; break; }
        else if (result === 'offline') { sum.outcome = 'offline'; break; }
        else if (result === 'network') { sum.retried += 1; sum.outcome = 'network'; break; }
        else if (result === 'dropped') { /* an image nothing refers to went: nothing to count */ }
        else {
          blocked.block(op);
          if (result === 'waiting') { /* held until its images are stored: not a failure */ }
          else if (result === 'transient') sum.retried += 1;
          else if (result === 'conflict') sum.conflicts += 1;
          else sum.failed += 1;
        }
        setCounts(await store.listOutbox());
      }
      ops = await store.listOutbox();
    } catch (e) {
      sum.outcome = 'failure';
      log.error('replay failed', { run, error: e?.name });
    } finally {
      localRunning = false;
    }
    if (unsupported.size) log.debug('operations of a type this version does not know were left queued', { run, count: unsupported.size });
    if (sum.outcome === 'offline' || (sum.outcome === 'network' && !isOnline())) parkUntilOnline();
    if (sum.outcome !== 'stopped') scheduleRetry(ops);
    counts = countOps(ops, conflictCount);
    runId = null;
    refresh();
    announce();
    log.info('replay finished', { run, ...sum, duration_ms: now() - started, ...counts });
    return { ...sum, runId: run };
  }

  async function lockedRun(trigger, force) {
    let detail;
    const seen = remoteRuns;
    const behind = remoteRunning; // another tab is running as this one asks
    try {
      const res = await lock.runExclusive(async () => {
        // Every tab hears "online", but only the first one's run may ignore the
        // backoff: one that waited behind another tab's run honours what that run
        // just stored (#327). Best effort: two tabs asking in the same instant,
        // before either has announced its run, can both force once.
        const forced = force && !(trigger === 'online' && (behind || remoteRuns !== seen));
        drainPromise = drain(trigger, forced);
        try {
          const value = await drainPromise;
          // Told before the lock is released (`sync:finished` follows after it, the
          // service worker updater needs the lock free by then): a tab waiting behind
          // this run learns that it ended before it starts its own.
          bus?.post({ type: 'sync:run-ended', from: id });
          return value;
        } finally {
          drainPromise = null;
        }
      });
      if (!res.ran) return;
      detail = { runId: res.value.runId ?? null, outcome: res.value.outcome, sent: res.value.sent };
    } catch (e) {
      log.error('replay could not run', { error: e?.name });
      detail = { runId: null, outcome: 'failure', sent: 0 };
    }
    bus?.post({ type: 'sync:finished', from: id, ...detail });
    target.dispatchEvent(new CustomEvent(REPLAY_FINISHED_EVENT, { detail }));
  }

  /**
   * Ask for a run. Resolves when this tab's run (or the wait behind another
   * tab's) is over. A trigger during a run makes one more run follow.
   */
  function requestRun(trigger, { force = false } = {}) {
    if (destroyed) return Promise.resolve();
    if (halt) {
      log.debug('replay not started, the engine is halted', { trigger, halt });
      return Promise.resolve();
    }
    if (!isOnline()) {
      parkUntilOnline();
      refresh();
      // A page loaded offline has not counted its queue yet: the indicator says how many wait.
      return countNow().catch((e) => log.warn('could not count the queued changes', { error: e?.name }));
    }
    if (active) {
      rerun = { trigger, force: force || !!rerun?.force };
      return active;
    }
    // `active` is released in the same step that finds no trigger waiting: a
    // request landing between the two would set `rerun` and never get a run.
    active = (async () => {
      let next = { trigger, force };
      try {
        while (next && !destroyed && !halt) {
          rerun = null;
          await lockedRun(next.trigger, next.force);
          next = rerun;
        }
      } finally {
        active = null;
      }
    })();
    return active;
  }

  // --- the user's say over single operations (#155) ---

  /** The queued operations in order, for the pending-changes list (they carry paths: UI only, never logs). */
  async function listOps() {
    // Another account's queued changes are neither shown nor acted on (#155, ADR 0009 "Accounts").
    if (halt === 'account-mismatch') return [];
    const store = await getStore();
    return store ? store.listOutbox() : [];
  }

  /**
   * Whether the text of a discarded change may be saved as a new note: that
   * writes to the signed-in account, so only when the changes are known to be
   * its own (not in another account's state, not while the session is unread).
   */
  function canKeepText() {
    return halt !== 'account-mismatch' && !identityPending;
  }

  /** Re-count after the queue changed outside a run (queued, retried, discarded). */
  async function recount(store) {
    if (destroyed) return;
    const ops = await store.listOutbox();
    conflictCount = await store.countConflicts();
    setCounts(ops);
    if (!localRunning) scheduleRetry(ops);
  }

  async function countNow() {
    const store = await getStore();
    if (store) await recount(store);
  }

  /**
   * Put an operation that needs attention (failed, a retry waiting out its
   * backoff) back in the queue and send it now. Not one being sent.
   * Resolves to true when it was queued again, false when it is gone or in flight.
   */
  async function retryOp(seq) {
    if (halt === 'account-mismatch') return false;
    const store = await getStore();
    if (!store) return false;
    const op = (await store.listOutbox()).find((o) => o.seq === seq);
    if (!op || op.state === 'inflight') return false;
    const next = await store.updateOp(seq, { state: 'pending', attempts: 0, nextAttemptAt: 0, lastError: undefined });
    if (!next) return false;
    log.info('operation queued again by the user', { opId: op.opId, type: op.type });
    await recount(store);
    requestRun('retry-op', { force: true });
    return true;
  }

  /**
   * Remove an operation the user gave up on. `keep({slug, path, type, text})`
   * runs first (`text` is the local text of an edit or new note, else null) so
   * the caller can save it as a new note. Order: the operation is held back
   * (`paused`, so no replay sends it meanwhile), then kept, then removed only if
   * the note still holds the text that was kept. When keeping fails, or the note
   * changed meanwhile, the operation goes back to its state and nothing is
   * removed. Resolves to true when removed, false when it is gone or in flight;
   * it throws when asked to keep text while that is not allowed (`canKeepText`).
   */
  async function discardOp(seq, { keep } = {}) {
    if (halt === 'account-mismatch') return false;
    const store = await getStore();
    if (!store) return false;
    const op = (await store.listOutbox()).find((o) => o.seq === seq);
    if (!op || op.state === 'inflight') return false;
    let res;
    if (keep) {
      if (!canKeepText()) throw new Error('The text cannot be kept as a new note until the account is confirmed. Discard without keeping it, or try again when you are online.');
      const hasText = !op.folder && (op.type === 'update' || op.type === 'create');
      const copy = hasText ? await store.getNote(op.slug, op.path) : null;
      const text = typeof copy?.content === 'string' ? copy.content : null;
      const held = await store.holdOp(seq);
      if (!held || held === 'busy') return false;
      const restore = async () => {
        await store.releaseHold(seq, held.heldAt);
        await recount(store);
        requestRun('discard-op');
      };
      try {
        await keep({ slug: op.slug, path: op.path, type: op.type, text });
        res = await store.discardOp(seq, text === null ? {} : { expectText: text });
      } catch (e) {
        await restore();
        throw e;
      }
      if (res === 'changed') {
        await restore();
        throw new Error('The note changed while its text was being kept. Look at it again before discarding.');
      }
    } else {
      res = await store.discardOp(seq);
    }
    if (!res || res === 'busy') return false;
    log.info('operation discarded by the user', { opId: op.opId, type: op.type, removed: res.removed });
    await recount(store);
    // Notes held back behind the discarded one can go on now.
    requestRun('discard-op');
    return true;
  }

  // --- control ---

  function applyPause() {
    halt = 'paused';
    refresh();
  }

  function applyResume(trigger) {
    halt = null;
    refresh();
    return requestRun(trigger, { force: true });
  }

  /** Stop replaying after the current operation; `resume()` continues. */
  function pause() {
    applyPause();
    announce();
    bus?.post({ type: 'sync:control', from: id, action: 'pause' });
    log.info('replay paused');
  }

  /** After a sign-in (or to undo `pause()`): continue from the first unsent operation. */
  function resume() {
    log.info('replay resumed');
    bus?.post({ type: 'sync:control', from: id, action: 'resume' });
    return applyResume('resume');
  }

  /** The "replay now" action: also ignores retry schedules; after a sign-in it is `resume()`. */
  function replayNow() {
    return halt === 'needs-sign-in' ? resume() : requestRun('manual', { force: true });
  }

  /**
   * Stop the run in progress after the operation being sent, without
   * halting the engine: for clearing the store (sign-out, lock, delete).
   * What is still queued is simply gone with the store; a send that was
   * already out finds its operation missing and writes nothing. Resolves
   * when this tab's run has ended, so callers can clear right after. The
   * stop covers every notebook: after clearing only one, call `restart()`.
   */
  function stop() {
    abortGen += 1;
    cancelRetry?.();
    cancelRetry = null;
    cancelIdentityRetry?.();
    cancelIdentityRetry = null;
    nextAttemptAt = null;
    uploadCtl?.abort();
    log.debug('replay stop requested');
    return (drainPromise ?? Promise.resolve()).then(() => {}, () => {});
  }

  function onMessage(m) {
    if (!m || typeof m !== 'object' || m.from === id) return;
    if (m.type === 'sync:state') {
      remoteRunning = m.state === 'running';
      if (m.state === 'paused' || m.state === 'needs-sign-in' || m.state === 'account-mismatch') halt = m.state;
      else if (m.state === 'running' && halt === 'needs-sign-in') halt = null;
      if (!localRunning) {
        counts = cleanCounts(m.counts);
        if (Number.isFinite(m.conflicts)) conflictCount = m.conflicts; // the entries live in the shared store
      }
      refresh();
    } else if (m.type === 'sync:finished') {
      remoteRunning = false;
      refresh();
      target.dispatchEvent(new CustomEvent(REPLAY_FINISHED_EVENT, {
        detail: { runId: m.runId ?? null, outcome: m.outcome, sent: m.sent, remote: true },
      }));
    } else if (m.type === 'sync:run-ended') {
      remoteRuns += 1;
    } else if (m.type === 'sync:control') {
      if (m.action === 'pause') applyPause();
      else if (m.action === 'resume') applyResume('resume');
    }
  }

  bus?.subscribe(onMessage);
  const onConflictsChanged = () => refreshConflicts().catch((e) => log.warn('could not count conflicts', { error: e?.name }));
  target.addEventListener(CONFLICTS_CHANGED_EVENT, onConflictsChanged);
  // Operations queued while no run is going (offline edits) change the counts the status shows (#155).
  const onOutboxChanged = () => countNow().catch((e) => log.warn('could not count operations', { error: e?.name }));
  target.addEventListener(OUTBOX_CHANGED_EVENT, onOutboxChanged);
  // An edit held back for an image (#157) is sent now, not at the next run.
  const onImageHeld = () => { requestRun('image-held'); };
  target.addEventListener(IMAGE_HELD_EVENT, onImageHeld);
  const offConnectivity = onOfflineChange((online) => {
    if (!online) parkUntilOnline();
    else if (identityPending) {
      identityPending = false;
      requestRun('online', { force: true });
    }
    refresh();
  });
  refresh();

  return {
    /** Read-only copy of the state: `{state, leader, runId, counts, nextAttemptAt, coordination}`. */
    getState: () => snapshot,
    /** `cb(state)` on every change; returns the unsubscribe function. */
    subscribe(cb) {
      subscribers.add(cb);
      return () => subscribers.delete(cb);
    },
    /** App start: replay what an earlier session left queued. */
    start: () => requestRun('start'),
    replayNow,
    listOps,
    canKeepText,
    retryOp,
    discardOp,
    pause,
    resume,
    stop,
    /** A normal run after a scoped clear: the other notebooks' queued edits go on. */
    restart: () => requestRun('restart'),
    /** Re-count unresolved conflicts (after the user resolved one). */
    refreshConflicts,
    /** Record the signed-in account as the owner of the local data (store just opened). */
    claimOwner,
    /** Whether any tab replays now (cross-tab through the run lock; this tab's own state without one). */
    isReplaying: () => lock.isHeld(),
    destroy() {
      destroyed = true;
      cancelRetry?.();
      cancelIdentityRetry?.();
      offConnectivity();
      target.removeEventListener(CONFLICTS_CHANGED_EVENT, onConflictsChanged);
      target.removeEventListener(OUTBOX_CHANGED_EVENT, onOutboxChanged);
      target.removeEventListener(IMAGE_HELD_EVENT, onImageHeld);
      lock.destroy();
      if (channel) {
        channel.onmessage = null;
        channel.close();
      }
      handlers.clear();
    },
  };
}
