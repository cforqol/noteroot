// Keeping the open editor's save base right when a queued edit of the same note is replayed
// while the user keeps typing (#393). The replay moves the file to a new version; an autosave
// typed during that flight still carries the old one and is refused with a 412 that is no real
// conflict. The editor retries once on the sha its own replay produced, and never on any other.

/** The sha of a `nr:note-synced` event, or null when it is not a non-empty string. */
export function acceptSyncedSha(sha) {
  return typeof sha === 'string' && sha ? sha : null;
}

/** Resolves on the next `name` event of `target`, or after `ms`; never rejects. */
export function whenEventOrTimeout(target, name, ms) {
  return new Promise((resolve) => {
    const done = () => {
      clearTimeout(timer);
      target.removeEventListener(name, done);
      resolve();
    };
    const timer = setTimeout(done, ms);
    target.addEventListener(name, done);
  });
}

/**
 * Decide, after a save was refused with 412, whether it was caused by our own replay.
 * Waits for a replay in progress (`isReplaying` may answer asynchronously), then returns the sha to retry on: only when the editor's
 * base moved to a sha that a replay of this note announced, and the refused save did not
 * already carry it. Otherwise null (a real conflict: the banner stays).
 */
export async function adoptedBaseAfterRefusal({ sentBase, getBase, getAdopted, isReplaying, whenReplayEnds }) {
  if (await isReplaying()) await whenReplayEnds();
  const base = getBase();
  const adopted = getAdopted();
  return adopted && base === adopted && base !== sentBase ? base : null;
}
