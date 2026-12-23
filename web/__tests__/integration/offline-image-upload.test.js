/**
 * Integration test for #157: an image added offline sits sealed in the real
 * IndexedDB store, and the real sync engine sends it through the real chunked
 * upload code against a fake server. A connection cut mid-way keeps the upload
 * id in the sealed operation; the next run asks the server for its offset and
 * continues there, and only after the upload is the note edit sent, holding the
 * final link and no placeholder.
 */
import { jest } from '@jest/globals';
import { webcrypto, createHash } from 'node:crypto';
import { IDBFactory } from 'fake-indexeddb';
import { createDeviceCodec } from '../../lib/device-codec.js';
import { openOfflineStore } from '../../lib/offline-store.js';
import { createSyncEngine } from '../../lib/sync-engine.js';
import { placeholderFor } from '../../lib/offline-attach.js';
import { createClock } from '../mocks/fake-tabs.js';

const MIB = 1024 * 1024;
const quiet = { debug() {}, info() {}, warn() {}, error() {} };

const reply = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  headers: { get: () => null },
  json: async () => body,
});

test('a cut upload resumes at the server offset, then the note edit goes with the final link', async () => {
  const bytes = new Uint8Array(4 * MIB + 10).map((_, i) => (i * 31 + 7) % 251);
  const sha = createHash('sha256').update(bytes).digest('hex');

  const idb = new IDBFactory();
  const codec = await createDeviceCodec({ indexedDB: new IDBFactory(), crypto: webcrypto });
  const store = await openOfflineStore({ indexedDB: idb, codec, storage: null, log: quiet });

  // The offline side: the image is kept, its placeholder is in the note, the edit is queued.
  await store.enqueueUpload({ slug: 'nb', path: 'a.md', sha, name: 'big.png', mime: 'image/png', bytes: bytes.buffer });
  await store.enqueue({ type: 'update', slug: 'nb', path: 'a.md', baseSha: 's0' }, {
    note: { path: 'a.md', fields: { content: `text ${placeholderFor('big.png', sha)}`, dirty: true, baseSha: 's0' } },
  });

  // The fake server: chunked uploads with an offset, a connection that dies twice on the second chunk.
  const server = { received: 0, begins: 0, patchOffsets: [], failPatches: 0, completes: 0 };
  const realFetch = globalThis.fetch;
  globalThis.fetch = jest.fn(async (url, init = {}) => {
    const u = String(url);
    const method = init.method || 'GET';
    if (u.endsWith('/resources/presign')) return reply(200, { direct: true });
    if (method === 'POST' && u === '/n/nb/uploads') {
      server.begins += 1;
      return reply(201, { id: 'up1', offset: 0, maxChunkSize: 2 * MIB });
    }
    if (u === '/n/nb/uploads/up1' && method === 'GET') return reply(200, { id: 'up1', offset: server.received });
    if (u === '/n/nb/uploads/up1' && method === 'PATCH') {
      server.patchOffsets.push(Number(init.headers['X-Noteroot-Offset']));
      if (server.received >= 2 * MIB && server.failPatches > 0) {
        server.failPatches -= 1;
        throw new TypeError('Failed to fetch');
      }
      server.received += init.body.size;
      return reply(200, { offset: server.received });
    }
    if (u === '/n/nb/uploads/up1/complete') {
      server.completes += 1;
      return reply(201, { id: 'up1', sha, size: bytes.length, created: true });
    }
    throw new Error(`unexpected request ${method} ${u}`);
  });
  server.failPatches = 2;

  const clock = createClock();
  const sent = [];
  const engine = createSyncEngine({
    getStore: async () => store,
    send: async (op, content) => { sent.push({ content, uploaded: server.completes }); return { sha: 'new' }; },
    fetchRemote: async () => ({ text: 'remote', sha: 'r' }),
    isOnline: () => true,
    whenOnline: () => new Promise(() => {}),
    onOfflineChange: () => () => {},
    locks: null,
    createChannel: () => null,
    target: new EventTarget(),
    now: clock.now,
    setTimer: clock.setTimer,
    random: () => 0,
    log: quiet,
  });

  try {
    // First run: the transfer is cut. The id of the upload is kept in the operation.
    await engine.replayNow();
    let ops = await store.listOutbox();
    const upload = ops.find((o) => o.type === 'upload');
    expect(upload).toMatchObject({ state: 'pending', attempts: 1, uploadId: 'up1', lastError: { kind: 'network' } });
    expect(sent).toEqual([]); // the edit does not go before its image
    expect(server.begins).toBe(1);
    expect(server.received).toBe(2 * MIB);

    // Later: forced run. It asks where the server is and continues from there.
    server.failPatches = 0;
    server.patchOffsets.length = 0;
    await engine.replayNow();
    expect(server.begins).toBe(1); // not started over
    expect(server.patchOffsets[0]).toBe(2 * MIB);
    expect(server.received).toBe(bytes.length);
    expect(server.completes).toBe(1);

    ops = await store.listOutbox();
    expect(ops).toEqual([]);
    expect(sent).toHaveLength(1);
    expect(sent[0].uploaded).toBe(1);
    expect(sent[0].content).toBe(`text ![big.png](/n/nb/resources/${sha})`);
    expect(sent[0].content).not.toContain('nr-upload:');
    expect(await store.blobStats()).toEqual({ count: 0, bytes: 0 });
    expect((await store.listBlobs('nb'))[0]).toMatchObject({ sha, state: 'done' });
  } finally {
    globalThis.fetch = realFetch;
    engine.destroy();
    store.close();
  }
}, 20000);
