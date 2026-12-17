/**
 * Integration tests for #292: the install entry in Settings > Offline,
 * driven by the real index.html and app.js.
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
  text: async () => JSON.stringify(body),
});
async function fakeFetch(url) {
  const u = new URL(url, 'http://x');
  switch (`GET ${u.pathname}`) {
    case 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'alpha' }] });
    case 'GET /n/alpha/tree': return respond(200, { name: '', path: '', isDir: true, children: [] });
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond, label) {
  for (let i = 0; i < 400; i += 1) {
    if (cond()) return;
    await sleep(5);
  }
  throw new Error(`timed out waiting for ${label}`);
}

async function bootApp({ standalone = false, ua } = {}) {
  document.documentElement.innerHTML = html.replace(/<script[\s\S]*?<\/script>/g, '');
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (media) => ({ matches: standalone, media, addEventListener() {}, removeEventListener() {} }),
  });
  if (ua) Object.defineProperty(window.navigator, 'userAgent', { configurable: true, value: ua });
  global.ResizeObserver = window.ResizeObserver = class {
    observe() {} unobserve() {} disconnect() {}
  };
  globalThis.fetch = fakeFetch;
  window.fetch = fakeFetch;
  await import('../../app.js');
  await until(() => $('notebooks').value === 'alpha', 'booted');
}

const IPHONE = 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 Version/17.0 Mobile/15E148 Safari/604.1';

function fireInstallPrompt(outcome = 'accepted') {
  const ev = new Event('beforeinstallprompt', { cancelable: true });
  ev.prompt = jest.fn(async () => {});
  ev.userChoice = Promise.resolve({ outcome });
  window.dispatchEvent(ev);
  return ev;
}

beforeEach(() => {
  jest.resetModules();
  localStorage.clear();
});

describe('install entry (#292)', () => {
  test('markup: row, button and hint are hidden by default and labelled', () => {
    document.documentElement.innerHTML = html.replace(/<script[\s\S]*?<\/script>/g, '');
    expect($('install-row').hidden).toBe(true);
    expect($('install-app').hidden).toBe(true);
    expect($('install-ios-hint').hidden).toBe(true);
    expect($('install-ios-dismiss').getAttribute('aria-label')).toBeTruthy();
    expect($('install-app').tagName).toBe('BUTTON');
  });

  test('nothing is shown until the browser offers installation', async () => {
    await bootApp();
    expect($('install-row').hidden).toBe(true);
  });

  test('beforeinstallprompt reveals the button; a click prompts once and hides it', async () => {
    await bootApp();
    const ev = fireInstallPrompt();
    expect(ev.defaultPrevented).toBe(true);
    expect($('install-row').hidden).toBe(false);
    expect($('install-app').hidden).toBe(false);
    $('install-app').click();
    await until(() => $('install-row').hidden, 'row hidden');
    expect(ev.prompt).toHaveBeenCalledTimes(1);
  });

  test('appinstalled hides the entry', async () => {
    await bootApp();
    fireInstallPrompt();
    window.dispatchEvent(new Event('appinstalled'));
    expect($('install-row').hidden).toBe(true);
  });

  test('standalone display mode never shows it', async () => {
    await bootApp({ standalone: true });
    fireInstallPrompt();
    expect($('install-row').hidden).toBe(true);
  });

  test('iOS Safari gets the hint, and dismissing it persists across a reload', async () => {
    await bootApp({ ua: IPHONE });
    expect($('install-row').hidden).toBe(false);
    expect($('install-ios-hint').hidden).toBe(false);
    expect($('install-app').hidden).toBe(true);
    $('install-ios-dismiss').click();
    expect($('install-row').hidden).toBe(true);
    expect(document.activeElement).toBe($('clear-offline-cache'));
    jest.resetModules();
    await bootApp({ ua: IPHONE });
    expect($('install-row').hidden).toBe(true);
  });
});
