import { jest } from '@jest/globals';
import {
  UPLOAD_CHUNK_SIZE, uploadsURL, uploadJobURL, uploadChunked, uploadProgressText,
} from '../../lib/upload.js';

// Resumable chunked upload (#117). The tests drive uploadChunked()
// against an in-memory stand-in for the server's /n/{slug}/uploads
// routes that answers exactly like the real handlers (offset-fenced
// PATCH, 409 with the true offset, retry-safe complete), with faults
// queued per request to play out a flaky connection.

const SHA = 'a'.repeat(64);

function jsonRes(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => body,
  };
}

// File-like duck type (jsdom's Blob lacks .arrayBuffer()): slice()
// hands back the raw bytes so the fake server can reassemble them.
function fileOf(size, { name = 'movie.mp4', type = 'video/mp4' } = {}) {
  const bytes = new Uint8Array(size);
  for (let i = 0; i < size; i++) bytes[i] = (i * 7 + 3) % 251;
  return { name, size, type, bytes, slice: (a, b) => bytes.slice(a, b) };
}

function fakeServer({ maxChunkSize = 1 << 20 } = {}) {
  const uploads = new Map();
  const faults = [];
  const requests = [];
  let seq = 0;

  const handle = (method, url, init) => {
    const m = url.match(/^\/n\/work\/uploads(?:\/([^/]+))?(\/complete)?$/);
    if (!m) return jsonRes(404, { error: 'no such route' });
    const [, id, complete] = m;
    if (!id) {
      const req = JSON.parse(init.body);
      const newId = `up${++seq}`;
      uploads.set(newId, { ...req, data: [], done: false });
      return jsonRes(201, { id: newId, offset: 0, size: req.size, maxChunkSize });
    }
    const up = uploads.get(id);
    if (!up) return jsonRes(404, { error: 'upload not found' });
    if (complete) {
      const result = { id, sha: SHA, filename: up.filename, size: up.size, mime: up.mime };
      if (up.done) return jsonRes(200, { ...result, created: false });
      if (up.data.length !== up.size) {
        return jsonRes(409, { error: 'upload incomplete', offset: up.data.length, size: up.size });
      }
      up.done = true;
      up.sentSha = init.headers && init.headers['X-Content-SHA256'];
      return jsonRes(201, { ...result, created: true });
    }
    if (up.done) return jsonRes(404, { error: 'upload not found' });
    if (method === 'GET') return jsonRes(200, { id, offset: up.data.length, size: up.size });
    if (method === 'DELETE') {
      uploads.delete(id);
      return jsonRes(200, { deleted: true });
    }
    const offset = Number(init.headers['X-Noteroot-Offset']);
    if (offset !== up.data.length) {
      return jsonRes(409, { error: 'offset mismatch', offset: up.data.length });
    }
    up.data.push(...init.body);
    return jsonRes(200, { offset: up.data.length });
  };

  const fetchFn = jest.fn(async (url, init = {}) => {
    const method = init.method || 'GET';
    requests.push({ method, url, offset: init.headers && init.headers['X-Noteroot-Offset'] });
    const i = faults.findIndex((f) => f.method === method && f.match.test(url));
    if (i < 0) return handle(method, url, init);
    const [fault] = faults.splice(i, 1);
    // "lost": the request reaches the server, the answer never comes back.
    if (fault.kind === 'lost') handle(method, url, init);
    if (fault.kind === 'lost' || fault.kind === 'network') throw new TypeError('Failed to fetch');
    if (fault.run) fault.run();
    return jsonRes(fault.status, fault.body || { error: fault.error });
  });

  return {
    fetchFn,
    uploads,
    requests,
    /** Queue a fault for the next request matching method + URL pattern. */
    fail(method, match, fault, times = 1) {
      for (let i = 0; i < times; i++) faults.push({ method, match, ...fault });
    },
    count: (method, match = /./) => requests.filter((r) => r.method === method && match.test(r.url)).length,
    only: () => [...uploads.values()].find((u) => u.done),
  };
}

function memoryStorage(initial = {}) {
  const items = new Map(Object.entries(initial));
  return {
    items,
    getItem: (k) => (items.has(k) ? items.get(k) : null),
    setItem: (k, v) => items.set(k, String(v)),
    removeItem: (k) => items.delete(k),
  };
}

const CHUNK = /\/uploads\/[^/]+$/;
const COMPLETE = /\/complete$/;
const BEGIN = /\/uploads$/;
const KEY = `noteroot_upload_work_${SHA}`;

function setup(serverOpts) {
  const server = fakeServer(serverOpts);
  const sleep = jest.fn(async () => {});
  const storage = memoryStorage();
  return { server, sleep, storage, deps: { fetchFn: server.fetchFn, sleep, storage } };
}

describe('upload URLs', () => {
  test('uploadsURL encodes the notebook slug', () => {
    expect(uploadsURL('work')).toBe('/n/work/uploads');
    expect(uploadsURL('my nb')).toBe('/n/my%20nb/uploads');
  });

  test('uploadJobURL encodes the upload id', () => {
    expect(uploadJobURL('work', 'abc')).toBe('/n/work/uploads/abc');
    expect(uploadJobURL('work', 'a/b')).toBe('/n/work/uploads/a%2Fb');
  });

  test('chunks are 4 MiB, well under the 16 MiB the server accepts', () => {
    expect(UPLOAD_CHUNK_SIZE).toBe(4 * 1024 * 1024);
  });
});

describe('uploadProgressText', () => {
  test('shows how far the upload is as a whole percentage', () => {
    expect(uploadProgressText('a.mp4', 0, 300)).toBe('Uploading a.mp4… 0%');
    expect(uploadProgressText('a.mp4', 100, 300)).toBe('Uploading a.mp4… 33%');
    expect(uploadProgressText('a.mp4', 299, 300)).toBe('Uploading a.mp4… 99%');
    expect(uploadProgressText('a.mp4', 300, 300)).toBe('Uploading a.mp4… 100%');
  });

  test('never reports more than everything, or divides by nothing', () => {
    expect(uploadProgressText('a.mp4', 400, 300)).toBe('Uploading a.mp4… 100%');
    expect(uploadProgressText('a.mp4', 0, 0)).toBe('Uploading a.mp4… 0%');
  });
});

describe('uploadChunked', () => {
  test('sends the file in sequential chunks and returns the stored resource', async () => {
    const { server, deps } = setup();
    const file = fileOf(2500);
    const progress = [];
    const res = await uploadChunked('work', file, {
      sha: SHA, chunkSize: 1000, onProgress: (sent, total) => progress.push([sent, total]),
    }, deps);

    expect(res).toEqual({ id: 'up1', sha: SHA, filename: 'movie.mp4', size: 2500, mime: 'video/mp4', created: true });
    const up = server.only();
    expect(Uint8Array.from(up.data)).toEqual(file.bytes);
    expect(up.sentSha).toBe(SHA);
    expect(server.requests.filter((r) => r.method === 'PATCH').map((r) => r.offset)).toEqual(['0', '1000', '2000']);
    expect(progress).toEqual([[0, 2500], [1000, 2500], [2000, 2500], [2500, 2500]]);
  });

  test('begins with the file name, size and type as JSON', async () => {
    const { server, deps } = setup();
    await uploadChunked('work', fileOf(10, { name: 'notes.bin', type: '' }), { chunkSize: 10 }, deps);
    const [url, init] = server.fetchFn.mock.calls[0];
    expect(url).toBe('/n/work/uploads');
    expect(init.method).toBe('POST');
    expect(init.headers['Content-Type']).toBe('application/json');
    expect(JSON.parse(init.body)).toEqual({ filename: 'notes.bin', size: 10, mime: 'application/octet-stream' });
  });

  test('sends no checksum header when the hash is unknown', async () => {
    const { server, deps } = setup();
    await uploadChunked('work', fileOf(10), { chunkSize: 10 }, deps);
    const init = server.fetchFn.mock.calls.find(([url]) => COMPLETE.test(url))[1];
    expect(init.headers).toEqual({});
  });

  test('never sends more per request than the server allows', async () => {
    const { server, deps } = setup({ maxChunkSize: 400 });
    await uploadChunked('work', fileOf(1000), { chunkSize: 1000 }, deps);
    expect(server.requests.filter((r) => r.method === 'PATCH').map((r) => r.offset)).toEqual(['0', '400', '800']);
  });

  test('keeps its own chunk size when the server states no limit', async () => {
    const { server, deps } = setup({ maxChunkSize: 0 });
    await uploadChunked('work', fileOf(1000), { chunkSize: 600 }, deps);
    expect(server.requests.filter((r) => r.method === 'PATCH').map((r) => r.offset)).toEqual(['0', '600']);
  });

  test('a chunk that never arrived is sent again after a pause', async () => {
    const { server, sleep, deps } = setup();
    server.fail('PATCH', CHUNK, { kind: 'network' });
    const file = fileOf(2500);
    const res = await uploadChunked('work', file, { sha: SHA, chunkSize: 1000 }, deps);

    expect(res.created).toBe(true);
    expect(Uint8Array.from(server.only().data)).toEqual(file.bytes);
    expect(sleep).toHaveBeenCalledTimes(1);
    expect(sleep).toHaveBeenCalledWith(500);
    // Asked the server where it stands before sending anything again.
    expect(server.count('GET', CHUNK)).toBe(1);
    expect(server.requests.filter((r) => r.method === 'PATCH').map((r) => r.offset)).toEqual(['0', '0', '1000', '2000']);
  });

  test('a chunk that landed but whose answer was lost is not sent twice', async () => {
    const { server, deps } = setup();
    server.fail('PATCH', CHUNK, { kind: 'lost' });
    const file = fileOf(2500);
    await uploadChunked('work', file, { sha: SHA, chunkSize: 1000 }, deps);

    expect(Uint8Array.from(server.only().data)).toEqual(file.bytes);
    expect(server.requests.filter((r) => r.method === 'PATCH').map((r) => r.offset)).toEqual(['0', '1000', '2000']);
  });

  test('a server error on a chunk is retried', async () => {
    const { server, sleep, deps } = setup();
    server.fail('PATCH', CHUNK, { status: 503, error: 'notebook unavailable' });
    const res = await uploadChunked('work', fileOf(1500), { chunkSize: 1000 }, deps);
    expect(res.created).toBe(true);
    expect(sleep).toHaveBeenCalledTimes(1);
  });

  test('a stale offset is corrected from the 409 answer', async () => {
    const { server, deps } = setup();
    // Another tab already pushed the first 1000 bytes of this upload.
    server.fail('PATCH', CHUNK, {
      status: 409,
      body: { error: 'offset mismatch', offset: 1000 },
      run: () => server.uploads.get('up1').data.push(...fileOf(1000).bytes),
    });
    const file = fileOf(2500);
    await uploadChunked('work', file, { chunkSize: 1000 }, deps);
    expect(Uint8Array.from(server.only().data)).toEqual(file.bytes);
    expect(server.requests.filter((r) => r.method === 'PATCH').map((r) => r.offset)).toEqual(['0', '1000', '2000']);
  });

  test('gives up after too many failures in a row, backing off between them', async () => {
    const { server, sleep, storage, deps } = setup();
    server.fail('PATCH', CHUNK, { kind: 'network' }, 20);
    await expect(uploadChunked('work', fileOf(2500), { sha: SHA, chunkSize: 1000 }, deps))
      .rejects.toThrow('upload interrupted: Failed to fetch');
    expect(sleep.mock.calls.map(([ms]) => ms)).toEqual([500, 1000, 2000, 4000, 8000]);
    // The upload stays on the server and stays remembered, so picking
    // the same file again carries on instead of starting over.
    expect(storage.items.get(KEY)).toBe('up1');
    expect(server.count('DELETE')).toBe(0);
  });

  test('the pause between retries is capped', async () => {
    const { server, sleep, deps } = setup();
    server.fail('PATCH', CHUNK, { kind: 'network' }, 8);
    await uploadChunked('work', fileOf(1000), { chunkSize: 1000, maxRetries: 8 }, deps);
    expect(Math.max(...sleep.mock.calls.map(([ms]) => ms))).toBe(8000);
  });

  test('an abandoned upload that cannot be resumed is cancelled on the server', async () => {
    const { server, deps } = setup();
    server.fail('PATCH', CHUNK, { kind: 'network' }, 20);
    // No hash, so nothing to recognise the file by next time.
    await expect(uploadChunked('work', fileOf(2500), { chunkSize: 1000 }, deps)).rejects.toThrow('upload interrupted');
    expect(server.count('DELETE', CHUNK)).toBe(1);
    expect(server.uploads.size).toBe(0);
  });

  test('a failing cancel does not mask the upload error', async () => {
    const { server, deps } = setup();
    server.fail('PATCH', CHUNK, { kind: 'network' }, 20);
    server.fail('DELETE', CHUNK, { kind: 'network' });
    await expect(uploadChunked('work', fileOf(2500), { chunkSize: 1000 }, deps)).rejects.toThrow('upload interrupted');
  });

  test('progress resets the failure count', async () => {
    const { server, deps } = setup();
    // Two failures per chunk, three chunks: six in total, never more
    // than two in a row.
    const file = fileOf(3000);
    const realFetch = server.fetchFn.getMockImplementation();
    const failed = new Map();
    server.fetchFn.mockImplementation(async (url, init = {}) => {
      if (init.method === 'PATCH') {
        const off = init.headers['X-Noteroot-Offset'];
        const n = failed.get(off) || 0;
        if (n < 2) {
          failed.set(off, n + 1);
          throw new TypeError('Failed to fetch');
        }
      }
      return realFetch(url, init);
    });
    const res = await uploadChunked('work', file, { chunkSize: 1000, maxRetries: 2 }, deps);
    expect(res.created).toBe(true);
    expect(Uint8Array.from(server.only().data)).toEqual(file.bytes);
  });

  test('while offline it waits for the connection instead of using up retries', async () => {
    const { server, sleep, deps } = setup();
    server.fail('PATCH', CHUNK, { kind: 'network' }, 4);
    let online = false;
    const whenOnline = jest.fn(async () => {
      if (whenOnline.mock.calls.length === 4) online = true;
    });
    const res = await uploadChunked('work', fileOf(1500), { chunkSize: 1000, maxRetries: 1 }, {
      ...deps, isOnline: () => online, whenOnline,
    });
    expect(res.created).toBe(true);
    expect(whenOnline).toHaveBeenCalledTimes(4);
    expect(sleep).not.toHaveBeenCalled();
  });

  test('without a way to wait for the connection, being offline is retried like any failure', async () => {
    const { server, sleep, deps } = setup();
    server.fail('PATCH', CHUNK, { kind: 'network' }, 20);
    await expect(uploadChunked('work', fileOf(1000), { chunkSize: 1000, maxRetries: 2 }, {
      ...deps, isOnline: () => false,
    })).rejects.toThrow('upload interrupted');
    expect(sleep).toHaveBeenCalledTimes(2);
  });

  test('a refused upload fails at once with the server message', async () => {
    const { server, sleep, deps } = setup();
    server.fail('POST', BEGIN, { status: 413, error: 'file too large' });
    await expect(uploadChunked('work', fileOf(100), { sha: SHA }, deps)).rejects.toThrow('file too large');
    expect(server.fetchFn).toHaveBeenCalledTimes(1);
    expect(sleep).not.toHaveBeenCalled();
  });

  test('a refusal without a JSON body still reports the status', async () => {
    const { server, deps } = setup();
    server.fetchFn.mockImplementationOnce(async () => ({
      ok: false, status: 403, json: async () => { throw new SyntaxError('not json'); },
    }));
    await expect(uploadChunked('work', fileOf(100), {}, deps)).rejects.toThrow('upload failed (403)');
  });

  test('running out of quota part-way is final, but the upload is kept for later', async () => {
    const { server, sleep, storage, deps } = setup();
    server.fail('PATCH', CHUNK, { status: 507, error: 'storage quota exceeded' });
    await expect(uploadChunked('work', fileOf(2500), { sha: SHA, chunkSize: 1000 }, deps))
      .rejects.toThrow('storage quota exceeded');
    expect(sleep).not.toHaveBeenCalled();
    expect(server.count('PATCH')).toBe(1);
    expect(storage.items.get(KEY)).toBe('up1');
  });

  test('a checksum mismatch at the end fails and forgets the upload', async () => {
    const { server, storage, deps } = setup();
    server.fail('POST', COMPLETE, { status: 422, error: 'upload corrupted in transit: checksum mismatch, please retry' });
    await expect(uploadChunked('work', fileOf(1000), { sha: SHA, chunkSize: 1000 }, deps))
      .rejects.toThrow('upload corrupted in transit');
    expect(storage.items.has(KEY)).toBe(false);
    expect(server.count('POST', COMPLETE)).toBe(1);
  });

  test('an upload the server no longer has is started over', async () => {
    const { server, deps } = setup();
    server.fail('PATCH', CHUNK, { status: 404, error: 'upload not found', run: () => server.uploads.clear() });
    const file = fileOf(2500);
    const progress = [];
    const res = await uploadChunked('work', file, {
      sha: SHA, chunkSize: 1000, onProgress: (sent) => progress.push(sent),
    }, deps);
    expect(res.id).toBe('up2');
    expect(Uint8Array.from(server.only().data)).toEqual(file.bytes);
    expect(server.count('POST', BEGIN)).toBe(2);
    expect(progress).toEqual([0, 0, 1000, 2000, 2500]);
  });

  test('an upload that keeps vanishing is not restarted forever', async () => {
    const { server, deps } = setup();
    server.fail('PATCH', CHUNK, { status: 404, error: 'upload not found' }, 20);
    await expect(uploadChunked('work', fileOf(1000), { chunkSize: 1000 }, deps))
      .rejects.toThrow('upload interrupted: upload not found');
    expect(server.count('POST', BEGIN)).toBe(6);
  });

  test('a lost answer to complete is asked for again and reports the stored resource', async () => {
    const { server, deps } = setup();
    server.fail('POST', COMPLETE, { kind: 'lost' });
    const res = await uploadChunked('work', fileOf(1000), { sha: SHA, chunkSize: 1000 }, deps);
    expect(res).toMatchObject({ sha: SHA, created: false });
    expect(server.count('POST', COMPLETE)).toBe(2);
    expect(server.count('PATCH')).toBe(1);
  });

  test('complete answering "incomplete" sends the missing bytes', async () => {
    const { server, deps } = setup();
    const file = fileOf(2000);
    // The server lost the tail of the staged data behind our back.
    server.fail('POST', COMPLETE, {
      status: 409,
      body: { error: 'upload incomplete', offset: 1000, size: 2000 },
      run: () => { server.uploads.get('up1').data.length = 1000; },
    });
    const res = await uploadChunked('work', file, { chunkSize: 1000 }, deps);
    expect(res.created).toBe(true);
    expect(Uint8Array.from(server.only().data)).toEqual(file.bytes);
    expect(server.requests.filter((r) => r.method === 'PATCH').map((r) => r.offset)).toEqual(['0', '1000', '1000']);
  });

  describe('resuming after the page went away', () => {
    test('remembers the upload under the notebook and file hash until it is stored', async () => {
      const { server, storage, deps } = setup();
      const seen = [];
      await uploadChunked('work', fileOf(2000), {
        sha: SHA, chunkSize: 1000, onProgress: () => seen.push(storage.items.get(KEY)),
      }, deps);
      expect(seen).toEqual(['up1', 'up1', 'up1']);
      expect(storage.items.has(KEY)).toBe(false);
      expect(server.only()).toBeTruthy();
    });

    test('picking the same file again continues from what the server already has', async () => {
      const { server, storage, deps } = setup();
      const file = fileOf(2500);
      // The first attempt gets one chunk through, then the connection
      // dies for good and the page is closed.
      await expect(uploadChunked('work', file, {
        sha: SHA,
        chunkSize: 1000,
        maxRetries: 0,
        onProgress: (sent) => { if (sent === 1000) server.fail('PATCH', CHUNK, { kind: 'network' }); },
      }, deps)).rejects.toThrow('upload interrupted');
      expect(server.uploads.get('up1').data.length).toBe(1000);
      server.requests.length = 0;

      const progress = [];
      const res = await uploadChunked('work', file, {
        sha: SHA, chunkSize: 1000, onProgress: (sent) => progress.push(sent),
      }, deps);

      expect(res).toMatchObject({ id: 'up1', created: true });
      expect(Uint8Array.from(server.only().data)).toEqual(file.bytes);
      expect(server.count('POST', BEGIN)).toBe(0);
      expect(server.requests.filter((r) => r.method === 'PATCH').map((r) => r.offset)).toEqual(['1000', '2000']);
      expect(progress).toEqual([1000, 2000, 2500]);
      expect(storage.items.has(KEY)).toBe(false);
    });

    test('a remembered upload the server has dropped starts a new one', async () => {
      const { server, deps } = setup();
      const storage = memoryStorage({ [KEY]: 'gone' });
      const res = await uploadChunked('work', fileOf(1000), { sha: SHA, chunkSize: 1000 }, { ...deps, storage });
      expect(res).toMatchObject({ id: 'up1', created: true });
      expect(server.requests[0]).toMatchObject({ method: 'GET', url: '/n/work/uploads/gone' });
      expect(storage.items.has(KEY)).toBe(false);
    });

    test('uploads without a hash are not remembered', async () => {
      const { storage, deps } = setup();
      const setItem = jest.spyOn(storage, 'setItem');
      await uploadChunked('work', fileOf(1000), { chunkSize: 1000 }, deps);
      expect(setItem).not.toHaveBeenCalled();
    });

    test('storage that refuses to work does not break the upload', async () => {
      const { deps } = setup();
      const broken = {
        getItem: () => { throw new Error('denied'); },
        setItem: () => { throw new Error('quota'); },
        removeItem: () => { throw new Error('denied'); },
      };
      const res = await uploadChunked('work', fileOf(1000), { sha: SHA, chunkSize: 1000 }, { ...deps, storage: broken });
      expect(res.created).toBe(true);
    });

    test('works with no storage at all', async () => {
      const { deps } = setup();
      const res = await uploadChunked('work', fileOf(1000), { sha: SHA, chunkSize: 1000 }, { ...deps, storage: null });
      expect(res.created).toBe(true);
    });
  });

  describe('defaults', () => {
    const origFetch = globalThis.fetch;
    afterEach(() => {
      globalThis.fetch = origFetch;
      localStorage.clear();
      jest.useRealTimers();
    });

    test('uses fetch, localStorage and a real timer when nothing is injected', async () => {
      const server = fakeServer();
      globalThis.fetch = server.fetchFn;
      server.fail('PATCH', CHUNK, { kind: 'network' });
      server.fail('POST', COMPLETE, { status: 507, error: 'storage quota exceeded' });
      jest.useFakeTimers();

      const pending = uploadChunked('work', fileOf(100), { sha: SHA });
      const settled = pending.catch((e) => e);
      await jest.advanceTimersByTimeAsync(500);
      const err = await settled;

      expect(err.message).toBe('storage quota exceeded');
      expect(server.count('PATCH')).toBe(2);
      expect(localStorage.getItem(KEY)).toBe('up1');
    });

    test('needs nothing but a notebook and a file', async () => {
      const server = fakeServer({ maxChunkSize: 16 << 20 });
      globalThis.fetch = server.fetchFn;
      const res = await uploadChunked('work', fileOf(100));
      expect(res).toMatchObject({ size: 100, created: true });
      expect(server.count('PATCH')).toBe(1);
      expect(localStorage.length).toBe(0);
    });
  });
});
