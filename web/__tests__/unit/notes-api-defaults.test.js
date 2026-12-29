/**
 * notes-api.js: omitted optional arguments (the option objects and the
 * global-fetch fallback) and the odd server replies around them (#332).
 */
import { jest } from '@jest/globals';
import {
  setFolderPref, putSidebarHidden, restoreTrashFolder, exportSelection,
  exportNotebookReady, uploadImportArchive, completeImportJob,
  importNotebookResumable, importForeignArchive,
  lockStatus, unlock, relock, getHistory, flushGit,
} from '../../lib/notes-api.js';
import { setOnline } from '../../lib/offline.js';

afterEach(() => setOnline(true));

function reply(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    statusText: '',
    headers: { get: () => '' },
    json: async () => { if (body === undefined) throw new Error('no body'); return body; },
    blob: async () => new Blob(['zip']),
    clone() { return this; },
  };
}

function mockFetch(responses) {
  const calls = [];
  const f = jest.fn(async (url, init) => {
    calls.push({ url, init });
    return responses.shift() ?? reply(200, {});
  });
  f.calls = calls;
  return f;
}

// Installs `f` as the global fetch for one test, for the functions that
// default their fetch argument to it.
function withGlobalFetch(f) {
  const real = globalThis.fetch;
  globalThis.fetch = f;
  return () => { globalThis.fetch = real; };
}

function fakeFile(size, name) {
  return { size, name, slice: (start, end) => ({ start, end: Math.min(end, size) }) };
}

test('setFolderPref without options sends empty emoji and color (clears the pref)', async () => {
  const f = mockFetch([reply(200, {})]);
  await setFolderPref('nb', 'a/b', undefined, f);
  expect(f.calls[0].url).toBe('/n/nb/folder-prefs');
  expect(f.calls[0].init.method).toBe('PUT');
  expect(JSON.parse(f.calls[0].init.body)).toEqual({ path: 'a/b', emoji: '', color: '' });
});

test('putSidebarHidden returns an empty list when the server answers without one', async () => {
  const f = mockFetch([reply(200, { hidden: 'tags' })]);
  expect(await putSidebarHidden(['tags'], f)).toEqual([]);
});

test('restoreTrashFolder without options restores with no query', async () => {
  const f = mockFetch([reply(200, {})]);
  await restoreTrashFolder('nb', undefined, f);
  expect(f.calls[0].url).toBe('/n/nb/trash/restore-folder');
  expect(f.calls[0].init.method).toBe('POST');
});

test('exportSelection without options asks for the notes only and returns the blob', async () => {
  const f = mockFetch([reply(200, {})]);
  const restore = withGlobalFetch(f);
  try {
    const blob = await exportSelection('nb', ['a.md', 'b/c.md']);
    expect(f.calls[0].url).toBe('/n/nb/export/selection?path=a.md&path=b%2Fc.md');
    expect(blob.size).toBe(3);
  } finally { restore(); }
});

describe('export job polling', () => {
  test('exportNotebookReady with only a slug uses the global fetch and returns once the job is done', async () => {
    const f = mockFetch([reply(202, { id: 'j1' }), reply(200, { status: 'done', size: 7 })]);
    const restore = withGlobalFetch(f);
    try {
      expect(await exportNotebookReady('nb')).toEqual({
        id: 'j1', url: '/n/nb/export/jobs/j1/download', size: 7, skipped: 0, historyOmitted: false,
      });
      expect(f).toHaveBeenCalledTimes(2);
    } finally { restore(); }
  });

  test('a failed build without a message rejects with a generic one', async () => {
    const f = mockFetch([reply(202, { id: 'j1' }), reply(200, { status: 'error' })]);
    await expect(exportNotebookReady('nb', f, { intervalMs: 1 })).rejects.toThrow('export failed');
  });
});

describe('import upload', () => {
  test('a 409 whose body has no offset restarts the chunk from offset 0', async () => {
    const f = mockFetch([
      reply(201, { id: 'job' }),
      reply(409, {}),
      reply(200, { offset: 4 }),
    ]);
    expect(await uploadImportArchive('nb', fakeFile(4), { chunkSize: 10 }, f)).toBe('job');
    expect(f.calls[1].init.headers['X-Noteroot-Offset']).toBe('0');
    expect(f.calls[2].init.headers['X-Noteroot-Offset']).toBe('0');
  });

  test('uploadImportArchive with only slug and file uses the global fetch and one chunk', async () => {
    const f = mockFetch([reply(201, { id: 'job' }), reply(200, { offset: 3 })]);
    const restore = withGlobalFetch(f);
    try {
      expect(await uploadImportArchive('nb', fakeFile(3))).toBe('job');
      expect(f.calls[1].init.method).toBe('PATCH');
      expect(f.calls[1].init.body).toEqual({ start: 0, end: 3 });
    } finally { restore(); }
  });

  test('completeImportJob without options applies the import (no dry run)', async () => {
    const f = mockFetch([reply(200, { dryRun: false })]);
    await completeImportJob('nb', 'job', undefined, f);
    expect(f.calls[0].url).toBe('/n/nb/import/jobs/job/complete');
    expect(f.calls[0].init.method).toBe('POST');
  });

  test('importNotebookResumable with only slug and file uploads then applies, via the global fetch', async () => {
    const f = mockFetch([
      reply(201, { id: 'job' }),
      reply(200, { offset: 2 }),
      reply(200, { dryRun: false, entries: [] }),
    ]);
    const restore = withGlobalFetch(f);
    try {
      expect(await importNotebookResumable('nb', fakeFile(2))).toEqual({ dryRun: false, entries: [] });
      expect(f.calls[2].url).toBe('/n/nb/import/jobs/job/complete');
    } finally { restore(); }
  });
});

test('importForeignArchive sends an empty name for a file without one', async () => {
  const f = mockFetch([reply(200, {})]);
  await importForeignArchive('nb', {}, undefined, f);
  expect(f.calls[0].url).toBe('/n/nb/import/archive?name=');
});

describe('content lock defaults', () => {
  test('lockStatus with only a slug asks for the whole notebook, with no query', async () => {
    const f = mockFetch([reply(200, {})]);
    await lockStatus('nb', undefined, undefined, f);
    expect(f.calls[0].url).toBe('/n/nb/contentlock');
  });

  test('unlock without a kind sends an empty kind', async () => {
    const f = mockFetch([reply(200, {})]);
    await unlock('nb', 'a.md', 'pw', undefined, f);
    expect(JSON.parse(f.calls[0].init.body)).toEqual({ path: 'a.md', kind: '', password: 'pw' });
  });

  test('relock without a kind sends an empty kind and returns the reply', async () => {
    const f = mockFetch([reply(200, { locked: true })]);
    expect(await relock('nb', 'a.md', undefined, f)).toEqual({ locked: true });
    expect(JSON.parse(f.calls[0].init.body)).toEqual({ path: 'a.md', kind: '' });
  });
});

describe('getHistory', () => {
  test('defaults to the first 50 entries: only the path is sent', async () => {
    const f = mockFetch([reply(200, [])]);
    await getHistory('nb', 'a b.md', undefined, f);
    expect(f.calls[0].url).toBe('/n/nb/note/history?path=a+b.md');
    expect(f.calls[0].init.method).toBe('GET');
  });

  test('an explicit limit of 50 is also left out', async () => {
    const f = mockFetch([reply(200, [])]);
    await getHistory('nb', 'a.md', { limit: 50 }, f);
    expect(f.calls[0].url).toBe('/n/nb/note/history?path=a.md');
  });

  test('a different limit and a before cursor are sent', async () => {
    const f = mockFetch([reply(200, [])]);
    await getHistory('nb', 'a.md', { limit: 10, before: 'abc123' }, f);
    expect(f.calls[0].url).toBe('/n/nb/note/history?path=a.md&limit=10&before=abc123');
  });
});

test('flushGit posts to the notebook flush route and tolerates the empty 204 body', async () => {
  const f = mockFetch([reply(204, undefined)]);
  await expect(flushGit('nb x', f)).resolves.toEqual({});
  expect(f.calls[0].url).toBe('/n/nb%20x/git/flush');
  expect(f.calls[0].init.method).toBe('POST');
});
