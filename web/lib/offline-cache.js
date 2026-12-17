/**
 * Settings > Offline for the local note store (#156): its share of the
 * cache size, and "Clear cache" for it.
 *
 * Like offline-policy.js the store is always passed in. Clearing removes
 * what the server has again (clean note copies and the kept trees); work
 * that has not reached the server (dirty copies, queued changes, conflicts)
 * is only removed after an explicit confirmation, and stays by default.
 */

import { unsyncedAll, describeUnsynced } from './offline-policy.js';

/** Bytes the local note store takes (0 without a store or when it cannot be read). */
export async function localCacheSize(store) {
  if (!store) return 0;
  try {
    return await store.usage();
  } catch {
    return 0;
  }
}

/**
 * Clear the local copies. `ask(message)` resolves to true when the user
 * accepts losing the unsynced work too; `discardAll()` then removes
 * everything (the app stops the sync first). Resolves to `{removed, kept,
 * discarded}`: clean copies removed, unsynced items still held, and whether
 * the unsynced work went too. Without a store nothing happens.
 */
export async function clearLocalCache(store, { ask, discardAll }) {
  if (!store) return { removed: 0, kept: 0, discarded: false };
  const removed = await store.clearClean();
  const unsynced = await unsyncedAll(store);
  if (!unsynced.total) return { removed, kept: 0, discarded: false };
  const message = `Clear cache also removes changes made offline that have not reached the server yet: ${describeUnsynced(unsynced)}. They will be lost.`;
  if (!(await ask(message))) return { removed, kept: unsynced.total, discarded: false };
  await discardAll();
  return { removed, kept: 0, discarded: true };
}

/** The toast text for the outcome of {@link clearLocalCache} (`hadServerCache`: the service worker cache existed). */
export function describeClearOutcome({ removed, kept, discarded }, hadServerCache) {
  const head = removed || hadServerCache ? 'Offline cache cleared.' : 'Offline cache was already empty.';
  if (discarded) return `${head} Unsynced changes were removed too.`;
  if (kept) return `${head} ${kept} unsynced ${kept === 1 ? 'change was' : 'changes were'} kept.`;
  return head;
}
