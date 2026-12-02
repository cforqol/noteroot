/**
 * Connectivity state for offline/read-only mode (#118).
 *
 * The primary signal is the browser's own `navigator.onLine` plus its
 * `online`/`offline` events (wired in app.js): simple, and good enough
 * for "the network interface is up or down". It is not reachability —
 * a captive portal or a dead upstream can leave `navigator.onLine` true
 * while the server is not actually answering.
 *
 * notes-api.js corrects for that on every note/tree read: the service
 * worker tags a response served from its offline fallback cache with
 * `X-Noteroot-Served-From: offline-cache` (syncOnlineFromResponse
 * below), and a normal response without that header proves the network
 * really did answer. Mutating requests are only *pre-checked* against
 * the current state and never flipped offline by their own failure, so
 * one transient error on a retry-oriented upload can't wrongly declare
 * the whole app offline.
 *
 * This is a v1 stand-in, not a real reachability probe. Revisit with a
 * small heartbeat ping if the event/header heuristic proves too slow
 * or too eager in practice.
 */

let online = navigator.onLine !== false;
const listeners = new Set();

/** Current best guess: true unless we have a reason to believe otherwise. */
export function isOnline() {
  return online;
}

/** Set the connectivity state. Notifies subscribers only on a real change. */
export function setOnline(next) {
  next = !!next;
  if (next === online) return;
  online = next;
  for (const cb of listeners) cb(online);
}

/** Subscribe to connectivity changes. Returns an unsubscribe function. */
export function onOfflineChange(cb) {
  listeners.add(cb);
  return () => listeners.delete(cb);
}

/**
 * Resolves once the app is online: at once when it already is, else on
 * the next change (a change away from offline can only be to online).
 * Long-running work such as a chunked upload (#117) parks here rather
 * than spend its retries on a connection that is known to be down.
 */
export function whenOnline() {
  if (online) return Promise.resolve();
  return new Promise((resolve) => {
    const stop = onOfflineChange(() => {
      stop();
      resolve();
    });
  });
}

/** Shown wherever a mutating action is refused because we're offline. */
export const OFFLINE_WRITE_MESSAGE = "You're offline — notebooks are read-only until you're back online.";

/** Thrown instead of attempting a write while offline. */
export class OfflineError extends Error {
  constructor(message = OFFLINE_WRITE_MESSAGE) {
    super(message);
    this.name = 'OfflineError';
    this.offline = true;
  }
}

/**
 * Cache Storage bucket the service worker keeps opened notes/images in
 * (sw.js, OFFLINE_CACHE). Cache Storage is shared between a page and
 * its service worker on the same origin, so Settings > Offline >
 * "Clear cache" can delete it directly with `caches.delete(...)` — no
 * message round-trip through the worker needed. Keep this in sync
 * with the literal in sw.js; it can't import this module (classic,
 * not module, worker script).
 */
export const OFFLINE_CACHE_NAME = 'noteroot-offline-v1';

/**
 * Drop every offline copy the service worker holds for one notebook:
 * its notes, tree and thumbnails. Called when a content lock is
 * engaged, so nothing read before the lock outlives it in the cache
 * (while a lock exists the server marks what it covers and sw.js never
 * keeps it in the first place). Resolves to the number of entries
 * removed and never rejects — a cache that can't be cleaned must not
 * fail the lock itself.
 */
export async function purgeOfflineNotebook(slug, cacheStorage = globalThis.caches) {
  if (!cacheStorage) return 0;
  const prefix = `/n/${encodeURIComponent(slug)}/`;
  let purged = 0;
  try {
    const cache = await cacheStorage.open(OFFLINE_CACHE_NAME);
    for (const req of await cache.keys()) {
      if (!new URL(req.url).pathname.startsWith(prefix)) continue;
      await cache.delete(req);
      purged++;
    }
  } catch {
    /* best effort */
  }
  return purged;
}

/** Header the service worker sets on a response served from its offline fallback cache. */
export const OFFLINE_CACHE_HEADER = 'X-Noteroot-Served-From';
export const OFFLINE_CACHE_HEADER_VALUE = 'offline-cache';

/**
 * Update connectivity state from a fetch Response: online unless it
 * carries the service worker's offline-fallback tag.
 */
export function syncOnlineFromResponse(r) {
  setOnline(r?.headers?.get?.(OFFLINE_CACHE_HEADER) !== OFFLINE_CACHE_HEADER_VALUE);
}
