/**
 * Boot guard: a page that cannot start repairs its own service worker and
 * caches, once, instead of staying broken until the user clears site data.
 */
import { jest } from '@jest/globals';

globalThis.__NR_BOOT_GUARD_MANUAL = true;
await import('../../lib/boot-guard.js');
const { create, TIMEOUT_MS, MAX_ATTEMPTS } = globalThis.NoterootBootGuard;

function rig({ search = '', online = true, stored = null, regs = 2, cacheNames } = {}) {
  const listeners = {};
  const timers = [];
  const store = new Map(stored ? [['nr.recover', JSON.stringify(stored)]] : []);
  const unregistered = [];
  const deleted = [];
  const messages = [];
  const actions = [];
  const env = {
    win: {
      addEventListener: (t, fn) => { (listeners[t] ||= []).push(fn); },
    },
    location: { host: 'x', pathname: '/', search, hash: '#x', reload: jest.fn(), replace: jest.fn() },
    storage: { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => store.set(k, v) },
    nav: {
      onLine: online,
      serviceWorker: {
        getRegistrations: async () => Array.from({ length: regs }, (_, i) => ({ unregister: async () => { unregistered.push(i); return true; } })),
      },
    },
    caches: {
      keys: async () => cacheNames ?? ['noteroot-static-v16-x', 'noteroot-offline-v2', 'other-app'],
      delete: async (n) => { deleted.push(n); return true; },
    },
    now: () => 1_000_000,
    setTimeout: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    clearTimeout: jest.fn(),
    showMessage: (m, action) => { messages.push(m); actions.push(action); },
  };
  const g = create(env);
  const fire = (type, ev) => (listeners[type] || []).forEach((fn) => fn(ev));
  const settle = () => new Promise((r) => setTimeout(r, 0));
  return { g, env, fire, timers, store, unregistered, deleted, messages, actions, settle };
}

const scriptError = (src = '/lib/tree-view.js') => ({ target: { tagName: 'SCRIPT', src: `http://x${src}` } });

test('a script of the app that fails to load repairs the worker and caches, then reloads once', async () => {
  const r = rig();
  r.g.start();
  r.fire('error', scriptError());
  await r.settle();
  expect(r.unregistered).toEqual([0, 1]);
  expect(r.deleted).toEqual(['noteroot-static-v16-x']); // only the app files: the offline copies survive an automatic repair
  expect(r.env.location.reload).toHaveBeenCalledTimes(1);
  expect(JSON.parse(r.store.get('nr.recover')).n).toBe(1);
});

test('an app that never reports it started is repaired after the timeout; one that did is left alone', async () => {
  const late = rig();
  late.g.start();
  expect(late.timers[0].ms).toBe(TIMEOUT_MS);
  late.timers[0].fn();
  await late.settle();
  expect(late.env.location.reload).toHaveBeenCalled();

  const ok = rig();
  ok.g.start();
  ok.g.booted();
  expect(ok.env.clearTimeout).toHaveBeenCalled();
  ok.fire('error', scriptError());
  await ok.settle();
  expect(ok.env.location.reload).not.toHaveBeenCalled();
});

test('errors that are not the app failing to load are ignored', async () => {
  const r = rig();
  r.g.start();
  r.fire('error', { target: { tagName: 'IMG', src: 'http://x/a.png' } });
  r.fire('error', scriptError('/n/work/note'));
  r.fire('error', { target: { tagName: 'SCRIPT', src: 'https://elsewhere.example/lib/x.js' } });
  r.fire('error', { target: {} });
  r.fire('error', {});
  await r.settle();
  expect(r.env.location.reload).not.toHaveBeenCalled();
});

test('stylesheets and plugin scripts count, unparseable addresses and other paths do not', async () => {
  const hit = rig();
  hit.g.start();
  hit.fire('error', { target: { tagName: 'LINK', href: 'http://x/lib/ui.css' } });
  await hit.settle();
  expect(hit.env.location.reload).toHaveBeenCalledTimes(1);

  const plugin = rig();
  plugin.g.start();
  plugin.fire('error', scriptError('/plugins/calendar/plugin.js'));
  await plugin.settle();
  expect(plugin.env.location.reload).toHaveBeenCalledTimes(1);

  const no = rig();
  no.g.start();
  no.fire('error', { target: { tagName: 'LINK', href: 'http://x/style.css' } });
  no.fire('error', { target: { tagName: 'SCRIPT', src: 'http://[bad' } });
  no.fire('error', { target: { tagName: 'SCRIPT', src: '' } });
  await no.settle();
  expect(no.env.location.reload).not.toHaveBeenCalled();
});

test('?nr-reset=1 alone returns to the bare path, and a page without a hash keeps none', async () => {
  const r = rig({ search: '?nr-reset=1' });
  r.env.location.hash = '';
  r.g.start();
  await r.settle();
  expect(r.env.location.replace).toHaveBeenCalledWith('/');
});

test('a file of the app that throws while loading counts, a failure elsewhere does not', async () => {
  const r = rig();
  r.g.start();
  r.fire('error', { target: {}, filename: 'http://x/lib/tree-view.js', message: 'SyntaxError' });
  await r.settle();
  expect(r.env.location.reload).toHaveBeenCalledTimes(1);

  const no = rig();
  no.g.start();
  no.fire('error', { target: {}, filename: 'https://elsewhere.example/lib/x.js' });
  no.fire('error', { target: {}, filename: 'http://x/n/work/note' });
  await no.settle();
  expect(no.env.location.reload).not.toHaveBeenCalled();
});

test('offline it does nothing: wiping the offline copy would remove the only thing that works', async () => {
  const r = rig({ online: false });
  r.g.start();
  r.fire('error', scriptError());
  r.timers[0].fn();
  await r.settle();
  expect(r.unregistered).toEqual([]);
  expect(r.env.location.reload).not.toHaveBeenCalled();
});

test('it gives up after the allowed attempts and says how to reset by hand, with no reload loop', async () => {
  const r = rig({ stored: { n: MAX_ATTEMPTS, at: 1_000_000 - 1000 } });
  r.g.start();
  r.fire('error', scriptError());
  await r.settle();
  expect(r.env.location.reload).not.toHaveBeenCalled();
  expect(r.messages).toHaveLength(1);
  expect(r.messages[0]).toContain('nr-reset=1');
});

test('the give-up message carries a button that resets', async () => {
  const r = rig({ stored: { n: MAX_ATTEMPTS, at: 1_000_000 - 1000 } });
  r.env.location.assign = jest.fn();
  r.g.start();
  r.fire('error', scriptError());
  await r.settle();
  expect(r.actions[0].label).toBe('Reset now');
  r.actions[0].run();
  expect(r.env.location.assign).toHaveBeenCalledWith(expect.stringContaining('?nr-reset=1'));
});

test('without working storage the cap still holds in memory', async () => {
  const r = rig();
  r.env.storage = { getItem: () => { throw new Error('denied'); }, setItem: () => { throw new Error('denied'); } };
  const g = create(r.env);
  g.start();
  for (let i = 0; i < 4; i++) { g.repair(); await r.settle(); }
  expect(r.env.location.reload.mock.calls.length).toBeLessThanOrEqual(MAX_ATTEMPTS);
});

test('booted() hides the note of a slow start', () => {
  const r = rig();
  r.env.hideMessage = jest.fn();
  create(r.env).booted();
  expect(r.env.hideMessage).toHaveBeenCalled();
});

test('the attempt counter expires, so a later problem is repaired again', async () => {
  const r = rig({ stored: { n: MAX_ATTEMPTS, at: 1_000_000 - 11 * 60 * 1000 } });
  r.g.start();
  r.fire('error', scriptError());
  await r.settle();
  expect(r.env.location.reload).toHaveBeenCalled();
  expect(JSON.parse(r.store.get('nr.recover')).n).toBe(1);
});

test('?nr-reset=1 repairs at once and returns to the page without the parameter', async () => {
  const r = rig({ search: '?a=1&nr-reset=1', stored: { n: MAX_ATTEMPTS, at: 1_000_000 } });
  r.g.start();
  await r.settle();
  expect(r.unregistered).toEqual([0, 1]);
  expect(r.env.location.replace).toHaveBeenCalledWith('/?a=1#x');
  expect(r.deleted.sort()).toEqual(['noteroot-offline-v2', 'noteroot-static-v16-x']); // the manual reset clears both, never other apps
  expect(r.env.location.reload).not.toHaveBeenCalled();
});

test('?nr-reset=1 while offline keeps the sealed offline copies', async () => {
  const r = rig({ search: '?nr-reset=1', online: false });
  r.g.start();
  await r.settle();
  expect(r.deleted).toEqual(['noteroot-static-v16-x']);
  expect(r.env.location.replace).toHaveBeenCalled();
});

test('a browser without service workers or Cache Storage still reloads, and storage failures do not throw', async () => {
  const r = rig();
  r.env.nav.serviceWorker = undefined;
  r.env.caches = undefined;
  r.env.storage = { getItem: () => { throw new Error('denied'); }, setItem: () => { throw new Error('denied'); } };
  const g = create(r.env);
  g.start();
  r.fire('error', scriptError());
  await r.settle();
  expect(r.env.location.reload).toHaveBeenCalledTimes(1);
});

test('a failing unregister or cache delete does not stop the reload', async () => {
  const r = rig();
  r.env.nav.serviceWorker.getRegistrations = async () => { throw new Error('boom'); };
  r.env.caches.keys = async () => { throw new Error('boom'); };
  const g = create(r.env);
  g.start();
  r.fire('error', scriptError());
  await r.settle();
  expect(r.env.location.reload).toHaveBeenCalledTimes(1);
});

test('loaded in a page it starts itself, and booted() stops the timer', async () => {
  delete globalThis.__NR_BOOT_GUARD_MANUAL;
  jest.resetModules();
  const spy = jest.spyOn(globalThis, 'clearTimeout');
  await import('../../lib/boot-guard.js?auto');
  expect(typeof globalThis.NoterootBootGuard.booted).toBe('function');
  // out of attempts: the page says how to reset by hand
  sessionStorage.setItem('nr.recover', JSON.stringify({ n: MAX_ATTEMPTS, at: Date.now() }));
  await globalThis.NoterootBootGuard.repair();
  expect(document.querySelector('#nr-boot-guard-note').textContent).toContain('nr-reset=1');
  globalThis.NoterootBootGuard.booted();
  expect(spy).toHaveBeenCalled();
  spy.mockRestore();
  globalThis.__NR_BOOT_GUARD_MANUAL = true;
});

test('repair runs once even when several scripts fail together', async () => {
  const r = rig();
  r.g.start();
  r.fire('error', scriptError('/lib/a.js'));
  r.fire('error', scriptError('/lib/b.js'));
  r.fire('error', scriptError('/app.js'));
  await r.settle();
  expect(r.env.location.reload).toHaveBeenCalledTimes(1);
  expect(JSON.parse(r.store.get('nr.recover')).n).toBe(1);
});
