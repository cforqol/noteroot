/**
 * What the user sees of syncing (#155, ADR 0009 "Resolution UI"): the model
 * behind the global sync indicator, the wording of its announcements, the
 * rows of the pending-changes list and the offline notice.
 *
 * Everything here is pure except `bindStatusIndicator`, which writes the
 * model into the page and announces changes through a polite live region.
 * Announcements carry counts and states only: no note names, paths or text.
 */

export const SYNC_KINDS = [
  'idle', 'pending', 'syncing', 'error', 'conflicts', 'needs-sign-in', 'account-mismatch', 'paused', 'offline',
];

const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;
const num = (v) => (Number.isFinite(v) && v > 0 ? v : 0);

/** Changes still to go out: queued, being sent or paused (failed ones are counted apart). */
export function waitingCount(counts = {}) {
  return num(counts.pending) + num(counts.inflight) + num(counts.paused);
}

/**
 * The indicator for an engine snapshot (`{state, counts}`).
 * `{kind, label, text, announce, action, count, offline}`: `label` is the short
 * visible text ('' when nothing needs saying), `text` the accessible name and
 * tooltip, `announce` what a screen reader is told when it changes, `action`
 * what a click on the call-to-action does ('sign-in', 'review' or null).
 */
export function statusModel({ state = 'idle', counts = {} } = {}) {
  const waiting = waitingCount(counts);
  const failed = num(counts.failed);
  const conflicts = num(counts.conflict);
  const offline = state === 'offline';
  const make = (kind, label, text, extra = {}) => ({
    kind, label, text, announce: text, action: null, count: 0, offline, ...extra,
  });
  if (state === 'account-mismatch') {
    return make('account-mismatch', 'Other account', 'Unsynced changes from another account are stored on this device. They are not sent.', { action: 'review' });
  }
  if (state === 'needs-sign-in') {
    return make('needs-sign-in', 'Sign in to sync', `Sign in to sync ${plural(waiting, 'change', 'changes')}.`, { action: 'sign-in', count: waiting });
  }
  if (state === 'running') {
    return make('syncing', 'Syncing…', waiting ? `Syncing ${plural(waiting, 'change', 'changes')}.` : 'Syncing.', { count: waiting });
  }
  if (failed) {
    return make('error', `${failed} failed`, `${plural(failed, 'change', 'changes')} could not be synced. Open the list to retry or discard.`, { action: 'review', count: failed });
  }
  if (conflicts) {
    return make('conflicts', plural(conflicts, 'conflict', 'conflicts'), `${plural(conflicts, 'sync conflict needs', 'sync conflicts need')} a decision.`, { action: 'review', count: conflicts });
  }
  if (state === 'paused') {
    return make('paused', 'Sync paused', 'Syncing is paused.', { count: waiting });
  }
  if (waiting) {
    const text = offline
      ? `Offline. ${plural(waiting, 'change', 'changes')} will sync when you are back online.`
      : `${plural(waiting, 'change', 'changes')} waiting to sync.`;
    return make('pending', `${waiting} pending`, text, { count: waiting });
  }
  if (offline) return make('offline', 'Offline', 'Offline. Changes are saved on this device and sync later.');
  return make('idle', '', 'All changes synced.');
}

/** The offline notice by the connectivity dot: writable (changes will sync) or read-only for an excluded notebook. */
export function offlineNotice({ online, excluded = false } = {}) {
  if (online) return { text: '', title: '', state: 'online' };
  if (excluded) {
    return {
      text: 'Offline: read-only',
      title: 'This notebook is locked, encrypted or not checked yet, so it is not kept on this device and is read-only until you are back online.',
      state: 'offline',
    };
  }
  return {
    text: 'Offline: changes will sync',
    title: "You're offline. Your changes are saved on this device and will sync when you are back online.",
    state: 'offline',
  };
}

// --- the pending-changes list ---

const TYPE_LABELS = {
  update: ['Edit', 'Edit'],
  create: ['New note', 'New folder'],
  rename: ['Rename', 'Rename folder'],
  move: ['Move', 'Move folder'],
  delete: ['Delete', 'Delete folder'],
  upload: ['Image', 'Image'],
};

/** "512 B", "1.5 KB", "2.1 MB" (a size for a row; '' when unknown). */
export function sizeText(bytes) {
  if (!Number.isFinite(bytes) || bytes < 0) return '';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
}

/** Why an image upload was refused, by the reason code the engine stored (never the server's own text). */
const UPLOAD_REASON_TEXT = {
  'too-large': 'The image is too large for the server.',
  type: 'The server does not allow this kind of file.',
  quota: 'The server storage quota is full. Free some space, then use Retry.',
  checksum: 'The image changed on its way to the server. Use Retry.',
  locked: 'The notebook is locked, so the image cannot be stored.',
  rejected: 'The server did not accept this image.',
};

/** `Edit`, `New folder`, ...; an unknown type shows as itself. */
export function describeOpType(op) {
  const labels = TYPE_LABELS[op?.type];
  if (!labels) return String(op?.type || 'Change');
  return labels[op.folder ? 1 : 0];
}

/** How long ago, in words ('' when the time is unknown). */
export function ageText(createdAt, now) {
  if (!Number.isFinite(createdAt) || !Number.isFinite(now)) return '';
  const s = Math.max(0, Math.round((now - createdAt) / 1000));
  if (s < 45) return 'just now';
  const m = Math.round(s / 60);
  if (m < 60) return `${m} min ago`;
  const h = Math.round(m / 60);
  if (h < 24) return `${h} h ago`;
  return `${Math.round(h / 24)} d ago`;
}

/** Why an operation needs attention, or null. */
export function describeError(op) {
  const e = op?.lastError;
  if (!e) return op?.state === 'conflict' ? 'The note changed on the server.' : null;
  switch (e.kind) {
    case 'http': return UPLOAD_REASON_TEXT[e.reason] || `The server refused this change${e.status ? ` (HTTP ${e.status})` : ''}.`;
    case 'transient': return `The server was busy${e.status ? ` (HTTP ${e.status})` : ''}. It will be tried again.`;
    case 'network': return 'The server could not be reached. It will be tried again.';
    case 'key-reused': return 'The server saw this change twice with different text.';
    case 'local-missing': return op?.type === 'upload' ? 'The saved copy of this image is missing on this device.' : 'The local copy of this note is missing.';
    case 'local-corrupt': return 'The saved copy of this image is damaged on this device.';
    case 'waiting-upload': return null;
    default: return 'This change failed.';
  }
}

const STATE_LABELS = { inflight: 'Sending', failed: 'Needs attention', conflict: 'Needs attention', paused: 'Paused' };

/**
 * One row of the pending-changes list. `progress` (`{seq, pct}`, the engine's) names the
 * image being sent and how far it is.
 */
export function describeOp(op, now, progress = null) {
  const hasText = !op.folder && (op.type === 'update' || op.type === 'create');
  const waiting = op.state === 'pending' && op.nextAttemptAt > now;
  const image = op.type === 'upload';
  let target = op.newPath !== undefined && op.newPath !== op.path ? `${op.path} → ${op.newPath}` : op.path;
  if (image) target = [op.name, sizeText(op.size) && `(${sizeText(op.size)})`].filter(Boolean).join(' ');
  let state = waiting ? 'Waiting to retry' : (STATE_LABELS[op.state] || 'Waiting');
  if (image && op.state === 'inflight' && progress?.seq === op.seq) state = `Uploading ${progress.pct}%`;
  if (op.lastError?.kind === 'waiting-upload' && op.state === 'pending') state = 'Waiting for image upload';
  return {
    seq: op.seq,
    type: describeOpType(op),
    target,
    age: ageText(op.createdAt, now),
    state,
    error: describeError(op),
    needsAttention: op.state === 'failed' || op.state === 'conflict',
    canRetry: op.state === 'failed' || op.state === 'conflict' || op.state === 'paused' || waiting || (op.state === 'pending' && !!op.lastError),
    canDiscard: op.state !== 'inflight',
    hasText,
    ...(image ? { image: true } : {}),
  };
}

// --- the indicator in the page ---

/**
 * Show the model on `button` (its label element and accessible name) and
 * announce changes through `live` (a polite live region). The first render is
 * silent; afterwards a change of the announcement text is announced once.
 * `signIn` is a button shown only while the action is 'sign-in'.
 */
export function bindStatusIndicator({ button, label, live, signIn = null }) {
  let spoken = null;
  return {
    render(model) {
      button.dataset.kind = model.kind;
      button.dataset.offline = model.offline ? 'true' : 'false';
      button.setAttribute('aria-label', `Sync status: ${model.text} Open the list of changes.`);
      button.title = model.text;
      if (label) {
        label.textContent = model.label;
        label.hidden = !model.label;
      }
      if (signIn) signIn.hidden = model.action !== 'sign-in';
      if (live && spoken !== null && model.announce !== spoken) live.textContent = model.announce;
      spoken = model.announce;
    },
  };
}
