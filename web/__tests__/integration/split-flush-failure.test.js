/**
 * Integration test (#307): when the second pane's save fails, opening another
 * note in the pane, swapping the panes and switching notebook must keep the
 * split editor and what was typed, and say why (as Done / Esc do, #301).
 * Own fake server + own app.js.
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
const puts = [];
const treeGets = [];
const notebookCalls = [];
async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const route = `${(init.method || 'GET').toUpperCase()} ${u.pathname}`;
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }, { slug: 'nb2' }] });
    case 'GET /n/nb/tree':
    case 'GET /n/nb2/tree':
      treeGets.push(u.pathname);
      return respond(200, tree);
    case 'PATCH /api/v1/notebooks/nb':
    case 'DELETE /api/v1/notebooks/nb':
      notebookCalls.push(route);
      return respond(200, { slug: 'nb3' });
    case 'GET /n/nb/note': return respond(200, { html: '<p>hi</p>', sha: 's1', title: 'welcome' });
    case 'GET /n/nb/raw': return respond(200, RAW, { ETag: '"s1"' });
    case 'PUT /n/nb/note':
      puts.push(init.body);
      if (putStatus === 423) return respond(423, { error: 'read-only', code: 'storage_read_only' });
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
  putStatus = 200;
  localStorage.setItem('nr.splitEditSide', 'right');
  if (!$('split-pane').hidden) {
    // reset from a previous test: a good save lets the pane close
    $('split-close').click();
    await until(() => $("split-pane").hidden && $("split-body").hidden && $("split-body").value === "", "split pane closed");
    await sleep(50);
  }
  $('tree').querySelector('[data-path="welcome.md"]').click();
  await until(() => !$('editbtn').hidden, 'note opened in read mode');
  $('splitbtn').click();
  await until(() => !$('split-body').hidden && $('split-body').value.includes('base text'), 'split editor open');
  $('split-body').value += 'typed in the split pane\n';
  $('split-body').dispatchEvent(new Event('input'));
  putStatus = 423;
  puts.length = 0;
}

function expectEditorKept() {
  expect($('split-body').hidden).toBe(false);
  expect($('split-body').value).toContain('typed in the split pane');
  expect($('split-done').hidden).toBe(false);
  expect($('split-savestate').textContent).toMatch(/^Save failed: .*read-only/i);
  expect($('toast').textContent).toMatch(/still there/i);
}

describe('a failed second-pane flush keeps the editor (#307)', () => {
  test('opening another note in the pane', async () => {
    await openSplitAndType();
    const row = $('tree').querySelector('[data-path="other.md"]').parentElement;
    row.querySelector('.row-menu').click();
    await until(() => document.querySelector('.ctx-menu'), 'context menu');
    [...document.querySelectorAll('.ctx-menu .ctx-item')].find((b) => b.textContent === 'Open in split pane').click();
    await until(() => puts.length > 0, 'save attempted');
    await sleep(100);
    expectEditorKept();
    expect($('split-path').textContent).toBe('welcome.md');
  });

  test('swapping the panes', async () => {
    await openSplitAndType();
    $('split-swap').click();
    await until(() => puts.length > 0, 'save attempted');
    await sleep(100);
    expectEditorKept();
    expect($('split-path').textContent).toBe('welcome.md');
  });

  test('switching notebook stays on the old notebook', async () => {
    await openSplitAndType();
    treeGets.length = 0;
    $('notebooks').value = 'nb2';
    $('notebooks').dispatchEvent(new Event('change'));
    await until(() => puts.length > 0, 'save attempted');
    await sleep(100);
    expectEditorKept();
    expect($('notebooks').value).toBe('nb');
    expect(treeGets).not.toContain('/n/nb2/tree');
  });

  test('renaming the notebook is not sent to the server while the pane cannot be saved', async () => {
    await openSplitAndType();
    notebookCalls.length = 0;
    $('notebooks').value = '__rename__';
    $('notebooks').dispatchEvent(new Event('change'));
    await until(() => document.querySelector('.dialog-form'), 'rename dialog');
    document.querySelector('.dialog-form [name="slug"]').value = 'nb3';
    document.querySelector('.dialog-form').dispatchEvent(new Event('submit', { cancelable: true }));
    await until(() => puts.length > 0, 'save attempted');
    await sleep(100);
    expectEditorKept();
    expect(notebookCalls).toEqual([]);
  });

  test('deleting the notebook is not sent to the server while the pane cannot be saved', async () => {
    await openSplitAndType();
    notebookCalls.length = 0;
    $('notebooks').value = '__delete__';
    $('notebooks').dispatchEvent(new Event('change'));
    await until(() => document.querySelector('.dialog-form'), 'delete dialog');
    document.querySelector('.dialog-form').dispatchEvent(new Event('submit', { cancelable: true }));
    await until(() => puts.length > 0, 'save attempted');
    await sleep(100);
    expectEditorKept();
    expect(notebookCalls).toEqual([]);
  });

  test('a good save lets the notebook switch go through', async () => {
    await openSplitAndType();
    putStatus = 200;
    $('notebooks').value = 'nb2';
    $('notebooks').dispatchEvent(new Event('change'));
    await until(() => $('split-pane').hidden && $('notebooks').value === 'nb2', 'switched');
    expect(puts.length).toBeGreaterThan(0);
  });
});
