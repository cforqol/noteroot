/**
 * Client side of the single-user login mode (ADR 0005, #88).
 *
 * The session is an HttpOnly cookie the page never sees. This module asks
 * the server who is signed in, signs in and out, and wraps fetch so an
 * expired session shows the login form over the page and then retries
 * the request that failed, keeping whatever the user was editing.
 * Passwords are passed straight to the request body and are never
 * stored, logged or returned.
 */

const SESSION_URL = '/api/v1/auth/session';
const LOGIN_URL = '/api/v1/auth/login';
const LOGOUT_URL = '/api/v1/auth/logout';
const AUTH_PREFIX = '/api/v1/auth/';

const UNKNOWN = { mode: 'unknown', authenticated: true, user: null };

const defaultFetch = (...a) => fetch(...a);

/**
 * Ask the server which auth mode is active and whether this browser is
 * signed in. Anything unexpected reads as "authenticated, mode unknown",
 * so a flaky network never puts up a login form.
 */
export async function fetchSession(deps = {}) {
  const fetchFn = deps.fetchFn || defaultFetch;
  try {
    const r = await fetchFn(SESSION_URL, { credentials: 'same-origin' });
    if (!r.ok) return { ...UNKNOWN };
    return await r.json();
  } catch {
    return { ...UNKNOWN };
  }
}

/**
 * Sign in. Resolves to { ok: true } or { ok: false, status, message,
 * retryAfter? }; never rejects and never echoes the credentials.
 */
export async function signIn(username, password, deps = {}) {
  const fetchFn = deps.fetchFn || defaultFetch;
  let r;
  try {
    r = await fetchFn(LOGIN_URL, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ username, password }),
    });
  } catch {
    return { ok: false, status: 0, message: 'Could not reach the server.' };
  }
  if (r.ok) return { ok: true };
  if (r.status === 401) return { ok: false, status: 401, message: 'Wrong username or password.' };
  if (r.status === 400) return { ok: false, status: 400, message: 'Enter a username and password.' };
  if (r.status === 429) {
    const secs = parseInt(r.headers?.get?.('Retry-After') ?? '', 10);
    const retryAfter = Number.isFinite(secs) && secs > 0 ? secs : 0;
    const message = retryAfter
      ? `Too many attempts. Try again in ${retryAfter} seconds.`
      : 'Too many attempts. Try again in a minute.';
    return { ok: false, status: 429, message, retryAfter };
  }
  return { ok: false, status: r.status, message: `Sign-in failed (HTTP ${r.status}).` };
}

/** End this browser's session. Resolves to true when the server did. */
export async function signOut(deps = {}) {
  const fetchFn = deps.fetchFn || defaultFetch;
  try {
    const r = await fetchFn(LOGOUT_URL, { method: 'POST', credentials: 'same-origin' });
    return r.ok;
  } catch {
    return false;
  }
}

function pathOf(input) {
  const raw = typeof input === 'string' ? input : (input?.url ?? String(input));
  try {
    return new URL(raw, 'http://localhost').pathname;
  } catch {
    return '';
  }
}

/**
 * Wrap a fetch so an expired session recovers in place. On a 401 whose
 * body says "unauthenticated" it calls requestLogin(); if that resolves
 * true the original request is sent once more. The auth endpoints
 * themselves and other kinds of 401 (bad API token) pass through, so
 * nothing can loop. A request whose body is a one-shot stream cannot be
 * resent; ordinary string, form and blob bodies can.
 * While isActive() is false the wrapper is the plain fetch (the same
 * promise, no extra ticks): the app switches it off once the server
 * says it is not in login mode.
 * @param {Function} baseFetch
 * @param {() => Promise<boolean>} requestLogin
 * @param {() => boolean} [isActive]
 */
export function createAuthFetch(baseFetch, requestLogin, isActive = () => true) {
  async function recover(input, init, retryInput) {
    const response = await baseFetch(input, init);
    if (response.status !== 401 || pathOf(input).startsWith(AUTH_PREFIX)) return response;
    let body = null;
    try {
      body = await response.clone().json();
    } catch {
      return response;
    }
    if (body?.error !== 'unauthenticated') return response;
    if (!(await requestLogin())) return response;
    return baseFetch(retryInput, init);
  }
  return function authFetch(input, init) {
    if (!isActive()) return baseFetch(input, init);
    const canClone = typeof Request !== 'undefined' && input instanceof Request;
    return recover(input, init, canClone ? input.clone() : input);
  };
}

/**
 * Turn a function that shows the login form into one safe to call from
 * many failed requests at once: callers that arrive while the form is
 * open share its outcome instead of stacking more forms.
 * @param {() => Promise<boolean>} show
 */
export function makeLoginGate(show) {
  let pending = null;
  return function gate() {
    if (!pending) {
      let shown;
      try {
        shown = Promise.resolve(show());
      } catch {
        shown = Promise.resolve(false);
      }
      pending = shown.catch(() => false).finally(() => { pending = null; });
    }
    return pending;
  };
}
