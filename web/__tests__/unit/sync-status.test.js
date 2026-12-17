/**
 * The sync indicator model, the pending-list rows and the offline notice (#155).
 */
import {
  statusModel, waitingCount, offlineNotice, describeOp, describeOpType, describeError, ageText,
  bindStatusIndicator, SYNC_KINDS,
} from '../../lib/sync-status.js';

const counts = (c = {}) => ({ total: 0, pending: 0, inflight: 0, conflict: 0, failed: 0, paused: 0, ...c });
const model = (state, c) => statusModel({ state, counts: counts(c) });

describe('statusModel', () => {
  test('idle: nothing visible, a quiet accessible name', () => {
    expect(model('idle')).toMatchObject({ kind: 'idle', label: '', text: 'All changes synced.', action: null, count: 0, offline: false });
    expect(statusModel()).toMatchObject({ kind: 'idle' });
  });

  test('offline with two queued operations shows 2 pending, and says it is offline', () => {
    const m = model('offline', { total: 2, pending: 2 });
    expect(m).toMatchObject({ kind: 'pending', label: '2 pending', count: 2, offline: true });
    expect(m.announce).toBe('Offline. 2 changes will sync when you are back online.');
  });

  test('online with one queued operation', () => {
    expect(model('idle', { total: 1, pending: 1 })).toMatchObject({ kind: 'pending', label: '1 pending', text: '1 change waiting to sync.', offline: false });
  });

  test('offline with nothing queued', () => {
    expect(model('offline')).toMatchObject({ kind: 'offline', label: 'Offline', offline: true });
  });

  test('syncing, with and without a count', () => {
    expect(model('running', { pending: 2, inflight: 1 })).toMatchObject({ kind: 'syncing', label: 'Syncing…', text: 'Syncing 3 changes.', count: 3 });
    expect(model('running')).toMatchObject({ kind: 'syncing', text: 'Syncing.' });
  });

  test('failed operations are an error with a review action', () => {
    expect(model('idle', { total: 2, failed: 2 })).toMatchObject({ kind: 'error', label: '2 failed', action: 'review', count: 2 });
    expect(model('idle', { failed: 1 }).text).toBe('1 change could not be synced. Open the list to retry or discard.');
  });

  test('conflicts', () => {
    expect(model('idle', { conflict: 1 })).toMatchObject({ kind: 'conflicts', label: '1 conflict', text: '1 sync conflict needs a decision.', action: 'review' });
    expect(model('idle', { conflict: 3 })).toMatchObject({ label: '3 conflicts', text: '3 sync conflicts need a decision.' });
  });

  test('needs sign-in offers the sign-in action', () => {
    expect(model('needs-sign-in', { pending: 2 })).toMatchObject({ kind: 'needs-sign-in', label: 'Sign in to sync', action: 'sign-in', text: 'Sign in to sync 2 changes.' });
  });

  test('another account\'s changes', () => {
    expect(model('account-mismatch', { pending: 1 })).toMatchObject({ kind: 'account-mismatch', action: 'review' });
  });

  test('paused', () => {
    expect(model('paused', { pending: 1 })).toMatchObject({ kind: 'paused', label: 'Sync paused', count: 1 });
  });

  test('halts win over running, errors over conflicts, conflicts over pending', () => {
    expect(model('needs-sign-in', { failed: 1 }).kind).toBe('needs-sign-in');
    expect(model('running', { failed: 1 }).kind).toBe('syncing');
    expect(model('idle', { failed: 1, conflict: 1, pending: 1 }).kind).toBe('error');
    expect(model('offline', { conflict: 1, pending: 1 }).kind).toBe('conflicts');
  });

  test('every kind it can return is a listed kind, and junk counts count as zero', () => {
    for (const state of ['idle', 'running', 'paused', 'needs-sign-in', 'account-mismatch', 'offline']) {
      for (const c of [{}, { pending: 1 }, { failed: 1 }, { conflict: 1 }]) expect(SYNC_KINDS).toContain(model(state, c).kind);
    }
    expect(waitingCount({ pending: NaN, inflight: -2, paused: '3' })).toBe(0);
    expect(waitingCount()).toBe(0);
    expect(waitingCount({ pending: 1, inflight: 2, paused: 3 })).toBe(6);
  });

  test('announcements carry counts only, never names or text', () => {
    for (const state of ['idle', 'running', 'offline', 'needs-sign-in']) {
      expect(model(state, { pending: 2, failed: 1, conflict: 1 }).announce).not.toMatch(/\.md|\//);
    }
  });
});

describe('offlineNotice', () => {
  test('online: nothing', () => {
    expect(offlineNotice({ online: true })).toEqual({ text: '', title: '', state: 'online' });
  });
  test('offline in an in-scope notebook: changes will sync, not read-only', () => {
    const n = offlineNotice({ online: false });
    expect(n).toMatchObject({ text: 'Offline: changes will sync', state: 'offline' });
    expect(n.title).not.toMatch(/read-only/);
  });
  test('offline in an excluded notebook keeps the read-only wording', () => {
    const n = offlineNotice({ online: false, excluded: true });
    expect(n.text).toBe('Offline: read-only');
    expect(n.title).toMatch(/read-only/);
  });
  test('called with nothing it is the offline, writable notice', () => {
    expect(offlineNotice().text).toBe('Offline: changes will sync');
  });
});

describe('pending list rows', () => {
  const NOW = 1_000_000;
  const base = { seq: 1, type: 'update', path: 'a.md', state: 'pending', createdAt: NOW - 5 * 60 * 1000, nextAttemptAt: 0 };

  test('type labels, for notes and folders, and an unknown type as itself', () => {
    expect(describeOpType({ type: 'update' })).toBe('Edit');
    expect(describeOpType({ type: 'update', folder: true })).toBe('Edit');
    expect(describeOpType({ type: 'create' })).toBe('New note');
    expect(describeOpType({ type: 'create', folder: true })).toBe('New folder');
    expect(describeOpType({ type: 'rename' })).toBe('Rename');
    expect(describeOpType({ type: 'move', folder: true })).toBe('Move folder');
    expect(describeOpType({ type: 'delete' })).toBe('Delete');
    expect(describeOpType({ type: 'delete', folder: true })).toBe('Delete folder');
    expect(describeOpType({ type: 'frob' })).toBe('frob');
    expect(describeOpType({})).toBe('Change');
    expect(describeOpType(undefined)).toBe('Change');
  });

  test('age in words', () => {
    expect(ageText(NOW, NOW)).toBe('just now');
    expect(ageText(NOW + 5000, NOW)).toBe('just now');
    expect(ageText(NOW - 90 * 1000, NOW)).toBe('2 min ago');
    expect(ageText(NOW - 3 * 3600 * 1000, NOW)).toBe('3 h ago');
    expect(ageText(NOW - 50 * 3600 * 1000, NOW)).toBe('2 d ago');
    expect(ageText(undefined, NOW)).toBe('');
    expect(ageText(NOW, NaN)).toBe('');
  });

  test('errors in words', () => {
    expect(describeError({ lastError: { kind: 'http', status: 409 } })).toBe('The server refused this change (HTTP 409).');
    expect(describeError({ lastError: { kind: 'http' } })).toBe('The server refused this change.');
    expect(describeError({ lastError: { kind: 'transient', status: 503 } })).toMatch(/busy \(HTTP 503\)/);
    expect(describeError({ lastError: { kind: 'transient' } })).toMatch(/^The server was busy\./);
    expect(describeError({ lastError: { kind: 'network' } })).toMatch(/could not be reached/);
    expect(describeError({ lastError: { kind: 'key-reused' } })).toMatch(/twice/);
    expect(describeError({ lastError: { kind: 'local-missing' } })).toMatch(/missing/);
    expect(describeError({ lastError: { kind: 'other' } })).toBe('This change failed.');
    expect(describeError({ state: 'conflict' })).toBe('The note changed on the server.');
    expect(describeError({ state: 'pending' })).toBeNull();
    expect(describeError(undefined)).toBeNull();
  });

  test('a pending edit: waiting, can be discarded, offers to keep its text', () => {
    expect(describeOp(base, NOW)).toEqual({
      seq: 1, type: 'Edit', target: 'a.md', age: '5 min ago', state: 'Waiting', error: null,
      needsAttention: false, canRetry: false, canDiscard: true, hasText: true,
    });
  });

  test('a failed operation shows its error and offers retry and discard', () => {
    const r = describeOp({ ...base, state: 'failed', lastError: { kind: 'http', status: 400 } }, NOW);
    expect(r).toMatchObject({ state: 'Needs attention', needsAttention: true, canRetry: true, canDiscard: true, error: expect.stringContaining('400') });
  });

  test('a retry waiting out its backoff can be tried now; an error on a pending one too', () => {
    expect(describeOp({ ...base, nextAttemptAt: NOW + 5000 }, NOW)).toMatchObject({ state: 'Waiting to retry', canRetry: true });
    expect(describeOp({ ...base, lastError: { kind: 'network' } }, NOW)).toMatchObject({ state: 'Waiting', canRetry: true });
  });

  test('in flight cannot be discarded; conflict and paused states', () => {
    expect(describeOp({ ...base, state: 'inflight' }, NOW)).toMatchObject({ state: 'Sending', canDiscard: false, canRetry: false });
    expect(describeOp({ ...base, state: 'conflict' }, NOW)).toMatchObject({ needsAttention: true, canRetry: true });
    expect(describeOp({ ...base, state: 'paused' }, NOW)).toMatchObject({ state: 'Paused', canRetry: true });
  });

  test('a rename shows both paths; a delete and a folder have no text to keep', () => {
    expect(describeOp({ ...base, type: 'rename', newPath: 'b.md' }, NOW)).toMatchObject({ target: 'a.md → b.md', hasText: false });
    expect(describeOp({ ...base, type: 'rename', newPath: 'a.md' }, NOW).target).toBe('a.md');
    expect(describeOp({ ...base, type: 'delete' }, NOW).hasText).toBe(false);
    expect(describeOp({ ...base, type: 'create', folder: true }, NOW)).toMatchObject({ type: 'New folder', hasText: false });
    expect(describeOp({ ...base, type: 'create' }, NOW).hasText).toBe(true);
  });
});

describe('bindStatusIndicator', () => {
  function dom() {
    document.body.innerHTML = '<button id="b"><span id="l"></span></button><button id="s" hidden></button><span id="live"></span>';
    return { button: document.getElementById('b'), label: document.getElementById('l'), signIn: document.getElementById('s'), live: document.getElementById('live') };
  }

  test('writes the model into the page; the first render is silent, later changes are announced once', () => {
    const els = dom();
    const v = bindStatusIndicator(els);
    v.render(model('idle'));
    expect(els.button.dataset.kind).toBe('idle');
    expect(els.button.dataset.offline).toBe('false');
    expect(els.label.hidden).toBe(true);
    expect(els.button.getAttribute('aria-label')).toBe('Sync status: All changes synced. Open the list of changes.');
    expect(els.live.textContent).toBe('');
    v.render(model('offline', { pending: 2 }));
    expect(els.button.dataset).toMatchObject({ kind: 'pending', offline: 'true' });
    expect(els.label.textContent).toBe('2 pending');
    expect(els.label.hidden).toBe(false);
    expect(els.button.title).toBe('Offline. 2 changes will sync when you are back online.');
    expect(els.live.textContent).toBe('Offline. 2 changes will sync when you are back online.');
    els.live.textContent = '';
    v.render(model('offline', { pending: 2 }));
    expect(els.live.textContent).toBe('');
    v.render(model('idle'));
    expect(els.live.textContent).toBe('All changes synced.');
  });

  test('the sign-in button shows only for that action', () => {
    const els = dom();
    const v = bindStatusIndicator(els);
    v.render(model('needs-sign-in', { pending: 1 }));
    expect(els.signIn.hidden).toBe(false);
    v.render(model('idle'));
    expect(els.signIn.hidden).toBe(true);
  });

  test('works with only a button', () => {
    const els = dom();
    const v = bindStatusIndicator({ button: els.button });
    v.render(model('idle'));
    v.render(model('offline'));
    expect(els.button.dataset.kind).toBe('offline');
  });
});
