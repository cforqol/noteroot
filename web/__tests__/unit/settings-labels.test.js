/**
 * Settings tells plugins from integrations (#182, ADR 0010).
 */
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const html = readFileSync(join(dirname(fileURLToPath(import.meta.url)), '..', '..', 'index.html'), 'utf8');
const doc = new DOMParser().parseFromString(html, 'text/html');
const section = (id) => doc.getElementById(id);
const text = (el) => el.textContent.replace(/\s+/g, ' ');

test('Plugins and Integrations are separate, labelled areas', () => {
  expect(section('set-plugins').querySelector('h3').textContent).toBe('Plugins');
  expect(section('set-integrations').querySelector('h3').textContent).toBe('Integrations');
  expect(section('set-plugins').contains(section('set-integrations'))).toBe(false);
  const nav = [...doc.querySelectorAll('.settings-nav button')].map((b) => [b.dataset.target, b.textContent]);
  expect(nav).toEqual(expect.arrayContaining([['set-integrations', 'Integrations'], ['set-plugins', 'Plugins']]));
});

test('the per-notebook toggles are under "Front-end plugins", apart from server-side (Lua) plugins', () => {
  const heads = [...section('set-plugins').querySelectorAll('h4')].map((h) => h.textContent);
  expect(heads).toEqual(['Front-end plugins', 'Server-side (Lua) plugins']);
  const kids = [...section('set-plugins').children];
  const at = (sel) => kids.findIndex((k) => k.matches(sel) || k.querySelector(sel));
  const fe = kids.findIndex((k) => k.textContent === 'Front-end plugins');
  const lua = kids.findIndex((k) => k.textContent === 'Server-side (Lua) plugins');
  expect(at('#ui-plugins-list')).toBeGreaterThan(fe);
  expect(at('#ui-plugins-list')).toBeLessThan(lua);
  expect(at('#lua-plugins-list')).toBeGreaterThan(lua);
});

test('every integration setting is labelled as an integration, never as a plugin', () => {
  const integrations = section('set-integrations');
  const intro = text(integrations.querySelector('.help-text'));
  expect(intro).toMatch(/not plugins/);
  for (const row of integrations.querySelectorAll('.setting')) {
    expect(text(row)).not.toMatch(/plugin/i);
  }
  for (const name of ['S3', 'Slink', 'Karakeep']) expect(text(integrations)).toContain(name);
});

test('the plugins area points at integrations for external services', () => {
  expect(text(section('set-plugins').querySelector('.help-text'))).toMatch(/Karakeep, Slink, S3, webhooks.*Integrations/);
});

test('no UI string calls a Lua plugin just a "Lua plugin"', () => {
  const app = readFileSync(join(dirname(fileURLToPath(import.meta.url)), '..', '..', 'app.js'), 'utf8');
  expect(app).not.toMatch(/["'`][^"'`\n]*\bLua plugins? (reloaded|found)/);
  expect(html).not.toMatch(/>Reload Lua plugins</);
});

describe('rendered per-notebook toggles under "Front-end plugins" (#323)', () => {
  const respond = (body) => ({ ok: true, status: 200, statusText: '200', json: async () => body, text: async () => JSON.stringify(body) });
  const fakeFetch = async (url) => {
    const path = new URL(url, 'http://x').pathname;
    if (path === '/api/v1/notebooks') return respond({ notebooks: [{ slug: 'nb' }] });
    if (path === '/n/nb/tree') return respond({ name: '', path: '', isDir: true, children: [] });
    return respond({});
  };

  beforeAll(async () => {
    document.documentElement.innerHTML = html.replace(/<script[\s\S]*?<\/script>/g, '');
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      value: (media) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} }),
    });
    global.ResizeObserver = window.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
    globalThis.fetch = fakeFetch;
    window.fetch = fakeFetch;
    localStorage.setItem('nr.editorPref', 'textarea');
    await import('../../app.js');
    document.getElementById('settingsbtn').click(); // opening Settings renders the rows
    for (let i = 0; i < 400 && !document.querySelector('#ui-plugins-list .plugin-row'); i += 1) {
      await new Promise((r) => setTimeout(r, 5));
    }
  });

  test('Calendar, Pomodoro and the HTML renderer are listed as toggles after the "Front-end plugins" heading', () => {
    const settings = document.getElementById('set-plugins');
    const kids = [...settings.children];
    const fe = kids.findIndex((k) => k.textContent === 'Front-end plugins');
    const list = document.getElementById('ui-plugins-list');
    expect(fe).toBeGreaterThan(-1);
    expect(kids.indexOf(list)).toBeGreaterThan(fe);
    expect(kids.indexOf(list)).toBeLessThan(kids.findIndex((k) => k.textContent === 'Server-side (Lua) plugins'));

    const rows = [...list.querySelectorAll('.plugin-row')];
    expect(rows.map((r) => r.querySelector('.plugin-name').textContent).sort())
      .toEqual(['Calendar', 'HTML code-block renderer', 'Pomodoro timer']);
    for (const row of rows) {
      expect(row.querySelector('label.plugin-toggle-label input[type=checkbox]')).not.toBeNull();
      expect(row.querySelector('.plugin-desc').textContent).not.toBe('');
    }
  });

  test('no plugin name or description in Settings contains the word "widget"', () => {
    expect(document.getElementById('ui-plugins-list').textContent).not.toMatch(/widget/i);
  });
});
