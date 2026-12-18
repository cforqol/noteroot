/**
 * An expired session removes the read copies, never unsynced work (#346).
 */
import { jest } from '@jest/globals';
import { createExpiryCleanup } from '../../lib/expiry.js';

function setup(session, over = {}) {
  const calls = [];
  const log = { info: jest.fn(), warn: jest.fn() };
  const run = createExpiryCleanup({
    fetchSession: over.fetchSession ?? (async () => session),
    forgetPlain: () => calls.push('forgetPlain'),
    deleteOfflineCache: over.deleteOfflineCache ?? (async () => { calls.push('cache'); }),
    clearClean: async () => { calls.push('clearClean'); },
    resetTimestamps: () => calls.push('timestamps'),
    log,
  });
  return { run, calls, log };
}

test('a login-mode session that is no longer authenticated removes the read copies', async () => {
  const { run, calls, log } = setup({ mode: 'login', authenticated: false });
  expect(await run()).toBe(true);
  expect(calls).toEqual(['forgetPlain', 'cache', 'timestamps', 'clearClean']);
  expect(log.info).toHaveBeenCalledTimes(1);
});

test('a failing store clear is logged, not thrown', async () => {
  const log = { info: jest.fn(), warn: jest.fn() };
  const run = createExpiryCleanup({
    fetchSession: async () => ({ mode: 'login', authenticated: false }),
    forgetPlain() {},
    deleteOfflineCache: async () => {},
    clearClean: async () => { throw new Error('idb'); },
    resetTimestamps() {},
    log,
  });
  expect(await run()).toBe(false);
  expect(log.warn).toHaveBeenCalledTimes(1);
});

test.each([
  ['still signed in', { mode: 'login', authenticated: true }],
  ['no accounts (forward auth)', { mode: 'forward', authenticated: true }],
  ['auth off', { mode: 'none' }],
  ['server unreachable or unknown', { mode: 'unknown' }],
])('nothing is removed when the session is %s', async (_n, session) => {
  const { run, calls } = setup(session);
  expect(await run()).toBe(false);
  expect(calls).toEqual([]);
});

test('a failing session read removes nothing and is logged', async () => {
  const { run, calls, log } = setup(null, { fetchSession: async () => { throw new TypeError('offline'); } });
  expect(await run()).toBe(false);
  expect(calls).toEqual([]);
  expect(log.warn).toHaveBeenCalledTimes(1);
});

test('a failing step is logged and does not throw; a later expiry runs again', async () => {
  let fail = true;
  const { run, calls, log } = setup({ mode: 'login', authenticated: false }, {
    deleteOfflineCache: async () => { if (fail) throw new Error('quota'); calls.push('cache'); },
  });
  expect(await run()).toBe(false);
  expect(log.warn).toHaveBeenCalledTimes(1);
  fail = false;
  expect(await run()).toBe(true);
});

test('calls made together share one run', async () => {
  let reads = 0;
  const { run } = setup(null, { fetchSession: async () => { reads += 1; return { mode: 'login', authenticated: false }; } });
  const [a, b] = await Promise.all([run(), run()]);
  expect([a, b]).toEqual([true, true]);
  expect(reads).toBe(1);
});

test('the module never touches unsynced data: it only calls the steps it is given', async () => {
  const { run, calls } = setup({ mode: 'login', authenticated: false });
  await run();
  expect(calls.filter((c) => !['forgetPlain', 'cache', 'clearClean', 'timestamps'].includes(c))).toEqual([]);
});
