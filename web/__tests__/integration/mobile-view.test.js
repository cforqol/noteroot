/**
 * Integration tests for #83: on a phone-width viewport the search box
 * becomes a dialog with live results, split view is gone, the notebook
 * picker lives in the sidebar, and Copy / History / Edit collapse into
 * one dropdown. Own fake server + own app.js instance.
 */
import { jest } from '@jest/globals';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const respond = (status, body, headers = {}) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: (k) => headers[k] || '' },
  json: async () => body,
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});

const tree = () => ({
  name: '', path: '', isDir: true,
  children: [{ name: 'a.md', path: 'a.md', isDir: false }],
});

const searched = [];
async function fakeFetch(url) {
  const u = new URL(url, 'http://x');
  switch (`GET ${u.pathname}`) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'alpha' }] });
    case 'GET /n/alpha/tree': return respond(200, tree());
    case 'GET /n/alpha/note':
      return respond(200, { path: 'a.md', id: '01ARZ3NDEKTSV4RRFFQ69G5FAV', title: 'Alpha', sha: 's1', html: '<p>hi</p>', outgoing: [], backlinks: [] });
    case 'GET /n/alpha/raw':
      return respond(200, '---\nid: 01ARZ3NDEKTSV4RRFFQ69G5FAV\n---\nhi', { ETag: '"s1"' });
    case 'GET /n/alpha/search': {
      const q = u.searchParams.get('q');
      searched.push(q);
      return respond(200, { hits: q === 'none' ? [] : [{ path: 'a.md', title: 'Alpha', snippet: `<b>${q}</b>` }] });
    }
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

function freshDom(phone) {
  document.documentElement.innerHTML = html.replace(/<script[\s\S]*?<\/script>/g, '');
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (media) => ({ matches: phone, media, addEventListener() {}, removeEventListener() {} }),
  });
  global.ResizeObserver = window.ResizeObserver = class {
    observe() {} unobserve() {} disconnect() {}
  };
}

async function bootApp() {
  globalThis.fetch = fakeFetch;
  window.fetch = fakeFetch;
  await import('../../app.js');
  await until(() => $('notebooks').value === 'alpha', 'booted');
}

async function openA() {
  await until(() => document.querySelector('#tree .node:not(.dir)'), 'tree');
  document.querySelector('#tree .node:not(.dir)').click();
  await until(() => !$('note-bar').hidden, 'note open');
}

beforeEach(() => {
  jest.resetModules();
  localStorage.clear();
  searched.length = 0;
});

const typeInto = (el, value) => {
  el.value = value;
  el.dispatchEvent(new Event('input', { bubbles: true }));
};

describe('phone view (#83)', () => {
  beforeEach(() => freshDom(true));

  test('search dialog shows live results with no submit, and picking one opens the note', async () => {
    await bootApp();
    $('search-btn').click();
    expect($('search-popup').hidden).toBe(false);
    typeInto($('search-popup-q'), 'foo');
    await until(() => $('search-popup-results').querySelector('button.hit'), 'live results');
    expect(searched).toContain('foo');
    $('search-popup-results').querySelector('button.hit').click();
    expect($('search-popup').hidden).toBe(true);
    await until(() => !$('note-bar').hidden, 'note opened');
  });

  test('blank query clears results and Escape dismisses without picking', async () => {
    await bootApp();
    $('search-btn').click();
    typeInto($('search-popup-q'), 'foo');
    await until(() => $('search-popup-results').querySelector('button.hit'));
    typeInto($('search-popup-q'), '  ');
    await until(() => $('search-popup-results').children.length === 0, 'cleared');
    $('search-popup-q').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    expect($('search-popup').hidden).toBe(true);
  });

  test('no matches shows a message', async () => {
    await bootApp();
    $('search-btn').click();
    typeInto($('search-popup-q'), 'none');
    await until(() => $('search-popup-results').textContent.includes('No matches'), 'empty msg');
  });

  test('a failed search shows an error in the dialog', async () => {
    await bootApp();
    const ok = globalThis.fetch;
    globalThis.fetch = window.fetch = async (url, ...r) => (String(url).includes('/search')
      ? respond(500, { error: 'boom' })
      : ok(url, ...r));
    $('search-btn').click();
    typeInto($('search-popup-q'), 'foo');
    await until(() => $('search-popup-results').textContent.includes('Search failed'), 'error msg');
  });

  test('split view is unreachable: no menu item, shortcut inert', async () => {
    await bootApp();
    await openA();
    document.querySelector('#tree .node:not(.dir)').dispatchEvent(
      new MouseEvent('contextmenu', { bubbles: true, clientX: 5, clientY: 5 }));
    await until(() => document.querySelector('.ctx-menu'), 'ctx menu');
    const labels = [...document.querySelectorAll('.ctx-item')].map((b) => b.textContent);
    expect(labels).toContain('Open');
    expect(labels).not.toContain('Open in split pane');
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'p', ctrlKey: true, bubbles: true }));
    await sleep(20);
    expect($('split-pane').hidden).toBe(true);
    expect(document.body.dataset.phone).toBe('on');
  });

  test('sidebar search box gives live results; picking opens the note and closes the drawer (#146)', async () => {
    await bootApp();
    const box = $('sidebar-q');
    expect($('sidebar').contains(box)).toBe(true);
    expect(box.compareDocumentPosition($('sidebar-notebook')) & Node.DOCUMENT_POSITION_PRECEDING).toBeTruthy();
    document.body.classList.add('tree-open');
    typeInto(box, 'bar');
    await until(() => $('sidebar-results').querySelector('button.hit'), 'sidebar results');
    expect(searched).toContain('bar');
    $('sidebar-results').querySelector('button.hit').click();
    expect(document.body.classList.contains('tree-open')).toBe(false);
    expect(box.value).toBe('');
    expect($('sidebar-results').children.length).toBe(0);
    await until(() => !$('note-bar').hidden, 'note opened');
  });

  test('sidebar search: blank clears, no matches and failure show messages (#146)', async () => {
    await bootApp();
    typeInto($('sidebar-q'), 'none');
    await until(() => $('sidebar-results').textContent.includes('No matches'), 'empty msg');
    typeInto($('sidebar-q'), '');
    await until(() => $('sidebar-results').children.length === 0, 'cleared');
    const ok = globalThis.fetch;
    globalThis.fetch = window.fetch = async (url, ...r) => (String(url).includes('/search')
      ? respond(500, { error: 'boom' })
      : ok(url, ...r));
    typeInto($('sidebar-q'), 'foo');
    await until(() => $('sidebar-results').textContent.includes('Search failed'), 'error msg');
  });

  test('top-bar search button still opens the dialog (#146)', async () => {
    await bootApp();
    $('search-btn').click();
    expect($('search-popup').hidden).toBe(false);
  });

  test('notebook picker moves into the sidebar', async () => {
    await bootApp();
    expect($('sidebar').contains($('notebooks'))).toBe(true);
    expect(document.querySelector('header.topbar').contains($('notebooks'))).toBe(false);
  });

  test('Copy and Edit are buttons next to Reload; History and Scroll sit in the dropdown, opened centered (#403)', async () => {
    await bootApp();
    await openA();
    expect($('noteactionsbtn').hidden).toBe(false);
    expect($('copybtn').hidden).toBe(false);
    expect($('editbtn').hidden).toBe(false);
    expect($('notereloadbtn').hidden).toBe(false);
    expect($('historybtn').hidden).toBe(true);
    expect($('autoscrollbtn').hidden).toBe(true);
    $('noteactionsbtn').click();
    const labels = [...document.querySelectorAll('.ctx-item')].map((b) => b.textContent.trim());
    expect(labels).toEqual(['History', 'Scroll']);
    expect([...document.querySelectorAll('.ctx-item')].map((b) => b.dataset.fa)).toEqual(['clock-rotate-left', 'play']);
    expect(document.querySelector('.ctx-menu').classList.contains('ctx-menu-center')).toBe(true);
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    $('editbtn').click();
    await until(() => !$('editor').hidden, 'editor opened');
  });
});

describe('phone sidebar dock icons (#404)', () => {
  beforeEach(() => freshDom(true));

  test('Notes uses the tree icon, Collections its own, and each tab has its own icon', async () => {
    await bootApp();
    const icons = {};
    for (const tab of document.querySelectorAll('#sidebar .dock-tab')) {
      icons[tab.dataset.dockView] = tab.querySelector('.dock-icon').dataset.fa;
    }
    expect(icons.notes).toBe('folder-tree');
    expect(icons['daily-notes']).toBe('calendar-day');
    expect(icons.tags).toBe('tag');
    expect(icons.collections).toBe('layer-group');
    expect(icons.trash).toBe('trash-can');
    const all = Object.values(icons);
    expect(new Set(all).size).toBe(all.length);
  });
});

describe('desktop view is unchanged (#83)', () => {
  beforeEach(() => freshDom(false));

  test('notebook picker stays in the top bar, edit button shown, no dropdown button', async () => {
    await bootApp();
    await openA();
    expect(document.querySelector('header.topbar').contains($('notebooks'))).toBe(true);
    expect($('editbtn').hidden).toBe(false);
    expect($('noteactionsbtn').hidden).toBe(true);
    expect(document.body.dataset.phone).toBeUndefined();
    // the sidebar search box exists but is hidden by CSS on desktop (#146)
    expect($('sidebar-q')).not.toBeNull();
  });
});
