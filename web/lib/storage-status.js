/**
 * Read-only state of the note storage (#231). When notes live in an object
 * store that has been failing, the server refuses writes and keeps serving
 * reads; this module keeps the banner honest: it asks the server for the
 * state, polls fast while read-only (so the banner clears once the store is
 * back) and slowly otherwise, and does not poll at all when notes are not in
 * an object store.
 */

/** True when the store was read-only and is writable again. */
export function recovered(prev, next) {
  return Boolean(prev && prev.enabled && prev.readOnly && next && !next.readOnly);
}

export const STORAGE_BANNER_TEXT =
  'Notes are read-only: the object store is not working. You can still read your notes. '
  + 'Saving is paused and resumes by itself when the store is back; text you are editing stays in the editor.';

const READ_ONLY_EVERY_MS = 10000;
const IDLE_EVERY_MS = 60000;

/**
 * @param {object} o
 * @param {() => Promise<{enabled: boolean, readOnly: boolean}>} o.fetchStatus
 * @param {(s: {enabled: boolean, readOnly: boolean}) => void} o.onChange called
 *   on the first answer and whenever enabled or readOnly changes
 */
export function createStorageStatus({
  fetchStatus,
  onChange,
  setTimer = (fn, ms) => setTimeout(fn, ms),
  clearTimer = (id) => clearTimeout(id),
}) {
  let timer = null;
  let last = null;
  let stopped = false;

  const schedule = (ms) => {
    if (stopped) return;
    timer = setTimer(refresh, ms);
  };

  async function refresh() {
    if (timer !== null) clearTimer(timer);
    timer = null;
    let status;
    try {
      status = await fetchStatus();
    } catch (e) {
      // An older server has no such route: nothing to watch. Any other
      // failure (offline, a restart) keeps the last state and tries later.
      if (e && e.status === 404) return;
      schedule(IDLE_EVERY_MS);
      return;
    }
    if (!last || last.enabled !== status.enabled || last.readOnly !== status.readOnly) {
      const prev = last;
      last = { enabled: status.enabled, readOnly: status.readOnly };
      onChange(last, prev);
    }
    if (status.enabled) schedule(status.readOnly ? READ_ONLY_EVERY_MS : IDLE_EVERY_MS);
  }

  function stop() {
    stopped = true;
    if (timer !== null) clearTimer(timer);
    timer = null;
  }

  return { refresh, stop };
}
