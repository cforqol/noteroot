/**
 * Integration test (#301): the second-pane editor's Done / Esc save and close,
 * but a save that fails (read-only storage, a conflict, a network error) must
 * keep the pane's editor open with what was typed, as #282 did for the main
 * editor. Own fake server + own app.js.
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
  { name: 'other.md', path: 'other.md', isDir: false, size: 1 },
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
let putGate = null; // when set, the next PUT waits for it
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
      if (putGate) { const g = putGate; putGate = null; await g; }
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


async function openSplitAndType() {
  localStorage.setItem('nr.splitEditSide', 'right');
  if (!$('split-pane').hidden) $('split-close').click(); // reset from a previous test
  await until(() => $('split-pane').hidden, 'split pane closed');
  $('tree').querySelector('[data-path="welcome.md"]').click();
  await until(() => !$('editbtn').hidden, 'note opened in read mode');
  $('splitbtn').click();
  await until(() => !$('split-body').hidden && $('split-body').value.includes('base text'), 'split editor open');
  $('split-body').value += 'typed in the split pane\n';
  $('split-body').dispatchEvent(new Event('input'));
}

async function failedSplitSaveKeepsTheEditor(close, reason) {
  await openSplitAndType();
  puts.length = 0;
  close();
  await until(() => puts.length > 0, 'save attempted');
  await until(() => /fail/i.test($('split-savestate').textContent), 'save failure shown');
  // the state says why, not only that it failed
  expect($('split-savestate').textContent).toMatch(reason);
  expect($('split-savestate').dataset.state).toBe('error');
  await sleep(300); // a close would follow the failed flush within this time
  expect($('split-body').hidden).toBe(false);
  expect($('split-body').value).toContain('typed in the split pane');
  expect($('split-done').hidden).toBe(false);
}

async function leaveAfterGoodSave() {
  putStatus = 200;
  puts.length = 0;
  $('split-done').click();
  await until(() => $('split-body').hidden, 'split editor closed after a good save');
  expect(puts.length).toBeGreaterThan(0);
}

const REASON_423 = /^Save failed: .*read-only/i;
const REASON_412 = /^Save failed: .*changed elsewhere/i;

// Esc calls the same saveAndCloseSplit; jsdom does not run its handler (see e2e/panes.spec.js).

describe('a failed save does not close the split editor (#301)', () => {
  test('Done keeps it open when the storage is read-only', async () => {
    putStatus = 423;
    await failedSplitSaveKeepsTheEditor(() => $('split-done').click(), REASON_423);
    await leaveAfterGoodSave();
  });

  test('Done keeps it open on a conflict (412)', async () => {
    putStatus = 412;
    await failedSplitSaveKeepsTheEditor(() => $('split-done').click(), REASON_412);
    await leaveAfterGoodSave();
  });

  test('a save that finishes after the pane moved to another note leaves that note\'s editor open', async () => {
    putStatus = 200;
    await openSplitAndType();
    let release;
    putGate = new Promise((r) => { release = r; });
    puts.length = 0;
    $('split-done').click(); // PUT 1 is held
    await until(() => puts.length === 1, 'first save in flight');
    // meanwhile the pane moves to another note and that one is opened for editing
    const row = $('tree').querySelector('[data-path="other.md"]').parentElement;
    row.querySelector('.row-menu').click();
    await until(() => document.querySelector('.ctx-menu'), 'context menu');
    [...document.querySelectorAll('.ctx-menu .ctx-item')].find((b) => b.textContent === 'Open in split pane').click();
    await until(() => $('split-path').textContent === 'other.md' && !$('split-edit').disabled, 'other note in the pane');
    $('split-edit').click();
    await until(() => !$('split-body').hidden, 'other note editor open');
    $('split-body').value += 'typed in the other note\n';
    $('split-body').dispatchEvent(new Event('input'));
    release(); // PUT 1 now succeeds
    await sleep(300); // the old close would act within this time
    expect($('split-path').textContent).toBe('other.md');
    expect($('split-body').hidden).toBe(false);
    expect($('split-body').value).toContain('typed in the other note');
    expect($('split-done').hidden).toBe(false);
  });
});
