/**
 * Offline structure changes: create, rename, move and delete of notes and
 * folders, folded into the queue, and the local view of the tree (#152).
 */
import { jest } from '@jest/globals';
import { IDBFactory } from 'fake-indexeddb';
import { openOfflineStore } from '../../lib/offline-store.js';
import { setOnline, OfflineError } from '../../lib/offline.js';
import { resetExclusions, excludeScope, OfflineExcludedError } from '../../lib/offline-policy.js';
import {
  configureOfflineWrites, queueUpdate, getLocalDraft, PLAIN_MARKER_KEY, UNKNOWN_PROTECTION_MESSAGE,
} from '../../lib/offline-writes.js';
import {
  queueCreateNote, queueCreateFolder, queueMoveNote, queueMoveFolder, queueDeleteNote, queueDeleteFolder,
  applyOpsToTree, overlayTree, mayHaveQueuedChanges,
  StructureError, StructureExistsError, StructureBusyError, StructureBlockedError,
} from '../../lib/offline-structure.js';

const quiet = { debug: jest.fn(), warn: jest.fn() };
let store;

function memStorage(init) {
  const m = new Map(Object.entries(init));
  return { getItem: (k) => m.get(k) ?? null, setItem: (k, v) => m.set(k, String(v)), removeItem: (k) => m.delete(k) };
}

beforeEach(async () => {
  resetExclusions();
  setOnline(false);
  jest.clearAllMocks();
  store = await openOfflineStore({ indexedDB: new IDBFactory(), storage: null, log: { debug() {}, warn() {} } });
  configureOfflineWrites({
    getStore: async () => store,
    storage: memStorage({ [PLAIN_MARKER_KEY]: JSON.stringify(['work']) }),
    fetchEncryptionStatus: async () => ({ enabled: false }),
    log: quiet,
  });
});
afterEach(() => {
  setOnline(true);
  configureOfflineWrites(null);
  store.close();
});

const ops = () => store.listOutbox();
const shape = async () => (await ops()).map((o) => [o.type, o.path, o.newPath, o.folder ? 'folder' : undefined].filter((x) => x !== undefined).join(' '));
const seed = (path, fields = {}) => store.putNote('work', path, { content: `text of ${path}`, baseSha: `sha-${path}`, ...fields });
const paths = async () => (await store.listNotes('work')).map((n) => n.path).sort();

describe('creating', () => {
  test('a new note is queued create-only with a temporary identity and kept as an unsynced copy', async () => {
    const res = await queueCreateNote('work', 'ideas/new.md', '# new');
    expect(res).toMatchObject({ queued: true, path: 'ideas/new.md', sha: null });
    expect(res.tempId).toMatch(/^[0-9a-f]{32}$/);
    const [op] = await ops();
    expect(op).toMatchObject({ type: 'create', slug: 'work', path: 'ideas/new.md', createOnly: true, tempId: res.tempId, state: 'pending' });
    expect(op.folder).toBeUndefined();
    expect(await store.getNote('work', 'ideas/new.md')).toMatchObject({ content: '# new', dirty: true, tempId: res.tempId });
    expect(await getLocalDraft('work', 'ideas/new.md')).toMatchObject({ content: '# new' });
  });

  test('a path that is already claimed here is refused like the server would', async () => {
    await queueCreateNote('work', 'a.md', 'x');
    await expect(queueCreateNote('work', 'a.md', 'y')).rejects.toMatchObject({ code: 'exists', status: 412 });
    await seed('b.md');
    await expect(queueCreateNote('work', 'b.md', 'y')).rejects.toBeInstanceOf(StructureExistsError);
    await seed('c.md');
    await queueMoveNote('work', 'c.md', 'd.md');
    await expect(queueCreateNote('work', 'd.md', 'y')).rejects.toMatchObject({ status: 412 });
    expect((await ops()).filter((o) => o.type === 'create')).toHaveLength(1);
  });

  test('protection comes first: excluded and unchecked notebooks queue nothing', async () => {
    excludeScope('work', 'secret', 'lock');
    await expect(queueCreateNote('work', 'secret/a.md', 'x')).rejects.toBeInstanceOf(OfflineExcludedError);
    await expect(queueCreateNote('other', 'a.md', 'x')).rejects.toMatchObject({ message: UNKNOWN_PROTECTION_MESSAGE });
    configureOfflineWrites(null);
    await expect(queueCreateNote('work', 'a.md', 'x')).rejects.toBeInstanceOf(OfflineError);
    expect(await ops()).toEqual([]);
  });

  test('a new folder is queued with a temporary identity and no text', async () => {
    const res = await queueCreateFolder('work', 'projects');
    expect(res).toMatchObject({ queued: true, path: 'projects' });
    expect((await ops())[0]).toMatchObject({ type: 'create', folder: true, path: 'projects', tempId: res.tempId });
    expect(await paths()).toEqual([]);
    await expect(queueCreateFolder('work', 'projects')).rejects.toMatchObject({ code: 'exists', status: 409 });
  });

  test('a folder cannot be created on a name another folder is about to take', async () => {
    await queueMoveFolder('work', 'old', 'fresh');
    await expect(queueCreateFolder('work', 'fresh')).rejects.toBeInstanceOf(StructureExistsError);
  });

  test('an edit of a note that is still to be created changes that create, no update is queued', async () => {
    await queueCreateNote('work', 'a.md', 'one');
    await queueUpdate('work', 'a.md', 'two', null);
    await queueUpdate('work', 'a.md', 'three', null);
    const all = await ops();
    expect(all.map((o) => o.type)).toEqual(['create']);
    expect(await store.getNote('work', 'a.md')).toMatchObject({ content: 'three', dirty: true });
  });

  test('a create that was already tried takes a new operation id when its text changes', async () => {
    await queueCreateNote('work', 'a.md', 'one');
    const [first] = await ops();
    await store.updateOp(first.seq, { attempts: 2 });
    await queueUpdate('work', 'a.md', 'two', null);
    const [again] = await ops();
    expect(again.seq).toBe(first.seq);
    expect(again.opId).not.toBe(first.opId);
  });

  test('an edit while the create is being sent queues an update behind it', async () => {
    await queueCreateNote('work', 'a.md', 'one');
    const [first] = await ops();
    await store.updateOp(first.seq, { state: 'inflight' });
    await queueUpdate('work', 'a.md', 'two', null);
    expect((await ops()).map((o) => o.type)).toEqual(['create', 'update']);
  });
});

describe('renaming and moving a note', () => {
  test('a synced note: one rename operation with the original path and base sha; the copy follows', async () => {
    await seed('a.md');
    expect(await queueMoveNote('work', 'a.md', 'b.md')).toMatchObject({ queued: true, from: 'a.md', to: 'b.md' });
    const [op] = await ops();
    expect(op).toMatchObject({ type: 'rename', path: 'a.md', newPath: 'b.md', baseSha: 'sha-a.md', state: 'pending' });
    expect(await paths()).toEqual(['b.md']);
  });

  test('into another folder it is a move, and a note nobody read here has no base sha', async () => {
    await queueMoveNote('work', 'a.md', 'dir/a.md');
    const [op] = await ops();
    expect(op).toMatchObject({ type: 'move', path: 'a.md', newPath: 'dir/a.md' });
    expect('baseSha' in op).toBe(false);
  });

  test('a note that is still to be created just changes its path', async () => {
    await queueCreateNote('work', 'a.md', 'text');
    await queueMoveNote('work', 'a.md', 'dir/b.md');
    const all = await ops();
    expect(all).toHaveLength(1);
    expect(all[0]).toMatchObject({ type: 'create', path: 'dir/b.md', createOnly: true });
    expect(await store.getNote('work', 'dir/b.md')).toMatchObject({ content: 'text', dirty: true });
    expect(await getLocalDraft('work', 'dir/b.md')).not.toBeNull();
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
  });

  test('renaming again changes the pending rename, and back to the start it is gone', async () => {
    await seed('a.md');
    await queueMoveNote('work', 'a.md', 'b.md');
    await queueMoveNote('work', 'b.md', 'dir/c.md');
    expect(await ops()).toHaveLength(1);
    expect((await ops())[0]).toMatchObject({ type: 'move', path: 'a.md', newPath: 'dir/c.md' });
    await queueMoveNote('work', 'dir/c.md', 'a.md');
    expect(await ops()).toEqual([]);
    expect(await paths()).toEqual(['a.md']);
  });

  test('a pending edit follows the rename and is queued again behind it, keeping its base sha', async () => {
    await seed('a.md', { dirty: true, content: 'edited' });
    await queueUpdate('work', 'a.md', 'edited more', 'sha-a.md');
    const [edit] = await ops();
    await queueMoveNote('work', 'a.md', 'b.md');
    const all = await ops();
    expect(all.map((o) => [o.type, o.path, o.newPath])).toEqual([['rename', 'a.md', 'b.md'], ['update', 'b.md', undefined]]);
    expect(all[1]).toMatchObject({ opId: edit.opId, baseSha: 'sha-a.md', state: 'pending' });
    expect(all[0].seq).toBeLessThan(all[1].seq);
    expect(await getLocalDraft('work', 'b.md')).toMatchObject({ content: 'edited more' });
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
    // Renamed again: both change in place.
    await queueMoveNote('work', 'b.md', 'dir/c.md');
    expect((await ops()).map((o) => [o.type, o.path, o.newPath])).toEqual([['move', 'a.md', 'dir/c.md'], ['update', 'dir/c.md', undefined]]);
    // And back to the start: the rename is dropped, the edit is at its first path again.
    await queueMoveNote('work', 'dir/c.md', 'a.md');
    expect((await ops()).map((o) => [o.type, o.path])).toEqual([['update', 'a.md']]);
  });

  test('an edit that was tried before gets a new operation id when it moves behind the rename', async () => {
    await seed('a.md');
    await queueUpdate('work', 'a.md', 'edited', 'sha-a.md');
    const [edit] = await ops();
    await store.updateOp(edit.seq, { attempts: 1 });
    await queueMoveNote('work', 'a.md', 'b.md');
    expect((await ops()).find((o) => o.type === 'update').opId).not.toBe(edit.opId);
  });

  test('a rename that was tried before takes a new operation id when it changes', async () => {
    await seed('a.md');
    await queueMoveNote('work', 'a.md', 'b.md');
    const [first] = await ops();
    await store.updateOp(first.seq, { attempts: 3 });
    await queueMoveNote('work', 'b.md', 'c.md');
    const [again] = await ops();
    expect(again).toMatchObject({ seq: first.seq, newPath: 'c.md' });
    expect(again.opId).not.toBe(first.opId);
  });

  test('a name that is taken here is refused; a change being sent or needing attention is busy', async () => {
    await seed('a.md');
    await seed('b.md');
    await expect(queueMoveNote('work', 'a.md', 'b.md')).rejects.toMatchObject({ code: 'exists', status: 412 });
    await queueMoveNote('work', 'a.md', 'c.md');
    const [op] = await ops();
    await store.updateOp(op.seq, { state: 'inflight' });
    await expect(queueMoveNote('work', 'c.md', 'd.md')).rejects.toBeInstanceOf(StructureBusyError);
    await store.updateOp(op.seq, { state: 'failed' });
    await expect(queueMoveNote('work', 'c.md', 'd.md')).rejects.toMatchObject({ code: 'busy' });
    expect(await shape()).toEqual(['rename a.md c.md']);
  });

  test('an operation that went in flight after it was read stops the change as busy', async () => {
    await seed('a.md');
    await queueMoveNote('work', 'a.md', 'b.md');
    const [op] = await ops();
    const real = store.commit;
    store.commit = async (c) => {
      await store.updateOp(op.seq, { state: 'inflight' });
      return real(c);
    };
    await expect(queueMoveNote('work', 'b.md', 'c.md')).rejects.toBeInstanceOf(StructureBusyError);
    store.commit = real;
    expect((await ops())[0]).toMatchObject({ newPath: 'b.md', state: 'inflight' });
  });

  test('a path an earlier rename left is free again for a new note', async () => {
    await seed('a.md');
    await queueMoveNote('work', 'a.md', 'b.md');
    await queueCreateNote('work', 'a.md', 'fresh');
    await queueMoveNote('work', 'a.md', 'z.md');
    expect(await shape()).toEqual(['rename a.md b.md', 'create z.md']);
  });
});

describe('deleting a note', () => {
  test('a synced note goes from the local view at once; the delete keeps the version the user saw', async () => {
    await seed('a.md', { dirty: false });
    expect(await queueDeleteNote('work', 'a.md')).toEqual({ queued: true, cancelled: false });
    const [op] = await ops();
    expect(op).toMatchObject({ type: 'delete', path: 'a.md', baseSha: 'sha-a.md', state: 'pending' });
    expect(await paths()).toEqual([]);
  });

  test('the base sha comes from the caller when no copy is kept; a note nobody read is refused, not deleted blind', async () => {
    await queueDeleteNote('work', 'a.md', { baseSha: 'given' });
    await expect(queueDeleteNote('work', 'b.md')).rejects.toMatchObject({ code: 'unknown-version' });
    const all = await ops();
    expect(all).toHaveLength(1);
    expect(all[0].baseSha).toBe('given');
  });

  test('a folder cannot be moved into itself', async () => {
    await seed('docs/a.md');
    await expect(queueMoveFolder('work', 'docs', 'docs/inner')).rejects.toMatchObject({ code: 'into-itself' });
    expect(await ops()).toEqual([]);
  });

  test('creating a note and deleting it cancels both: nothing is sent', async () => {
    await queueCreateNote('work', 'a.md', 'x');
    expect(await queueDeleteNote('work', 'a.md')).toEqual({ queued: true, cancelled: true });
    expect(await ops()).toEqual([]);
    expect(await paths()).toEqual([]);
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
  });

  test('deleting a renamed note deletes it at its first path', async () => {
    await seed('a.md');
    await queueMoveNote('work', 'a.md', 'b.md');
    await queueDeleteNote('work', 'b.md');
    expect(await shape()).toEqual(['delete a.md']);
    expect((await ops())[0].baseSha).toBe('sha-a.md');
    expect(await paths()).toEqual([]);
  });

  test('deleting a note with a pending edit drops the edit and guards with the edit\'s base', async () => {
    await seed('a.md', { baseSha: 'newer-copy-sha' });
    await queueUpdate('work', 'a.md', 'edited', 'edit-base');
    await queueDeleteNote('work', 'a.md');
    expect(await shape()).toEqual(['delete a.md']);
    expect((await ops())[0].baseSha).toBe('edit-base');
    expect(await getLocalDraft('work', 'a.md')).toBeNull();
  });

  test('a rename of the same name elsewhere is left alone', async () => {
    await seed('a.md');
    await queueMoveNote('work', 'a.md', 'b.md');
    await queueCreateNote('work', 'a.md', 'fresh');
    await queueDeleteNote('work', 'a.md');
    expect(await shape()).toEqual(['rename a.md b.md']);
  });

  test('a change in flight is busy and queues nothing', async () => {
    await queueCreateNote('work', 'a.md', 'x');
    const [op] = await ops();
    await store.updateOp(op.seq, { state: 'inflight' });
    await expect(queueDeleteNote('work', 'a.md')).rejects.toBeInstanceOf(StructureBusyError);
    expect(await ops()).toHaveLength(1);
  });
});

describe('folders', () => {
  test('a synced folder: one rename operation; clean copies beneath follow', async () => {
    await seed('docs/a.md');
    await seed('other.md');
    await queueMoveFolder('work', 'docs', 'papers');
    expect(await shape()).toEqual(['rename docs papers folder']);
    expect(await paths()).toEqual(['other.md', 'papers/a.md']);
    await queueMoveFolder('work', 'papers', 'x/papers');
    expect(await shape()).toEqual(['move docs x/papers folder']);
    await queueMoveFolder('work', 'x/papers', 'docs');
    expect(await ops()).toEqual([]);
    expect(await paths()).toEqual(['docs/a.md', 'other.md']);
  });

  test('a folder with unsynced work beneath it cannot change before that is synced', async () => {
    await seed('docs/a.md');
    await queueUpdate('work', 'docs/a.md', 'edited', 'sha');
    await expect(queueMoveFolder('work', 'docs', 'papers')).rejects.toBeInstanceOf(StructureBlockedError);
    await expect(queueDeleteFolder('work', 'docs')).rejects.toMatchObject({ code: 'blocked' });
    expect(await shape()).toEqual(['update docs/a.md']);
    expect(await paths()).toEqual(['docs/a.md']);
  });

  test('a folder that is still to be created takes everything beneath it along when renamed', async () => {
    await queueCreateFolder('work', 'new');
    await queueCreateFolder('work', 'new/sub');
    await queueCreateNote('work', 'new/sub/a.md', 'a');
    await seed('moved-in.md');
    await queueMoveNote('work', 'moved-in.md', 'new/moved-in.md');
    await queueMoveFolder('work', 'new', 'renamed');
    expect(await shape()).toEqual([
      'create renamed folder', 'create renamed/sub folder', 'create renamed/sub/a.md', 'move moved-in.md renamed/moved-in.md',
    ]);
    expect(await paths()).toEqual(['renamed/moved-in.md', 'renamed/sub/a.md']);
    expect(await getLocalDraft('work', 'renamed/sub/a.md')).toMatchObject({ content: 'a' });
  });

  test('a folder rename is refused when its target is claimed, busy when something beneath is being sent', async () => {
    await queueCreateFolder('work', 'new');
    await queueCreateFolder('work', 'taken');
    await expect(queueMoveFolder('work', 'new', 'taken')).rejects.toMatchObject({ status: 409 });
    await queueCreateNote('work', 'new/a.md', 'a');
    const note = (await ops()).find((o) => o.path === 'new/a.md');
    await store.updateOp(note.seq, { state: 'inflight' });
    await expect(queueMoveFolder('work', 'new', 'newer')).rejects.toBeInstanceOf(StructureBusyError);
    await seed('docs/b.md');
    await queueMoveFolder('work', 'docs', 'papers');
    const [rename] = (await ops()).filter((o) => o.type === 'rename');
    await store.updateOp(rename.seq, { state: 'failed' });
    await expect(queueMoveFolder('work', 'papers', 'books')).rejects.toBeInstanceOf(StructureBusyError);
  });

  test('a folder rename that was tried before takes a new operation id when it changes', async () => {
    await queueMoveFolder('work', 'docs', 'papers');
    const [first] = await ops();
    await store.updateOp(first.seq, { attempts: 1 });
    await queueMoveFolder('work', 'papers', 'books');
    expect((await ops())[0].opId).not.toBe(first.opId);
  });

  test('deleting a synced folder is one operation and its local copies go', async () => {
    await seed('docs/a.md');
    await seed('keep.md');
    expect(await queueDeleteFolder('work', 'docs')).toEqual({ queued: true, cancelled: false });
    expect(await shape()).toEqual(['delete docs folder']);
    expect(await paths()).toEqual(['keep.md']);
  });

  test('deleting a folder that is still to be created cancels it and everything made in it', async () => {
    await queueCreateFolder('work', 'new');
    await queueCreateNote('work', 'new/a.md', 'a');
    await queueCreateFolder('work', 'new/sub');
    await queueCreateNote('work', 'keep.md', 'k');
    expect(await queueDeleteFolder('work', 'new')).toEqual({ queued: true, cancelled: true });
    expect(await shape()).toEqual(['create keep.md']);
    expect(await paths()).toEqual(['keep.md']);
    expect(await getLocalDraft('work', 'new/a.md')).toBeNull();
  });

  test('a note moved into a folder that is still to be created blocks deleting that folder', async () => {
    await seed('x.md');
    await queueCreateFolder('work', 'new');
    await queueMoveNote('work', 'x.md', 'new/x.md');
    await expect(queueDeleteFolder('work', 'new')).rejects.toBeInstanceOf(StructureBlockedError);
    expect(await ops()).toHaveLength(2);
  });

  test('a delete waiting beside the folder keeps it from being deleted too', async () => {
    await queueDeleteNote('work', 'docs/a.md', { baseSha: 's' });
    await expect(queueDeleteFolder('work', 'docs')).rejects.toBeInstanceOf(StructureBlockedError);
    const [op] = await ops();
    await store.updateOp(op.seq, { state: 'inflight' });
    await expect(queueDeleteFolder('work', 'docs')).rejects.toBeInstanceOf(StructureBusyError);
  });

  test('the errors are offline errors a caller can tell apart', () => {
    const errors = [new StructureExistsError('a.md', 412), new StructureBusyError(), new StructureBlockedError()];
    for (const e of errors) {
      expect(e).toBeInstanceOf(StructureError);
      expect(e).toBeInstanceOf(OfflineError);
    }
    expect(new StructureError('m', 'c').status).toBeUndefined();
  });
});

describe('the local tree', () => {
  const tree = () => ({
    name: '', path: '', isDir: true,
    children: [
      {
        name: 'docs', path: 'docs', isDir: true,
        children: [
          { name: 'a.md', path: 'docs/a.md', isDir: false },
          { name: 'sub', path: 'docs/sub', isDir: true, children: [{ name: 'deep.md', path: 'docs/sub/deep.md', isDir: false }] },
        ],
      },
      { name: 'b.md', path: 'b.md', isDir: false },
    ],
  });
  const names = (n) => (n.children || []).map((c) => (c.isDir ? `${c.path}/[${names(c)}]` : c.path)).join(',');
  const op = (o) => ({ slug: 'work', state: 'pending', createdAt: 5000, ...o });

  test('a created note appears, flagged unsynced, in order, and the server tree is not changed', () => {
    const t = tree();
    const out = applyOpsToTree(t, [op({ type: 'create', path: 'docs/Zed.md' }), op({ type: 'create', path: 'a-first.md' })]);
    expect(names(out)).toBe('docs/[docs/sub/[docs/sub/deep.md],docs/a.md,docs/Zed.md],a-first.md,b.md');
    const added = out.children[0].children[2];
    expect(added).toMatchObject({ name: 'Zed.md', isDir: false, unsynced: true, modTime: 5 });
    expect(names(t)).toBe('docs/[docs/a.md,docs/sub/[docs/sub/deep.md]],b.md');
  });

  test('a note created in a folder that does not exist yet brings that folder, unsynced', () => {
    const out = applyOpsToTree(tree(), [op({ type: 'create', path: 'new/deep/n.md' })]);
    expect(names(out)).toBe('docs/[docs/a.md,docs/sub/[docs/sub/deep.md]],new/[new/deep/[new/deep/n.md]],b.md');
    expect(out.children[1]).toMatchObject({ name: 'new', unsynced: true });
    expect(out.children[1].children[0]).toMatchObject({ name: 'deep', unsynced: true });
  });

  test('a note created in an empty notebook, whose root has no children list, appears (found by #161)', () => {
    const empty = { name: '', path: '', isDir: true }; // what the server sends for an empty vault
    const out = applyOpsToTree(empty, [op({ type: 'create', path: 'first.md' })]);
    expect(out.children.map((c) => c.path)).toEqual(['first.md']);
    expect(out.children[0]).toMatchObject({ unsynced: true });
  });

  test('a created folder appears; one that exists already is left as it is', () => {
    const out = applyOpsToTree(tree(), [op({ type: 'create', folder: true, path: 'docs' }), op({ type: 'create', folder: true, path: 'a/b' })]);
    expect(names(out)).toBe('a/[a/b/[]],docs/[docs/a.md,docs/sub/[docs/sub/deep.md]],b.md');
    expect(out.children.find((c) => c.name === 'docs').unsynced).toBeUndefined();
  });

  test('an edit flags its note; an edit of a note that is not there is ignored', () => {
    const out = applyOpsToTree(tree(), [op({ type: 'update', path: 'b.md' }), op({ type: 'update', path: 'nope.md' }), op({ type: 'update', path: 'docs/nope.md' })]);
    expect(out.children.find((c) => c.name === 'b.md').unsynced).toBe(true);
    expect(names(out)).toBe('docs/[docs/a.md,docs/sub/[docs/sub/deep.md]],b.md');
  });

  test('a renamed or moved note is shown at its new path, flagged', () => {
    const out = applyOpsToTree(tree(), [
      op({ type: 'rename', path: 'b.md', newPath: 'c.md' }),
      op({ type: 'move', path: 'docs/a.md', newPath: 'docs/sub/a.md' }),
      op({ type: 'move', path: 'missing.md', newPath: 'x.md' }),
    ]);
    expect(names(out)).toBe('docs/[docs/sub/[docs/sub/a.md,docs/sub/deep.md]],c.md');
    expect(out.children[1]).toMatchObject({ name: 'c.md', path: 'c.md', unsynced: true });
  });

  test('a moved folder takes its children along and a delete removes the item', () => {
    const out = applyOpsToTree(tree(), [
      op({ type: 'move', folder: true, path: 'docs/sub', newPath: 'moved/sub' }),
      op({ type: 'delete', path: 'b.md' }),
      op({ type: 'delete', path: 'ghost.md' }),
    ]);
    expect(names(out)).toBe('docs/[docs/a.md],moved/[moved/sub/[moved/sub/deep.md]]');
    const sub = out.children[1].children[0];
    expect(sub).toMatchObject({ name: 'sub', path: 'moved/sub', unsynced: true });
    expect(sub.children[0]).toMatchObject({ name: 'deep.md', path: 'moved/sub/deep.md' });
  });

  test('a note created over a path the tree already shows replaces it', () => {
    const out = applyOpsToTree(tree(), [op({ type: 'create', path: 'b.md' })]);
    expect(out.children.filter((c) => c.name === 'b.md')).toHaveLength(1);
    expect(out.children.find((c) => c.name === 'b.md').unsynced).toBe(true);
  });

  test('an operation of a kind the view does not know changes nothing', () => {
    expect(names(applyOpsToTree(tree(), [op({ type: 'frobnicate', path: 'b.md' })]))).toBe(names(tree()));
  });

  test('overlayTree applies what is queued for this notebook only', async () => {
    await queueCreateNote('work', 'n.md', 'x');
    const t = tree();
    expect(names(await overlayTree('work', t))).toContain('n.md');
    expect(await overlayTree('elsewhere', t)).toBe(t);
    expect(await overlayTree('work', null)).toBeNull();
  });

  test('overlayTree returns the tree itself when nothing is queued, there is no store or the store fails', async () => {
    const t = tree();
    expect(await overlayTree('work', t)).toBe(t);
    configureOfflineWrites({ getStore: async () => null, storage: memStorage({}), fetchEncryptionStatus: async () => ({}), log: quiet });
    expect(await overlayTree('work', t)).toBe(t);
    configureOfflineWrites({ getStore: async () => ({ listDirty: async () => [], listOutbox: async () => { throw new Error('closed'); } }), storage: memStorage({}), log: quiet });
    expect(await overlayTree('work', t)).toBe(t);
    expect(quiet.warn).toHaveBeenCalledWith('queued changes could not be applied to the tree', { error: 'Error' });
    configureOfflineWrites(null);
    expect(await overlayTree('work', t)).toBe(t);
  });

  test('mayHaveQueuedChanges is cheap: unknown after a new configuration, then true only for notebooks with changes', async () => {
    expect(mayHaveQueuedChanges('work')).toBe(true); // nothing read from this store yet
    await overlayTree('work', tree());
    expect(mayHaveQueuedChanges('work')).toBe(false);
    await queueCreateNote('work', 'n.md', 'x');
    expect(mayHaveQueuedChanges('work')).toBe(true);
    expect(mayHaveQueuedChanges('other')).toBe(false);
    for (const o of await ops()) await store.completeOp(o.seq);
    await overlayTree('work', tree());
    expect(mayHaveQueuedChanges('work')).toBe(false);
    configureOfflineWrites(null);
    expect(mayHaveQueuedChanges('work')).toBe(false);
  });

  test('an edit queued by queueUpdate marks its notebook as having changes to overlay (the unsynced mark, #155)', async () => {
    await overlayTree('work', tree());
    expect(mayHaveQueuedChanges('work')).toBe(false);
    await queueUpdate('work', 'a.md', 'edited', 's');
    expect(mayHaveQueuedChanges('work')).toBe(true);
    expect(mayHaveQueuedChanges('other')).toBe(false);
  });

  test('queued folder changes make a notebook worth asking about too', async () => {
    await overlayTree('work', tree());
    await queueCreateFolder('work', 'f');
    expect(mayHaveQueuedChanges('work')).toBe(true);
    for (const o of await ops()) await store.completeOp(o.seq);
    await overlayTree('work', tree());
    await queueDeleteFolder('work', 'docs');
    expect(mayHaveQueuedChanges('work')).toBe(true);
  });
});
