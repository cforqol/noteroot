/**
 * Integration tests for #115: the sidebar's persisted section order
 * (applied at boot), the lock setting gating drag-reorder, an actual
 * drag reordering two sections, and remembering the last notebook
 * opened. Own fake server + own app.js instance, same pattern as
 * whitespace-settings.test.js.
 *
 * jsdom has no DataTransfer/DragEvent constructors, so drag gestures
 * are simulated with plain Events carrying a hand-built `dataTransfer`
 * (dragstart) and MouseEvent's real `clientY` (dragover) — the only
 * two properties app.js's handlers actually read.
 */
import { jest } from '@jest/globals';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const respond = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: () => '' },
  json: async () => body,
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});

const emptyTree = () => ({ name: '', path: '', isDir: true, children: [] });

async function fakeFetch(url) {
  const u = new URL(url, 'http://x');
  const route = `GET ${u.pathname}`;
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'alpha' }, { slug: 'beta' }] });
    case 'GET /n/alpha/tree':
    case 'GET /n/beta/tree':
      return respond(200, emptyTree());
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

function freshDom() {
  document.documentElement.innerHTML = html.replace(/<script[\s\S]*?<\/script>/g, '');
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (media) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} }),
  });
  global.ResizeObserver = window.ResizeObserver = class {
    observe() {} unobserve() {} disconnect() {}
  };
}

async function bootApp() {
  globalThis.fetch = fakeFetch;
  window.fetch = fakeFetch;
  await import('../../app.js');
  await until(() => $('notebooks').value === 'alpha' || $('notebooks').value === 'beta', 'booted');
}

beforeEach(() => {
  jest.resetModules();
  localStorage.clear();
  freshDom();
});

describe('sidebar section order is applied at boot (#115)', () => {
  test('default order: Daily Notes, Tags, Collections, Comments, Trash', async () => {
    await bootApp();
    const order = qa('#sidebar [data-sidebar-section]').map((el) => el.dataset.sidebarSection);
    expect(order).toEqual(['daily-notes', 'tags', 'collections', 'comments', 'trash']);
  });

  test('a saved order is applied instead of the default', async () => {
    localStorage.setItem('nr.sidebarSectionOrder', JSON.stringify(['trash', 'daily-notes', 'tags']));
    await bootApp();
    const order = qa('#sidebar [data-sidebar-section]').map((el) => el.dataset.sidebarSection);
    // An order saved before Collections existed gets it appended.
    expect(order).toEqual(['trash', 'daily-notes', 'tags', 'collections', 'comments']);
  });
});

describe('sidebar section lock (#115)', () => {
  test('locked by default: section titles are not drag handles', async () => {
    await bootApp();
    expect($('daily-notes-toggle').draggable).toBe(false);
    expect($('tags-toggle').draggable).toBe(false);
    expect($('trash-toggle').draggable).toBe(false);
    expect(document.body.dataset.sidebarLocked).toBe('on');
  });

  test('unlocking makes every section title draggable', async () => {
    await bootApp();
    const lock = $('set-tree').querySelector('[data-setting="sidebarSectionsLocked"]');
    lock.checked = false;
    lock.dispatchEvent(new Event('change', { bubbles: true }));
    expect($('daily-notes-toggle').draggable).toBe(true);
    expect($('tags-toggle').draggable).toBe(true);
    expect($('trash-toggle').draggable).toBe(true);
    expect(document.body.dataset.sidebarLocked).toBe('off');
  });

  test('a locked dragstart is refused: the order never changes', async () => {
    await bootApp();
    const before = qa('#sidebar [data-sidebar-section]').map((el) => el.dataset.sidebarSection);
    const dragstart = new Event('dragstart', { bubbles: true, cancelable: true });
    dragstart.dataTransfer = { effectAllowed: null, setData: () => {} };
    $('trash-toggle').dispatchEvent(dragstart);
    expect(dragstart.defaultPrevented).toBe(true);
    const after = qa('#sidebar [data-sidebar-section]').map((el) => el.dataset.sidebarSection);
    expect(after).toEqual(before);
  });
});

describe('dragging a section title reorders the sidebar (#115)', () => {
  function unlock() {
    const lock = $('set-tree').querySelector('[data-setting="sidebarSectionsLocked"]');
    lock.checked = false;
    lock.dispatchEvent(new Event('change', { bubbles: true }));
  }

  // Stubs getBoundingClientRect for the three sections as if stacked
  // vertically in their default order, 20px tall each.
  function stackSectionsVertically() {
    const order = ['daily-notes', 'tags', 'collections', 'comments', 'trash'];
    order.forEach((key, i) => {
      $(`${key}-section`).getBoundingClientRect = () => ({ top: i * 20, height: 20, bottom: i * 20 + 20 });
    });
  }

  test('dropping Trash above Tags moves it there and persists the order', async () => {
    await bootApp();
    unlock();
    stackSectionsVertically();

    const dataTransfer = { effectAllowed: null, setData: () => {} };
    const dragstart = new Event('dragstart', { bubbles: true, cancelable: true });
    dragstart.dataTransfer = dataTransfer;
    $('trash-toggle').dispatchEvent(dragstart);
    expect(dragstart.defaultPrevented).toBe(false);

    // Tags occupies [20, 40); clientY=25 is above its midpoint (30), so
    // the dragged section (Trash) lands right before it.
    const dragover = new MouseEvent('dragover', { bubbles: true, cancelable: true, clientY: 25 });
    dragover.dataTransfer = dataTransfer;
    $('tags-section').dispatchEvent(dragover);

    const dragend = new Event('dragend', { bubbles: true, cancelable: true });
    dragend.dataTransfer = dataTransfer;
    $('trash-toggle').dispatchEvent(dragend);

    const order = qa('#sidebar [data-sidebar-section]').map((el) => el.dataset.sidebarSection);
    expect(order).toEqual(['daily-notes', 'trash', 'tags', 'collections', 'comments']);
    expect(JSON.parse(localStorage.getItem('nr.sidebarSectionOrder'))).toEqual(order);
  });

  test('dragging over itself is a no-op', async () => {
    await bootApp();
    unlock();
    stackSectionsVertically();
    const before = qa('#sidebar [data-sidebar-section]').map((el) => el.dataset.sidebarSection);

    const dataTransfer = { effectAllowed: null, setData: () => {} };
    const dragstart = new Event('dragstart', { bubbles: true, cancelable: true });
    dragstart.dataTransfer = dataTransfer;
    $('trash-toggle').dispatchEvent(dragstart);

    const dragover = new MouseEvent('dragover', { bubbles: true, cancelable: true, clientY: 45 });
    dragover.dataTransfer = dataTransfer;
    $('trash-section').dispatchEvent(dragover);

    const after = qa('#sidebar [data-sidebar-section]').map((el) => el.dataset.sidebarSection);
    expect(after).toEqual(before);
  });
});

describe('remembers the last notebook opened (#115)', () => {
  test('nothing remembered yet: opens the first notebook', async () => {
    await bootApp();
    expect($('notebooks').value).toBe('alpha');
  });

  test('reopens the remembered notebook instead of the first one', async () => {
    localStorage.setItem('nr.lastNotebook', 'beta');
    await bootApp();
    expect($('notebooks').value).toBe('beta');
  });

  test('a remembered notebook that no longer exists falls back to the first', async () => {
    localStorage.setItem('nr.lastNotebook', 'gone');
    await bootApp();
    expect($('notebooks').value).toBe('alpha');
  });

  test('switching notebooks updates the memory', async () => {
    await bootApp();
    expect($('notebooks').value).toBe('alpha');
    $('notebooks').value = 'beta';
    $('notebooks').dispatchEvent(new Event('change', { bubbles: true }));
    await until(() => localStorage.getItem('nr.lastNotebook') === 'beta', 'switched to beta');
  });
});
