/**
 * Integration test for #117: attaching a file larger than one upload
 * chunk goes through the resumable /n/{slug}/uploads routes instead of
 * the single-request upload, and the save-state line follows it.
 *
 * jsdom's File has no arrayBuffer(), so the file's hash cannot be
 * computed here — the same position a browser is in on a plain-HTTP
 * origin, where WebCrypto is unavailable. The upload must still go up
 * in chunks, just without a checksum or a remembered upload id. Own
 * fake server + own app.js instance, as attaching needs an open editor.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const MIB = 1024 * 1024;
const SHA = 'c'.repeat(64);

const respond = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: new Headers(),
  json: async () => body,
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});

const requests = [];
const upload = { received: 0, declared: null, completeHeaders: null, failNextChunk: false };
async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const method = (init.method || 'GET').toUpperCase();
  const route = `${method} ${u.pathname}`;
  requests.push(`${route}${u.search}`);
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, { name: '', path: '', isDir: true, children: [
      { name: 'welcome.md', path: 'welcome.md', isDir: false, size: 1 },
    ] });
    case 'GET /n/nb/note': return respond(200, { html: '<p>hi</p>', sha: 's1', title: 'welcome' });
    case 'GET /n/nb/raw': return respond(200, 'hi there');
    case 'GET /api/v1/integrations/status': return respond(200, { slink: false, karakeep: false, s3: false });
    case 'POST /n/nb/resources': return respond(201, { sha: SHA, filename: 'small.bin', created: true });
    case 'POST /n/nb/uploads':
      upload.declared = JSON.parse(init.body);
      upload.received = 0;
      return respond(201, { id: 'job1', offset: 0, size: upload.declared.size, maxChunkSize: 16 * MIB });
    case 'GET /n/nb/uploads/job1':
      return respond(200, { id: 'job1', offset: upload.received, size: upload.declared.size });
    case 'PATCH /n/nb/uploads/job1':
      if (upload.failNextChunk) {
        upload.failNextChunk = false;
        throw new TypeError('Failed to fetch');
      }
      if (Number(init.headers['X-Noteroot-Offset']) !== upload.received) {
        return respond(409, { error: 'offset mismatch', offset: upload.received });
      }
      upload.received += init.body.size;
      return respond(200, { offset: upload.received });
    case 'POST /n/nb/uploads/job1/complete':
      upload.completeHeaders = init.headers;
      return respond(201, {
        id: 'job1', sha: SHA, filename: upload.declared.filename, size: upload.received,
        mime: upload.declared.mime, created: true,
      });
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond, label = 'condition') {
  for (let i = 0; i < 600; i += 1) {
    if (cond()) return;
    await sleep(5);
  }
  throw new Error(`timed out waiting for ${label}`);
}

const states = [];
beforeAll(async () => {
  document.documentElement.innerHTML = html.replace(/<script[\s\S]*?<\/script>/g, '');
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (media) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} }),
  });
  global.ResizeObserver = window.ResizeObserver = class {
    observe() {} unobserve() {} disconnect() {}
  };
  globalThis.fetch = fakeFetch;
  window.fetch = fakeFetch;
  localStorage.setItem('nr.editorPref', 'textarea');
  await import('../../app.js');
  await until(() => $('tree').querySelectorAll('.node').length > 0, 'initial tree');
  $('tree').querySelector('[data-path="welcome.md"]').click();
  await until(() => !$('editbtn').hidden, 'note opened in read mode');
  $('editbtn').click();
  await until(() => !$('editor').hidden, 'editor opened');
  new MutationObserver(() => states.push($('savestate').textContent))
    .observe($('savestate'), { childList: true, characterData: true, subtree: true });
});

function attach(name, size) {
  const file = new File([new Uint8Array(size)], name, { type: 'application/zip' });
  const input = $('attach-file');
  Object.defineProperty(input, 'files', { value: [file], configurable: true });
  input.dispatchEvent(new Event('change'));
}

beforeEach(() => {
  requests.length = 0;
  states.length = 0;
});

describe('attaching a large file (#117)', () => {
  test('goes up in 4 MiB chunks and embeds the stored resource', async () => {
    attach('archive.zip', 9 * MIB);
    await until(() => $('editbody').value.includes(`[archive.zip](/n/nb/resources/${SHA})`), 'link embedded');

    expect(upload.declared).toEqual({ filename: 'archive.zip', size: 9 * MIB, mime: 'application/zip' });
    expect(requests.filter((r) => r.includes('/uploads'))).toEqual([
      'POST /n/nb/uploads',
      'PATCH /n/nb/uploads/job1',
      'PATCH /n/nb/uploads/job1',
      'PATCH /n/nb/uploads/job1',
      'POST /n/nb/uploads/job1/complete',
    ]);
    expect(upload.received).toBe(9 * MIB);
    expect(requests).not.toContain('POST /n/nb/resources?filename=archive.zip');
    // No hash could be computed here, so none is claimed and nothing is remembered.
    expect(upload.completeHeaders).toEqual({});
    expect(Object.keys(localStorage).filter((k) => k.startsWith('noteroot_upload_'))).toEqual([]);
  });

  test('reports its progress in the save-state line, then the result', async () => {
    attach('archive.zip', 9 * MIB);
    await until(() => states.some((s) => s.startsWith('Uploaded archive.zip')), 'upload finished');
    for (const pct of [0, 44, 88, 100]) expect(states).toContain(`Uploading archive.zip… ${pct}%`);
  });

  test('a chunk lost to the network is sent again and the upload still finishes', async () => {
    upload.failNextChunk = true;
    attach('archive.zip', 5 * MIB);
    await until(() => states.some((s) => s.startsWith('Uploaded archive.zip')), 'upload finished after a retry');
    expect(requests.filter((r) => r.includes('/uploads'))).toEqual([
      'POST /n/nb/uploads',
      'PATCH /n/nb/uploads/job1', // lost
      'GET /n/nb/uploads/job1',
      'PATCH /n/nb/uploads/job1',
      'PATCH /n/nb/uploads/job1',
      'POST /n/nb/uploads/job1/complete',
    ]);
    expect(upload.received).toBe(5 * MIB);
  });

  test('a file that fits in one chunk keeps the single-request upload', async () => {
    attach('small.bin', 4 * MIB);
    await until(() => requests.includes('POST /n/nb/resources?filename=small.bin'), 'single-request upload');
    await until(() => states.some((s) => s.startsWith('Uploaded small.bin')), 'upload finished');
    expect(requests.filter((r) => r.includes('/uploads'))).toEqual([]);
  });
});
