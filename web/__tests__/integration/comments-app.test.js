/**
 * Integration tests for #363: comments in the app. The tree hides `_comments`, the sidebar Comments
 * section lists them with an orphan badge, the note panel lists a note's comments apart from its other
 * links, and a comment link opens the popup instead of navigating. Own fake server and own app.js
 * instance per test, same pattern as collections-sidebar.test.js.
 */
import { jest } from '@jest/globals';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import { mintId } from '../../lib/frontmatter.js';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const ID = mintId({ now: 1700000000000, random: () => new Uint8Array(10).fill(7) });
const ID2 = mintId({ now: 1700000000001, random: () => new Uint8Array(10).fill(9) });
const CPATH = `_comments/${ID}.md`;
const SOURCE = `see [[${ID}|the text]] here\n`;

const respond = (status, body, headers = {}) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: (n) => headers[n] ?? '' },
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
    commentsStatus: 200,
    comments: [
      { path: CPATH, id: ID, title: 'Comment: the text', linkedFrom: ['a.md'], orphan: false },
      { path: `_comments/${ID2}.md`, id: ID2, title: 'Comment: lonely', linkedFrom: [], orphan: true },
    ],
  };
}

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const method = (init.method || 'GET').toUpperCase();
  const route = `${method} ${u.pathname}`;
  requests.push({ route, path: u.searchParams.get('path'), body: init.body });
  const path = u.searchParams.get('path');
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, {
      name: '', path: '', isDir: true,
      children: [
        { name: 'a.md', path: 'a.md', isDir: false, modTime: 1 },
        { name: '_comments', path: '_comments', isDir: true, children: [{ name: `${ID}.md`, path: CPATH, isDir: false, modTime: 1 }] },
      ],
    });
    case 'GET /n/nb/note':
      if (path === CPATH) return respond(200, { path, title: 'Comment: the text', sha: 'c1', html: '<p>my <strong>remark</strong></p>', outgoing: [], backlinks: [] });
      return respond(200, {
        path,
        title: 'A',
        sha: 'v1',
        html: `<p data-sl="0-0">see <a class="wikilink" href="#" data-path="${CPATH}">the text</a> here</p>`,
        outgoing: [{ path: CPATH, label: 'the text' }, { path: 'b.md', label: 'B' }],
        backlinks: [{ path: `x/_comments/${ID2}.md`, title: 'odd' }, { path: 'c.md', title: 'C' }],
      });
    case 'GET /n/nb/raw': return respond(200, SOURCE, { ETag: '"v1"' });
    case 'PUT /n/nb/note': return respond(200, { sha: 'v2' });
    case 'GET /n/nb/comments':
      if (server.commentsStatus !== 200) return respond(server.commentsStatus, { error: 'nope' });
      return respond(200, { comments: server.comments });
    case 'GET /n/nb/contentlock': return respond(200, { locked: false, unlocked: true });
    case 'GET /n/nb/encryption': return respond(200, { enabled: false, locked: false, pending: '', job: null });
    case 'GET /n/nb/trash': return respond(200, { retentionDays: 30, entries: [] });
    case 'GET /n/nb/tags': return respond(200, { tags: {} });
    case 'GET /n/nb/folder-prefs': return respond(200, {});
    case 'GET /n/nb/plugins/panels': return respond(200, { panels: [] });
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
}

const openA = async () => {
  q('#tree [data-path="a.md"]').click();
  await until(() => q('#note a.comment'), 'note drawn');
};

beforeEach(() => {
  jest.resetModules();
  localStorage.clear();
  resetServer();
  freshDom();
});

describe('#363 comments in the app', () => {
  test('the tree does not show the _comments folder', async () => {
    await bootApp();
    expect(qa('#tree .node').map((n) => n.dataset.path)).toEqual(['a.md']);
  });

  test('the sidebar lists the comments with a badge on an orphan and opens one', async () => {
    await bootApp();
    await until(() => !$('comments-section').hidden, 'comments section shown');
    expect($('comments-count').textContent).toBe('(2, 1 not linked)');
    const rows = qa('#comments-list .comment-item');
    expect(rows.map((r) => r.querySelector('.comment-item-link').textContent)).toEqual(['the text', 'lonely']);
    expect(rows[1].querySelector('.badge-orphan')).not.toBeNull();
    expect(rows[0].querySelector('.badge-orphan')).toBeNull();
    rows[0].querySelector('.comment-item-link').click();
    await until(() => $('note').textContent.includes('remark'), 'comment note opened');
  });

  test('the section header folds the list', async () => {
    await bootApp();
    await until(() => !$('comments-section').hidden, 'comments section shown');
    $('comments-toggle').click();
    expect($('comments-list').hidden).toBe(true);
    expect($('comments-toggle').getAttribute('aria-expanded')).toBe('false');
    $('comments-toggle').click();
    expect($('comments-list').hidden).toBe(false);
  });

  test('without comments, or when the list cannot be had, the section stays hidden', async () => {
    server.commentsStatus = 423;
    const warn = jest.spyOn(console, 'warn').mockImplementation(() => {});
    await bootApp();
    await until(() => requests.some((r) => r.route === 'GET /n/nb/comments'), 'asked');
    await sleep(20);
    expect($('comments-section').hidden).toBe(true);
    warn.mockRestore();
  });

  test('the note panel lists the comments apart from outgoing links and backlinks', async () => {
    await bootApp();
    await openA();
    await until(() => !$('rp-comments').hidden, 'comments in panel');
    expect(qa('#rp-comments a.wikilink.comment').map((a) => a.textContent)).toEqual(['the text']);
    expect(qa('#rp-out .rp-list a').map((a) => a.textContent)).toEqual(['B']);
    expect(qa('#rp-back .rp-list a').map((a) => a.textContent)).toEqual(['C']);
  });

  test('a comment link in the note opens the popup with the body and does not navigate', async () => {
    await bootApp();
    await openA();
    q('#note a.comment').click();
    await until(() => q('.cm-pop:not([hidden]) .cm-body strong'), 'popup body');
    expect(q('.cm-pop .cm-body').textContent).toBe('my remark');
    expect($('note').textContent).toContain('see the text here'); // still the same note
  });

  test('Remove link writes the note without the link and keeps the comment note', async () => {
    await bootApp();
    await openA();
    q('#note a.comment').click();
    await until(() => q('.cm-pop:not([hidden]) .cm-body strong'), 'popup body');
    [...qa('.cm-pop button')].find((b) => b.textContent === 'Remove link').click();
    // (opening a note without frontmatter makes the app save one first; the unlink is the other write)
    const unlinked = () => requests.find((r) => r.route === 'PUT /n/nb/note' && r.body === 'see the text here\n');
    await until(unlinked, 'saved');
    expect(unlinked().path).toBe('a.md');
    expect(requests.some((r) => r.route === 'DELETE /n/nb/note')).toBe(false);
  });
});
