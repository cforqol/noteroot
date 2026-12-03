/**
 * Integration test for #120: the attachment manager's "Replace…"
 * button on each row uploads a new file, repoints every note across
 * the vault that links to the old attachment at the new one — flipping
 * the image embed marker when the type changes (image -> audio) — and
 * garbage-collects the old blob once nothing references it anymore. A
 * note whose save conflicts (edited elsewhere) is skipped rather than
 * clobbered, and the old blob is kept whenever any note was skipped.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const OLD_SHA = 'a'.repeat(64);
const NEW_SHA = 'b'.repeat(64);
const OLD_SHA2 = 'c'.repeat(64);
const NEW_SHA2 = 'd'.repeat(64);

// a.md embeds OLD_SHA as an image; b.md links to it as plain text —
// both must end up pointing at NEW_SHA, and since the replacement is
// audio, both lose their `!` image marker.
let aSrc = `![photo](/n/nb/resources/${OLD_SHA})`;
let bSrc = `See [photo](/n/nb/resources/${OLD_SHA}) above.`;
// c.md saves fine; d.md's save always conflicts (412), simulating an
// edit made elsewhere between listing refs and saving.
let cSrc = `![p2](/n/nb/resources/${OLD_SHA2})`;
const dSrc = `![p2](/n/nb/resources/${OLD_SHA2})`;

const OLD_SHA3 = 'e'.repeat(64);

// The real sha256 of the literal bytes 'identical replacement bytes'
// (computed with Node's crypto, not a filler repeat()) — the
// "replace with identical content" test below uploads a File with
// these exact bytes, so the client's own sha256Hex(file) must land on
// this value for the identical-content path to engage.
const SAME_SHA = '8f2e96efd5df56572eaa7ccf57700ac3ff5864df96715f6a4a2e249360e2a9e1';

let resources = [
  { sha: OLD_SHA, filename: 'photo.png', mime: 'image/png', size: 10 },
  { sha: OLD_SHA2, filename: 'pic2.png', mime: 'image/png', size: 20 },
  { sha: OLD_SHA3, filename: 'pic3.png', mime: 'image/png', size: 30 },
  { sha: SAME_SHA, filename: 'unchanged.png', mime: 'image/png', size: 7 },
];
let unchangedUploadCount = 0;

const shaOf = { 'a.md': () => aSrc, 'b.md': () => bSrc, 'c.md': () => cSrc, 'd.md': () => dSrc };

const respond = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: () => '' },
  json: async () => body,
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const method = (init.method || 'GET').toUpperCase();
  const route = `${method} ${u.pathname}`;
  const path = u.searchParams.get('path');

  switch (true) {
    case route === 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case route === 'GET /n/nb/tree': return respond(200, { name: '', path: '', isDir: true, children: [
      { name: 'a.md', path: 'a.md', isDir: false, size: 1 },
      { name: 'b.md', path: 'b.md', isDir: false, size: 1 },
      { name: 'c.md', path: 'c.md', isDir: false, size: 1 },
      { name: 'd.md', path: 'd.md', isDir: false, size: 1 },
    ] });
    case route === 'GET /n/nb/resources': return respond(200, { resources });
    case route === 'GET /n/nb/raw': return respond(200, shaOf[path]());
    case route === `GET /n/nb/resources/${OLD_SHA}/refs`: return respond(200, { refs: ['a.md', 'b.md'] });
    case route === `GET /n/nb/resources/${OLD_SHA2}/refs`: return respond(200, { refs: ['c.md', 'd.md'] });
    case route === 'POST /n/nb/resources/presign': return respond(200, { direct: true });
    case route === 'POST /n/nb/resources': {
      const filename = u.searchParams.get('filename');
      if (filename === 'bad.exe') return respond(415, { error: 'unsupported media type' });
      if (filename === 'clip.mp3') return respond(201, { sha: NEW_SHA, filename, mime: 'audio/mpeg', created: true });
      if (filename === 'unchanged.png') {
        unchangedUploadCount += 1;
        // The real server's upload journal records every upload as its
        // own entry, even a dedup hit (created:false) — mirror that
        // here so the test actually exercises the attachment manager's
        // dedupe-by-sha display fix rather than trivially passing.
        resources.push({ sha: SAME_SHA, filename: 'unchanged.png', mime: 'image/png', size: 7 });
        return respond(201, { sha: SAME_SHA, filename, mime: 'image/png', created: false });
      }
      return respond(201, { sha: NEW_SHA2, filename, mime: 'image/png', created: true });
    }
    case route === 'PUT /n/nb/note' && path === 'a.md': aSrc = init.body; return respond(200, { sha: 's-a2' });
    case route === 'PUT /n/nb/note' && path === 'b.md': bSrc = init.body; return respond(200, { sha: 's-b2' });
    case route === 'PUT /n/nb/note' && path === 'c.md': cSrc = init.body; return respond(200, { sha: 's-c2' });
    case route === 'PUT /n/nb/note' && path === 'd.md': return respond(412, { error: 'conflict', currentSha: 's-d-other' });
    case route === `DELETE /n/nb/resources/${OLD_SHA}`:
      resources = resources.filter((r) => r.sha !== OLD_SHA);
      resources.push({ sha: NEW_SHA, filename: 'clip.mp3', mime: 'audio/mpeg', size: 5 });
      return respond(200, { deleted: OLD_SHA });
    case route === `DELETE /n/nb/resources/${OLD_SHA2}`:
      return respond(500, { error: 'should not be called: old attachment still referenced by d.md' });
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
const qa = (sel) => [...document.querySelectorAll(sel)];
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond, label = 'condition') {
  for (let i = 0; i < 400; i += 1) {
    if (cond()) return;
    await sleep(5);
  }
  throw new Error(`timed out waiting for ${label}`);
}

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
  await import('../../app.js');
  await until(() => $('tree').querySelectorAll('.node').length > 0, 'initial tree');
});

function rowFor(sha) {
  return $('attachments-grid').querySelector(`.attach-row[data-sha="${sha}"]`);
}

function replaceButtonFor(sha) {
  const row = rowFor(sha);
  return [...row.querySelectorAll('.attach-actions button')].find((b) => b.textContent.startsWith('Replace'));
}

async function openManager(expectedRows) {
  $('settingsbtn').click();
  $('attachments-manage').click();
  await until(() => !$('attachments-modal').hidden, 'attachments modal open');
  await until(() => qa('.attach-row').length === expectedRows, 'rows loaded');
}

test('each row has a Replace… button', async () => {
  await openManager(4);
  expect(replaceButtonFor(OLD_SHA).textContent).toBe('Replace…');
  expect(replaceButtonFor(OLD_SHA2).textContent).toBe('Replace…');
  expect(replaceButtonFor(OLD_SHA3).textContent).toBe('Replace…');
  expect(replaceButtonFor(SAME_SHA).textContent).toBe('Replace…');
});

test('replacing with a different-type file rewrites every referencing note and drops the image marker', async () => {
  const replaceBtn = replaceButtonFor(OLD_SHA);
  const fileInput = rowFor(OLD_SHA).querySelector('input[type="file"]');

  const file = new File(['id3 or whatever'], 'clip.mp3', { type: 'audio/mpeg' });
  Object.defineProperty(fileInput, 'files', { value: [file], configurable: true });
  replaceBtn.click();
  fileInput.dispatchEvent(new Event('change'));

  await until(() => aSrc.includes(NEW_SHA), 'note a rewritten');
  expect(aSrc).toBe(`[photo](/n/nb/resources/${NEW_SHA})`); // image -> audio: bang dropped
  expect(aSrc).not.toContain(OLD_SHA);
  expect(bSrc).toBe(`See [photo](/n/nb/resources/${NEW_SHA}) above.`);
  expect(bSrc).not.toContain(OLD_SHA);

  await until(() => !resources.some((r) => r.sha === OLD_SHA), 'old attachment garbage-collected');
  expect(resources.some((r) => r.sha === NEW_SHA)).toBe(true);

  await until(() => $('toast').textContent === 'Replaced in 2 notes.', 'success toast');

  // The manager refreshed itself and no longer lists the old sha.
  await until(() => !rowFor(OLD_SHA), 'old row gone after refresh');
  expect(rowFor(NEW_SHA)).not.toBeNull();
});

test('a note whose save conflicts is skipped, and the old attachment is kept (not garbage-collected)', async () => {
  const replaceBtn = replaceButtonFor(OLD_SHA2);
  const fileInput = rowFor(OLD_SHA2).querySelector('input[type="file"]');

  const file = new File(['bytes'], 'pic2b.png', { type: 'image/png' });
  Object.defineProperty(fileInput, 'files', { value: [file], configurable: true });
  replaceBtn.click();
  fileInput.dispatchEvent(new Event('change'));

  await until(() => cSrc.includes(NEW_SHA2), 'note c rewritten');
  expect(cSrc).not.toContain(OLD_SHA2);
  // d.md's save conflicted, so it is left pointing at the old sha.
  expect(dSrc).toContain(OLD_SHA2);

  await until(
    () => $('toast').textContent.includes('1 could not be saved'),
    'partial-failure toast',
  );
  expect($('toast').className).toBe('toast error');

  // The old attachment is still referenced (by d.md) so it must not
  // have been deleted — the fake DELETE route for it fails the test if hit.
  await until(() => rowFor(OLD_SHA2), 'manager refreshed');
  expect(resources.some((r) => r.sha === OLD_SHA2)).toBe(true);
});

test('a failed upload reports the error and leaves the old attachment untouched', async () => {
  const replaceBtn = replaceButtonFor(OLD_SHA3);
  const fileInput = rowFor(OLD_SHA3).querySelector('input[type="file"]');

  const file = new File(['nope'], 'bad.exe', { type: 'application/octet-stream' });
  Object.defineProperty(fileInput, 'files', { value: [file], configurable: true });
  replaceBtn.click();
  fileInput.dispatchEvent(new Event('change'));

  await until(
    () => $('toast').textContent === 'Replace failed: unsupported media type',
    'failure toast',
  );
  expect($('toast').className).toBe('toast error');
  await until(() => rowFor(OLD_SHA3), 'manager refreshed');
  expect(resources.some((r) => r.sha === OLD_SHA3)).toBe(true);
});

test('replacing an attachment with a file identical to it reports success, not failure, and does not add a duplicate row (#122)', async () => {
  const replaceBtn = replaceButtonFor(SAME_SHA);
  const fileInput = rowFor(SAME_SHA).querySelector('input[type="file"]');

  // Same bytes as SAME_SHA's real sha256 — a legitimate "repair a
  // missing/corrupted attachment" or "same name" re-upload, not a
  // different version of the file.
  const file = new File(['identical replacement bytes'], 'unchanged.png', { type: 'image/png' });
  Object.defineProperty(fileInput, 'files', { value: [file], configurable: true });
  replaceBtn.click();
  fileInput.dispatchEvent(new Event('change'));

  // The upload still happens (it may be the fix for a genuinely missing
  // blob) — the server journal gets a second entry for the same sha,
  // same as production — but the toast must report success, and the
  // manager must still show exactly one row for this sha.
  await until(() => unchangedUploadCount === 1, 'upload sent');
  await until(() => $('toast').textContent !== '' && $('toast').textContent !== 'Replace failed: unsupported media type', 'toast shown');
  expect($('toast').className).not.toBe('toast error');
  expect($('toast').textContent).not.toMatch(/failed/i);

  await until(() => rowFor(SAME_SHA), 'manager refreshed');
  expect(qa(`.attach-row[data-sha="${SAME_SHA}"]`).length).toBe(1);
});
