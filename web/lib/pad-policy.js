// Whether the crash pad (localStorage `nr.pad.*`) may hold a note's unsaved
// text. Known protected (locked, encrypted, excluded) means no pad; not yet
// verified means a pad, so an unsaved edit survives a page hide or crash
// before the first online check succeeded. The pad is cleared at sign-out
// and when an exclusion or encryption is learned later (clearDraftsIn).

import { isOfflineEligible } from './offline-policy.js';
import { isVerifiedPlain } from './offline-writes.js';

/**
 * 'write' keeps the pad, 'skip' means none (and an existing one is cleared).
 * A notebook found encrypted is put on the exclusion list by verifyNotebook,
 * so "known encrypted" is the same as "not eligible".
 */
export function padPolicy(slug, path) {
  return isOfflineEligible(slug, path) ? 'write' : 'skip';
}

/** Whether the notebook still has to be checked against the server. */
export function padNeedsVerify(slug, path) {
  return padPolicy(slug, path) === 'write' && !isVerifiedPlain(slug);
}

let inFlight = false;

/**
 * Fire-and-forget retry of the notebook check for an unverified notebook,
 * with at most one check running at a time.
 */
export function retryVerify(slug, path, verify) {
  if (inFlight || !padNeedsVerify(slug, path)) return false;
  inFlight = true;
  const done = () => { inFlight = false; };
  new Promise((resolve) => resolve(verify(slug))).then(done, done);
  return true;
}
