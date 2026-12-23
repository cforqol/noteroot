/**
 * Replaying a queued image (#157): `uploadBlob`, and the errors and abort
 * support `uploadChunked` and `presignUpload` gained for it.
 */
import { jest } from '@jest/globals';
import { uploadBlob, uploadChunked, presignUpload, UPLOAD_CHUNK_SIZE } from '../../lib/upload.js';

const FILE_BYTES = new Uint8Array([1, 2, 3, 4, 5, 6, 7, 8]);
let FILE_SHA;
const hex = (buf) => [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, '0')).join('');

// jsdom's File lacks arrayBuffer() and slice() that return bytes: a duck type like the other upload tests.
function fileOf(size = FILE_BYTES.length, { name = 'cat.png', type = 'image/png' } = {}) {
  const bytes = size === FILE_BYTES.length ? FILE_BYTES : new Uint8Array(size).map((_, i) => (i * 7 + 3) % 251);
  return { name, size, type, bytes, arrayBuffer: async () => bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.length), slice: (a, b) => bytes.slice(a, b) };
}

function res(status, body, headers = {}) {
  return {
    ok: status >= 200 && status < 300,
    status,
    headers: { get: (k) => headers[k] ?? null },
    json: async () => {
      if (body === undefined) throw new Error('not json');
      return body;
    },
  };
}

function memoryStorage(initial = {}) {
  const items = new Map(Object.entries(initial));
  return { items, getItem: (k) => (items.has(k) ? items.get(k) : null), setItem: (k, v) => items.set(k, String(v)), removeItem: (k) => items.delete(k) };
}

beforeAll(async () => {
  FILE_SHA = hex(await crypto.subtle.digest('SHA-256', FILE_BYTES));
});

describe('uploadChunked errors carry the status for the sync engine', () => {
  const deps = (fetchFn) => ({ fetchFn, sleep: async () => {}, storage: memoryStorage() });

  test.each([[413, 'file too large'], [415, 'type not allowed'], [507, 'storage quota exceeded'], [423, 'locked']])('a refusal %i keeps its status', async (status, error) => {
    const fetchFn = async () => res(status, { error });
    const e = await uploadChunked('work', fileOf(), {}, deps(fetchFn)).catch((x) => x);
    expect(e.message).toBe(error);
    expect(e.status).toBe(status);
  });

  test('a busy server that never recovers gives its status and Retry-After', async () => {
    const fetchFn = async () => res(503, { error: 'busy' }, { 'Retry-After': '7' });
    const e = await uploadChunked('work', fileOf(), { maxRetries: 1 }, deps(fetchFn)).catch((x) => x);
    expect(e.message).toBe('upload interrupted: busy');
    expect(e.status).toBe(503);
    expect(e.retryAfter).toBe('7');
  });

  test('a dead connection has no status (it reads as a network error)', async () => {
    const fetchFn = async () => { throw new TypeError('Failed to fetch'); };
    const e = await uploadChunked('work', fileOf(), { maxRetries: 1 }, deps(fetchFn)).catch((x) => x);
    expect(e.message).toBe('upload interrupted: Failed to fetch');
    expect(e).toBeInstanceOf(TypeError);
    expect(e.status).toBeUndefined();
    expect(e.retryAfter).toBeUndefined();
  });

  test('a response without headers still works', async () => {
    const fetchFn = async () => ({ ok: false, status: 400, json: async () => ({ error: 'bad' }) });
    const e = await uploadChunked('work', fileOf(), {}, deps(fetchFn)).catch((x) => x);
    expect(e.status).toBe(400);
  });

  test('an aborted signal ends the upload before another request, and is handed to every request', async () => {
    const ctrl = new AbortController();
    const seen = [];
    const fetchFn = jest.fn(async (url, init) => {
      seen.push(init.signal);
      ctrl.abort();
      return res(201, { id: 'u1', offset: 0, maxChunkSize: 100 });
    });
    const e = await uploadChunked('work', fileOf(), { signal: ctrl.signal }, deps(fetchFn)).catch((x) => x);
    expect(e.name).toBe('AbortError');
    expect(seen[0]).toBe(ctrl.signal);
    expect(fetchFn).toHaveBeenCalledTimes(1);
  });
});

describe('presignUpload refusals carry the status', () => {
  test('the status of a policy rejection is returned with the message', async () => {
    const r = await presignUpload('work', fileOf(), { fetchFn: async () => res(415, { error: 'unsupported media type' }) });
    expect(r).toEqual({ mode: 'error', error: 'unsupported media type', status: 415 });
  });

  test('a failed S3 PUT or confirm throws with the status', async () => {
    const presign = res(200, { direct: false, uploadURL: 'https://s3.example/x', sha: FILE_SHA, entryID: 'e1' });
    const e = await presignUpload('work', fileOf(), { fetchFn: async () => presign, putFn: async () => res(403) }).catch((x) => x);
    expect(e.status).toBe(403);
    const f = await presignUpload('work', fileOf(), {
      fetchFn: async (url) => (url.endsWith('/presign') ? presign : res(500, { error: 'nope' })),
      putFn: async () => res(200),
    }).catch((x) => x);
    expect(f.status).toBe(500);
  });
});

describe('uploadBlob', () => {
  const presignDirect = () => res(200, { direct: true });

  function server(routes) {
    const calls = [];
    const fetchFn = jest.fn(async (url, init = {}) => {
      calls.push({ url, init });
      for (const [match, answer] of routes) if (match.test(url)) return typeof answer === 'function' ? answer(url, init) : answer;
      throw new Error(`unexpected ${url}`);
    });
    return { fetchFn, calls };
  }

  test('an image the server has already is not sent: presign says it exists', async () => {
    const s = server([[/presign$/, res(200, { exists: true, sha: FILE_SHA })]]);
    const out = await uploadBlob('work', fileOf(), { sha: FILE_SHA }, { fetchFn: s.fetchFn });
    expect(out).toEqual({ sha: FILE_SHA, filename: 'cat.png', mime: 'image/png', created: false });
    expect(s.calls).toHaveLength(1);
  });

  test('a small image goes up in one request with its checksum and the signal', async () => {
    const ctrl = new AbortController();
    const s = server([
      [/presign$/, presignDirect()],
      [/resources\?filename=cat\.png$/, res(201, { sha: FILE_SHA, created: true })],
    ]);
    const out = await uploadBlob('work', fileOf(), { sha: FILE_SHA, signal: ctrl.signal }, { fetchFn: s.fetchFn });
    expect(out).toEqual({ sha: FILE_SHA, created: true });
    const post = s.calls[1];
    expect(post.init.method).toBe('POST');
    expect(post.init.headers).toEqual({ 'Content-Type': 'image/png', 'X-Content-SHA256': FILE_SHA });
    expect(post.init.signal).toBe(ctrl.signal);
    expect(s.calls[0].init.signal).toBe(ctrl.signal);
  });

  test('a type-less file is sent as octet-stream, and no signal is added when there is none', async () => {
    const s = server([[/presign$/, presignDirect()], [/resources\?/, res(200, { sha: FILE_SHA })]]);
    await uploadBlob('work', fileOf(8, { type: '' }), { sha: FILE_SHA }, { fetchFn: s.fetchFn });
    expect(s.calls[1].init.headers['Content-Type']).toBe('application/octet-stream');
    expect('signal' in s.calls[1].init).toBe(false);
  });

  test.each([[413, 'too large'], [415, 'bad type'], [507, 'quota'], [423, 'locked'], [400, 'bad']])('a refusal %i has its status and message', async (status, error) => {
    const s = server([[/presign$/, presignDirect()], [/resources\?/, res(status, { error })]]);
    const e = await uploadBlob('work', fileOf(), { sha: FILE_SHA }, { fetchFn: s.fetchFn }).catch((x) => x);
    expect(e).toMatchObject({ message: error, status });
  });

  test('a refusal without a JSON body falls back to the status, with Retry-After', async () => {
    const s = server([[/presign$/, presignDirect()], [/resources\?/, res(429, undefined, { 'Retry-After': '30' })]]);
    const e = await uploadBlob('work', fileOf(), { sha: FILE_SHA }, { fetchFn: s.fetchFn }).catch((x) => x);
    expect(e).toMatchObject({ message: 'upload failed (429)', status: 429, retryAfter: '30' });
  });

  test('a refusal whose JSON has no message falls back to the status too', async () => {
    const s = server([[/presign$/, presignDirect()], [/resources\?/, res(413, {})]]);
    const e = await uploadBlob('work', fileOf(), { sha: FILE_SHA }, { fetchFn: s.fetchFn }).catch((x) => x);
    expect(e).toMatchObject({ message: 'upload failed (413)', status: 413 });
  });

  test('a presign refusal is an error with its status', async () => {
    const s = server([[/presign$/, res(507, { error: 'notebook is full' })]]);
    const e = await uploadBlob('work', fileOf(), { sha: FILE_SHA }, { fetchFn: s.fetchFn }).catch((x) => x);
    expect(e).toMatchObject({ message: 'notebook is full', status: 507 });
  });

  test('an answer for other bytes than were queued fails as a checksum mismatch (422)', async () => {
    const s = server([[/presign$/, presignDirect()], [/resources\?/, res(201, { sha: 'f'.repeat(64) })]]);
    const e = await uploadBlob('work', fileOf(), { sha: FILE_SHA }, { fetchFn: s.fetchFn }).catch((x) => x);
    expect(e.status).toBe(422);
    expect(e.message).toMatch(/checksum/);
  });

  test('a lost connection is a plain network error (no status)', async () => {
    const fetchFn = async (url) => {
      if (url.endsWith('/presign')) return presignDirect();
      throw new TypeError('Failed to fetch');
    };
    const e = await uploadBlob('work', fileOf(), { sha: FILE_SHA }, { fetchFn }).catch((x) => x);
    expect(e).toBeInstanceOf(TypeError);
    expect(e.status).toBeUndefined();
  });

  test('an S3 deployment: the direct PUT and the confirm are used, and the result checked', async () => {
    const s = server([
      [/presign$/, res(200, { direct: false, uploadURL: 'https://s3.example/obj', sha: FILE_SHA, entryID: 'e1' })],
      [/confirm$/, res(200, { ok: true })],
    ]);
    const putFn = jest.fn(async () => res(200));
    const out = await uploadBlob('work', fileOf(), { sha: FILE_SHA, signal: new AbortController().signal }, { fetchFn: s.fetchFn, putFn });
    expect(out).toMatchObject({ sha: FILE_SHA, created: true });
    expect(putFn.mock.calls[0][1].signal).toBeDefined();
    const plain = jest.fn(async () => res(200));
    await uploadBlob('work', fileOf(), { sha: FILE_SHA }, { fetchFn: s.fetchFn, putFn: plain });
    expect('signal' in plain.mock.calls[0][1]).toBe(false);
  });

  test('the S3 PUT uses the page fetch when none is injected', async () => {
    const orig = globalThis.fetch;
    const urls = [];
    globalThis.fetch = async (url) => {
      urls.push(String(url));
      return res(200, { direct: false, uploadURL: 'https://s3.example/obj', sha: FILE_SHA, entryID: 'e1' });
    };
    try {
      await uploadBlob('work', fileOf(), { sha: FILE_SHA });
    } finally {
      globalThis.fetch = orig;
    }
    expect(urls).toContain('https://s3.example/obj');
  });

  test('without injected fetch it uses the page fetch', async () => {
    const orig = globalThis.fetch;
    globalThis.fetch = async () => res(200, { exists: true, sha: FILE_SHA });
    try {
      expect((await uploadBlob('work', fileOf(), { sha: FILE_SHA })).created).toBe(false);
    } finally {
      globalThis.fetch = orig;
    }
  });

  test('a big image goes up in chunks with a single retry, the upload id kept through the storage adapter, and progress', async () => {
    const size = UPLOAD_CHUNK_SIZE + 10;
    const file = fileOf(size);
    const sha = hex(await crypto.subtle.digest('SHA-256', file.bytes));
    const storage = memoryStorage({ [`noteroot_upload_work_${sha}`]: 'up9' });
    const progress = [];
    let patches = 0;
    const fetchFn = async (url, init = {}) => {
      if (url.endsWith('/presign')) return presignDirect();
      if (url === '/n/work/uploads/up9' && !init.method) return res(200, { offset: UPLOAD_CHUNK_SIZE });
      if (init.method === 'PATCH') {
        patches += 1;
        expect(init.headers['X-Noteroot-Offset']).toBe(String(UPLOAD_CHUNK_SIZE));
        return res(200, { offset: size });
      }
      if (url.endsWith('/complete')) return res(201, { sha, created: true });
      throw new Error(`unexpected ${url}`);
    };
    const out = await uploadBlob('work', file, { sha, onProgress: (a, b) => progress.push([a, b]) }, { fetchFn, storage, sleep: async () => {} });
    expect(out).toMatchObject({ sha, created: true });
    expect(patches).toBe(1);
    expect(progress[0]).toEqual([UPLOAD_CHUNK_SIZE, size]);
    expect(storage.items.size).toBe(0); // cleared once stored
  });

  test('a big image whose connection dies ends the attempt at once (the engine retries it later) and keeps its id', async () => {
    const size = UPLOAD_CHUNK_SIZE + 10;
    const file = fileOf(size);
    const sha = 'a'.repeat(64);
    const storage = memoryStorage();
    let n = 0;
    const fetchFn = async (url, init = {}) => {
      if (url.endsWith('/presign')) return presignDirect();
      n += 1;
      if (init.method === 'POST' && url.endsWith('/uploads')) return res(201, { id: 'up1', offset: 0, maxChunkSize: UPLOAD_CHUNK_SIZE });
      throw new TypeError('Failed to fetch');
    };
    const e = await uploadBlob('work', file, { sha }, { fetchFn, storage, sleep: async () => {} }).catch((x) => x);
    expect(e.message).toMatch(/upload interrupted/);
    expect(e.status).toBeUndefined();
    expect(storage.items.get(`noteroot_upload_work_${sha}`)).toBe('up1');
    expect(n).toBeLessThan(8);
  });
});
