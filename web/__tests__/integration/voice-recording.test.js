/**
 * Integration test for #94 (ADR 0014): the real index.html + app.js against a fake API and a
 * fake MediaRecorder. "Voice note" in the new-note menu uploads the take and creates a note
 * with a heading and the link; "Record voice…" in the attach menu inserts the link at the
 * caret. Nothing is uploaded before Save or Insert, a failed create keeps the take, and the
 * entry points are hidden where the browser cannot record.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const SHA = 'd'.repeat(64);
const notes = new Map([['welcome.md', 'hello']]);
const requests = [];
const uploads = [];
let slinkCalls = 0;

const respond = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: new Headers(),
  json: async () => body,
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});

function tree() {
  return {
    name: '', path: '', isDir: true,
    children: [...notes.keys()].sort().map((p) => ({ name: p, path: p, isDir: false, size: notes.get(p).length })),
  };
}

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const method = (init.method || 'GET').toUpperCase();
  const p = u.searchParams.get('path') || '';
  const route = `${method} ${u.pathname}`;
  requests.push(route);
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, tree());
    case 'GET /n/nb/tags': return respond(200, { tags: {} });
    case 'GET /api/v1/integrations/status': return respond(200, { slink: true, karakeep: false, s3: false });
    case 'GET /api/v1/integrations/slink/test': return respond(200, { ok: true });
    case 'POST /api/v1/integrations/slink/upload': slinkCalls += 1; return respond(200, { url: 'https://slink.example/x' });
    case 'POST /n/nb/resources':
      uploads.push({ filename: u.searchParams.get('filename'), type: init.headers['Content-Type'], size: init.body.size });
      return respond(201, { sha: SHA, filename: u.searchParams.get('filename'), created: true });
    case 'PUT /n/nb/note': {
      const createOnly = Object.values(init.headers || {}).includes('*');
      if (createOnly && notes.has(p)) return respond(412, { error: 'exists' });
      notes.set(p, init.body);
      return respond(200, { sha: `s-${p}` });
    }
    case 'GET /n/nb/note':
      return notes.has(p)
        ? respond(200, { path: p, id: '', title: p, tags: [], sha: `s-${p}`, html: `<p>${p}</p>` })
        : respond(404, { error: 'not found' });
    case 'GET /n/nb/raw': return notes.has(p) ? respond(200, notes.get(p)) : respond(404, { error: 'nf' });
    default: return respond(200, {});
  }
}

class FakeMR {
  constructor() { this.state = 'inactive'; FakeMR.made.push(this); }
  start() { this.state = 'recording'; }
  pause() { this.state = 'paused'; }
  resume() { this.state = 'recording'; }
  stop() {
    this.state = 'inactive';
    this.ondataavailable?.({ data: new Blob([new Uint8Array(64)]) });
    this.onstop?.();
  }
}
FakeMR.made = [];
FakeMR.isTypeSupported = (t) => t === 'audio/webm;codecs=opus';

const $ = (id) => document.getElementById(id);
const q = (sel) => document.querySelector(sel);
const qa = (sel) => [...document.querySelectorAll(sel)];
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond, label = 'condition') {
  for (let i = 0; i < 600; i += 1) {
    if (cond()) return;
    await sleep(5);
  }
  throw new Error(`timed out waiting for ${label}`);
}
const dlgBtn = (label) => qa('.dialog button').filter((b) => b.textContent === label).pop();

let tracksStopped = 0;
function installMic() {
  window.MediaRecorder = FakeMR;
  Object.defineProperty(window, 'isSecureContext', { configurable: true, value: true });
  Object.defineProperty(navigator, 'mediaDevices', {
    configurable: true,
    value: {
      getUserMedia: async () => ({ getTracks: () => [{ stop: () => { tracksStopped += 1; } }] }),
    },
  });
  window.URL.createObjectURL = () => 'blob:voice';
  window.URL.revokeObjectURL = () => {};
}

async function menuItems(openerId) {
  $(openerId).click();
  await until(() => q('.ctx-menu'), 'menu');
  return qa('.ctx-menu .ctx-item');
}

async function recordTake() {
  await until(() => dlgBtn('Record'), 'recorder dialog');
  dlgBtn('Record').click();
  await until(() => !dlgBtn('Stop').hidden, 'recording');
  dlgBtn('Stop').click();
  await until(() => !q('.rec-preview').hidden, 'preview');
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
  installMic();
  await import('../../app.js');
  await until(() => requests.includes('GET /n/nb/tree'), 'app booted');
});

beforeEach(() => {
  localStorage.setItem('nr.editorPref', 'textarea');
  requests.length = 0;
  uploads.length = 0;
});

describe('voice recordings (#94)', () => {
  test('the entry points are hidden where the browser cannot record', async () => {
    Object.defineProperty(window, 'isSecureContext', { configurable: true, value: false });
    const items = await menuItems('new-more');
    expect(items.map((b) => b.textContent)).not.toContain('Voice note');
    q('.ctx-menu').remove();
    Object.defineProperty(window, 'isSecureContext', { configurable: true, value: true });
    const again = await menuItems('new-more');
    expect(again.map((b) => b.textContent)).toContain('Voice note');
    again.find((b) => b.textContent === 'Voice note').click();
    await until(() => dlgBtn('Record'), 'dialog');
    dlgBtn('Cancel').click();
    await until(() => !q('.dialog'), 'closed');
  });

  test('a new voice note: nothing uploads before Save, then upload and create with heading and link', async () => {
    const items = await menuItems('new-more');
    items.find((b) => b.textContent === 'Voice note').click();
    await recordTake();
    expect(requests.filter((r) => r === 'POST /n/nb/resources')).toHaveLength(0);
    expect(q('input[name=name]').value).toMatch(/^Voice note \d{4}-\d{2}-\d{2} \d{4}$/);
    q('input[name=name]').value = 'standup';
    dlgBtn('Save').click();
    await until(() => notes.has('standup.md'), 'note created');
    expect(uploads).toHaveLength(1);
    expect(uploads[0].type).toBe('audio/webm');
    expect(uploads[0].filename).toMatch(/^voice-\d{4}-\d{2}-\d{2}-\d{4}\.webm$/);
    expect(notes.get('standup.md')).toMatch(
      new RegExp(`\\n# standup\\n\\n\\[Voice recording \\d{2}:\\d{2}\\]\\(/n/nb/resources/${SHA}\\)\\n$`));
    expect(slinkCalls).toBe(0);
    await until(() => !q('.dialog'), 'dialog closed');
    await until(() => requests.includes('GET /n/nb/note'), 'note opened');
    expect(tracksStopped).toBeGreaterThan(0);
  });

  test('a name that exists keeps the take; renaming and retrying saves it', async () => {
    const items = await menuItems('new-more');
    items.find((b) => b.textContent === 'Voice note').click();
    await recordTake();
    q('input[name=name]').value = 'standup';
    dlgBtn('Save').click();
    await until(() => !q('.dialog-error').hidden, 'error shown');
    expect(q('.dialog-error').textContent).toMatch(/already exists/);
    expect(q('.rec-preview').hidden).toBe(false);
    expect(dlgBtn('Retry')).toBeDefined();
    q('input[name=name]').value = 'standup two';
    dlgBtn('Retry').click();
    await until(() => notes.has('standup two.md'), 'second note created');
    await until(() => !q('.dialog'), 'closed');
  });

  test('an invalid name is refused before any upload', async () => {
    const items = await menuItems('new-more');
    items.find((b) => b.textContent === 'Voice note').click();
    await recordTake();
    q('input[name=name]').value = '../bad';
    dlgBtn('Save').click();
    await until(() => !q('.dialog-error').hidden, 'error shown');
    expect(uploads).toHaveLength(0);
    dlgBtn('Cancel').click();
    await until(() => qa('.dialog').length === 2, 'discard confirm');
    dlgBtn('Discard').click();
    await until(() => !q('.dialog'), 'closed');
  });

  test('Record voice… in the attach menu inserts a link at the caret and never uses Slink', async () => {
    q('#tree [data-path="welcome.md"]').click();
    await until(() => $('note').textContent.includes('welcome.md'), 'welcome loaded');
    await until(() => !$('editbtn').hidden, 'note open');
    $('editbtn').click();
    await until(() => !$('editor').hidden, 'editor open');
    const items = await menuItems('attachbtn');
    expect(items.map((b) => b.textContent)).toContain('Record voice…');
    items.find((b) => b.textContent === 'Record voice…').click();
    await recordTake();
    dlgBtn('Insert').click();
    await until(() => uploads.length === 1, 'uploaded');
    await until(() => $('editbody').value.includes(SHA), 'link inserted');
    expect($('editbody').value).toMatch(/\[Voice recording \d{2}:\d{2}\]/);
    expect(uploads).toHaveLength(1);
    expect(slinkCalls).toBe(0);
    await until(() => !q('.dialog'), 'closed');
  });

  test('if the editor closes while recording, Insert reports it and keeps the take', async () => {
    const items = await menuItems('attachbtn');
    items.find((b) => b.textContent === 'Record voice…').click();
    await recordTake();
    $('closebtn').click();
    await until(() => $('editor').hidden, 'editor closed');
    dlgBtn('Insert').click();
    await until(() => !q('.dialog-error').hidden, 'error shown');
    expect(q('.dialog-error').textContent).toMatch(/editor was closed/);
    expect(uploads).toHaveLength(0);
    dlgBtn('Cancel').click();
    await until(() => qa('.dialog').length === 2, 'confirm');
    dlgBtn('Discard').click();
    await until(() => !q('.dialog'), 'closed');
  });
});
