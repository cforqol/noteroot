/**
 * The pending-changes list and the conflict dialog (#155, ADR 0009
 * "Resolution UI").
 *
 * The list shows every queued operation (type, note, age, last error) with
 * Retry and Discard (confirmed; for an edit or a new note it offers to keep
 * the local text as a new note), and the unresolved conflicts with a Review
 * button. The conflict dialog shows the server's and the local text side by
 * side, read-only, and carries out the user's choice through the
 * conflict API (#154): Keep both, Use local, Use remote and Delete anyway
 * (each destructive one confirmed) and Dismiss.
 *
 * Everything the panel touches comes in through `createSyncPanel`'s
 * arguments, so it is tested without the app. Nothing is logged here: the
 * engine and the conflict API log ids and kinds, and no note text or path
 * ever reaches a log.
 */

import { setIcon } from './icons.js';
import { formDialog, confirmDialog } from './dialog.js';
import { saveConflictCopy, conflictDate, CONFLICTS_CHANGED_EVENT } from './conflicts.js';
import { statusModel, describeOp } from './sync-status.js';

const FOCUSABLE = 'button, textarea, input, select, [tabindex]:not([tabindex="-1"])';

function el(doc, tag, className, text) {
  const e = doc.createElement(tag);
  if (className) e.className = className;
  if (text !== undefined) e.textContent = text;
  return e;
}

function button(doc, label, key, className = 'btn small') {
  const b = el(doc, 'button', className, label);
  b.type = 'button';
  b.dataset.key = key;
  return b;
}

/** The heading and the explanation of a conflict entry. */
export function conflictTexts(entry) {
  const copy = entry.copyPath ? `“${entry.copyPath}”` : 'a conflict copy';
  switch (entry.kind) {
    case 'edit-edit':
      return { title: 'Edited in two places', message: `“${entry.path}” was changed here and on the server. The server's version stays on the note; your text is saved as ${copy}.` };
    case 'edit-delete':
      return { title: 'Changed here, gone on the server', message: `“${entry.path}” was deleted or renamed on the server while you edited it. Your text is saved as ${copy}.` };
    case 'create-create':
      return { title: 'Name already taken', message: `A note named “${entry.path}” already exists on the server. Your new note was saved as ${copy}.` };
    default:
      return { title: 'Deleted here, changed on the server', message: `You deleted “${entry.path}”, but it changed on the server meanwhile. It was not deleted.` };
  }
}

const GONE_TEXT = {
  'edit-delete': '(The note was deleted or renamed on the server.)',
};

function pane(doc, heading, text) {
  const section = el(doc, 'section', 'sync-pane');
  const id = `sync-pane-${heading.split(' ')[0].toLowerCase()}`;
  const label = el(doc, 'h3', 'sync-pane-title', heading);
  label.id = id;
  const area = el(doc, 'textarea', 'sync-pane-text');
  area.readOnly = true;
  area.value = text;
  area.setAttribute('aria-labelledby', id);
  section.append(label, area);
  return section;
}

/** The read-only two-pane view, remote | local (stacked on a narrow screen). */
export function conflictPanes(entry, doc = document) {
  const wrap = el(doc, 'div', 'sync-compare');
  const remote = typeof entry.remoteText === 'string' ? entry.remoteText : (GONE_TEXT[entry.kind] || '(The server text is not available.)');
  wrap.append(pane(doc, 'Server version', remote));
  if (entry.kind !== 'delete-edit') wrap.append(pane(doc, 'Local version', entry.localText ?? ''));
  return wrap;
}

/**
 * @param {object} o
 * @param {object} o.engine     sync engine: getState, subscribe, listOps, retryOp, discardOp, replayNow
 * @param {object} o.conflicts  conflict API (createConflictApi)
 * @param {(slug:string, path:string, text:string) => Promise<unknown>} o.createNote  create-only; a taken path fails with 412
 * @param {() => Promise<unknown>} [o.signIn]   shows the sign-in form
 * @param {(msg:string, isError?:boolean) => void} [o.toast]
 * @param {() => void} [o.onChanged]            the queue or the conflicts changed (the tree follows)
 * @param {EventTarget} [o.target]              gets `nr:conflicts-changed`
 * @param {() => number} [o.now]
 * @param {Document} [o.doc]
 * @param {Function} [o.ask]                    formDialog
 * @param {Function} [o.confirm]                confirmDialog
 */
export function createSyncPanel({
  engine, conflicts, createNote, signIn = async () => false, toast = () => {}, onChanged = () => {},
  target = globalThis, now = () => Date.now(), doc = document, ask = formDialog, confirm = confirmDialog,
}) {
  let root = null;
  let content = null;
  let opener = null;
  let unsubscribe = null;
  let generation = 0;
  let list = null;
  let summary = null;
  let banner = null;

  const failure = (e) => toast(e?.message || 'That did not work.', true);

  // --- keeping a discarded edit ---

  /** Save `text` as a new note next to `path`, under a free conflict-copy name. */
  async function keepAsNewNote({ slug, path, text }) {
    if (text === null) return null;
    const { copyPath } = await saveConflictCopy({
      path,
      date: conflictDate(new Date(now())),
      create: (copyPath) => createNote(slug, copyPath, text),
    });
    toast(`Your text was saved as “${copyPath}”.`);
    return copyPath;
  }

  // --- the list ---

  function opRow(op, progress) {
    const row = describeOp(op, now(), progress);
    const li = el(doc, 'li', `sync-item${row.needsAttention ? ' needs-attention' : ''}`);
    li.dataset.seq = String(row.seq);
    const head = el(doc, 'div', 'sync-item-head');
    head.append(el(doc, 'strong', 'sync-item-type', row.type), el(doc, 'span', 'sync-item-target', row.target));
    li.append(head);
    li.append(el(doc, 'div', 'sync-item-meta help-text small', [row.state, row.age].filter(Boolean).join(' · ')));
    if (row.error) li.append(el(doc, 'p', 'sync-item-error', row.error));
    const actions = el(doc, 'div', 'sync-item-actions');
    if (row.canRetry) {
      const retry = button(doc, 'Retry', `op-${row.seq}-retry`);
      retry.setAttribute('aria-label', `Retry: ${row.type} ${row.target}`);
      retry.addEventListener('click', () => retryOp(row.seq, retry.dataset.key));
      actions.append(retry);
    }
    if (row.canDiscard) {
      const discard = button(doc, 'Discard', `op-${row.seq}-discard`, 'btn small danger');
      discard.setAttribute('aria-label', `Discard: ${row.type} ${row.target}`);
      discard.addEventListener('click', () => discardOp(op, row));
      actions.append(discard);
    }
    li.append(actions);
    return li;
  }

  function conflictRow(entry) {
    const { title } = conflictTexts(entry);
    const li = el(doc, 'li', 'sync-item needs-attention');
    li.dataset.conflict = entry.id;
    const head = el(doc, 'div', 'sync-item-head');
    head.append(el(doc, 'strong', 'sync-item-type', 'Conflict'), el(doc, 'span', 'sync-item-target', entry.path));
    li.append(head, el(doc, 'p', 'sync-item-error', title));
    const actions = el(doc, 'div', 'sync-item-actions');
    const review = button(doc, 'Review', `conflict-${entry.id}-review`);
    review.setAttribute('aria-label', `Review conflict: ${entry.path}`);
    review.addEventListener('click', () => openConflict(entry.id, review.dataset.key));
    actions.append(review);
    li.append(actions);
    return li;
  }

  /** Redraw the list from the store; `focusKey` names the control to focus afterwards. */
  async function refresh(focusKey) {
    if (!root) return;
    const mine = ++generation;
    const [ops, entries] = await Promise.all([engine.listOps().catch(() => []), conflicts.list().catch(() => [])]);
    if (!root || mine !== generation) return;
    const state = engine.getState() || {};
    const model = statusModel(state);
    // Another account's changes are not shown, nor acted on (#155).
    const shown = state.state === 'account-mismatch' ? [] : entries;
    // Focus only moves when it is the panel's to move: asked for, or already inside it.
    const active = doc.activeElement;
    const mayFocus = !doc.querySelector('.modal.dialog') && (focusKey !== undefined || content.contains(active) || active === doc.body);
    const focused = focusKey ?? active?.dataset?.key;
    summary.textContent = model.text;
    banner.replaceChildren();
    if (model.action === 'sign-in') {
      const b = button(doc, 'Sign in', 'sign-in', 'btn small primary');
      b.addEventListener('click', async () => {
        await signIn();
        refresh('sign-in');
      });
      banner.append(el(doc, 'span', '', 'Syncing is waiting for you to sign in.'), b);
    }
    banner.hidden = !banner.childElementCount;
    const items = [...ops.map((o) => opRow(o, state.progress)), ...shown.map(conflictRow)];
    if (!items.length) {
      list.replaceChildren(el(doc, 'li', 'sync-empty help-text', 'Nothing is waiting to sync.'));
    } else {
      list.replaceChildren(...items);
    }
    if (!mayFocus) return;
    const again = focused && [...content.querySelectorAll('[data-key]')].find((n) => n.dataset.key === focused);
    (again || content.querySelector('[data-close]')).focus();
  }

  async function retryOp(seq, key) {
    try {
      if (!(await engine.retryOp(seq))) toast('That change is already being sent, or it is gone.');
    } catch (e) {
      failure(e);
    }
    onChanged();
    await refresh(key);
  }

  async function discardOp(op, row) {
    // Saving the text writes to the signed-in account: only when the changes are known to be its own.
    const mayKeep = engine.canKeepText ? engine.canKeepText() : true;
    const keepField = row.hasText && mayKeep
      ? [{ name: 'keep', type: 'checkbox', label: 'Keep my text as a new note', value: true }]
      : [];
    const answer = await ask({
      title: row.image ? 'Discard this image?' : 'Discard this change?',
      message: row.image
        ? `${row.target}\nThe image is removed from this device and will never be uploaded. Where the note shows it, the note gets plain text saying the image was not uploaded.`
        : `${row.type}: ${row.target}\nThe change is removed from this device and will never be sent.${row.hasText && !mayKeep ? '\nYour text cannot be kept as a new note right now.' : ''}`,
      fields: keepField,
      okLabel: 'Discard',
      danger: true,
    }, doc);
    if (!answer) {
      await refresh(`op-${op.seq}-discard`);
      return;
    }
    try {
      const done = await engine.discardOp(op.seq, answer.keep ? { keep: keepAsNewNote } : {});
      if (!done) toast('That change is already being sent, or it is gone.');
    } catch (e) {
      failure(e);
    }
    onChanged();
    await refresh();
  }

  // --- the conflict dialog ---

  async function settle(id, work, done) {
    try {
      await work();
    } catch (e) {
      failure(e);
      // The remote moved again: the entry now holds what is there; look again.
      if (e?.code === 'remote-changed') await openConflict(id);
      return false;
    }
    toast(done);
    onChanged();
    return true;
  }

  /** Open the dialog for one conflict; resolves when it is closed. */
  async function openConflict(id, returnKey) {
    const entry = await conflicts.get(id).catch(() => null);
    if (!entry) {
      toast('That conflict is already resolved.');
      await refresh();
      return;
    }
    const deleted = entry.kind === 'delete-edit';
    const { title, message } = conflictTexts(entry);
    const actions = deleted
      ? [{ label: 'Delete anyway', name: 'delete-anyway' }]
      : [{ label: 'Use local', name: 'use-local' }, { label: 'Use remote', name: 'use-remote' }, { label: 'Dismiss', name: 'dismiss' }];
    const choice = await ask({
      title, message, extra: conflictPanes(entry, doc), wide: true, actions, cancelLabel: 'Close',
      okLabel: deleted ? 'Keep note' : 'Keep both',
    }, doc);
    const action = choice?.__action ?? (choice ? 'default' : 'close');
    if (action === 'default') {
      if (deleted) await settle(id, () => conflicts.dismiss(id), 'The note was kept.');
      else await settle(id, () => conflicts.keepBoth(id), 'Both versions are kept. Dismiss the conflict when you are done with it.');
    } else if (action === 'dismiss') {
      await settle(id, () => conflicts.dismiss(id), 'Conflict dismissed.');
    } else if (action === 'use-local') {
      if (await confirm({
        title: 'Use your version?',
        message: "The server's version of this note is replaced by your text.\nThis cannot be undone from here.",
        okLabel: 'Use local', danger: true,
      }, doc)) await settle(id, () => conflicts.useLocal(id, { confirmed: true }), 'Your version was saved over the server note.');
    } else if (action === 'use-remote') {
      const answer = await ask({
        title: 'Use the server version?',
        message: 'Your text is discarded and the note stays as it is on the server.',
        fields: [{ name: 'keep', type: 'checkbox', label: 'Keep my text as a new note instead of moving it to the trash', value: false }],
        okLabel: 'Use remote', danger: true,
      }, doc);
      if (answer) await settle(id, () => conflicts.useRemote(id, { confirmed: true, keepAsNote: !!answer.keep }), 'The server version was kept.');
    } else if (action === 'delete-anyway') {
      if (await confirm({
        title: 'Delete this note?',
        message: 'The note changed on the server since you deleted it. Deleting it now moves it to the trash.',
        okLabel: 'Delete anyway', danger: true,
      }, doc)) await settle(id, () => conflicts.deleteAnyway(id, { confirmed: true }), 'The note was deleted.');
    }
    await refresh(returnKey);
  }

  // --- the panel ---

  function onKey(e) {
    // A dialog opened from the panel handles its own keys.
    if (doc.querySelector('.modal.dialog')) return;
    if (e.key === 'Escape') {
      close();
    } else if (e.key === 'Tab') {
      const stops = [...content.querySelectorAll(FOCUSABLE)].filter((x) => !x.disabled);
      const i = stops.indexOf(doc.activeElement);
      const next = e.shiftKey ? (i <= 0 ? stops.length - 1 : i - 1) : (i === stops.length - 1 ? 0 : i + 1);
      e.preventDefault();
      stops[next].focus();
    }
  }

  function close() {
    if (!root) return;
    root.remove();
    root = null;
    unsubscribe?.();
    unsubscribe = null;
    doc.removeEventListener('keydown', onKey);
    target.removeEventListener(CONFLICTS_CHANGED_EVENT, onConflictsChanged);
    if (opener?.focus && opener.isConnected) opener.focus();
  }

  function onConflictsChanged() {
    refresh();
  }

  /** Show the pending-changes list. */
  function open() {
    if (root) return refresh();
    opener = doc.activeElement;
    root = el(doc, 'div', 'modal sync-panel');
    root.setAttribute('role', 'dialog');
    root.setAttribute('aria-modal', 'true');
    root.setAttribute('aria-label', 'Pending changes');
    const backdrop = el(doc, 'div', 'modal-backdrop');
    backdrop.addEventListener('click', close);
    content = el(doc, 'div', 'modal-content sync-panel-content');
    const head = el(doc, 'div', 'modal-header');
    const closeX = button(doc, '', 'close-x', 'btn icon-btn ghost');
    setIcon(closeX, 'xmark');
    closeX.setAttribute('aria-label', 'Close');
    closeX.dataset.close = '';
    closeX.addEventListener('click', close);
    head.append(el(doc, 'h2', '', 'Pending changes'), closeX);
    const body = el(doc, 'div', 'modal-body sync-panel-body');
    summary = el(doc, 'p', 'help-text sync-summary');
    banner = el(doc, 'div', 'warn sync-banner');
    banner.hidden = true;
    list = el(doc, 'ul', 'sync-list');
    body.append(summary, banner, list);
    const foot = el(doc, 'div', 'modal-footer');
    const now1 = button(doc, 'Sync now', 'sync-now');
    now1.addEventListener('click', () => {
      Promise.resolve().then(() => engine.replayNow()).catch(failure);
    });
    foot.append(now1, el(doc, 'span', 'spacer'));
    content.append(head, body, foot);
    root.append(backdrop, content);
    doc.body.append(root);
    doc.addEventListener('keydown', onKey);
    target.addEventListener(CONFLICTS_CHANGED_EVENT, onConflictsChanged);
    unsubscribe = engine.subscribe(() => { refresh(); });
    closeX.focus();
    return refresh();
  }

  return { open, close, isOpen: () => root !== null, openConflict };
}
