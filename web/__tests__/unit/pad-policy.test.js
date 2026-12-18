/**
 * Crash pad policy: known protected means no pad, unverified still gets one.
 */
import { jest } from '@jest/globals';
import { resetExclusions, excludeScope } from '../../lib/offline-policy.js';
import { configureOfflineWrites, verifyNotebook, PLAIN_MARKER_KEY } from '../../lib/offline-writes.js';
import { padPolicy, padNeedsVerify, retryVerify } from '../../lib/pad-policy.js';

function memStorage(init = {}) {
  const m = new Map(Object.entries(init));
  return {
    getItem: (k) => (m.has(k) ? m.get(k) : null),
    setItem: (k, v) => m.set(k, String(v)),
    removeItem: (k) => m.delete(k),
  };
}

const quiet = { debug: jest.fn(), warn: jest.fn() };

function configure(plain, encryption = async () => ({ enabled: false })) {
  configureOfflineWrites({
    getStore: async () => null,
    storage: memStorage({ [PLAIN_MARKER_KEY]: JSON.stringify(plain) }),
    fetchEncryptionStatus: encryption,
    log: quiet,
  });
}

beforeEach(() => {
  resetExclusions();
  configure([]);
});
afterEach(() => configureOfflineWrites(null));

describe('padPolicy', () => {
  test('a notebook not verified yet still gets a pad', () => {
    expect(padPolicy('work', 'a.md')).toBe('write');
    expect(padNeedsVerify('work', 'a.md')).toBe(true);
  });

  test('a verified plain notebook gets a pad and needs no check', () => {
    configure(['work']);
    expect(padPolicy('work', 'a.md')).toBe('write');
    expect(padNeedsVerify('work', 'a.md')).toBe(false);
  });

  test('an excluded note or notebook gets none, verified or not', () => {
    excludeScope('work', 'secret', 'denied');
    expect(padPolicy('work', 'secret/a.md')).toBe('skip');
    expect(padNeedsVerify('work', 'secret/a.md')).toBe(false);
    configure(['lk']);
    excludeScope('lk', '', 'locked');
    expect(padPolicy('lk', 'a.md')).toBe('skip');
  });

  test('a notebook found encrypted is excluded and gets no pad afterwards', async () => {
    configure([], async () => ({ enabled: true }));
    expect(padPolicy('enc', 'a.md')).toBe('write');
    await verifyNotebook('enc');
    expect(padPolicy('enc', 'a.md')).toBe('skip');
  });
});

describe('retryVerify', () => {
  test('checks an unverified notebook, without waiting, one at a time', async () => {
    let release;
    const verify = jest.fn(() => new Promise((r) => { release = r; }));
    expect(retryVerify('work', 'a.md', verify)).toBe(true);
    expect(retryVerify('work', 'a.md', verify)).toBe(false); // one in flight
    expect(verify).toHaveBeenCalledTimes(1);
    expect(verify).toHaveBeenCalledWith('work');
    release(true);
    await new Promise((r) => setTimeout(r, 0));
    expect(retryVerify('work', 'a.md', verify)).toBe(true); // free again
    release(true);
    await new Promise((r) => setTimeout(r, 0));
  });

  test('a failing check is swallowed and frees the guard', async () => {
    const verify = jest.fn(async () => { throw new Error('down'); });
    expect(retryVerify('work', 'a.md', verify)).toBe(true);
    await new Promise((r) => setTimeout(r, 0));
    expect(retryVerify('work', 'a.md', verify)).toBe(true);
    await new Promise((r) => setTimeout(r, 0));
  });

  test('nothing to check for a verified or excluded notebook', () => {
    const verify = jest.fn();
    configure(['work']);
    expect(retryVerify('work', 'a.md', verify)).toBe(false);
    excludeScope('x', '', 'locked');
    expect(retryVerify('x', 'a.md', verify)).toBe(false);
    expect(verify).not.toHaveBeenCalled();
  });
});
