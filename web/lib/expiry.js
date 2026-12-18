/**
 * An expired session (#346). Once the server says this browser is no longer
 * signed in (login mode, session read as unauthenticated), the copies of the
 * server's text kept for offline reading (the service worker's read cache, the
 * clean notes of the local store, the "checked plain" markers) are removed
 * before the sign-in form shows, as at a sign-out. What the user wrote and
 * never synced (dirty notes, queued operations, conflicts) and the crash pads
 * stay for the next sign-in of the same account (ADR 0009).
 *
 * The check runs only when the gate fires after an answer from the server, so
 * a user who is merely offline keeps reading offline.
 *
 * `clearClean` must not wait for the notebook list (it needs the sign-in this
 * gate is about to ask for): the caller opens the store without it.
 */

/**
 * @param {object} o
 * @param {() => Promise<{mode:string, authenticated?:boolean}>} o.fetchSession
 * @param {() => void} o.forgetPlain
 * @param {() => Promise<void>} o.deleteOfflineCache
 * @param {() => Promise<void>} o.clearClean
 * @param {() => void} o.resetTimestamps
 * @param {{info:Function, warn:Function}} [o.log]
 * @returns {() => Promise<boolean>} resolves to true when the copies were removed;
 *   concurrent calls share one run
 */
export function createExpiryCleanup({ fetchSession, forgetPlain, deleteOfflineCache, clearClean, resetTimestamps, log = console }) {
  let running = null;
  return function dropReadCopies() {
    running ??= (async () => {
      try {
        const s = await fetchSession();
        if (s.mode !== 'login' || s.authenticated) return false;
        log.info('[auth] session expired, read copies removed');
        forgetPlain();
        await deleteOfflineCache();
        resetTimestamps();
        await clearClean();
        return true;
      } catch (e) {
        log.warn('[offline] could not clear read copies of an expired session', e);
        return false;
      } finally {
        running = null;
      }
    })();
    return running;
  };
}
