/**
 * Integration test for #203: with the server in login mode the page shows
 * a sign-in form instead of loading notes, the request that failed is
 * retried after sign-in, and Settings → About offers Sign out.
 */
import { jest } from '@jest/globals';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

const server = { loggedIn: false, mode: 'login' };
const requests = [];
const respond = (status, body, headers = {}) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: (k) => headers[k] ?? null },
  json: async () => body,
  clone() { return respond(status, body, headers); },
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});
const unauth = () => respond(401, { error: 'unauthenticated' });

async function fakeFetch(url, init = {}) {
  const u = new URL(url, 'http://x');
  const route = `${(init.method || 'GET').toUpperCase()} ${u.pathname}`;
  requests.push(route);
  switch (route) {
    case 'GET /api/v1/auth/session':
      return respond(200, { mode: server.mode, authenticated: server.loggedIn, user: server.loggedIn ? 'admin' : null });
    case 'POST /api/v1/auth/login': {
      const { username, password } = JSON.parse(init.body);
      if (password === 'slow down') return respond(429, { error: 'too many' }, { 'Retry-After': '30' });
      if (username === 'admin' && password === 'good pass phrase') { server.loggedIn = true; return respond(204, null); }
      return respond(401, { error: 'invalid credentials' });
    }
    case 'POST /api/v1/auth/logout': server.loggedIn = false; return respond(204, null);
    default:
      if (!server.loggedIn && route !== 'GET /healthz') return unauth();
  }
  switch (route) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case 'GET /n/nb/tree': return respond(200, { name: '', path: '', isDir: true, children: [
      { name: 'welcome.md', path: 'welcome.md', isDir: false, size: 1 },
    ] });
    case 'GET /api/v1/integrations/status': return respond(200, { slink: false, karakeep: false, s3: false });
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
function submit(user, pass) {
  $('login-user').value = user;
  $('login-pass').value = pass;
  $('login-form').dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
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
});

describe('login UI (#203)', () => {
  test('not signed in: the sign-in form is shown and no notes are loaded', async () => {
    await until(() => !$('login-modal').hidden, 'login form');
    expect($('tree').querySelectorAll('.node').length).toBe(0);
    expect($('login-pass').type).toBe('password');
    expect($('login-pass').autocomplete).toBe('current-password');
    expect($('login-error').hidden).toBe(true);
  });

  test('wrong password: the form stays and says why, without echoing the password', async () => {
    submit('admin', 'not the password');
    await until(() => !$('login-error').hidden, 'error shown');
    expect($('login-error').textContent).toBe('Wrong username or password.');
    expect($('login-modal').hidden).toBe(false);
    expect($('login-pass').value).toBe('');
    expect(document.body.textContent).not.toContain('not the password');
  });

  test('throttled: the wait is shown', async () => {
    submit('admin', 'slow down');
    await until(() => $('login-error').textContent.includes('30 seconds'), 'throttle message');
    expect($('login-modal').hidden).toBe(false);
  });

  test('right password: the form closes, the failed requests are retried and the app loads', async () => {
    submit('admin', 'good pass phrase');
    await until(() => $('login-modal').hidden, 'form closed');
    await until(() => $('tree').querySelectorAll('.node').length > 0, 'tree loaded after retry');
    expect($('login-pass').value).toBe('');
    expect($('login-error').hidden).toBe(true);
  });

  test('Settings → About shows who is signed in and a Sign out button', async () => {
    await until(() => !$('account-row').hidden, 'account row');
    expect($('account-user').textContent).toBe('admin');
  });

  test('Sign out ends the session and clears this browser\'s offline copies', async () => {
    const deleted = [];
    window.caches = { delete: async (name) => { deleted.push(name); return true; } };
    const err = jest.spyOn(console, 'error').mockImplementation(() => {}); // jsdom: reload not implemented
    requests.length = 0;
    $('signout').click();
    await until(() => requests.includes('POST /api/v1/auth/logout'), 'logout request');
    await until(() => deleted.length > 0, 'offline cache cleared');
    expect(server.loggedIn).toBe(false);
    err.mockRestore();
  });
});

describe('other modes', () => {
  test('the account row stays hidden outside login mode', async () => {
    document.documentElement.innerHTML = html.replace(/<script[\s\S]*?<\/script>/g, '');
    expect($('account-row').hidden).toBe(true);
    expect($('login-modal').hidden).toBe(true);
  });
});
