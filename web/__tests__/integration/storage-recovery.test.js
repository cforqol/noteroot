/**
 * Integration test for #231: text typed while the note storage was read-only
 * is saved by itself once the store is back, without another keystroke.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const RAW = ['---', 'id: abc', 'created: 2026-01-01T00:00', 'updated: 2026-01-01T00:00', '---', '', 'hello', ''].join('\n');

const respond = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: () => '' },
  json: async () => body,
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});

let storage = { enabled: true, readOnly: false };
let putsRefused = 0; // how many saves the fake server still refuses as read-only
const saved = [];
const typedSaves = () => saved.filter((b) => b.includes('typed during the outage'));

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const route = `${(init.method || 'GET').toUpperCase()} ${u.pathname}`;
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /api/v1/storage/status': return respond(200, { notes: storage });
    case 'GET /n/nb/tree':
      return respond(200, { name: '', path: '', isDir: true, children: [{ name: 'a.md', path: 'a.md', isDir: false, size: 1 }] });
    case 'GET /n/nb/note': return respond(200, { html: '<p>hi</p>', sha: 's1', title: 'a' });
    case 'GET /n/nb/raw': return respond(200, RAW);
    case 'PUT /n/nb/note':
      if (putsRefused > 0) {
        putsRefused -= 1;
        return respond(423, { error: 'the object store is not working', code: 'storage_read_only' });
      }
      saved.push(init.body);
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

test('a refused save keeps the text, the banner appears, and the store coming back saves it', async () => {
  $('tree').querySelector('[data-path="a.md"]').click();
  await until(() => !$('editbtn').hidden, 'note opened');
  $('editbtn').click();
  await until(() => !$('editbody').hidden && $('editbody').value !== '', 'editor opened');

  // The store is down: the server refuses the save as read-only.
  putsRefused = 99;
  storage = { enabled: true, readOnly: true };
  $('editbody').value += '\ntyped during the outage\n';
  $('editbody').dispatchEvent(new Event('input'));
  $('savebtn').click();
  await until(() => !$('storage-banner').hidden, 'banner shown');
  await until(() => /read-only/i.test($('storage-banner').textContent), 'banner text');
  expect($('storage-banner').textContent).toMatch(/still read/i);
  expect($('editbody').value).toContain('typed during the outage'); // nothing lost
  await sleep(50);
  expect(typedSaves()).toHaveLength(0);

  // The store is back but the server still refuses this one save: the next
  // status answer says writable, and the open note is saved without typing.
  putsRefused = 1;
  storage = { enabled: true, readOnly: false };
  $('savebtn').click();
  await until(() => typedSaves().length === 1, 'saved after recovery');
  await until(() => $('storage-banner').hidden, 'banner cleared');
  await until(() => $('storage-banner').textContent === '', 'banner emptied');
});
