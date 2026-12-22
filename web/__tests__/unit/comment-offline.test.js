/**
 * Adding a comment offline (#363): the comment note is created first and the link written second, in
 * that order in the sync queue, which the sync engine replays in seq order.
 */
import { jest } from '@jest/globals';
import { IDBFactory } from 'fake-indexeddb';
import { openOfflineStore } from '../../lib/offline-store.js';
import { setOnline } from '../../lib/offline.js';
import { resetExclusions } from '../../lib/offline-policy.js';
import { configureOfflineWrites, PLAIN_MARKER_KEY } from '../../lib/offline-writes.js';
import * as notesApi from '../../lib/notes-api.js';
import { registerCommentActions } from '../../lib/comment-ui.js';
import { mintId } from '../../lib/frontmatter.js';

const ID = mintId({ now: 1700000000000, random: () => new Uint8Array(10).fill(7) });
let store;

beforeEach(async () => {
  resetExclusions();
  setOnline(false);
  store = await openOfflineStore({ indexedDB: new IDBFactory(), storage: null, log: { debug() {}, warn() {} } });
  const m = new Map([[PLAIN_MARKER_KEY, JSON.stringify(['work'])]]);
  configureOfflineWrites({
    getStore: async () => store,
    storage: { getItem: (k) => m.get(k) ?? null, setItem: (k, v) => m.set(k, String(v)), removeItem: (k) => m.delete(k) },
    fetchEncryptionStatus: async () => ({ enabled: false }),
    log: { debug: jest.fn(), warn: jest.fn() },
  });
});
afterEach(() => {
  setOnline(true);
  configureOfflineWrites(null);
  store.close();
});

test('the comment note create is queued before the link update', async () => {
  const specs = [];
  registerCommentActions({ addAction: (s) => specs.push(s) }, {
    api: { createNote: (s, p, t) => notesApi.createNote(s, p, t), listComments: async () => [], lockStatus: async () => ({ locked: false }) },
    toast: jest.fn(),
    dialog: jest.fn(),
  });
  const comment = specs[0];
  const info = {
    sl: '0-0', rendered: 'plain words', skip: Array(11).fill(false), link: Array(11).fill(false), selStart: 0, selEnd: 5,
  };
  const ctx = { slug: 'work', path: 'dir/note.md', sha: 'v1' };
  const given = { id: ID, body: 'my comment' };
  const plan = comment.plan('plain words\n', info, given);
  expect(plan.ok).toBe(true);

  // what the highlight popover does: beforeSave (create the note), then the save of the planned text
  await comment.beforeSave(given, plan, ctx);
  const saved = await notesApi.saveNote(ctx.slug, ctx.path, plan.text, { baseSha: ctx.sha });
  expect(saved.queued).toBe(true);

  const ops = await store.listOutbox();
  expect(ops.map((o) => [o.type, o.path])).toEqual([
    ['create', `dir/_comments/${ID}.md`],
    ['update', 'dir/note.md'],
  ]);
  expect(ops[0].seq).toBeLessThan(ops[1].seq);
  expect(ops[0].createOnly).toBe(true);
  expect(ops[1].baseSha).toBe('v1');
});
