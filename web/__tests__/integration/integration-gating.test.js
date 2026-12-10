/**
 * Integration test for #197: a configured integration whose check fails
 * is treated as disabled. Slink image uploads fall back to the notebook's
 * own storage with a message, the Karakeep bookmarks button is disabled
 * with the reason, and re-running the check re-enables both without a
 * reload.
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const respond = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  json: async () => body,
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});
const server = { slinkOk: false, karakeepOk: false };
const requests = [];
async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const route = `${(init.method || 'GET').toUpperCase()} ${u.pathname}`;
  requests.push(`${route}${u.search}`);
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, { name: '', path: '', isDir: true, children: [
      { name: 'welcome.md', path: 'welcome.md', isDir: false, size: 1 },
    ] });
    case 'GET /n/nb/note': return respond(200, { html: '<p>hi</p>', sha: 's1', title: 'welcome' });
    case 'GET /n/nb/raw': return respond(200, 'hi there');
    case 'GET /api/v1/integrations/status': return respond(200, { slink: true, karakeep: true, s3: false });
    case 'GET /api/v1/integrations/slink/test':
      return respond(200, server.slinkOk ? { ok: true } : { ok: false, error: 'host unreachable' });
    case 'GET /api/v1/integrations/karakeep/test':
      return respond(200, server.karakeepOk ? { ok: true } : { ok: false, error: 'unauthorized' });
    case 'POST /api/v1/integrations/slink/upload': return respond(200, { url: 'https://slink.example/img/abc.png' });
    case 'POST /n/nb/resources': return respond(201, { sha: 'b'.repeat(64), filename: 'pic.png', created: true });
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
const badge = (name) => document.querySelector(`#integrations-info [data-integration="${name}"]`);

function attachImage(name) {
  const file = new File(['pixels'], name, { type: 'image/png' });
  const input = $('attach-file');
  Object.defineProperty(input, 'files', { value: [file], configurable: true });
  input.dispatchEvent(new Event('change'));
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
  // The startup check has run: both configured integrations failed.
  await until(() => requests.includes('GET /api/v1/integrations/slink/test'), 'startup check');
  $('tree').querySelector('[data-path="welcome.md"]').click();
  await until(() => !$('editbtn').hidden, 'note opened in read mode');
  $('editbtn').click();
  await until(() => !$('editor').hidden, 'editor opened');
});

describe('features follow integration health (#197)', () => {
  test('Slink disabled: image upload falls back to notebook storage with a message', async () => {
    requests.length = 0;
    attachImage('a.png');
    await until(() => requests.includes('POST /n/nb/resources?filename=a.png'), 'local upload');
    expect(requests).not.toContain('POST /api/v1/integrations/slink/upload');
    expect($('toast').textContent).toContain('Slink is disabled (host unreachable)');
  });

  test('Karakeep disabled: Bookmarks button is disabled and says why', async () => {
    $('settingsbtn').click();
    await until(() => badge('karakeep')?.textContent.includes('Disabled'), 'karakeep badge');
    expect($('bookmarks-manage').disabled).toBe(true);
    expect($('bookmarks-manage').title).toContain('unauthorized');
    expect($('integ-karakeep-use').disabled).toBe(true);
    expect($('integ-slink-use').disabled).toBe(true);
  });

  test('re-running the check re-enables the features without a reload', async () => {
    server.slinkOk = true;
    server.karakeepOk = true;
    $('test-slink').click();
    await until(() => badge('slink')?.textContent === 'Enabled', 'slink recovered');
    $('test-karakeep').click();
    await until(() => badge('karakeep')?.textContent === 'Enabled', 'karakeep recovered');
    expect($('bookmarks-manage').disabled).toBe(false);
    expect($('bookmarks-manage').title).toBe('');
    expect($('integ-slink-use').disabled).toBe(false);

    requests.length = 0;
    attachImage('b.png');
    await until(() => requests.includes('POST /api/v1/integrations/slink/upload'), 'slink upload again');
    expect(requests).not.toContain('POST /n/nb/resources?filename=b.png');
  });
});
