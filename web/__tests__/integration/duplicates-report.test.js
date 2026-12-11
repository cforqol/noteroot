/**
 * Integration tests for #263 and #312: the near-duplicate report, opened
 * from Settings > Data. Own fake server and own app.js instance per test, same pattern
 * as sidebar-features.test.js.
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
    builds: 0,
    locked: false,
    dupStatus: 200,
    report: {
      distance: 10,
      groups: [{ size: 2, notes: [{ path: 'a.md', title: 'Alpha', distance: 0 }, { path: 'b.md', title: 'Beta', distance: 4 }] }],
    },
  };
}

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const method = (init.method || 'GET').toUpperCase();
  const route = `${method} ${u.pathname}`;
  requests.push(`${route}${u.search}`);
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, {
      name: '', path: '', isDir: true,
      children: [
        { name: 'a.md', path: 'a.md', isDir: false, modTime: 1 },
        { name: 'b.md', path: 'b.md', isDir: false, modTime: 1 },
      ],
    });
    case 'GET /n/nb/note': return respond(200, { path: u.searchParams.get('path'), title: 'T', html: '<p>body</p>', outgoing: [], backlinks: [] });
    case 'GET /n/nb/raw': return respond(200, 'body\n');
    case 'GET /n/nb/contentlock': return respond(200, { locked: server.locked, unlocked: !server.locked });
    case 'GET /n/nb/encryption': return respond(200, { enabled: false, locked: false, pending: '', job: null });
    case 'GET /n/nb/trash': return respond(200, { retentionDays: 30, entries: [] });
    case 'GET /n/nb/tags': return respond(200, { tags: {} });
    case 'GET /n/nb/duplicates':
      if (server.builds > 0) {
        server.builds -= 1;
        return respond(202, { building: true, indexed: 3, total: 10 });
      }
      if (server.dupStatus !== 200) return respond(server.dupStatus, { error: 'index update failed' });
      return respond(200, server.report);
    case 'GET /n/nb/folder-prefs': return respond(200, {});
    case 'GET /n/nb/plugins/panels': return respond(200, { panels: [] });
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

async function bootApp({ locked = false } = {}) {
  globalThis.fetch = fakeFetch;
  window.fetch = fakeFetch;
  await import('../../app.js');
  await until(() => $('notebooks').value === 'nb', 'booted');
  await until(() => qa('#tree .node').length > 0, 'tree drawn');
  if (!locked) await until(() => !$('tags-section').hidden, 'tags section shown');
}

beforeEach(() => {
  jest.resetModules();
  localStorage.clear();
  resetServer();
  freshDom();
});

describe('#263 near-duplicate report', () => {
  test('Settings > Data offers the report; nothing is requested until it is asked for', async () => {
    await bootApp();
    expect($('set-data').contains($('dup-open'))).toBe(true);
    expect(requests.some((r) => r.includes('/duplicates'))).toBe(false);
  });

  test('opening it lists the groups, and a note opens in the editor view', async () => {
    await bootApp();
    $('dup-open').click();
    await until(() => document.querySelector('.dup-report .dup-group'), 'report shown');
    expect(document.querySelector('.dialog').textContent).toContain('Alpha');
    expect(document.querySelector('.dialog').textContent).toContain('94% similar');
    expect(document.querySelector('.dialog').textContent).toMatch(/only reported/);
    expect(document.querySelector('.dialog').textContent).toMatch(/almost identical/i);
    expect(document.querySelector('.dialog').textContent).toMatch(/not.*related/i);
    qa('.dup-note')[1].click();
    await until(() => requests.includes('GET /n/nb/note?path=b.md'), 'note requested');
  });

  test('shows indexing progress while the first build runs, then the report', async () => {
    server.builds = 1;
    await bootApp();
    $('dup-open').click();
    await until(() => document.querySelector('.dialog [role=status]')?.textContent.includes('3 of 10'), 'progress shown');
    await until(() => document.querySelector('.dup-report'), 'report after the build');
  });

  test('an empty report says so', async () => {
    server.report = { distance: 10, groups: [] };
    await bootApp();
    $('dup-open').click();
    await until(() => document.querySelector('.dialog')?.textContent.includes('No near-duplicate notes'), 'empty state');
  });

  test('a failure shows an alert and leaves the app usable', async () => {
    server.dupStatus = 500;
    await bootApp();
    $('dup-open').click();
    await until(() => document.querySelector('.dup-box [role=alert]'), 'error shown');
    expect(document.querySelector('.dup-box [role=alert]').textContent).toContain('index update failed');
    expect($('tags-section').hidden).toBe(false);
  });

  test('the control is a labelled button in Settings > Data, not in the sidebar, and closes Settings', async () => {
    await bootApp();
    const b = $('dup-open');
    expect(b.tagName).toBe('BUTTON');
    expect(b.type).toBe('button');
    expect(b.textContent.trim()).toMatch(/^Find/);
    expect($('tags-section').contains(b)).toBe(false);
    expect($('sidebar').contains(b)).toBe(false);
    $('settings-modal').hidden = false;
    b.click();
    await until(() => document.querySelector('.dup-report'), 'report shown');
    expect($('settings-modal').hidden).toBe(true);
  });

  test('closing the report puts the focus back on the Settings button, not on a hidden control', async () => {
    await bootApp();
    $('settings-modal').hidden = false;
    $('dup-open').click();
    await until(() => document.querySelector('.dup-report'), 'report shown');
    document.querySelector('.dialog .dialog-buttons button:last-child').click();
    await until(() => !document.querySelector('.dialog'), 'dialog closed');
    await until(() => document.activeElement === $('settingsbtn'), 'focus back on the Settings button');
  });

  test('a locked notebook is not asked for a report', async () => {
    resetServer();
    server.locked = true;
    await bootApp({ locked: true });
    $('dup-open').click();
    await until(() => /unlock/i.test($('toast').textContent), 'locked toast');
    expect(requests.some((r) => r.includes('/duplicates'))).toBe(false);
    expect(document.querySelector('.dup-box')).toBeNull();
  });
});
