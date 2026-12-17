/**
 * The pending-changes list and the conflict dialog (#155).
 */
import { jest } from '@jest/globals';
import { createSyncPanel, conflictTexts, conflictPanes } from '../../lib/sync-panel.js';
import { CONFLICTS_CHANGED_EVENT, ConflictError } from '../../lib/conflicts.js';

const NOW = 10_000_000;
const tick = () => new Promise((r) => setTimeout(r, 0));
const settle = async () => { for (let i = 0; i < 8; i++) await tick(); };
const $q = (sel) => document.querySelector(sel);
const $a = (sel) => [...document.querySelectorAll(sel)];
const dialog = () => $q('.modal.dialog');
const dialogButton = (text) => $a('.modal.dialog button').find((b) => b.textContent === text);
const panelButton = (text) => $a('.sync-panel button').find((b) => b.textContent === text);
const submit = () => dialog().querySelector('form').dispatchEvent(new Event('submit', { cancelable: true }));
const key = (k, init = {}) => document.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init }));

const op = (seq, extra = {}) => ({
  seq, opId: `o${seq}`, type: 'update', slug: 'nb', path: `n${seq}.md`, state: 'pending', attempts: 0, nextAttemptAt: 0, createdAt: NOW - 120000, ...extra,
});
const entry = (id, extra = {}) => ({
  id, slug: 'nb', path: 'a.md', copyPath: 'a (conflict 2026-01-02).md', kind: 'edit-edit',
  remoteSha: 'r1', localText: 'LOCAL TEXT', remoteText: 'REMOTE TEXT', createdAt: 1, ...extra,
});

function setup({ ops = [], entries = [], state = { state: 'idle', counts: {} }, ...over } = {}) {
  const subs = new Set();
  const engine = {
    ops,
    state,
    getState: () => engine.state,
    listOps: jest.fn(async () => engine.ops.map((o) => ({ ...o }))),
    subscribe: jest.fn((cb) => { subs.add(cb); return () => subs.delete(cb); }),
    retryOp: jest.fn(async () => true),
    discardOp: jest.fn(async (seq, { keep } = {}) => {
      if (keep) await keep({ slug: 'nb', path: 'n1.md', type: 'update', text: 'my words' });
      return true;
    }),
    replayNow: jest.fn(async () => {}),
    emit: () => subs.forEach((cb) => cb(engine.state)),
    subs,
  };
  const store = new Map(entries.map((e) => [e.id, e]));
  const conflicts = {
    store,
    list: jest.fn(async () => [...store.values()]),
    get: jest.fn(async (id) => store.get(id) ?? null),
    keepBoth: jest.fn(async () => {}),
    useLocal: jest.fn(async () => {}),
    useRemote: jest.fn(async () => {}),
    deleteAnyway: jest.fn(async () => {}),
    dismiss: jest.fn(async () => {}),
  };
  const target = new EventTarget();
  const toast = jest.fn();
  const createNote = jest.fn(async () => ({ sha: 's' }));
  const signIn = jest.fn(async () => true);
  const onChanged = jest.fn();
  const panel = createSyncPanel({
    engine, conflicts, createNote, signIn, toast, onChanged, target, now: () => NOW, ...over,
  });
  return { panel, engine, conflicts, toast, createNote, signIn, onChanged, target };
}

let opener;
beforeEach(() => {
  document.body.innerHTML = '<button id="opener">sync</button>';
  opener = document.getElementById('opener');
  opener.focus();
});

describe('conflict wording and panes', () => {
  test('every kind has a heading and an explanation; a missing copy name is worded around', () => {
    const kinds = ['edit-edit', 'edit-delete', 'create-create', 'delete-edit'];
    const texts = kinds.map((kind) => conflictTexts(entry('x', { kind })));
    expect(new Set(texts.map((t) => t.title)).size).toBe(4);
    expect(texts[0].message).toContain('“a (conflict 2026-01-02).md”');
    expect(conflictTexts(entry('x', { copyPath: undefined })).message).toContain('a conflict copy');
    expect(texts[3].message).toContain('was not deleted');
  });

  test('panes: server and local text read-only side by side; a delete conflict has only the server side', () => {
    const wrap = conflictPanes(entry('x'));
    const areas = [...wrap.querySelectorAll('textarea')];
    expect(areas.map((a) => a.value)).toEqual(['REMOTE TEXT', 'LOCAL TEXT']);
    expect(areas.every((a) => a.readOnly)).toBe(true);
    expect(areas.map((a) => document.getElementById ? a.getAttribute('aria-labelledby') : '')).toEqual(['sync-pane-server', 'sync-pane-local']);
    expect(wrap.querySelectorAll('.sync-pane')).toHaveLength(2);
    expect(conflictPanes(entry('x', { kind: 'delete-edit', localText: undefined })).querySelectorAll('textarea')).toHaveLength(1);
  });

  test('a missing server text is explained, and a missing local text is empty', () => {
    const gone = conflictPanes(entry('x', { kind: 'edit-delete', remoteText: undefined, localText: undefined }));
    expect([...gone.querySelectorAll('textarea')].map((a) => a.value)).toEqual(['(The note was deleted or renamed on the server.)', '']);
    const unknown = conflictPanes(entry('x', { remoteText: undefined }));
    expect(unknown.querySelector('textarea').value).toBe('(The server text is not available.)');
  });
});

describe('the pending list', () => {
  test('opens as a modal dialog with each operation: type, note, age, state, error', async () => {
    const { panel } = setup({ ops: [op(1), op(2, { type: 'rename', newPath: 'z.md', state: 'failed', lastError: { kind: 'http', status: 409 } })] });
    await panel.open();
    const root = $q('.sync-panel');
    expect(root.getAttribute('role')).toBe('dialog');
    expect(root.getAttribute('aria-modal')).toBe('true');
    expect(panel.isOpen()).toBe(true);
    const items = $a('.sync-item');
    expect(items).toHaveLength(2);
    expect(items[0].textContent).toContain('Edit');
    expect(items[0].textContent).toContain('n1.md');
    expect(items[0].textContent).toContain('2 min ago');
    expect(items[1].textContent).toContain('n2.md → z.md');
    expect(items[1].textContent).toContain('The server refused this change (HTTP 409).');
    expect(items[1].classList.contains('needs-attention')).toBe(true);
    expect(items[1].querySelector('button').textContent).toBe('Retry');
    expect(items[0].querySelector('button').textContent).toBe('Discard');
    expect($q('.sync-summary').textContent).toBe('All changes synced.');
    expect(document.activeElement.getAttribute('aria-label')).toBe('Close');
  });

  test('an empty queue says so', async () => {
    const { panel } = setup();
    await panel.open();
    expect($q('.sync-empty').textContent).toBe('Nothing is waiting to sync.');
  });

  test('conflict entries are listed with Review; a failing conflict list shows only the queue; no state is fine', async () => {
    const a = setup({ ops: [op(1)], entries: [entry('c1')] });
    a.engine.getState = () => null;
    await a.panel.open();
    expect($a('.sync-item')).toHaveLength(2);
    expect($q('[data-conflict="c1"]').textContent).toContain('Edited in two places');
    expect(panelButton('Review')).toBeTruthy();
    a.panel.close();
    const b = setup({ ops: [op(1)] });
    b.conflicts.list = async () => { throw new Error('no store'); };
    await b.panel.open();
    expect($a('.sync-item')).toHaveLength(1);
    b.panel.close();
    const c = setup();
    c.engine.listOps = async () => { throw new Error('closed'); };
    await c.panel.open();
    expect($q('.sync-empty')).toBeTruthy();
  });

  test('a second open only refreshes it', async () => {
    const { panel, engine } = setup({ ops: [op(1)] });
    await panel.open();
    engine.ops = [op(1), op(2)];
    await panel.open();
    expect($a('.sync-panel')).toHaveLength(1);
    expect($a('.sync-item')).toHaveLength(2);
  });

  test('follows the engine and the conflict events while open, and stops after close', async () => {
    const { panel, engine, target, conflicts } = setup({ ops: [op(1)] });
    await panel.open();
    engine.ops = [];
    engine.state = { state: 'offline', counts: { pending: 0 } };
    engine.emit();
    await settle();
    expect($q('.sync-empty')).toBeTruthy();
    expect($q('.sync-summary').textContent).toMatch(/^Offline/);
    conflicts.store.set('c9', entry('c9'));
    target.dispatchEvent(new CustomEvent(CONFLICTS_CHANGED_EVENT, { detail: { count: 1 } }));
    await settle();
    expect($q('[data-conflict="c9"]')).toBeTruthy();
    panel.close();
    expect(engine.subs.size).toBe(0);
    const calls = engine.listOps.mock.calls.length;
    target.dispatchEvent(new CustomEvent(CONFLICTS_CHANGED_EVENT, { detail: { count: 0 } }));
    await settle();
    expect(engine.listOps.mock.calls.length).toBe(calls);
  });

  test('a redraw that finishes after the panel was closed, or after a newer one started, draws nothing', async () => {
    const { panel, engine } = setup({ ops: [op(1)] });
    let release;
    const slow = new Promise((r) => { release = r; });
    await panel.open();
    engine.listOps = jest.fn(async () => { await slow; return [op(5)]; });
    engine.emit();
    panel.close();
    release();
    await settle();
    expect($q('.sync-panel')).toBeNull();
    // newer wins
    const t = setup({ ops: [op(1)] });
    await t.panel.open();
    let first;
    const gate = new Promise((r) => { first = r; });
    let n = 0;
    t.engine.listOps = jest.fn(async () => { n += 1; if (n === 1) { await gate; return [op(7)]; } return [op(8)]; });
    t.engine.emit();
    t.engine.emit();
    await settle();
    first();
    await settle();
    expect($a('.sync-item-target').map((x) => x.textContent)).toEqual(['n8.md']);
    t.panel.close();
  });

  test('close returns focus to the opener; Escape and the backdrop and the close button close it', async () => {
    const { panel } = setup();
    await panel.open();
    key('Escape');
    expect(panel.isOpen()).toBe(false);
    expect(document.activeElement).toBe(opener);
    await panel.open();
    $q('.sync-panel .modal-backdrop').click();
    expect(panel.isOpen()).toBe(false);
    await panel.open();
    $q('[data-close]').click();
    expect(panel.isOpen()).toBe(false);
    panel.close(); // closing twice is harmless
    expect($q('.sync-panel')).toBeNull();
  });

  test('closing does not take focus from an opener that is gone', async () => {
    const { panel } = setup();
    await panel.open();
    opener.remove();
    panel.close();
    expect(document.activeElement).toBe(document.body);
  });

  test('Tab stays inside the panel in both directions; other keys are ignored', async () => {
    const { panel } = setup({ ops: [op(1)] });
    await panel.open();
    const stops = $a('.sync-panel button');
    stops[stops.length - 1].focus();
    key('Tab');
    expect(document.activeElement).toBe(stops[0]);
    key('Tab', { shiftKey: true });
    expect(document.activeElement).toBe(stops[stops.length - 1]);
    stops[0].focus();
    key('Tab');
    expect(document.activeElement).toBe(stops[1]);
    document.activeElement.blur();
    key('Tab');
    expect(document.activeElement).toBe(stops[0]);
    key('a');
    expect(panel.isOpen()).toBe(true);
  });

  test('a button of the list keeps focus through a redraw; a vanished one falls back to the close button', async () => {
    const { panel, engine } = setup({ ops: [op(1, { state: 'failed' }), op(2)] });
    await panel.open();
    const retry = panelButton('Retry');
    retry.focus();
    engine.emit();
    await settle();
    expect(document.activeElement.dataset.key).toBe('op-1-retry');
    engine.ops = [op(2)];
    engine.emit();
    await settle();
    expect(document.activeElement.dataset.close).toBe('');
  });

  test('sign-in banner offers the sign-in action', async () => {
    const { panel, signIn, engine } = setup({ ops: [op(1)], state: { state: 'needs-sign-in', counts: { pending: 1 } } });
    await panel.open();
    expect($q('.sync-banner').hidden).toBe(false);
    expect($q('.sync-summary').textContent).toBe('Sign in to sync 1 change.');
    engine.state = { state: 'idle', counts: {} };
    panelButton('Sign in').click();
    await settle();
    expect(signIn).toHaveBeenCalledTimes(1);
    expect($q('.sync-banner').hidden).toBe(true);
  });

  test('Sync now asks the engine to replay; a failure is shown', async () => {
    const { panel, engine, toast } = setup();
    await panel.open();
    panelButton('Sync now').click();
    await settle();
    expect(engine.replayNow).toHaveBeenCalledTimes(1);
    engine.replayNow.mockImplementation(async () => { throw new Error('nope'); });
    panelButton('Sync now').click();
    await settle();
    expect(toast).toHaveBeenCalledWith('nope', true);
    engine.replayNow.mockImplementation(() => { throw new Error('sync broke'); });
    panelButton('Sync now').click();
    await settle();
    expect(toast).toHaveBeenCalledWith('sync broke', true);
  });

  test('the panel works with the defaults of its optional arguments', async () => {
    const { engine, conflicts, createNote } = setup({ ops: [op(1, { state: 'failed' })], state: { state: 'needs-sign-in', counts: {} } });
    engine.retryOp.mockResolvedValue(false);
    const panel = createSyncPanel({ engine, conflicts, createNote });
    await panel.open();
    panelButton('Retry').click();
    await settle();
    expect(engine.retryOp).toHaveBeenCalledWith(1);
    panelButton('Sign in').click();
    await settle();
    panel.close();
  });
});

describe('retry', () => {
  test('retries the operation and redraws; the tree is told', async () => {
    const { panel, engine, onChanged } = setup({ ops: [op(4, { state: 'failed', lastError: { kind: 'http', status: 400 } })] });
    await panel.open();
    expect(panelButton('Retry').getAttribute('aria-label')).toBe('Retry: Edit n4.md');
    panelButton('Retry').click();
    await settle();
    expect(engine.retryOp).toHaveBeenCalledWith(4);
    expect(onChanged).toHaveBeenCalled();
  });

  test('an operation that is gone or in flight is said so; an error is shown', async () => {
    const { panel, engine, toast } = setup({ ops: [op(4, { state: 'failed' })] });
    await panel.open();
    engine.retryOp.mockResolvedValueOnce(false);
    panelButton('Retry').click();
    await settle();
    expect(toast).toHaveBeenCalledWith('That change is already being sent, or it is gone.');
    engine.retryOp.mockRejectedValueOnce(new Error('store closed'));
    panelButton('Retry').click();
    await settle();
    expect(toast).toHaveBeenCalledWith('store closed', true);
    engine.retryOp.mockRejectedValueOnce({});
    panelButton('Retry').click();
    await settle();
    expect(toast).toHaveBeenCalledWith('That did not work.', true);
  });
});

describe('discard', () => {
  test('asks first; Cancel changes nothing and focus stays on the Discard button', async () => {
    const { panel, engine } = setup({ ops: [op(1, { state: 'failed' })] });
    await panel.open();
    panelButton('Discard').click();
    expect(dialog().querySelector('h2').textContent).toBe('Discard this change?');
    expect(dialog().textContent).toContain('Edit: n1.md');
    dialogButton('Cancel').click();
    await settle();
    expect(engine.discardOp).not.toHaveBeenCalled();
    expect(document.activeElement.dataset.key).toBe('op-1-discard');
  });

  test('an edit offers to keep the text as a new note (on by default) and saves it before removing', async () => {
    const { panel, engine, createNote, toast, onChanged } = setup({ ops: [op(1, { state: 'failed' })] });
    await panel.open();
    panelButton('Discard').click();
    expect(dialog().querySelector('[name=keep]').checked).toBe(true);
    expect(dialog().querySelector('[name=keep]').closest('label').textContent).toContain('Keep my text as a new note');
    submit();
    await settle();
    expect(engine.discardOp).toHaveBeenCalledWith(1, { keep: expect.any(Function) });
    expect(createNote).toHaveBeenCalledWith('nb', expect.stringMatching(/^n1 \(conflict \d{4}-\d{2}-\d{2}\)\.md$/), 'my words');
    expect(toast).toHaveBeenCalledWith(expect.stringContaining('Your text was saved as'));
    expect(onChanged).toHaveBeenCalled();
  });

  test('a taken name moves on to the next free one', async () => {
    const { panel, createNote } = setup({ ops: [op(1, { state: 'failed' })] });
    createNote.mockRejectedValueOnce(Object.assign(new Error('exists'), { status: 412 }));
    await panel.open();
    panelButton('Discard').click();
    submit();
    await settle();
    expect(createNote).toHaveBeenCalledTimes(2);
    expect(createNote.mock.calls[1][1]).toMatch(/\) 2\.md$/);
  });

  test('unchecked, the text is not kept', async () => {
    const { panel, engine, createNote } = setup({ ops: [op(1, { state: 'failed' })] });
    await panel.open();
    panelButton('Discard').click();
    dialog().querySelector('[name=keep]').checked = false;
    submit();
    await settle();
    expect(engine.discardOp).toHaveBeenCalledWith(1, {});
    expect(createNote).not.toHaveBeenCalled();
  });

  test('a change without text (a delete, a folder) has no keep option, and nothing to save', async () => {
    const { panel, engine, createNote } = setup({ ops: [op(1, { type: 'delete', state: 'failed' })] });
    await panel.open();
    panelButton('Discard').click();
    expect(dialog().querySelector('[name=keep]')).toBeNull();
    submit();
    await settle();
    expect(engine.discardOp).toHaveBeenCalledWith(1, {});
    expect(createNote).not.toHaveBeenCalled();
  });

  test('when the engine has no text for the edit, nothing is saved', async () => {
    const { panel, engine, createNote, toast } = setup({ ops: [op(1, { state: 'failed' })] });
    engine.discardOp.mockImplementation(async (seq, { keep }) => { await keep({ slug: 'nb', path: 'n1.md', type: 'update', text: null }); return true; });
    await panel.open();
    panelButton('Discard').click();
    submit();
    await settle();
    expect(createNote).not.toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalledWith(expect.stringContaining('saved as'));
  });

  test('when saving the text fails the change stays and the error is shown', async () => {
    const { panel, engine, createNote, toast } = setup({ ops: [op(1, { state: 'failed' })] });
    createNote.mockRejectedValueOnce(Object.assign(new Error('Storage is full.'), { status: 507 }));
    await panel.open();
    panelButton('Discard').click();
    submit();
    await settle();
    expect(toast).toHaveBeenCalledWith('Storage is full.', true);
    expect(engine.ops).toHaveLength(1);
    expect($a('.sync-item')).toHaveLength(1);
  });

  test('an operation that is in flight or gone is said so', async () => {
    const { panel, engine, toast } = setup({ ops: [op(1, { state: 'failed' })] });
    engine.discardOp.mockResolvedValueOnce(false);
    await panel.open();
    panelButton('Discard').click();
    submit();
    await settle();
    expect(toast).toHaveBeenCalledWith('That change is already being sent, or it is gone.');
  });

  test('Escape in the confirmation closes only the confirmation, not the list', async () => {
    const { panel } = setup({ ops: [op(1, { state: 'failed' })] });
    await panel.open();
    panelButton('Discard').click();
    key('Escape');
    await settle();
    expect(dialog()).toBeNull();
    expect(panel.isOpen()).toBe(true);
    panelButton('Discard').click();
    key('Tab');
    expect(panel.isOpen()).toBe(true);
    expect(dialog()).toBeTruthy();
    dialogButton('Cancel').click();
    await settle();
  });

  test('a redraw while a confirmation is open does not take its focus', async () => {
    const { panel, engine } = setup({ ops: [op(1, { state: 'failed' })] });
    await panel.open();
    panelButton('Discard').click();
    const inDialog = document.activeElement;
    expect(dialog().contains(inDialog)).toBe(true);
    engine.emit();
    await settle();
    expect(dialog().contains(document.activeElement)).toBe(true);
    dialogButton('Cancel').click();
    await settle();
  });
});

describe('the conflict dialog', () => {
  const open = async (e, over = {}) => {
    const s = setup({ entries: [e], ...over });
    await s.panel.open();
    panelButtonByKey(`conflict-${e.id}-review`).click();
    await settle();
    return s;
  };
  const panelButtonByKey = (k) => $a('.sync-panel button').find((b) => b.dataset.key === k);

  test('shows the server and local text read-only, side by side, with the actions', async () => {
    await open(entry('c1'));
    expect(dialog().querySelector('h2').textContent).toBe('Edited in two places');
    expect([...dialog().querySelectorAll('textarea')].map((t) => t.value)).toEqual(['REMOTE TEXT', 'LOCAL TEXT']);
    const labels = $a('.modal.dialog button').map((b) => b.textContent);
    expect(labels).toEqual(['Use local', 'Use remote', 'Dismiss', 'Close', 'Keep both']);
    expect(dialog().classList.contains('dialog-wide')).toBe(true);
    expect(panelButtonByKey('conflict-c1-review').getAttribute('aria-label')).toBe('Review conflict: a.md');
    dialogButton('Close').click();
    await settle();
    expect(document.activeElement.dataset.key).toBe('conflict-c1-review');
  });

  test('Keep both (the default) changes nothing and says both are kept', async () => {
    const { conflicts, toast, onChanged } = await open(entry('c1'));
    submit();
    await settle();
    expect(conflicts.keepBoth).toHaveBeenCalledWith('c1');
    expect(toast).toHaveBeenCalledWith(expect.stringContaining('Both versions are kept'));
    expect(onChanged).toHaveBeenCalled();
  });

  test('Close does nothing', async () => {
    const { conflicts, toast } = await open(entry('c1'));
    dialogButton('Close').click();
    await settle();
    expect(conflicts.keepBoth).not.toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalled();
  });

  test('Dismiss clears the entry without asking', async () => {
    const { conflicts, toast } = await open(entry('c1'));
    dialogButton('Dismiss').click();
    await settle();
    expect(conflicts.dismiss).toHaveBeenCalledWith('c1');
    expect(toast).toHaveBeenCalledWith('Conflict dismissed.');
  });

  test('Use local needs a confirmation, then overwrites with confirmed: true', async () => {
    const { conflicts, toast } = await open(entry('c1'));
    dialogButton('Use local').click();
    await settle();
    expect(dialog().querySelector('h2').textContent).toBe('Use your version?');
    dialogButton('Cancel').click();
    await settle();
    expect(conflicts.useLocal).not.toHaveBeenCalled();
    panelButtonByKey('conflict-c1-review').click();
    await settle();
    dialogButton('Use local').click();
    await settle();
    dialogButton('Use local').click();
    await settle();
    expect(conflicts.useLocal).toHaveBeenCalledWith('c1', { confirmed: true });
    expect(toast).toHaveBeenCalledWith('Your version was saved over the server note.');
  });

  test('Use remote asks, offers to keep the text as a new note, and passes the choice on', async () => {
    const { conflicts } = await open(entry('c1'));
    dialogButton('Use remote').click();
    await settle();
    expect(dialog().querySelector('h2').textContent).toBe('Use the server version?');
    expect(dialog().querySelector('[name=keep]').checked).toBe(false);
    dialog().querySelector('[name=keep]').checked = true;
    submit();
    await settle();
    expect(conflicts.useRemote).toHaveBeenCalledWith('c1', { confirmed: true, keepAsNote: true });
  });

  test('Use remote without keeping, and cancelling it', async () => {
    const { conflicts } = await open(entry('c1'));
    dialogButton('Use remote').click();
    await settle();
    submit();
    await settle();
    expect(conflicts.useRemote).toHaveBeenCalledWith('c1', { confirmed: true, keepAsNote: false });
    panelButtonByKey('conflict-c1-review').click();
    await settle();
    dialogButton('Use remote').click();
    await settle();
    dialogButton('Cancel').click();
    await settle();
    expect(conflicts.useRemote).toHaveBeenCalledTimes(1);
  });

  test('a delete conflict: Keep note dismisses, Delete anyway confirms first, one pane only', async () => {
    const e = entry('d1', { kind: 'delete-edit', copyPath: undefined, localText: undefined });
    const s = await open(e);
    expect(dialog().querySelectorAll('textarea')).toHaveLength(1);
    expect($a('.modal.dialog button').map((b) => b.textContent)).toEqual(['Delete anyway', 'Close', 'Keep note']);
    submit();
    await settle();
    expect(s.conflicts.dismiss).toHaveBeenCalledWith('d1');
    expect(s.toast).toHaveBeenCalledWith('The note was kept.');
    panelButtonByKey('conflict-d1-review').click();
    await settle();
    dialogButton('Delete anyway').click();
    await settle();
    expect(dialog().querySelector('h2').textContent).toBe('Delete this note?');
    dialogButton('Cancel').click();
    await settle();
    expect(s.conflicts.deleteAnyway).not.toHaveBeenCalled();
    panelButtonByKey('conflict-d1-review').click();
    await settle();
    dialogButton('Delete anyway').click();
    await settle();
    dialogButton('Delete anyway').click();
    await settle();
    expect(s.conflicts.deleteAnyway).toHaveBeenCalledWith('d1', { confirmed: true });
    expect(s.toast).toHaveBeenCalledWith('The note was deleted.');
  });

  test('a refusal is shown and the entry stays', async () => {
    const { conflicts, toast, onChanged } = await open(entry('c1'));
    conflicts.dismiss.mockRejectedValueOnce(new ConflictError('The conflict copy does not exist, keep the entry.', 'no-copy'));
    dialogButton('Dismiss').click();
    await settle();
    expect(toast).toHaveBeenCalledWith('The conflict copy does not exist, keep the entry.', true);
    expect(onChanged).not.toHaveBeenCalled();
    expect($q('[data-conflict="c1"]')).toBeTruthy();
  });

  test('when the remote changed again the dialog opens anew with what the entry holds now', async () => {
    const s = await open(entry('c1'));
    s.conflicts.useLocal.mockImplementationOnce(async () => {
      s.conflicts.store.set('c1', entry('c1', { remoteText: 'NEWER REMOTE' }));
      throw new ConflictError('The note changed again since the conflict. Review it before choosing.', 'remote-changed', 412);
    });
    dialogButton('Use local').click();
    await settle();
    dialogButton('Use local').click();
    await settle();
    expect(s.toast).toHaveBeenCalledWith(expect.stringContaining('changed again'), true);
    expect([...dialog().querySelectorAll('textarea')].map((t) => t.value)).toEqual(['NEWER REMOTE', 'LOCAL TEXT']);
    dialogButton('Close').click();
    await settle();
  });

  test('an entry that is already resolved is said so and the list redraws', async () => {
    const s = setup({ entries: [entry('c1')] });
    await s.panel.open();
    s.conflicts.store.delete('c1');
    $q('[data-conflict="c1"] button').click();
    await settle();
    expect(s.toast).toHaveBeenCalledWith('That conflict is already resolved.');
    expect($q('[data-conflict="c1"]')).toBeNull();
    s.conflicts.get.mockRejectedValueOnce(new Error('closed'));
    await s.panel.openConflict('c1');
    expect(s.toast).toHaveBeenCalledTimes(2);
  });

  test('openConflict is usable on its own, without a return focus key', async () => {
    const s = setup({ entries: [entry('c1')] });
    await s.panel.open();
    const done = s.panel.openConflict('c1');
    await settle();
    dialogButton('Close').click();
    await done;
    expect(dialog()).toBeNull();
  });
});

describe('account guard in the panel (#155 QA)', () => {
  test('when the text cannot be kept the option is not offered and a plain discard goes ahead', async () => {
    const { panel, engine, createNote } = setup({ ops: [op(1, { state: 'failed' })] });
    engine.canKeepText = () => false;
    await panel.open();
    panelButton('Discard').click();
    expect(dialog().querySelector('[name=keep]')).toBeNull();
    expect(dialog().textContent).toContain('cannot be kept');
    submit();
    await settle();
    expect(engine.discardOp).toHaveBeenCalledWith(1, {});
    expect(createNote).not.toHaveBeenCalled();
  });

  test('conflict entries are not listed in account-mismatch', async () => {
    const { panel } = setup({ entries: [entry('c1')], state: { state: 'account-mismatch', counts: {} } });
    await panel.open();
    expect($q('[data-conflict="c1"]')).toBeNull();
    expect($q('.sync-summary').textContent).toMatch(/another account/);
  });
});
