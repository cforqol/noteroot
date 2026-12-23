/**
 * Replaying queued image uploads (#157, ADR 0013): uploads go before the note
 * edits that hold their placeholder, a note never leaves with a placeholder in
 * it, a cut upload resumes, refusals become `failed` with a reason code, and
 * stop() aborts the transfer. The store is the in-memory stand-in.
 */
import { jest } from '@jest/globals';
import {
  createSyncEngine, classifyFailure, ATTACHMENT_RESOLVED_EVENT, REPLAY_FINISHED_EVENT,
} from '../../lib/sync-engine.js';
import { IMAGE_HELD_EVENT } from '../../lib/offline-writes.js';
import { createClock, createMemStore, flush } from '../mocks/fake-tabs.js';

const SHA = 'a'.repeat(64);
const SHA2 = 'b'.repeat(64);
const BYTES = new Uint8Array([1, 2, 3]);
let SHA_OF_BYTES;
const hex = (buf) => [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, '0')).join('');
const httpError = (status, extra = {}) => Object.assign(new Error(`http ${status}`), { status, ...extra });
const token = (sha = SHA_OF_BYTES) => `![cat.png](nr-upload:${sha})`;

beforeAll(async () => {
  SHA_OF_BYTES = hex(await crypto.subtle.digest('SHA-256', BYTES));
});

let opN = 0;
const uploadOp = (extra = {}) => ({ opId: `up-${++opN}`, type: 'upload', path: 'a.md', blobId: 'b1', sha: SHA_OF_BYTES, name: 'cat.png', size: 3, ...extra });
const updateOp = (path, extra = {}) => ({ opId: `op-${++opN}`, type: 'update', path, baseSha: 's0', ...extra });
const image = (extra = {}) => ({ sha: SHA_OF_BYTES, name: 'cat.png', mime: 'image/png', size: 3, bytes: BYTES.buffer.slice(0), ...extra });

function setup({ ops, notes, blobs = [image()], uploadFile, send, online = true, realUpload = false } = {}) {
  const store = createMemStore({ ops, notes, blobs });
  const clock = createClock();
  let isOn = online;
  const target = new EventTarget();
  const events = [];
  const resolved = [];
  target.addEventListener(REPLAY_FINISHED_EVENT, (e) => events.push(e.detail));
  target.addEventListener(ATTACHMENT_RESOLVED_EVENT, (e) => resolved.push(e.detail));
  const sent = [];
  const uploads = [];
  const lg = { debug: jest.fn(), info: jest.fn(), warn: jest.fn(), error: jest.fn() };
  const engine = createSyncEngine({
    getStore: async () => store,
    send: async (o, content) => { sent.push({ path: o.path, content }); return (send || (async () => ({ sha: 'new-sha' })))(o, content); },
    create: async (o, content) => { sent.push({ path: o.path, content, create: true }); return { sha: 'new-sha', id: 'ULID' }; },
    uploadFile: realUpload ? undefined : async (slug, file, opts, deps) => {
      uploads.push({ slug, name: file.name, type: file.type, size: file.size, sha: opts.sha, deps });
      return (uploadFile || (async () => ({ sha: opts.sha, created: true })))(slug, file, opts, deps);
    },
    makeFile: realUpload ? undefined : (bytes, name, type) => new File([bytes], name, { type }),
    fetchRemote: async () => ({ text: 'remote', sha: 'remote-sha' }),
    createCopy: async () => ({ sha: 'copy' }),
    isOnline: () => isOn,
    whenOnline: () => new Promise(() => {}),
    onOfflineChange: () => () => {},
    locks: null,
    createChannel: () => null,
    target,
    now: clock.now,
    setTimer: clock.setTimer,
    random: () => 0,
    newId: () => `id-${Math.random().toString(36).slice(2, 10)}`,
    log: lg,
  });
  return { engine, store, sent, uploads, events, resolved, log: lg, clock, target, setOnline: (v) => { isOn = v; } };
}

const run = async (ctx) => {
  await ctx.engine.replayNow();
  await flush();
};

describe('classifyFailure for uploads', () => {
  test('507 (the server is out of space) is not retried by itself', () => {
    expect(classifyFailure(httpError(507))).toBe('failed');
    expect(classifyFailure(httpError(503))).toBe('transient');
  });
});

describe('order: the upload goes before the note edit that holds it', () => {
  test('an edit queued before the image was dropped (lower seq) is sent after the upload, with the final link', async () => {
    const ctx = setup({
      ops: [updateOp('a.md'), uploadOp()],
      notes: { 'nb/a.md': { content: `before ${token()}`, dirty: true } },
    });
    // The upload completing is what rewrites the copy; the mem store does that like the real one.
    await run(ctx);
    expect(ctx.uploads).toHaveLength(1);
    expect(ctx.store.calls.indexOf('completeUpload')).toBeGreaterThan(-1);
    expect(ctx.sent).toEqual([{ path: 'a.md', content: `before ![cat.png](/n/nb/resources/${SHA_OF_BYTES})` }]);
    expect(ctx.store.outbox).toEqual([]);
    expect(ctx.resolved).toEqual([{ slug: 'nb', sha: SHA_OF_BYTES }]);
    expect(ctx.uploads[0]).toMatchObject({ slug: 'nb', name: 'cat.png', type: 'image/png', size: 3, sha: SHA_OF_BYTES });
  });

  test('the same holds for a new note', async () => {
    const ctx = setup({
      ops: [{ opId: 'c1', type: 'create', path: 'n.md' }, uploadOp({ path: 'n.md' })],
      notes: { 'nb/n.md': { content: `x ${token()}`, dirty: true } },
    });
    await run(ctx);
    expect(ctx.sent[0]).toMatchObject({ path: 'n.md', create: true, content: `x ![cat.png](/n/nb/resources/${SHA_OF_BYTES})` });
  });

  test('no token ever appears in a sent body: a done image whose copy still holds the token is substituted at send time', async () => {
    const ctx = setup({
      ops: [updateOp('a.md')],
      notes: { 'nb/a.md': { content: `late ${token()} again ${token()}`, dirty: true, baseSha: 's0' } },
      blobs: [image({ state: 'done', bytes: undefined })],
    });
    await run(ctx);
    expect(ctx.sent).toHaveLength(1);
    expect(ctx.sent[0].content).not.toContain('nr-upload:');
    expect(ctx.sent[0].content).toBe(`late ![cat.png](/n/nb/resources/${SHA_OF_BYTES}) again ![cat.png](/n/nb/resources/${SHA_OF_BYTES})`);
    expect(ctx.store.completed.replaces).toBe(`late ${token()} again ${token()}`);
  });

  test('an edit without a placeholder is sent as before, with no extra lookups', async () => {
    const ctx = setup({ ops: [updateOp('a.md')], notes: { 'nb/a.md': { content: 'plain', dirty: true } } });
    await run(ctx);
    expect(ctx.sent).toEqual([{ path: 'a.md', content: 'plain' }]);
    expect(ctx.store.completed.replaces).toBeUndefined();
  });
});

describe('the gate holds a note back', () => {
  test('a note whose image is still queued waits without using an attempt, while other notes go on', async () => {
    const ctx = setup({
      ops: [updateOp('a.md'), updateOp('b.md')],
      notes: { 'nb/a.md': { content: token(), dirty: true }, 'nb/b.md': { content: 'fine', dirty: true } },
    });
    await run(ctx);
    expect(ctx.sent.map((s) => s.path)).toEqual(['b.md']);
    const a = ctx.store.outbox.find((o) => o.path === 'a.md');
    expect(a).toMatchObject({ state: 'pending', attempts: 0, lastError: { kind: 'waiting-upload' } });
    expect(ctx.events.at(-1).outcome).toBe('drained');
  });

  test('a token with no image record is plain text: the edit is sent as it is, never failed (SEC-1.4)', async () => {
    const ctx = setup({
      ops: [updateOp('a.md')],
      notes: { 'nb/a.md': { content: `how to write nr-upload:${SHA2} literally`, dirty: true } },
      blobs: [],
    });
    await run(ctx);
    expect(ctx.sent).toEqual([{ path: 'a.md', content: `how to write nr-upload:${SHA2} literally` }]);
    expect(ctx.store.outbox).toEqual([]);
  });

  test('a literal token next to an image still queued: the edit waits for the image, the literal stays untouched', async () => {
    const ctx = setup({
      ops: [updateOp('a.md')],
      notes: { 'nb/a.md': { content: `${token()} nr-upload:${SHA2}`, dirty: true } },
    });
    await run(ctx);
    expect(ctx.sent).toEqual([]);
    expect(ctx.store.outbox[0]).toMatchObject({ state: 'pending', lastError: { kind: 'waiting-upload' } });
  });

  test('a literal token next to an uploaded image: only the image is resolved', async () => {
    const ctx = setup({
      ops: [updateOp('a.md')],
      notes: { 'nb/a.md': { content: `${token()} nr-upload:${SHA2}`, dirty: true } },
      blobs: [image({ state: 'done', bytes: undefined })],
    });
    await run(ctx);
    expect(ctx.sent[0].content).toBe(`![cat.png](/n/nb/resources/${SHA_OF_BYTES}) nr-upload:${SHA2}`);
  });

  test('a failed upload holds the edit of its note (the upload is blocked, so is the note)', async () => {
    const ctx = setup({
      ops: [uploadOp({ state: 'failed', lastError: { kind: 'http', status: 413, reason: 'too-large' } }), updateOp('a.md')],
      notes: { 'nb/a.md': { content: token(), dirty: true } },
    });
    await run(ctx);
    expect(ctx.uploads).toEqual([]);
    expect(ctx.sent).toEqual([]);
    expect(ctx.store.outbox.map((o) => o.state)).toEqual(['failed', 'pending']);
  });
});

describe('what an upload needs', () => {
  test('a missing image record fails the upload with local-missing', async () => {
    const ctx = setup({ ops: [uploadOp({ blobId: 'zzz' })], notes: { 'nb/a.md': { content: token() } } });
    await run(ctx);
    expect(ctx.store.outbox[0]).toMatchObject({ state: 'failed', lastError: { kind: 'local-missing' } });
    expect(ctx.uploads).toEqual([]);
  });

  test('an image whose bytes are gone fails with local-missing', async () => {
    const ctx = setup({ ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } }, blobs: [image({ bytes: undefined })] });
    await run(ctx);
    expect(ctx.store.outbox[0].lastError.kind).toBe('local-missing');
  });

  test('an image that cannot be decrypted fails with local-corrupt; other errors end the run', async () => {
    const ctx = setup({ ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } } });
    ctx.store.blobFailure = Object.assign(new Error('x'), { name: 'UndecryptableError' });
    await run(ctx);
    expect(ctx.store.outbox[0]).toMatchObject({ state: 'failed', lastError: { kind: 'local-corrupt' } });
    const other = setup({ ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } } });
    other.store.blobFailure = new Error('disk');
    await run(other);
    expect(other.events.at(-1).outcome).toBe('failure');
  });

  test('bytes that no longer hash to the queued sha fail with local-corrupt and nothing is sent', async () => {
    const ctx = setup({ ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } }, blobs: [image({ bytes: new Uint8Array([9, 9]).buffer })] });
    await run(ctx);
    expect(ctx.store.outbox[0]).toMatchObject({ state: 'failed', lastError: { kind: 'local-corrupt' } });
    expect(ctx.uploads).toEqual([]);
  });

  test('an image no note holds any more (placeholder deleted) is dropped without sending a byte, once it is not brand new', async () => {
    const ctx = setup({
      ops: [uploadOp()], notes: { 'nb/a.md': { content: 'the image was deleted again' } },
      blobs: [image({ createdAt: 0 })],
    });
    await run(ctx);
    expect(ctx.uploads).toEqual([]);
    expect(ctx.store.calls).toContain('discardOp');
    expect(ctx.store.outbox).toEqual([]);
    expect(ctx.events.at(-1)).toMatchObject({ outcome: 'drained', sent: 0 });
  });

  test('an image op that is gone when it is dropped ends the run as cleared', async () => {
    const ctx = setup({ ops: [uploadOp()], notes: { 'nb/a.md': { content: 'no image here' } }, blobs: [image({ createdAt: 0 })] });
    ctx.store.discardOp = async () => null;
    await run(ctx);
    expect(ctx.events.at(-1).outcome).toBe('cleared');
  });

  test('a brand-new image whose note text is not saved yet is still uploaded', async () => {
    const ctx = setup({
      ops: [uploadOp()], notes: { 'nb/a.md': { content: 'autosave has not run yet' } },
      blobs: [image({ createdAt: 1_000_000 })], // the clock of the setup starts there
    });
    await run(ctx);
    expect(ctx.uploads).toHaveLength(1);
  });
});

describe('refusals and retries', () => {
  test.each([
    [413, 'too-large'], [415, 'type'], [507, 'quota'], [422, 'checksum'], [423, 'locked'], [400, 'rejected'],
  ])('a %i makes the upload failed with the reason code %s, the placeholder stays and the note waits', async (status, reason) => {
    const ctx = setup({
      ops: [uploadOp(), updateOp('a.md')],
      notes: { 'nb/a.md': { content: `x ${token()}`, dirty: true } },
      uploadFile: async () => { throw httpError(status, { message: 'a server text that is never kept' }); },
    });
    await run(ctx);
    const up = ctx.store.outbox.find((o) => o.type === 'upload');
    expect(up).toMatchObject({ state: 'failed', lastError: { kind: 'http', status, reason } });
    expect(JSON.stringify(up.lastError)).not.toContain('never kept');
    expect(ctx.sent).toEqual([]);
    expect(ctx.store.copies.get('nb/a.md').content).toBe(`x ${token()}`);
    expect(ctx.store.images[0].state).toBe('queued');
  });

  test('another refusal keeps just its status', async () => {
    const ctx = setup({ ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } }, uploadFile: async () => { throw httpError(403); } });
    await run(ctx);
    expect(ctx.store.outbox[0].lastError).toEqual({ kind: 'http', status: 403 });
  });

  test('a busy server (503, Retry-After) backs off and other notes go on', async () => {
    const ctx = setup({
      ops: [uploadOp(), updateOp('b.md')],
      notes: { 'nb/a.md': { content: token() }, 'nb/b.md': { content: 'fine', dirty: true } },
      uploadFile: async () => { throw httpError(503, { retryAfter: '30' }); },
    });
    await run(ctx);
    const up = ctx.store.outbox[0];
    expect(up).toMatchObject({ state: 'pending', attempts: 1, lastError: { kind: 'transient', status: 503 } });
    expect(up.nextAttemptAt).toBeGreaterThanOrEqual(ctx.clock.now() + 30000);
    expect(ctx.sent.map((s) => s.path)).toEqual(['b.md']);
  });

  test('a lost connection ends the run, the upload stays pending with its upload id', async () => {
    let storage;
    const ctx = setup({
      ops: [uploadOp(), updateOp('b.md')],
      notes: { 'nb/a.md': { content: token() }, 'nb/b.md': { content: 'fine', dirty: true } },
      uploadFile: async (_s, _f, _o, deps) => {
        storage = deps.storage;
        deps.storage.setItem('k', 'up-42');
        throw new TypeError('Failed to fetch');
      },
    });
    await run(ctx);
    expect(storage).toBeDefined();
    expect(ctx.store.outbox[0]).toMatchObject({ state: 'pending', attempts: 1, uploadId: 'up-42', lastError: { kind: 'network' } });
    expect(ctx.sent).toEqual([]);
    expect(ctx.events.at(-1).outcome).toBe('network');
  });

  test('the next run hands the kept upload id back so the transfer resumes at the server offset', async () => {
    let seen;
    const ctx = setup({
      ops: [uploadOp({ uploadId: 'up-42' })],
      notes: { 'nb/a.md': { content: token() } },
      uploadFile: async (_s, _f, opts, deps) => {
        seen = deps.storage.getItem('noteroot_upload_nb_x');
        opts.onProgress(1, 2);
        deps.storage.removeItem('noteroot_upload_nb_x');
        return { sha: opts.sha };
      },
    });
    await run(ctx);
    expect(seen).toBe('up-42');
    expect(ctx.store.outbox).toEqual([]);
    expect(ctx.store.images[0].state).toBe('done');
  });

  test('a storage adapter that has no id yet answers null; a failed write is only logged', async () => {
    const ctx = setup({
      ops: [uploadOp()],
      notes: { 'nb/a.md': { content: token() } },
      uploadFile: async (_s, _f, opts, deps) => {
        expect(deps.storage.getItem('k')).toBeNull();
        const real = ctx.store.updateOp;
        ctx.store.updateOp = async () => { throw new Error('store closed'); };
        deps.storage.setItem('k', 'x');
        await flush();
        ctx.store.updateOp = real;
        return { sha: opts.sha };
      },
    });
    await run(ctx);
    expect(ctx.log.warn).toHaveBeenCalledWith(expect.stringMatching(/upload id/), expect.anything());
    expect(ctx.store.outbox).toEqual([]);
  });

  test('the server answering with another sha for the bytes fails the upload (checksum)', async () => {
    const ctx = setup({
      ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } },
      uploadFile: async () => { throw httpError(422, { message: 'checksum mismatch' }); },
    });
    await run(ctx);
    expect(ctx.store.outbox[0].lastError.reason).toBe('checksum');
  });

  test('a sign-in redirect leaves the upload as it was and halts', async () => {
    const ctx = setup({
      ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } },
      uploadFile: async () => { throw httpError(401); },
    });
    await run(ctx);
    expect(ctx.store.outbox[0].state).toBe('pending');
    expect(ctx.engine.getState().state).toBe('needs-sign-in');
  });

  test('progress is reported by whole percent while it uploads and cleared after', async () => {
    const seen = [];
    let ctxRef;
    const ctx = setup({
      ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } },
      uploadFile: async (_s, _f, opts) => {
        opts.onProgress(1, 4);
        seen.push(ctxRef.engine.getState().progress);
        opts.onProgress(1, 4); // same percent: no new state
        opts.onProgress(2, 4);
        seen.push(ctxRef.engine.getState().progress);
        opts.onProgress(0, 0);
        return { sha: opts.sha };
      },
    });
    ctxRef = ctx;
    await run(ctx);
    expect(seen).toEqual([{ seq: 1, pct: 25 }, { seq: 1, pct: 50 }]);
    expect(ctx.engine.getState().progress).toBeNull();
  });
});

describe('without injected collaborators', () => {
  test('the image goes to the notebook through the page fetch, as a File of the stored bytes', async () => {
    const orig = globalThis.fetch;
    const calls = [];
    globalThis.fetch = async (url, init = {}) => {
      calls.push({ url: String(url), method: init.method, type: init.headers?.['Content-Type'], sha: init.headers?.['X-Content-SHA256'] });
      const ok = (status, body) => ({ ok: true, status, headers: { get: () => null }, json: async () => body });
      return String(url).endsWith('/presign') ? ok(200, { direct: true }) : ok(201, { sha: SHA_OF_BYTES, created: true });
    };
    try {
      const ctx = setup({ ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } }, realUpload: true });
      await run(ctx);
      expect(ctx.store.outbox).toEqual([]);
    } finally {
      globalThis.fetch = orig;
    }
    expect(calls.at(-1)).toEqual({ url: '/n/nb/resources?filename=cat.png', method: 'POST', type: 'image/png', sha: SHA_OF_BYTES });
  });
});

describe('stop()', () => {
  test('aborts the transfer in flight; the upload stays pending and nothing is counted as a failure', async () => {
    let signal;
    let release;
    const ctx = setup({
      ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } },
      uploadFile: (_s, _f, opts) => new Promise((_, reject) => {
        signal = opts.signal;
        release = () => reject(new DOMException('aborted', 'AbortError'));
        signal.addEventListener('abort', release);
      }),
    });
    const running = ctx.engine.replayNow();
    for (let i = 0; i < 1000 && !signal; i += 1) await new Promise((r) => setTimeout(r, 5)); // hashing is real
    expect(signal.aborted).toBe(false);
    const stopped = ctx.engine.stop();
    expect(signal.aborted).toBe(true);
    await stopped;
    await running;
    expect(ctx.store.outbox[0]).toMatchObject({ state: 'pending', attempts: 0 });
  });

  test('stop() with nothing in flight just stops', async () => {
    const ctx = setup({ ops: [] });
    await expect(ctx.engine.stop()).resolves.toBeUndefined();
  });

  test('an upload prepared when stop() arrives never leaves', async () => {
    const ctx = setup({ ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } } });
    const real = ctx.store.updateOp;
    let stopping;
    ctx.store.updateOp = async (...a) => {
      const r = await real(...a);
      if (a[1].state === 'inflight' && !stopping) stopping = ctx.engine.stop();
      return r;
    };
    await run(ctx);
    await stopping;
    expect(ctx.uploads).toEqual([]);
    expect(ctx.store.outbox[0].state).toBe('pending');
  });

  test('the store cleared during the upload leaves nothing to complete', async () => {
    const ctx = setup({
      ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } },
      uploadFile: async (_s, _f, opts) => { ctx.store.clearAll(); return { sha: opts.sha }; },
    });
    await run(ctx);
    expect(ctx.events.at(-1).outcome).toBe('cleared');
    expect(ctx.resolved).toEqual([]);
  });

  test('an upload op that vanished before it was marked in flight is cleared', async () => {
    const ctx = setup({ ops: [uploadOp()], notes: { 'nb/a.md': { content: token() } } });
    const real = ctx.store.updateOp;
    ctx.store.updateOp = async (...a) => (a[1].state === 'inflight' ? null : real(...a));
    await run(ctx);
    expect(ctx.events.at(-1).outcome).toBe('cleared');
  });
});

// #157 review r2 (SEC-2.3): a save that was queued only because its text holds an image token
// must not wait for a timer; the notes api announces it and the engine sends it when online.
describe('a save held back for an image wakes the engine', () => {
  const held = (ctx) => ctx.target.dispatchEvent(new CustomEvent(IMAGE_HELD_EVENT));

  test('online: the queued edit is sent with the final link', async () => {
    const ctx = setup({
      ops: [updateOp('a.md')],
      notes: { 'nb/a.md': { content: `late ${token()}`, dirty: true, baseSha: 's0' } },
      blobs: [image({ state: 'done', bytes: undefined })],
    });
    held(ctx);
    await flush();
    expect(ctx.sent).toEqual([{ path: 'a.md', content: `late ![cat.png](/n/nb/resources/${SHA_OF_BYTES})` }]);
  });

  test('offline it waits for the connection, and a destroyed engine ignores it', async () => {
    const off = setup({ ops: [updateOp('a.md')], notes: { 'nb/a.md': { content: 'x', dirty: true } }, online: false });
    held(off);
    await flush();
    expect(off.sent).toEqual([]);
    const gone = setup({ ops: [updateOp('a.md')], notes: { 'nb/a.md': { content: 'x', dirty: true } } });
    gone.engine.destroy();
    held(gone);
    await flush();
    expect(gone.sent).toEqual([]);
  });
});
