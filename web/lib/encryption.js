/**
 * Display helpers for encryption at rest (Settings → Encryption).
 *
 * Pure functions over the server's status/estimate/job JSON, so the
 * wording can be unit-tested without a DOM. This is separate from the
 * content lock (lock.js / Settings → Lock), which is only a UI gate.
 */

import { humanSize } from './stats.js';

/** Must match crypt.MinPasswordLen on the server. */
export const MIN_PASSWORD_LEN = 8;

const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;

/** True for the 423 an encrypted, still-locked notebook answers with. */
export function isEncryptionLocked(err) {
  return !!err && err.status === 423 && err.code === 'encryption_locked';
}

/** One-line state of the notebook, for the settings info text. */
export function describeEncryption(st) {
  if (!st) return 'Open a notebook to manage its encryption.';
  if (!st.enabled) return 'Not encrypted. Notes and attachments are stored as plain files on the server.';
  if (st.pending) {
    // The run is not unfinished while it is still going; the job line shows progress.
    if (st.job && st.job.state === 'running') {
      return `${st.pending === 'decrypt' ? 'Decrypting' : 'Encrypting'}… Writes are paused until it finishes.`;
    }
    return `Encrypted, with an unfinished ${st.pending} run. Resume it to finish.`;
  }
  const base = st.locked
    ? 'Encrypted and locked. Enter the password to open it.'
    : 'Encrypted and unlocked. The key is held in server memory until you lock it or the server restarts.';
  // Only an explicit false: an older server does not report the field.
  return st.namesHidden === false ? `${base} File names are still visible on the server.` : base;
}

/**
 * Warning for a notebook whose notes live in the object store (S3 notes
 * opt-in): the note paths become object keys, readable by whoever operates
 * the bucket. '' when the server does not say keys are visible (#269).
 */
export function describeKeysVisible(st) {
  if (!st || st.keysVisible !== true) return '';
  const what = 'Note names, folder structure and sizes are stored as object keys that whoever operates the storage bucket can read.';
  if (st.enabled) {
    if (st.pending) return `${what} Resume the unfinished run to finish hiding them.`;
    const how = st.locked ? 'Unlock this notebook, then use Hide file names' : 'Use Hide file names';
    return `${what} ${how} to hide the names and folders.`;
  }
  return `${what} Encrypting this notebook hides the names and folders; approximate sizes stay visible.`;
}

/** Shows the keys warning in its element, or hides the element when there is none. */
export function applyKeysWarning(el, st) {
  if (!el) return;
  const text = describeKeysVisible(st);
  el.textContent = text;
  el.hidden = !text;
}

/** Progress / outcome line for a conversion job, '' when there is none. */
export function describeJob(job) {
  if (!job) return '';
  const verb = job.direction === 'decrypt' ? 'decrypting' : 'encrypting';
  const cap = verb[0].toUpperCase() + verb.slice(1);
  // Client-side only: the request has been sent but the server has not answered yet.
  if (job.state === 'starting') return 'Starting…';
  if (job.state === 'running') {
    if (job.paused) return `${cap} paused: waiting for the storage to come back… ${job.done} of ${job.total} files`;
    return job.total ? `${cap}… ${job.done} of ${job.total} files` : `${cap}…`;
  }
  if (job.state === 'done') return `Finished ${verb} ${plural(job.total, 'file', 'files')}.`;
  if (job.state === 'failed') return `${cap} stopped: ${job.error}`;
  if (job.state === 'canceled') return `${cap} canceled. Resume to finish.`;
  return '';
}

/** "about 2 minutes" style duration. */
export function formatDuration(seconds) {
  if (!(seconds >= 1)) return 'under a second';
  const s = Math.round(seconds);
  if (s < 60) return `about ${plural(s, 'second', 'seconds')}`;
  const m = Math.round(s / 60);
  if (m < 60) return `about ${plural(m, 'minute', 'minutes')}`;
  return `about ${plural(Math.round(m / 60), 'hour', 'hours')}`;
}

/** What a conversion will touch and roughly how long it takes. */
export function describeEstimate(est) {
  return `${plural(est.noteFiles, 'note', 'notes')} (${humanSize(est.notesBytes)}) and `
    + `${plural(est.resourceFiles, 'attachment', 'attachments')} (${humanSize(est.resourcesBytes)}); `
    + `${formatDuration(est.estimatedSeconds)}.`;
}
