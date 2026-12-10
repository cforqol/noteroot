/**
 * Integration test (#282): Done / Esc / :wq save and close (Esc is covered by
 * e2e/storage-readonly-banner.spec.js; jsdom does not run its handler), but a save that
 * fails (the note storage went read-only, a conflict, a network error) must
 * keep the editor open with what was typed. The read-only banner promises
 * "text you are editing stays in the editor". Own fake server + own app.js.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const RAW = [
  '---',
  'id: 01ABCDEFGHJKMNPQRSTVWXYZ0100',
  'title: welcome',
  'created: 2026-01-01T00:00',
  'updated: 2026-01-01T00:00',
  '---',
  '',
  'base text',
  '',
].join('\n');

const tree = { name: '', path: '', isDir: true, children: [
  { name: 'welcome.md', path: 'welcome.md', isDir: false, size: 1 },
] };
const respond = (status, body, headers = {}) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: (k) => headers[k] || '' },
  json: async () => body,
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});

let putStatus = 423;
const puts = [];
async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const route = `${(init.method || 'GET').toUpperCase()} ${u.pathname}`;
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, tree);
    case 'GET /n/nb/note': return respond(200, { html: '<p>hi</p>', sha: 's1', title: 'welcome' });
    case 'GET /n/nb/raw': return respond(200, RAW, { ETag: '"s1"' });
    case 'PUT /n/nb/note':
      puts.push(init.body);
      if (putStatus === 423) return respond(423, { error: 'read-only', code: 'storage_read_only' });
      if (putStatus === 412) return respond(412, { error: 'changed elsewhere' });
      return respond(200, { sha: 's2' });
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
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
  localStorage.setItem('nr.editorPref', 'textarea');
  await import('../../app.js');
  await until(() => $('tree').querySelectorAll('.node').length > 0, 'initial tree');
});

beforeEach(() => localStorage.setItem('nr.editorPref', 'textarea'));

async function openEditorAndType() {
  $('tree').querySelector('[data-path="welcome.md"]').click();
  await until(() => !$('editbtn').hidden, 'note opened in read mode');
  $('editbtn').click();
  await until(() => !$('editor').hidden && !$('editbody').hidden && $('editbody').value.includes('base text')
    && !$('editbody').value.includes('typed while'), 'editor opened on the saved text');
  $('editbody').value += 'typed while the store is down\n';
  $('editbody').dispatchEvent(new Event('input'));
}


async function failedSaveKeepsTheEditor(close) {
  await openEditorAndType();
  puts.length = 0;
  close();
  await until(() => puts.length > 0, 'save attempted');
  await until(() => /fail|elsewhere/i.test($('savestate').textContent), 'save failure shown');
  await sleep(300); // a close would follow the failed flush within this time
  expect($('editor').hidden).toBe(false);
  expect($('editbody').value).toContain('typed while the store is down');
}

async function closeEditorAfterGoodSave() {
  putStatus = 200;
  puts.length = 0;
  $('closebtn').click();
  await until(() => $('editor').hidden, 'editor closed after a good save');
  expect(puts.length).toBeGreaterThan(0);
}

describe('a failed save does not close the editor (#282)', () => {
  test('Done keeps the editor open with the typed text when the storage is read-only', async () => {
    putStatus = 423;
    await failedSaveKeepsTheEditor(() => $('closebtn').click());
    await closeEditorAfterGoodSave(); // the user can still leave once the save works
  });

  test('a conflict (412) keeps the editor open too', async () => {
    putStatus = 412;
    await failedSaveKeepsTheEditor(() => $('closebtn').click());
    expect(document.querySelector('#cfforce')).not.toBeNull(); // the conflict banner offers its way out
    putStatus = 200;
    $('cfforce').click();
    await until(() => !document.querySelector('#cfforce'), 'conflict resolved');
    await closeEditorAfterGoodSave();
  });
});
