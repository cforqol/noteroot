import { jest } from '@jest/globals';
import {
  isOnline, setOnline, onOfflineChange, syncOnlineFromResponse,
  OfflineError, OFFLINE_WRITE_MESSAGE, OFFLINE_CACHE_HEADER, OFFLINE_CACHE_HEADER_VALUE,
  OFFLINE_CACHE_NAME, purgeOfflineNotebook, whenOnline,
} from '../../lib/offline.js';

beforeEach(() => setOnline(true));

describe('isOnline / setOnline', () => {
  test('defaults to online', () => {
    expect(isOnline()).toBe(true);
  });

  test('setOnline(false) flips state', () => {
    setOnline(false);
    expect(isOnline()).toBe(false);
  });

  test('setOnline coerces truthy/falsy values', () => {
    setOnline(0);
    expect(isOnline()).toBe(false);
    setOnline(1);
    expect(isOnline()).toBe(true);
  });

  test('setOnline to the same value is a no-op (no notification)', () => {
    const cb = jest.fn();
    onOfflineChange(cb);
    setOnline(true); // already true
    expect(cb).not.toHaveBeenCalled();
  });
});

describe('onOfflineChange', () => {
  test('notifies subscribers with the new state on change', () => {
    const cb = jest.fn();
    onOfflineChange(cb);
    setOnline(false);
    expect(cb).toHaveBeenCalledWith(false);
    setOnline(true);
    expect(cb).toHaveBeenCalledWith(true);
    expect(cb).toHaveBeenCalledTimes(2);
  });

  test('supports multiple subscribers', () => {
    const a = jest.fn();
    const b = jest.fn();
    onOfflineChange(a);
    onOfflineChange(b);
    setOnline(false);
    expect(a).toHaveBeenCalledWith(false);
    expect(b).toHaveBeenCalledWith(false);
  });

  test('unsubscribe stops notifications', () => {
    const cb = jest.fn();
    const unsubscribe = onOfflineChange(cb);
    unsubscribe();
    setOnline(false);
    expect(cb).not.toHaveBeenCalled();
  });
});

describe('OfflineError', () => {
  test('defaults to OFFLINE_WRITE_MESSAGE', () => {
    const err = new OfflineError();
    expect(err.message).toBe(OFFLINE_WRITE_MESSAGE);
    expect(err.name).toBe('OfflineError');
    expect(err.offline).toBe(true);
  });

  test('accepts a custom message', () => {
    const err = new OfflineError('custom');
    expect(err.message).toBe('custom');
  });
});

describe('syncOnlineFromResponse', () => {
  test('marks online for a normal response', () => {
    setOnline(false);
    syncOnlineFromResponse({ headers: new Headers() });
    expect(isOnline()).toBe(true);
  });

  test('marks offline when the offline-cache header is present', () => {
    const headers = new Headers();
    headers.set(OFFLINE_CACHE_HEADER, OFFLINE_CACHE_HEADER_VALUE);
    syncOnlineFromResponse({ headers });
    expect(isOnline()).toBe(false);
  });

  test('tolerates a response without a headers object', () => {
    expect(() => syncOnlineFromResponse({})).not.toThrow();
    expect(isOnline()).toBe(true);
  });
});

describe('purgeOfflineNotebook', () => {
  function fakeCaches(urls) {
    const store = new Map(urls.map((u) => [u, { url: u }]));
    const cache = {
      keys: async () => [...store.values()],
      delete: jest.fn(async (req) => store.delete(req.url)),
    };
    return { open: jest.fn(async () => cache), store };
  }

  test("drops every cached entry of that notebook and nothing else", async () => {
    const c = fakeCaches([
      'http://localhost/n/work/note?path=a.md',
      'http://localhost/n/work/raw?path=a.md',
      'http://localhost/n/work/tree',
      `http://localhost/n/work/resources/${'a'.repeat(64)}/thumb?w=320`,
      'http://localhost/n/work2/note?path=a.md', // a different notebook sharing the prefix
      'http://localhost/n/home/tree',
      'http://localhost/api/v1/notebooks',
    ]);
    expect(await purgeOfflineNotebook('work', c)).toBe(4);
    expect(c.open).toHaveBeenCalledWith(OFFLINE_CACHE_NAME);
    expect([...c.store.keys()]).toEqual([
      'http://localhost/n/work2/note?path=a.md',
      'http://localhost/n/home/tree',
      'http://localhost/api/v1/notebooks',
    ]);
  });

  test('matches the slug the way request URLs encode it', async () => {
    const c = fakeCaches(['http://localhost/n/my%20nb/tree']);
    expect(await purgeOfflineNotebook('my nb', c)).toBe(1);
  });

  test('is a no-op where Cache Storage does not exist', async () => {
    expect(globalThis.caches).toBeUndefined();
    expect(await purgeOfflineNotebook('work')).toBe(0);
  });

  test('never throws: a failing cache counts as nothing purged', async () => {
    const broken = { open: async () => { throw new Error('quota'); } };
    expect(await purgeOfflineNotebook('work', broken)).toBe(0);
  });
});

describe('whenOnline', () => {
  test('resolves at once when already online', async () => {
    await expect(whenOnline()).resolves.toBeUndefined();
  });

  test('waits for the connection to come back, then stops listening', async () => {
    setOnline(false);
    let done = false;
    const waiting = whenOnline().then(() => { done = true; });
    await Promise.resolve();
    expect(done).toBe(false);

    setOnline(true);
    await waiting;
    expect(done).toBe(true);

    // A later drop and return must not disturb the settled promise.
    setOnline(false);
    setOnline(true);
  });
});
