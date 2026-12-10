import { jest } from '@jest/globals';
import {
  fetchSession,
  signIn,
  signOut,
  createAuthFetch,
  makeLoginGate,
} from '../../lib/auth.js';

const res = (status, body, headers = {}) => ({
  ok: status >= 200 && status < 300,
  status,
  headers: { get: (k) => headers[k] ?? headers[k.toLowerCase()] ?? null },
  json: async () => body,
  clone() { return res(status, body, headers); },
});

describe('fetchSession', () => {
  test('returns the server state', async () => {
    const fetchFn = jest.fn().mockResolvedValue(res(200, { mode: 'login', authenticated: false, user: null }));
    expect(await fetchSession({ fetchFn })).toEqual({ mode: 'login', authenticated: false, user: null });
    expect(fetchFn).toHaveBeenCalledWith('/api/v1/auth/session', { credentials: 'same-origin' });
  });

  test('an unreachable or odd server never locks the UI out', async () => {
    const expected = { mode: 'unknown', authenticated: true, user: null };
    expect(await fetchSession({ fetchFn: jest.fn().mockRejectedValue(new Error('offline')) })).toEqual(expected);
    expect(await fetchSession({ fetchFn: jest.fn().mockResolvedValue(res(500, {})) })).toEqual(expected);
    const bad = { ok: true, status: 200, json: async () => { throw new Error('x'); } };
    expect(await fetchSession({ fetchFn: jest.fn().mockResolvedValue(bad) })).toEqual(expected);
  });
});

describe('default fetch', () => {
  test('uses the global fetch when none is injected', async () => {
    const orig = globalThis.fetch;
    globalThis.fetch = jest.fn().mockResolvedValue(res(200, { mode: 'none', authenticated: true, user: null }));
    try {
      expect((await fetchSession()).mode).toBe('none');
    } finally {
      globalThis.fetch = orig;
    }
  });
});

describe('signIn', () => {
  test('posts JSON and reports success', async () => {
    const fetchFn = jest.fn().mockResolvedValue(res(204, null));
    expect(await signIn('admin', 'pw', { fetchFn })).toEqual({ ok: true });
    const [url, init] = fetchFn.mock.calls[0];
    expect(url).toBe('/api/v1/auth/login');
    expect(init.method).toBe('POST');
    expect(init.headers['Content-Type']).toBe('application/json');
    expect(JSON.parse(init.body)).toEqual({ username: 'admin', password: 'pw' });
  });

  test.each([
    [401, {}, /wrong username or password/i],
    [400, {}, /enter a username and password/i],
    [500, {}, /HTTP 500/],
  ])('status %i gives a readable message', async (status, headers, re) => {
    const r = await signIn('a', 'b', { fetchFn: jest.fn().mockResolvedValue(res(status, {}, headers)) });
    expect(r.ok).toBe(false);
    expect(r.status).toBe(status);
    expect(r.message).toMatch(re);
  });

  test('throttled: says how long to wait', async () => {
    const r = await signIn('a', 'b', { fetchFn: jest.fn().mockResolvedValue(res(429, {}, { 'Retry-After': '42' })) });
    expect(r).toMatchObject({ ok: false, status: 429, retryAfter: 42 });
    expect(r.message).toMatch(/42 seconds/);
  });

  test('throttled without a usable Retry-After still explains', async () => {
    const r = await signIn('a', 'b', { fetchFn: jest.fn().mockResolvedValue(res(429, {})) });
    expect(r.message).toMatch(/too many attempts/i);
    expect(r.retryAfter).toBe(0);
  });

  test('network failure', async () => {
    const r = await signIn('a', 'b', { fetchFn: jest.fn().mockRejectedValue(new Error('down')) });
    expect(r).toMatchObject({ ok: false, status: 0 });
    expect(r.message).toMatch(/reach the server/i);
  });

  test('the password never appears in the result', async () => {
    const r = await signIn('a', 'hunter2hunter2', { fetchFn: jest.fn().mockResolvedValue(res(401, {})) });
    expect(JSON.stringify(r)).not.toContain('hunter2');
  });
});

describe('signOut', () => {
  test('posts and reports success', async () => {
    const fetchFn = jest.fn().mockResolvedValue(res(204, null));
    expect(await signOut({ fetchFn })).toBe(true);
    expect(fetchFn.mock.calls[0][0]).toBe('/api/v1/auth/logout');
    expect(fetchFn.mock.calls[0][1].method).toBe('POST');
  });
  test('failure and network error', async () => {
    expect(await signOut({ fetchFn: jest.fn().mockResolvedValue(res(401, {})) })).toBe(false);
    expect(await signOut({ fetchFn: jest.fn().mockRejectedValue(new Error('x')) })).toBe(false);
  });
});

describe('createAuthFetch', () => {
  const unauth = () => res(401, { error: 'unauthenticated' });

  test('when switched off it is the plain fetch: same promise, no recovery', async () => {
    const pending = Promise.resolve(unauth());
    const base = jest.fn().mockReturnValue(pending);
    const requestLogin = jest.fn();
    const p = createAuthFetch(base, requestLogin, () => false)('/n/nb/tree', { a: 1 });
    expect(p).toBe(pending);
    expect(base).toHaveBeenCalledWith('/n/nb/tree', { a: 1 });
    expect((await p).status).toBe(401);
    expect(requestLogin).not.toHaveBeenCalled();
  });

  test('passes ordinary responses through untouched', async () => {
    const base = jest.fn().mockResolvedValue(res(200, { a: 1 }));
    const requestLogin = jest.fn();
    const r = await createAuthFetch(base, requestLogin)('/n/nb/tree');
    expect(r.status).toBe(200);
    expect(requestLogin).not.toHaveBeenCalled();
  });

  test('signs in on an expired session, then retries the request once', async () => {
    const base = jest.fn()
      .mockResolvedValueOnce(unauth())
      .mockResolvedValueOnce(res(200, { saved: true }));
    const requestLogin = jest.fn().mockResolvedValue(true);
    const init = { method: 'PUT', body: 'note text' };
    const r = await createAuthFetch(base, requestLogin)('/n/nb/note', init);
    expect(requestLogin).toHaveBeenCalledTimes(1);
    expect(base).toHaveBeenCalledTimes(2);
    expect(base.mock.calls[1]).toEqual(['/n/nb/note', init]);
    expect(r.status).toBe(200);
  });

  test('if the user does not sign in, the 401 is returned as is', async () => {
    const base = jest.fn().mockResolvedValue(unauth());
    const r = await createAuthFetch(base, jest.fn().mockResolvedValue(false))('/n/nb/tree');
    expect(r.status).toBe(401);
    expect(base).toHaveBeenCalledTimes(1);
  });

  test('retries only once even if the retry is also 401', async () => {
    const base = jest.fn().mockResolvedValue(unauth());
    const r = await createAuthFetch(base, jest.fn().mockResolvedValue(true))('/n/nb/tree');
    expect(base).toHaveBeenCalledTimes(2);
    expect(r.status).toBe(401);
  });

  test.each([
    ['token routes', '/api/v1/n/nb/note', { error: 'invalid token' }],
    ['other 401 bodies', '/n/nb/tree', { error: 'something else' }],
  ])('ignores 401s that are not an expired session: %s', async (_n, url, body) => {
    const requestLogin = jest.fn();
    const r = await createAuthFetch(jest.fn().mockResolvedValue(res(401, body)), requestLogin)(url);
    expect(r.status).toBe(401);
    expect(requestLogin).not.toHaveBeenCalled();
  });

  test('never loops on the auth endpoints themselves', async () => {
    const requestLogin = jest.fn();
    const af = createAuthFetch(jest.fn().mockResolvedValue(unauth()), requestLogin);
    await af('/api/v1/auth/login', { method: 'POST' });
    await af(new URL('http://x/api/v1/auth/logout'));
    await af({ url: '/api/v1/auth/session' });
    expect(requestLogin).not.toHaveBeenCalled();
  });

  test('an unparsable URL is treated as an ordinary request', async () => {
    const requestLogin = jest.fn().mockResolvedValue(false);
    const r = await createAuthFetch(jest.fn().mockResolvedValue(unauth()), requestLogin)('http://[');
    expect(r.status).toBe(401);
    expect(requestLogin).toHaveBeenCalledTimes(1);
  });

  test('an unparsable 401 body is left alone', async () => {
    const odd = { status: 401, clone: () => ({ json: async () => { throw new Error('x'); } }) };
    const requestLogin = jest.fn();
    const r = await createAuthFetch(jest.fn().mockResolvedValue(odd), requestLogin)('/n/nb/tree');
    expect(r).toBe(odd);
    expect(requestLogin).not.toHaveBeenCalled();
  });

  test('a Request input is cloned so the retry can resend its body', async () => {
    const clone = { id: 'clone' };
    const request = { url: '/n/nb/note', clone: jest.fn(() => clone) };
    const origRequest = globalThis.Request;
    globalThis.Request = function FakeRequest() {};
    Object.setPrototypeOf(request, globalThis.Request.prototype);
    try {
      const base = jest.fn().mockResolvedValueOnce(unauth()).mockResolvedValueOnce(res(200, {}));
      await createAuthFetch(base, jest.fn().mockResolvedValue(true))(request);
      expect(base.mock.calls[1][0]).toBe(clone);
    } finally {
      globalThis.Request = origRequest;
    }
  });
});

describe('makeLoginGate', () => {
  test('concurrent expiries share one prompt', async () => {
    let resolve;
    const show = jest.fn(() => new Promise((r) => { resolve = r; }));
    const gate = makeLoginGate(show);
    const a = gate();
    const b = gate();
    expect(show).toHaveBeenCalledTimes(1);
    resolve(true);
    expect(await a).toBe(true);
    expect(await b).toBe(true);
  });

  test('a later expiry prompts again', async () => {
    const show = jest.fn().mockResolvedValue(true);
    const gate = makeLoginGate(show);
    await gate();
    await gate();
    expect(show).toHaveBeenCalledTimes(2);
  });

  test('a prompt that throws at once counts as not signed in', async () => {
    const gate = makeLoginGate(() => { throw new Error('x'); });
    expect(await gate()).toBe(false);
  });

  test('a prompt that throws counts as not signed in', async () => {
    const gate = makeLoginGate(jest.fn().mockRejectedValue(new Error('x')));
    expect(await gate()).toBe(false);
  });
});
