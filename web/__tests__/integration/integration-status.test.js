/**
 * Integration test for #196: Settings → Integrations shows an
 * Enabled/Disabled badge per integration, driven by its test endpoint.
 * S3 is unconfigured (disabled, no probe), Slink passes, Karakeep fails.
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
const requests = [];
async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const route = `${(init.method || 'GET').toUpperCase()} ${u.pathname}`;
  requests.push(route);
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, { name: '', path: '', isDir: true, children: [] });
    case 'GET /api/v1/integrations/status': return respond(200, { slink: true, karakeep: true, s3: false });
    case 'GET /api/v1/integrations/slink/test': return respond(200, { ok: true });
    case 'GET /api/v1/integrations/karakeep/test': return respond(200, { ok: false, error: 'unauthorized' });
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
  await until(() => $('settingsbtn'), 'app ready');
  $('settingsbtn').click();
});

describe('Integration status badges (#196)', () => {
  test('unconfigured integration is Disabled with its reason and is never probed', async () => {
    await until(() => badge('s3')?.textContent.includes('Disabled'), 's3 badge');
    expect(badge('s3').classList.contains('badge-err')).toBe(true);
    expect(badge('s3').textContent).toContain('Not configured');
    expect(requests).not.toContain('GET /api/v1/integrations/s3/test');
  });

  test('configured integration whose test passes is Enabled', async () => {
    await until(() => badge('slink')?.textContent.includes('Enabled'), 'slink badge');
    expect(badge('slink').classList.contains('badge-ok')).toBe(true);
  });

  test('configured integration whose test fails is Disabled and shows why', async () => {
    await until(() => badge('karakeep')?.textContent.includes('Disabled'), 'karakeep badge');
    expect(badge('karakeep').textContent).toContain('unauthorized');
    expect(badge('karakeep').classList.contains('badge-err')).toBe(true);
  });
});
