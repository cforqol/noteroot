/**
 * Integration tests for #142 (trashed notes open read-only), #143
 * (daily notes get the cache dot and the note actions menu) and #144
 * (root-folder menu: cache all notes for offline). Own fake server and
 * own app.js instance per test, same pattern as sidebar-sections.test.js.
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
  clone() { return this; },
});

let requests;
let server;

function resetServer() {
  requests = [];
  server = {
    notes: {
      'a.md': { modTime: 1000, text: '# A\n' },
      'daily/2026-12-02.md': { modTime: 1000, text: '# D2\n' },
      'daily/2026-12-03.md': { modTime: 1000, text: '# D3\n' },
    },
    trash: [
      { name: 'old.md', origPath: 'old.md', deletedAt: 1700000000, expiresAt: 4102444800, html: '<p>trashed body</p><ul><li><input type="checkbox" disabled> task</li></ul>', title: 'Old' },
    ],
    lockedPaths: new Set(),
    tagBuilds: 0,
    tags: {},
  };
}

function treeJSON() {
  const dirs = {};
  const root = { name: '', path: '', isDir: true, children: [] };
  for (const [path, n] of Object.entries(server.notes)) {
    const parts = path.split('/');
    let parent = root;
    for (let i = 0; i < parts.length - 1; i += 1) {
      const dp = parts.slice(0, i + 1).join('/');
      if (!dirs[dp]) {
        dirs[dp] = { name: parts[i], path: dp, isDir: true, children: [] };
        parent.children.push(dirs[dp]);
      }
      parent = dirs[dp];
    }
    parent.children.push({ name: parts[parts.length - 1], path, isDir: false, modTime: n.modTime });
  }
  return root;
}

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const method = (init.method || 'GET').toUpperCase();
  const route = `${method} ${u.pathname}`;
  requests.push(`${route}${u.search}`);
  const path = u.searchParams.get('path');
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, treeJSON());
    case 'GET /n/nb/note': {
      if (server.lockedPaths.has(path)) return respond(423, { error: 'locked' });
      const n = server.notes[path];
      return n ? respond(200, { path, title: path, html: `<p>${n.text}</p>`, outgoing: [], backlinks: [] }) : respond(404, { error: 'not found' });
    }
    case 'GET /n/nb/raw': {
      const n = server.notes[path];
      return n ? respond(200, n.text) : respond(404, { error: 'not found' });
    }
    case 'DELETE /n/nb/note': {
      const n = server.notes[path];
      if (!n) return respond(404, { error: 'not found' });
      delete server.notes[path];
      server.trash.push({ name: path.replace(/\//g, '_'), origPath: path, deletedAt: 1700000100, expiresAt: 4102444800, html: '', title: path });
      return respond(200, {});
    }
    case 'GET /n/nb/trash': return respond(200, { retentionDays: 30, entries: server.trash.map(({ html: _h, title: _t, ...e }) => e) });
    case 'GET /n/nb/trash/note': {
      const e = server.trash.find((t) => t.name === u.searchParams.get('name'));
      return e ? respond(200, e) : respond(404, { error: 'not found' });
    }
    case 'POST /n/nb/trash/restore': {
      const i = server.trash.findIndex((t) => t.name === u.searchParams.get('name'));
      const [e] = server.trash.splice(i, 1);
      server.notes[e.origPath] = { modTime: 2000, text: 'restored\n' };
      return respond(200, { path: e.origPath });
    }
    case 'DELETE /n/nb/trash': {
      server.trash = server.trash.filter((t) => t.name !== u.searchParams.get('name'));
      return respond(200, {});
    }
    case 'GET /n/nb/contentlock': return respond(200, { locked: false, unlocked: true });
    case 'GET /n/nb/encryption': return respond(200, { enabled: false, locked: false, pending: '', job: null });
    case 'GET /n/nb/tags':
      if (server.tagBuilds > 0) {
        server.tagBuilds -= 1;
        return respond(202, { building: true, indexed: 3, total: 10 });
      }
      return respond(200, { tags: server.tags });
    case 'GET /n/nb/folder-prefs': return respond(200, {});
    case 'GET /n/nb/plugins/panels': return respond(200, { panels: [] });
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
const qa = (sel) => [...document.querySelectorAll(sel)];
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond, label = 'condition', tries = 400) {
  for (let i = 0; i < tries; i += 1) {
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
  await until(() => $('notebooks').value === 'nb', 'booted');
  await until(() => qa('#tree .node').length > 0, 'tree drawn');
  await until(() => qa('#daily-notes-list .daily-note-item').length > 0, 'daily notes drawn');
  await until(() => qa('#trash-sidebar-list .trash-item').length > 0, 'trash drawn');
}

const clickMenuItem = async (label) => {
  const item = qa('.ctx-menu .ctx-item').find((b) => b.textContent === label);
  if (!item) throw new Error(`no menu item "${label}" in: ${qa('.ctx-menu .ctx-item').map((b) => b.textContent)}`);
  item.click();
};

beforeEach(() => {
  jest.resetModules();
  localStorage.clear();
  resetServer();
  freshDom();
});

describe('#142 a trashed note opens read-only', () => {
  const openTrashed = async () => {
    qa('#trash-sidebar-list .trash-path')[0].click();
    await until(() => document.querySelector('#note .trash-banner'), 'trashed note shown');
  };

  test('clicking a trash entry shows the note with an "in the trash" banner', async () => {
    await bootApp();
    await openTrashed();
    expect($('note').textContent).toContain('trashed body');
    expect(document.querySelector('.trash-banner-text').textContent).toMatch(/^In the trash — read-only\. old\.md/);
    expect(requests).toContain('GET /n/nb/trash/note?name=old.md');
    expect(qa('#trash-sidebar-list .trash-item')[0].classList.contains('active')).toBe(true);
  });

  test('no way to edit: Edit and the note menu are hidden, the checkbox stays disabled', async () => {
    await bootApp();
    await openTrashed();
    expect($('editbtn').hidden).toBe(true);
    expect($('notemenu').hidden).toBe(true);
    expect($('editor').hidden).toBe(true);
    expect(document.querySelector('#note input[type=checkbox]').disabled).toBe(true);
  });

  test('the edit shortcut and a checkbox click send no write request', async () => {
    await bootApp();
    await openTrashed();
    const before = requests.length;
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'e', bubbles: true }));
    document.querySelector('#note input[type=checkbox]').click();
    await sleep(30);
    expect($('editor').hidden).toBe(true);
    const writes = requests.slice(before).filter((r) => !r.startsWith('GET '));
    expect(writes).toEqual([]);
  });

  test('Restore from the banner restores and opens the note, editable again', async () => {
    await bootApp();
    await openTrashed();
    document.getElementById('trash-banner-restore').click();
    await until(() => requests.some((r) => r.startsWith('POST /n/nb/trash/restore?')), 'restore request');
    await until(() => !document.querySelector('#note .trash-banner') && $('editbtn').hidden === false, 'opened as a normal note');
    expect(server.notes['old.md']).toBeDefined();
  });

  test('Delete permanently asks first, then removes the entry and clears the view', async () => {
    await bootApp();
    await openTrashed();
    document.getElementById('trash-banner-delete').click();
    await until(() => document.querySelector('dialog, .modal-content, [role=dialog]'), 'confirm dialog');
    const ok = [...document.querySelectorAll('button')].find((b) => b.textContent === 'Delete' && b.closest('[role=dialog], .modal-content, dialog'));
    ok.click();
    await until(() => requests.some((r) => r.startsWith('DELETE /n/nb/trash?')), 'delete request');
    await until(() => !document.querySelector('#note .trash-banner'), 'view cleared');
    expect(server.trash).toHaveLength(0);
  });

  test('opening a regular note afterwards leaves the trash view and the highlight', async () => {
    await bootApp();
    await openTrashed();
    qa('#tree .node').find((n) => n.dataset.path === 'a.md').click();
    await until(() => !document.querySelector('#note .trash-banner'), 'left the trash view');
    expect(qa('#trash-sidebar-list .trash-item')[0].classList.contains('active')).toBe(false);
    expect($('editbtn').hidden).toBe(false);
  });

  test('Esc leaves the trashed note', async () => {
    await bootApp();
    await openTrashed();
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    await until(() => !document.querySelector('#note .trash-banner'), 'closed by Esc');
    expect(qa('#trash-sidebar-list .trash-item')[0].classList.contains('active')).toBe(false);
  });

  test('a failed fetch shows an error and leaves the view alone', async () => {
    await bootApp();
    server.trash[0].name = 'gone.md';
    server.trash = [];
    qa('#trash-sidebar-list .trash-path')[0].click();
    await sleep(50);
    expect(document.querySelector('#note .trash-banner')).toBeNull();
    expect($('toast').hidden).toBe(false);
  });

  test('keyboard: Enter on a trash entry opens it', async () => {
    await bootApp();
    qa('#trash-sidebar-list .trash-path')[0].dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
    await until(() => document.querySelector('#note .trash-banner'), 'opened by keyboard');
  });
});

describe('#143 daily notes behave like regular notes', () => {
  test('each entry has the cache dot, uncached until the note is opened', async () => {
    await bootApp();
    const dots = qa('#daily-notes-list .daily-note-item .cache-dot');
    expect(dots).toHaveLength(2);
    expect(dots.every((d) => d.classList.contains('cache-uncached'))).toBe(true);
    expect(dots[0].title).toBe('Not available offline');
  });

  test('every entry has a ⋯ button; its menu is the regular note menu including Delete', async () => {
    await bootApp();
    const btn = qa('#daily-notes-list .row-menu')[0];
    expect(btn.getAttribute('aria-label')).toBe('Actions for 2026-12-03');
    btn.click();
    const labels = qa('.ctx-menu .ctx-item').map((b) => b.textContent);
    expect(labels).toEqual(expect.arrayContaining(['Open', 'Rename…', 'Pin', 'Delete note…']));
  });

  test('right-click opens the same menu', async () => {
    await bootApp();
    qa('#daily-notes-list .daily-note-item')[0].dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 4, clientY: 4 }));
    expect(qa('.ctx-menu .ctx-item').map((b) => b.textContent)).toContain('Delete note…');
  });

  test('Delete from a daily note moves it to the trash and updates the list and count', async () => {
    await bootApp();
    expect($('daily-notes-count').textContent).toBe('(2)');
    qa('#daily-notes-list .row-menu')[0].click();
    await clickMenuItem('Delete note…');
    await until(() => document.querySelector('[role=dialog], .modal-content, dialog'), 'confirm dialog');
    [...document.querySelectorAll('button')].find((b) => b.textContent === 'Delete').click();
    await until(() => requests.includes('DELETE /n/nb/note?path=daily%2F2026-12-03.md'), 'delete request');
    await until(() => qa('#daily-notes-list .daily-note-item').length === 1, 'list updated');
    expect($('daily-notes-count').textContent).toBe('(1)');
    await until(() => qa('#trash-sidebar-list .trash-item').length === 2, 'trash updated');
  });

  test('opening a daily note turns its dot green once it is cached', async () => {
    const store = new Map();
    global.caches = {
      open: async () => ({
        keys: async () => [...store.keys()].map((u) => ({ url: `http://x${u}` })),
        match: async (req) => store.get(new URL(req.url || req, 'http://x').pathname + new URL(req.url || req, 'http://x').search),
      }),
    };
    store.set('/n/nb/note?path=daily%2F2026-12-03.md', { headers: new Headers({ 'Last-Modified': new Date(5_000_000).toUTCString() }) });
    await bootApp();
    qa('#daily-notes-list .daily-note-link')[0].click();
    await until(() => qa('#daily-notes-list .cache-dot')[0].classList.contains('cache-fresh'), 'dot turned fresh');
    delete global.caches;
  });
});

describe('#144 root folder menu: cache all notes for offline', () => {
  const rootMenu = () => qa('#tree .root-zone .row-menu')[0];

  test('the root row has a ⋯ button offering "Cache all notes for offline"', async () => {
    await bootApp();
    rootMenu().click();
    expect(qa('.ctx-menu .ctx-item').map((b) => b.textContent)).toEqual(['Cache all notes for offline']);
  });

  test('right-clicking the root row opens it too', async () => {
    await bootApp();
    qa('#tree .root-zone')[0].dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 2, clientY: 2 }));
    expect(qa('.ctx-menu .ctx-item')).toHaveLength(1);
  });

  test('choosing it fetches the rendered view and the source of every note, then reports', async () => {
    await bootApp();
    requests.length = 0;
    rootMenu().click();
    await clickMenuItem('Cache all notes for offline');
    await until(() => $('toast').textContent.startsWith('Cached all 3 notes'), 'completion message');
    for (const p of ['a.md', 'daily%2F2026-12-02.md', 'daily%2F2026-12-03.md']) {
      expect(requests).toContain(`GET /n/nb/note?path=${p}`);
      expect(requests).toContain(`GET /n/nb/raw?path=${p}`);
    }
  });

  test('notes that cannot be read are counted, not fatal', async () => {
    await bootApp();
    server.lockedPaths.add('a.md');
    rootMenu().click();
    await clickMenuItem('Cache all notes for offline');
    await until(() => /Cached 2 of 3 notes; 1 could not be read/.test($('toast').textContent), 'summary with failures');
  });

  test('while running the menu offers Stop, and stopping keeps what was cached', async () => {
    await bootApp();
    let release;
    const gate = new Promise((r) => { release = r; });
    const inner = globalThis.fetch;
    const slow = async (url, init) => {
      if (String(url).includes('/n/nb/note?')) await gate;
      return inner(url, init);
    };
    globalThis.fetch = slow;
    window.fetch = slow;
    rootMenu().click();
    await clickMenuItem('Cache all notes for offline');
    await sleep(20);
    rootMenu().click();
    const items = qa('.ctx-menu .ctx-item').map((b) => b.textContent);
    expect(items).toHaveLength(1);
    expect(items[0]).toMatch(/^Stop caching \(\d+ of 3\)$/);
    await clickMenuItem(items[0]);
    release();
    await until(() => /^Stopped: \d+ of 3 notes cached\.$/.test($('toast').textContent), 'stopped message');
    // Starting again is allowed afterwards.
    rootMenu().click();
    expect(qa('.ctx-menu .ctx-item')[0].textContent).toBe('Cache all notes for offline');
  });

  test('a second start while one is running does not begin another job', async () => {
    await bootApp();
    let release;
    const gate = new Promise((r) => { release = r; });
    const inner = globalThis.fetch;
    globalThis.fetch = async (url, init) => { if (String(url).includes('/n/nb/note?')) await gate; return inner(url, init); };
    window.fetch = globalThis.fetch;
    requests.length = 0;
    rootMenu().click();
    await clickMenuItem('Cache all notes for offline');
    await sleep(20);
    rootMenu().click();
    expect(qa('.ctx-menu .ctx-item')[0].textContent).toMatch(/^Stop caching/);
    release();
    await until(() => $('toast').textContent.startsWith('Cached all 3 notes'), 'done');
    expect(requests.filter((r) => r.startsWith('GET /n/nb/note?'))).toHaveLength(3);
  });

  test('offline: the item is disabled and says why', async () => {
    await bootApp();
    const { setOnline } = await import('../../lib/offline.js');
    setOnline(false);
    rootMenu().click();
    const item = qa('.ctx-menu .ctx-item')[0];
    expect(item.textContent).toBe('Cache all notes for offline (you are offline)');
    expect(item.disabled).toBe(true);
    setOnline(true);
  });
});

describe('#222 tags while the index builds', () => {
  test('the tags panel shows build progress, then the tags once the server answers 200', async () => {
    // Hold the build open until the progress was asserted: a fixed count
    // let a slow runner finish the poll before the first check (flaky in CI).
    server.tagBuilds = Infinity;
    server.tags = { go: ['a.md'] };
    await bootApp();
    await until(() => $('tags-list').textContent.includes('Indexing notes'), 'progress shown');
    expect($('tags-list').textContent).toBe('Indexing notes\u2026 3 of 10');
    expect($('tags-list').querySelector('[role=status]')).not.toBeNull();
    server.tagBuilds = 0;
    await until(() => qa('#tags-list .tag-item').length === 1, 'tags drawn after the build', 1000);
    expect(requests.filter((r) => r === 'GET /n/nb/tags').length).toBeGreaterThanOrEqual(2);
  });
});
