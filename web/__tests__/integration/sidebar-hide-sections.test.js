/**
 * Integration tests for #277: hiding sidebar sections. The real index.html
 * and app.js in jsdom against a fake API holding the per-user list.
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

let serverHidden = [];
let putFails = false;
let putDelays = [];
let putFailsOnce = false;
let sidebarGetFails = false;
const puts = [];

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const method = init.method || 'GET';
  const route = `${method} ${u.pathname}`;
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'alpha' }] });
    case 'GET /n/alpha/tree': return respond(200, emptyTree());
    case 'GET /api/v1/user/sidebar':
      return sidebarGetFails ? respond(500, { error: 'boom' }) : respond(200, { hidden: serverHidden });
    case 'PUT /api/v1/user/sidebar': {
      const body = JSON.parse(init.body);
      puts.push(body.hidden);
      if (putDelays.length) await sleep(putDelays.shift());
      if (putFailsOnce) { putFailsOnce = false; return respond(500, { error: 'disk full' }); }
      if (putFails) return respond(500, { error: 'disk full' });
      if (body.hidden.includes('trash')) return respond(400, { error: 'the trash section is always visible and cannot be hidden' });
      serverHidden = body.hidden;
      return respond(200, { hidden: serverHidden });
    }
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
  await until(() => $('notebooks').value === 'alpha', 'booted');
}

const off = (id) => $(`${id}-section`).classList.contains('sidebar-section-off');
const box = (id) => document.querySelector(`#sidebar-sections-settings input[data-section="${id}"]`);

beforeEach(() => {
  jest.resetModules();
  localStorage.clear();
  freshDom();
  serverHidden = [];
  putFails = false;
  putDelays = [];
  putFailsOnce = false;
  sidebarGetFails = false;
  puts.length = 0;
});

describe('hide sidebar sections (#277)', () => {
  test('the server list is applied after boot, trash stays', async () => {
    serverHidden = ['tags', 'daily-notes'];
    await bootApp();
    await until(() => off('tags'), 'tags hidden');
    expect(off('daily-notes')).toBe(true);
    expect(off('collections')).toBe(false);
    expect(off('trash')).toBe(false);
  });

  test('the settings list shows a switch per section, trash disabled', async () => {
    await bootApp();
    $('settings-btn')?.click();
    await until(() => box('tags'), 'settings list');
    expect(qa('#sidebar-sections-settings input').map((i) => i.dataset.section))
      .toEqual(['daily-notes', 'tags', 'collections', 'comments', 'trash']);
    expect(box('trash').disabled).toBe(true);
    expect(box('trash').checked).toBe(true);
  });

  test('switching a section off hides it at once, saves to the server and the browser copy', async () => {
    await bootApp();
    await until(() => box('tags'), 'settings list');
    box('tags').checked = false;
    box('tags').dispatchEvent(new Event('change', { bubbles: true }));
    expect(off('tags')).toBe(true);
    await until(() => puts.length === 1, 'saved');
    expect(puts[0]).toEqual(['tags']);
    expect(JSON.parse(localStorage.getItem('nr.sidebarHidden'))).toEqual(['tags']);
  });

  test('every other section hidden: the trash and the notebook tree remain', async () => {
    serverHidden = ['daily-notes', 'tags', 'collections'];
    await bootApp();
    await until(() => off('collections'), 'all hidden');
    expect(off('trash')).toBe(false);
    expect($('tree')).not.toBeNull();
    expect($('tree').closest('#sidebar')).not.toBeNull();
  });

  test('a failed save puts the section back and says so', async () => {
    await bootApp();
    await until(() => box('tags'), 'settings list');
    putFails = true;
    box('tags').checked = false;
    box('tags').dispatchEvent(new Event('change', { bubbles: true }));
    await until(() => !off('tags'), 'reverted');
    expect($('toast').textContent).toMatch(/could not save the sidebar sections/i);
    expect(box('tags').checked).toBe(true);
    expect(JSON.parse(localStorage.getItem('nr.sidebarHidden'))).toEqual([]);
  });

  test('an unknown stored id is ignored and the browser copy covers a failed read', async () => {
    localStorage.setItem('nr.sidebarHidden', JSON.stringify(['collections', 'gone']));
    sidebarGetFails = true;
    await bootApp();
    expect(off('collections')).toBe(true);
    expect(off('tags')).toBe(false);
    expect(qa('.sidebar-section-off')).toHaveLength(1);
  });

  test('an id this build does not know survives a toggle', async () => {
    serverHidden = ['tags', 'future-section'];
    await bootApp();
    await until(() => off('tags'), 'loaded');
    box('daily-notes').checked = false;
    box('daily-notes').dispatchEvent(new Event('change', { bubbles: true }));
    await until(() => puts.length === 1, 'saved');
    expect(puts[0]).toEqual(['daily-notes', 'future-section', 'tags']);
  });

  test('quick toggles are saved in order, the last one wins on the server', async () => {
    await bootApp();
    await until(() => box('tags'), 'settings list');
    putDelays = [40, 0];
    box('tags').checked = false;
    box('tags').dispatchEvent(new Event('change', { bubbles: true }));
    box('collections').checked = false;
    box('collections').dispatchEvent(new Event('change', { bubbles: true }));
    await until(() => serverHidden.length === 2, 'both saved');
    expect(serverHidden).toEqual(['collections', 'tags']);
    expect(puts[puts.length - 1]).toEqual(['collections', 'tags']);
  });

  test('a save that fails while a newer change is queued does not undo the newer change', async () => {
    await bootApp();
    await until(() => box('tags'), 'settings list');
    putDelays = [40];
    putFailsOnce = true;
    box('tags').checked = false;
    box('tags').dispatchEvent(new Event('change', { bubbles: true }));
    await until(() => puts.length === 1, 'first save in flight');
    box('collections').checked = false;
    box('collections').dispatchEvent(new Event('change', { bubbles: true }));
    await until(() => serverHidden.length === 2, 'newer save accepted');
    expect(off('tags')).toBe(true);
    expect(off('collections')).toBe(true);
    expect(serverHidden).toEqual(['collections', 'tags']);
  });

  test('a late server answer does not overwrite a change made meanwhile', async () => {
    serverHidden = ['collections'];
    await bootApp();
    box('tags').checked = false;
    box('tags').dispatchEvent(new Event('change', { bubbles: true }));
    await until(() => serverHidden.includes('tags'), 'saved');
    expect(off('tags')).toBe(true);
  });
});
