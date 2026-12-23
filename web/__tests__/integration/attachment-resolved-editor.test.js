// #157 review (SEC-1.2, QA-1.2): when a queued image finishes uploading, the open editor follows,
// in plain text mode and in Vim mode, so the next autosave cannot bring the placeholder back.
// Own fake server and own app.js instance, same pattern as editor-mode-switch.test.js.
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import { VimWasm } from '../mocks/vimwasm.js';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const SHA = 'c'.repeat(64);
const OTHER = 'd'.repeat(64);
const LINK = `/n/nb/resources/${SHA}`;
const SOURCE = `hi ![x.png](nr-upload:${SHA}) and ![y.png](nr-upload:${OTHER})\n`;

const respond = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: () => '' },
  json: async () => body,
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
  clone() { return this; },
});
const tree = { name: '', path: '', isDir: true, children: [{ name: 'welcome.md', path: 'welcome.md', isDir: false, size: 1 }] };
async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  switch (`${(init.method || 'GET').toUpperCase()} ${u.pathname}`) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, tree);
    case 'GET /n/nb/note': return respond(200, { html: '<p>hi</p>', sha: 's1', title: 'welcome' });
    case 'GET /n/nb/raw': return respond(200, SOURCE);
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond, label) {
  for (let i = 0; i < 400; i += 1) {
    if (cond()) return;
    await sleep(5);
  }
  throw new Error(`timed out waiting for ${label}`);
}
const resolved = (sha = SHA, slug = 'nb') => window.dispatchEvent(new CustomEvent('nr:attachment-resolved', { detail: { slug, sha } }));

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
  await until(() => !$('editbtn').hidden, 'note opened');
  $('editbtn').click();
  await until(() => !$('editor').hidden, 'editor opened');
});

test('plain text mode: the placeholder of the uploaded image becomes the link, the others stay, the caret follows', async () => {
  const ta = $('editbody');
  await until(() => ta.value.includes('nr-upload:'), 'the text');
  const at = ta.value.indexOf(' and ');
  ta.selectionStart = ta.selectionEnd = at;
  resolved();
  await until(() => ta.value.includes(LINK), 'the link');
  expect(ta.value).toBe(`hi ![x.png](${LINK}) and ![y.png](nr-upload:${OTHER})\n`);
  expect(ta.selectionStart).toBe(ta.value.indexOf(' and '));
});

test('another notebook\'s event changes nothing', async () => {
  const ta = $('editbody');
  const before = ta.value;
  resolved(OTHER, 'elsewhere');
  await sleep(20);
  expect(ta.value).toBe(before);
});

test('Vim mode: the live buffer is rewritten too (it used to keep the token)', async () => {
  $('modeswitch').click();
  await until(() => $('modeswitch').textContent === 'Use plain text', 'vim mode');
  await until(() => VimWasm.last.running, 'vim running');
  const first = VimWasm.last;
  first.buffer = `typed ![x.png](nr-upload:${SHA}) more ![y.png](nr-upload:${OTHER})\n`;
  resolved();
  await until(() => VimWasm.last !== first && VimWasm.last.buffer.includes(LINK), 'the buffer to be restarted on the link');
  expect(VimWasm.last.buffer).toBe(`typed ![x.png](${LINK}) more ![y.png](nr-upload:${OTHER})\n`);
});

test('Vim mode: a buffer without the token is left alone (no restart)', async () => {
  await until(() => VimWasm.last.running, 'vim running');
  const cur = VimWasm.last;
  cur.buffer = 'nothing to follow\n';
  resolved();
  await sleep(60);
  expect(VimWasm.last).toBe(cur);
});
