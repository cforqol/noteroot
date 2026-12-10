/**
 * Integration tests for #260: the Collections sidebar section (saved
 * searches). Own fake server and own app.js instance per test, same
 * pattern as duplicates-report.test.js.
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
  json: async () => {
    if (body === undefined) throw new Error('no body');
    return body;
  },
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
  clone() { return this; },
});

let requests;
let server;

function resetServer() {
  requests = [];
  server = {
    colls: [],
    nextId: 1,
    locked: false,
    encLocked: false,
    deleteStatus: 204,
    listStatus: 200,
    hits: { 'q-quick': [{ path: 'a.md', title: 'Alpha', snippet: 'the <b>quick</b> fox' }] },
  };
}

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const method = (init.method || 'GET').toUpperCase();
  const route = `${method} ${u.pathname}`;
  requests.push(`${route}${u.search}`);
  const body = init.body && typeof init.body === 'string' && init.body.startsWith('{') ? JSON.parse(init.body) : {};
  const coll = u.pathname.match(/^\/n\/nb\/collections\/([^/]+)(\/notes)?$/);
  if (coll) {
    const c = server.colls.find((x) => x.id === decodeURIComponent(coll[1]));
    if (!c) return respond(404, { error: 'no such collection' });
    if (coll[2] && method === 'GET') {
      return respond(200, { collection: c, query: c.query, hits: server.hits[c.query] ?? [] });
    }
    if (method === 'PATCH') {
      if (body.name && server.colls.some((x) => x.id !== c.id && x.name.toLowerCase() === body.name.toLowerCase())) {
        return respond(409, { error: 'a collection with that name already exists' });
      }
      Object.assign(c, body);
      return respond(200, c);
    }
    if (method === 'DELETE') {
      if (server.deleteStatus !== 204) return respond(server.deleteStatus, { error: 'storage is read only' });
      server.colls = server.colls.filter((x) => x !== c);
      return respond(204, undefined);
    }
  }
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, {
      name: '', path: '', isDir: true,
      children: [{ name: 'a.md', path: 'a.md', isDir: false, modTime: 1 }],
    });
    case 'GET /n/nb/note': return respond(200, { path: u.searchParams.get('path'), title: 'T', html: '<p>body</p>', outgoing: [], backlinks: [] });
    case 'GET /n/nb/raw': return respond(200, 'body\n');
    case 'GET /n/nb/contentlock': return respond(200, { locked: server.locked, unlocked: !server.locked });
    case 'GET /n/nb/encryption': return respond(200, { enabled: false, locked: false, pending: '', job: null });
    case 'GET /n/nb/trash': return respond(200, { retentionDays: 30, entries: [] });
    case 'GET /n/nb/tags': return respond(200, { tags: {} });
    case 'GET /n/nb/folder-prefs': return respond(200, {});
    case 'GET /n/nb/plugins/panels': return respond(200, { panels: [] });
    case 'POST /n/nb/folder': return respond(201, body);
    case 'GET /n/nb/collections':
      if (server.encLocked) return respond(423, { error: 'notebook is locked', code: 'encryption_locked' });
      if (server.listStatus !== 200) return respond(server.listStatus, { error: 'collections unavailable' });
      return respond(200, { collections: server.colls });
    case 'POST /n/nb/collections': {
      if (server.colls.some((x) => x.name.toLowerCase() === body.name.toLowerCase())) {
        return respond(409, { error: 'a collection with that name already exists' });
      }
      const c = { id: `id${server.nextId++}`, name: body.name.trim(), query: body.query.trim() };
      server.colls.push(c);
      return respond(201, c);
    }
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
const q = (sel) => document.querySelector(sel);
const qa = (sel) => [...document.querySelectorAll(sel)];
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond, label = 'condition', tries = 600) {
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
  await until(() => !$('collections-section').hidden, 'collections section shown');
}

async function submitDialog(values = {}) {
  await until(() => q('.dialog form'), 'dialog');
  for (const [name, v] of Object.entries(values)) q(`.dialog [name="${name}"]`).value = v;
  q('.dialog form').dispatchEvent(new Event('submit', { cancelable: true }));
}

const names = () => qa('#collections-list .collection-item').map((b) => b.textContent);
const seed = (name, query) => {
  const c = { id: `id${server.nextId++}`, name, query };
  server.colls.push(c);
  return c;
};

beforeEach(() => {
  jest.resetModules();
  localStorage.clear();
  resetServer();
  freshDom();
});

describe('#260 collections section', () => {
  test('with no collections the section shows an empty state with a create action', async () => {
    await bootApp();
    expect($('collections-list').textContent).toMatch(/No collections yet/);
    expect(q('#collections-list .collection-create-empty')).not.toBeNull();
    expect($('collections-section').dataset.sidebarSection).toBe('collections');
  });

  test('lists collections by name', async () => {
    seed('Quick', 'q-quick');
    seed('Work', 'q-work');
    await bootApp();
    await until(() => names().length === 2, 'collections listed');
    expect(names()).toEqual(['Quick', 'Work']);
  });

  test('choosing a collection lists its notes and a note opens as from search', async () => {
    seed('Quick', 'q-quick');
    await bootApp();
    await until(() => names().length === 1, 'listed');
    q('#collections-list .collection-item').click();
    await until(() => q('#note .collection-summary'), 'results shown');
    expect(q('#note .collection-summary').textContent).toMatch(/1 note in .Quick./);
    expect(q('#note .hit-snippet b').textContent).toBe('quick');
    expect(requests).toContain('GET /n/nb/collections/id1/notes?limit=50');
    expect(q('#collections-list .collection-item[aria-current="true"]')).not.toBeNull();
    q('#note .node.hit').click();
    await until(() => requests.some((r) => r.startsWith('GET /n/nb/note?path=a.md')), 'note requested');
  });

  test('a collection that matches nothing says so', async () => {
    seed('Empty', 'q-none');
    await bootApp();
    await until(() => names().length === 1, 'listed');
    q('#collections-list .collection-item').click();
    await until(() => q('#note .collection-summary'), 'results shown');
    expect(q('#note .collection-summary').textContent).toMatch(/0 notes in/);
  });

  test('creating a collection adds it to the list', async () => {
    await bootApp();
    $('collections-add').click();
    await submitDialog({ name: ' Quick ', query: ' q-quick ' });
    await until(() => names().length === 1, 'new collection listed');
    expect(names()).toEqual(['Quick']);
    expect(requests).toContain('POST /n/nb/collections');
  });

  test('the form refuses an empty name or query without a request', async () => {
    await bootApp();
    $('collections-add').click();
    await submitDialog({ name: '  ', query: 'x' });
    await until(() => !q('.dialog-error').hidden, 'problem shown');
    expect(q('.dialog-error').textContent).toMatch(/name/i);
    expect(requests).not.toContain('POST /n/nb/collections');
    q('.dialog .dialog-buttons button').click(); // Cancel
  });

  test('a rejected name keeps the typed values and the list intact', async () => {
    seed('Quick', 'q-quick');
    await bootApp();
    await until(() => names().length === 1, 'listed');
    $('collections-add').click();
    await submitDialog({ name: 'quick', query: 'my long query' });
    await until(() => q('.dialog [role="alert"]')?.textContent.includes('already exists'), 'error shown in the form');
    expect(q('.dialog [name="name"]').value).toBe('quick');
    expect(q('.dialog [name="query"]').value).toBe('my long query');
    expect(names()).toEqual(['Quick']);
  });

  test('editing renames and changes the query; the open view follows', async () => {
    seed('Quick', 'q-quick');
    await bootApp();
    await until(() => names().length === 1, 'listed');
    q('#collections-list .collection-item').click();
    await until(() => q('#note .collection-summary'), 'results shown');
    q('#collections-list .collection-edit').click();
    await submitDialog({ name: 'Fast', query: 'q-none' });
    await until(() => names()[0] === 'Fast', 'renamed');
    const patch = requests.find((r) => r.startsWith('PATCH /n/nb/collections/id1'));
    expect(patch).toBeTruthy();
    await until(() => q('#note .collection-summary')?.textContent.includes('0 notes in “Fast”'), 'view refreshed');
  });

  test('deleting asks first, and Cancel sends nothing', async () => {
    seed('Quick', 'q-quick');
    await bootApp();
    await until(() => names().length === 1, 'listed');
    q('#collections-list .collection-delete').click();
    await until(() => q('.dialog form'), 'confirmation');
    q('.dialog .dialog-buttons button').click(); // Cancel
    await sleep(20);
    expect(requests.some((r) => r.startsWith('DELETE'))).toBe(false);
    expect(names()).toEqual(['Quick']);

    q('#collections-list .collection-delete').click();
    await until(() => q('.dialog form'), 'confirmation');
    q('.dialog form').dispatchEvent(new Event('submit', { cancelable: true }));
    await until(() => names().length === 0, 'deleted');
    expect(requests).toContain('DELETE /n/nb/collections/id1');
    expect($('collections-list').textContent).toMatch(/No collections yet/);
  });

  test('deleting the open collection clears its results', async () => {
    seed('Quick', 'q-quick');
    await bootApp();
    await until(() => names().length === 1, 'listed');
    q('#collections-list .collection-item').click();
    await until(() => q('#note .collection-summary'), 'results shown');
    q('#collections-list .collection-delete').click();
    await until(() => q('.dialog form'), 'confirmation');
    q('.dialog form').dispatchEvent(new Event('submit', { cancelable: true }));
    await until(() => !q('#note .collection-summary'), 'results cleared');
  });

  test('the open list refreshes after a note changes', async () => {
    seed('Quick', 'q-quick');
    await bootApp();
    await until(() => names().length === 1, 'listed');
    q('#collections-list .collection-item').click();
    await until(() => q('#note .collection-summary'), 'results shown');
    expect(qa('#note .node.hit')).toHaveLength(1);
    server.hits['q-quick'].push({ path: 'b.md', title: 'Beta', snippet: 'quick again' });
    $('new-folder').click(); // any tree change schedules the refresh
    await submitDialog({ name: 'x' });
    await until(() => qa('#note .node.hit').length === 2, 'list refreshed', 1000);
  });

  test('a failed load shows the error in the section and keeps it usable', async () => {
    server.listStatus = 500;
    await bootApp();
    expect($('collections-list').textContent).toMatch(/Could not load collections/);
    expect(q('#collections-list [role="alert"]')).not.toBeNull();
    expect($('collections-add')).not.toBeNull();
  });

  test('a locked notebook shows no collection names', async () => {
    server.locked = true;
    seed('Secret plans', 'q-secret');
    globalThis.fetch = fakeFetch;
    window.fetch = fakeFetch;
    await import('../../app.js');
    await until(() => $('notebooks').value === 'nb', 'booted');
    await until(() => !$('tree-locked').hidden, 'locked placeholder');
    await sleep(50);
    expect($('collections-section').hidden).toBe(true);
    expect(document.body.textContent).not.toContain('Secret plans');
    expect(requests.some((r) => r.includes('/collections'))).toBe(false);
  });

  test('an encrypted notebook that is still locked answers 423 and shows no section', async () => {
    server.encLocked = true;
    seed('Secret plans', 'q-secret');
    globalThis.fetch = fakeFetch;
    window.fetch = fakeFetch;
    await import('../../app.js');
    await until(() => $('notebooks').value === 'nb', 'booted');
    await until(() => requests.includes('GET /n/nb/collections'), 'asked');
    await sleep(50);
    expect($('collections-section').hidden).toBe(true);
    expect(document.body.textContent).not.toContain('Secret plans');
  });

  test('saving an edit that changes nothing sends no request', async () => {
    seed('Quick', 'q-quick');
    await bootApp();
    await until(() => names().length === 1, 'listed');
    q('#collections-list .collection-edit').click();
    await submitDialog({});
    await sleep(30);
    expect(requests.some((r) => r.startsWith('PATCH'))).toBe(false);
  });

  test('a failed delete keeps the collection and says why', async () => {
    seed('Quick', 'q-quick');
    server.deleteStatus = 500;
    await bootApp();
    await until(() => names().length === 1, 'listed');
    q('#collections-list .collection-delete').click();
    await until(() => q('.dialog form'), 'confirmation');
    q('.dialog form').dispatchEvent(new Event('submit', { cancelable: true }));
    await until(() => document.body.textContent.includes('Could not delete the collection'), 'error shown');
    expect(names()).toEqual(['Quick']);
  });

  test('the section header and rows are reachable by keyboard and labelled', async () => {
    seed('Quick', 'q-quick');
    await bootApp();
    await until(() => names().length === 1, 'listed');
    expect($('collections-toggle').getAttribute('aria-expanded')).toBe('true');
    expect($('collections-toggle').getAttribute('aria-controls')).toBe('collections-list');
    expect($('collections-list').getAttribute('role')).toBe('list');
    expect($('collections-list').getAttribute('aria-label')).toBe('Collections');
    expect($('collections-add').getAttribute('aria-label')).toBe('New collection');
    expect(q('#collections-list .collection-edit').getAttribute('aria-label')).toBe('Edit collection Quick');
    $('collections-toggle').click();
    expect($('collections-list').hidden).toBe(true);
    expect($('collections-toggle').getAttribute('aria-expanded')).toBe('false');
  });
});
