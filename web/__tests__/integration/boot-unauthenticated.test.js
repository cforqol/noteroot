/**
 * Integration test (#134): GET /api/v1/notebooks answers 401 when the
 * proxy has not authenticated the user. The app must say so in the page
 * instead of throwing, and must not log an error of its own.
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
  statusText: status === 401 ? 'Unauthorized' : String(status),
  json: async () => body,
  text: async () => JSON.stringify(body),
});

async function fakeFetch(url) {
  const u = new URL(url, 'http://x');
  if (u.pathname === '/api/v1/notebooks') return respond(401, { error: 'unauthenticated' });
  return respond(200, {});
}

const $ = (id) => document.getElementById(id);
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));

test('an unauthenticated boot shows "Could not start" and logs no error', async () => {
  const errors = [];
  const unhandled = (e) => errors.push(e);
  process.on('unhandledRejection', unhandled);
  const spy = jest.spyOn(console, 'error').mockImplementation((...a) => errors.push(a));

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
  await import('../../app.js');

  for (let i = 0; i < 200 && !document.querySelector('#note .empty-state'); i += 1) await sleep(5);
  const state = document.querySelector('#note .empty-state');
  expect(state).toBeTruthy();
  expect(state.textContent).toContain('Could not start');
  expect(state.textContent).toContain('unauthenticated');
  await sleep(20);
  process.off('unhandledRejection', unhandled);
  spy.mockRestore();
  expect(errors).toEqual([]);
});
