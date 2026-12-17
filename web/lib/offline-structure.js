/**
 * Offline structure changes: create, rename, move and delete of notes and
 * folders (#152, ADR 0009 "Offline structure changes").
 *
 * Like an offline edit (offline-writes.js), a change is kept on this device and
 * queued as one outbox operation that the sync engine replays when the app can
 * reach the server again. Every queue function runs the same protection checks
 * as `queueUpdate` (`prepareQueue`: excluded, locked and encrypted notebooks and
 * unchecked ones are refused, and so are another account's unsynced changes).
 *
 * Operations (`type`; `folder: true` when the target is a folder):
 *
 * - `create`: `{path, tempId, createOnly: true}`; the text is the dirty note
 *   copy at `path`. `tempId` is the client identity until the server answers
 *   with the ULID. A folder create has no text.
 * - `rename` / `move`: `{path, newPath, baseSha?}` (the same PATCH; `rename`
 *   when the folder stays the same). The local copy follows to `newPath`.
 * - `delete`: `{path, baseSha?}`; the server moves the note to its trash. The
 *   local copy goes at once.
 *
 * Folding (what is queued before the new change is changed instead of adding an
 * operation): an edit of a note that is still to be created updates its create
 * (offline-writes `queueUpdate`); renaming one changes the create's path;
 * creating then deleting it cancels both; renaming a note again changes its
 * pending rename (or drops it when the note is back at its first path); deleting
 * a renamed note deletes the note at its first path; deleting a note drops its
 * pending edit. A pending edit follows a rename (it is queued again after it).
 *
 * Only operations that are still `pending` change. One that is in flight (or
 * failed) is {@link StructureBusyError}: the change is not queued and nothing is
 * lost. A folder with unsynced work beneath it that exists on the server cannot
 * be renamed, moved or deleted offline ({@link StructureBlockedError}): the
 * queued operations of its notes name the paths as they are now. A folder that
 * is itself still to be created takes everything beneath it along.
 *
 * `overlayTree` applies the queue to the server's tree for display: created
 * items appear, renamed ones move, deleted ones are gone, and every touched item
 * carries `unsynced: true`.
 *
 * Logs carry operation ids and types only, never paths or text.
 */

import { OfflineError } from './offline.js';
import {
  prepareQueue, trackDirty, notifyOutboxChanged, OUTBOX_CHANGED_EVENT, newId, localStore, writesLog, isConfigured, configGeneration,
} from './offline-writes.js';
import { baseName, parentDir, isWithin } from './tree.js';

/** A queue problem the caller can tell apart by `code` (and `status`, as an HTTP refusal would). */
export class StructureError extends OfflineError {
  constructor(message, code, status) {
    super(message);
    this.name = 'StructureError';
    this.code = code;
    if (status) this.status = status;
  }
}

/** The target already exists here (a note, or a change that makes it). Same status as the server's. */
export class StructureExistsError extends StructureError {
  constructor(path, status) {
    super(`“${path}” already exists.`, 'exists', status);
    this.name = 'StructureExistsError';
  }
}

/** A queued change of this item is being sent right now (or needs attention). */
export class StructureBusyError extends StructureError {
  constructor() {
    super('This item has a change that is being synced or needs attention. Try again in a moment.', 'busy');
    this.name = 'StructureBusyError';
  }
}

/** A folder holds unsynced work, so it cannot be changed before that is synced. */
export class StructureBlockedError extends StructureError {
  constructor() {
    super('Notes in this folder have changes that are not synced yet. Reconnect so they sync, then try again.', 'blocked');
    this.name = 'StructureBlockedError';
  }
}

// The notebooks known to have queued operations, so a tree read that has none
// to apply adds no turn of the event loop (the tree is the hottest request).
// `seen` is the configuration the set was last read from the store for.
const queued = new Set();
let seen = -1;

// An edit queued by offline-writes also has something to show (its unsynced mark).
globalThis.addEventListener?.(OUTBOX_CHANGED_EVENT, (e) => { if (e.detail?.slug) queued.add(e.detail.slug); });

/** Whether `overlayTree` may have something to apply for `slug` (cheap, synchronous). */
export function mayHaveQueuedChanges(slug) {
  return isConfigured() && (seen !== configGeneration() || queued.has(slug));
}

const isMove = (o) => o.type === 'rename' || o.type === 'move';
const kindOf = (from, to) => (parentDir(from) === parentDir(to) ? 'rename' : 'move');
// The operations that stand for the note now at `path`: its create, its edits, the move that brought it here.
const standsFor = (o, path) => !o.folder
  && ((o.type === 'create' && o.path === path) || (o.type === 'update' && o.path === path) || (isMove(o) && o.newPath === path));
const touchesTree = (o, dir) => isWithin(o.path, dir) || (o.newPath !== undefined && isWithin(o.newPath, dir));
const swap = (p, from, to) => (isWithin(p, from) ? to + p.slice(from.length) : p);

/** Changes to an operation; one already tried gets a new id (its request differs now). */
const patch = (o, fields) => ({ seq: o.seq, fields: { ...fields, ...(o.attempts > 0 ? { opId: newId() } : {}) } });

async function context(slug, ...paths) {
  const store = await prepareQueue(slug, ...paths);
  const ops = (await store.listOutbox()).filter((o) => o.slug === slug);
  return { store, ops };
}

function needPending(ops) {
  if (ops.some((o) => o.state !== 'pending')) throw new StructureBusyError();
}

/** Refuse a name that a queued change (or a copy kept here) already claims. */
async function assertFree(store, ops, slug, path, { folder = false } = {}) {
  const taken = ops.some((o) => !!o.folder === folder && ((o.type === 'create' && o.path === path) || (isMove(o) && o.newPath === path)));
  if (taken || (!folder && await store.getNote(slug, path))) throw new StructureExistsError(path, folder ? 409 : 412);
}

async function apply(store, changes) {
  const res = await store.commit(changes);
  if (!res) throw new StructureBusyError();
  queued.add(changes.slug);
  notifyOutboxChanged();
  return res;
}

/**
 * Keep a new note on this device. The result is the queued save result
 * (`{queued: true, path, sha: null}`) plus the temporary identity.
 */
export async function queueCreateNote(slug, path, content) {
  const { store, ops } = await context(slug, path);
  await assertFree(store, ops, slug, path);
  const tempId = newId();
  const { opId } = await store.enqueue(
    { type: 'create', slug, path, tempId, createOnly: true },
    { note: { path, fields: { content, dirty: true, tempId } } },
  );
  queued.add(slug);
  notifyOutboxChanged();
  trackDirty(slug, path, true);
  writesLog().debug('create queued', { opId });
  return { queued: true, path, sha: null, tempId };
}

/** Keep a new folder on this device. */
export async function queueCreateFolder(slug, path) {
  const { store, ops } = await context(slug, path);
  await assertFree(store, ops, slug, path, { folder: true });
  const tempId = newId();
  const { opId } = await store.enqueue({ type: 'create', slug, path, tempId, folder: true });
  queued.add(slug);
  notifyOutboxChanged();
  writesLog().debug('folder create queued', { opId });
  return { queued: true, path, tempId };
}

/** Rename or move a note offline (folding into what is queued, see the module comment). */
export async function queueMoveNote(slug, from, to) {
  const { store, ops } = await context(slug, from, to);
  const mine = ops.filter((o) => standsFor(o, from));
  needPending(mine);
  await assertFree(store, ops, slug, to);
  const create = mine.find((o) => o.type === 'create');
  const earlier = mine.find((o) => isMove(o) && o.newPath === from);
  const edits = mine.filter((o) => o.type === 'update');
  const copy = await store.getNote(slug, from);
  let reorder = false;
  const changes = { slug, removeOps: [], patchOps: [], addOps: [], moveNotes: copy ? [{ from, to }] : [] };
  if (create) {
    changes.patchOps.push(patch(create, { path: to }));
  } else if (earlier && earlier.path === to) {
    changes.removeOps.push(earlier.seq); // back where it started: nothing to send
  } else if (earlier) {
    changes.patchOps.push(patch(earlier, { newPath: to, type: kindOf(earlier.path, to) }));
  } else {
    changes.addOps.push({
      type: kindOf(from, to), path: from, newPath: to, ...(copy?.baseSha ? { baseSha: copy.baseSha } : {}),
    });
    reorder = true;
  }
  for (const e of edits) {
    if (!reorder) {
      changes.patchOps.push(patch(e, { path: to }));
      continue;
    }
    // The edit has to wait behind the rename: queued again after it, at the new path.
    changes.removeOps.push(e.seq);
    changes.addOps.push({
      type: 'update', path: to, opId: e.attempts > 0 ? newId() : e.opId, ...(e.baseSha ? { baseSha: e.baseSha } : {}),
    });
  }
  const { added } = await apply(store, changes);
  if (copy?.dirty) {
    trackDirty(slug, from, false);
    trackDirty(slug, to, true);
  }
  writesLog().debug('note move queued', { opId: added[0]?.opId, folded: added.length === 0 });
  return { queued: true, from, to };
}

/** Delete a note offline: it disappears here at once and goes to the server trash on replay. */
export async function queueDeleteNote(slug, path, { baseSha } = {}) {
  const { store, ops } = await context(slug, path);
  const mine = ops.filter((o) => standsFor(o, path));
  needPending(mine);
  const create = mine.find((o) => o.type === 'create');
  const earlier = mine.find((o) => isMove(o) && o.newPath === path);
  const copy = await store.getNote(slug, path);
  const changes = { slug, removeOps: mine.map((o) => o.seq), addOps: [], removeNotes: [path] };
  if (!create) {
    // The version the user last saw: their own edit's base, else the note's.
    const base = mine.find((o) => o.type === 'update')?.baseSha ?? earlier?.baseSha ?? baseSha ?? copy?.baseSha;
    // Without it the replay would delete whatever the server holds then, an edit made elsewhere included.
    if (!base) throw new StructureError('This note has not been opened on this device, so a delete could remove a newer version. Open it once while online, or delete it when you are back online.', 'unknown-version');
    changes.addOps.push({ type: 'delete', path: earlier ? earlier.path : path, baseSha: base });
  }
  const { added } = await apply(store, changes);
  trackDirty(slug, path, false);
  writesLog().debug('note delete queued', { opId: added[0]?.opId, cancelled: !!create });
  return { queued: true, cancelled: !!create };
}

/** Rename or move a folder offline. */
export async function queueMoveFolder(slug, from, to) {
  if (isWithin(to, from)) throw new StructureError('A folder cannot be moved into itself.', 'into-itself');
  const { store, ops } = await context(slug, from, to);
  await assertFree(store, ops, slug, to, { folder: true });
  const beneath = ops.filter((o) => touchesTree(o, from));
  const create = ops.find((o) => o.folder && o.type === 'create' && o.path === from);
  const earlier = ops.find((o) => o.folder && isMove(o) && o.newPath === from);
  const copies = (await store.listNotes(slug)).filter((n) => isWithin(n.path, from));
  const changes = {
    slug, removeOps: [], patchOps: [], addOps: [], moveNotes: copies.map((n) => ({ from: n.path, to: swap(n.path, from, to) })),
  };
  if (create) {
    // Still to be created: everything beneath is too, and moves along.
    needPending(beneath);
    for (const o of beneath) {
      changes.patchOps.push(patch(o, { path: swap(o.path, from, to), ...(o.newPath === undefined ? {} : { newPath: swap(o.newPath, from, to) }) }));
    }
  } else {
    if (beneath.some((o) => o !== earlier)) throw new StructureBlockedError();
    needPending(beneath);
    if (earlier && earlier.path === to) changes.removeOps.push(earlier.seq);
    else if (earlier) changes.patchOps.push(patch(earlier, { newPath: to, type: kindOf(earlier.path, to) }));
    else changes.addOps.push({ type: kindOf(from, to), folder: true, path: from, newPath: to });
  }
  const { added } = await apply(store, changes);
  for (const n of copies.filter((c) => c.dirty)) {
    trackDirty(slug, n.path, false);
    trackDirty(slug, swap(n.path, from, to), true);
  }
  writesLog().debug('folder move queued', { opId: added[0]?.opId, folded: added.length === 0 });
  return { queued: true, from, to };
}

/** Delete a folder offline: it and its notes disappear here at once; the server trashes the notes on replay. */
export async function queueDeleteFolder(slug, path) {
  const { store, ops } = await context(slug, path);
  const beneath = ops.filter((o) => touchesTree(o, path));
  needPending(beneath);
  const create = ops.find((o) => o.folder && o.type === 'create' && o.path === path);
  const copies = (await store.listNotes(slug)).filter((n) => isWithin(n.path, path));
  const changes = { slug, removeOps: [], addOps: [], removeNotes: copies.map((n) => n.path) };
  // A note moved into or out of a folder that is still to be created has a move
  // that cannot just be dropped with it.
  if (!create || beneath.some(isMove)) {
    if (beneath.length) throw new StructureBlockedError();
    changes.addOps.push({ type: 'delete', folder: true, path });
  } else {
    changes.removeOps.push(...beneath.map((o) => o.seq));
  }
  const { added } = await apply(store, changes);
  for (const n of copies) trackDirty(slug, n.path, false);
  writesLog().debug('folder delete queued', { opId: added[0]?.opId, cancelled: !!create });
  return { queued: true, cancelled: !!create };
}

// --- the local view ---

const order = (a, b) => (a.isDir === b.isDir
  ? String(a.name).toLowerCase().localeCompare(String(b.name).toLowerCase())
  : (a.isDir ? -1 : 1));

function copyTree(node) {
  return { ...node, ...(node.children ? { children: node.children.map(copyTree) } : {}) };
}

function find(root, path) {
  let parent = null;
  let node = root;
  let index = -1;
  for (const name of path.split('/')) {
    index = (node.children || []).findIndex((c) => c.name === name);
    if (index < 0) return null;
    parent = node;
    node = parent.children[index];
  }
  return { parent, index, node };
}

/** The folder node at `dir`, created (unsynced) with its missing ancestors. */
function dirAt(root, dir) {
  let node = root;
  let path = '';
  for (const name of dir ? dir.split('/') : []) {
    path = path ? `${path}/${name}` : name;
    let next = (node.children ||= []).find((c) => c.name === name);
    if (!next) {
      next = { name, path, isDir: true, children: [], unsynced: true };
      node.children.push(next);
      node.children.sort(order);
    }
    node = next;
  }
  return node;
}

function place(root, node) {
  const parent = dirAt(root, parentDir(node.path));
  // An empty notebook's root (and an empty folder) comes without a list.
  const siblings = (parent.children ||= []);
  const same = siblings.findIndex((c) => c.name === node.name);
  if (same >= 0) siblings.splice(same, 1);
  siblings.push(node);
  siblings.sort(order);
}

function retarget(node, path) {
  node.name = baseName(path);
  node.path = path;
  for (const c of node.children || []) retarget(c, `${path}/${c.name}`);
}

/**
 * The server's tree with the queued structure changes applied (a copy; the
 * argument is not changed). Touched items get `unsynced: true`.
 */
export function applyOpsToTree(tree, ops) {
  const root = copyTree(tree);
  for (const o of ops) {
    if (o.type === 'create' && o.folder) {
      const dir = find(root, o.path);
      if (dir) continue;
      dirAt(root, o.path);
    } else if (o.type === 'create') {
      place(root, {
        name: baseName(o.path), path: o.path, isDir: false, size: 0, modTime: Math.floor(o.createdAt / 1000), unsynced: true,
      });
    } else if (o.type === 'update') {
      const hit = find(root, o.path);
      if (hit) hit.node.unsynced = true;
    } else if (isMove(o)) {
      const hit = find(root, o.path);
      if (!hit) continue;
      hit.parent.children.splice(hit.index, 1);
      retarget(hit.node, o.newPath);
      hit.node.unsynced = true;
      place(root, hit.node);
    } else if (o.type === 'delete') {
      const hit = find(root, o.path);
      if (hit) hit.parent.children.splice(hit.index, 1);
    }
  }
  return root;
}

/**
 * `tree` as this device sees it: the queued changes of notebook `slug`
 * applied. Resolves to `tree` itself when nothing is queued, the module is not
 * wired or the store cannot be read (the server's tree is then all there is).
 */
export async function overlayTree(slug, tree) {
  try {
    const store = tree ? await localStore() : null;
    if (!store) {
      seen = configGeneration();
      return tree;
    }
    const all = await store.listOutbox();
    seen = configGeneration();
    queued.clear();
    for (const o of all) queued.add(o.slug);
    const ops = all.filter((o) => o.slug === slug);
    return ops.length ? applyOpsToTree(tree, ops) : tree;
  } catch (e) {
    writesLog()?.warn('queued changes could not be applied to the tree', { error: e?.name });
    return tree;
  }
}
