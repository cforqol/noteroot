/**
 * Tells the other tabs of this browser that the user signed out here (#324).
 *
 * The tab that signed out has already asked about unsynced changes and
 * cleared the local store. Another tab only learns of it through this
 * channel; it then drops what the server has again (clean copies) and keeps
 * any unsynced work: a tab that holds some was not covered by the question.
 * Session expiry (a 401) is not announced: it never clears local data
 * (ADR 0009), the sync engine just waits for the next sign-in.
 *
 * Nothing but the message type is sent; no account name, no paths.
 */

export const SESSION_CHANNEL = 'noteroot-session';

function defaultChannel(name) {
  return typeof BroadcastChannel === 'function' ? new BroadcastChannel(name) : null;
}

/**
 * Listen for sign-outs in other tabs. `onSignedOut` is called once per
 * message. Returns `{ announceSignOut, stop }`; without BroadcastChannel
 * both do nothing.
 */
export function startSessionSync(onSignedOut, { createChannel = defaultChannel } = {}) {
  const channel = createChannel(SESSION_CHANNEL);
  if (!channel) return { announceSignOut() {}, stop() {} };
  channel.onmessage = (ev) => {
    if (ev?.data?.type === 'signed-out') onSignedOut();
  };
  return {
    announceSignOut() { channel.postMessage({ type: 'signed-out' }); },
    stop() {
      channel.onmessage = null;
      channel.close();
    },
  };
}
