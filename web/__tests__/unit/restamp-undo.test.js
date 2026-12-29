import { jest } from '@jest/globals';
import { createRestampUndo } from '../../lib/restamp-undo.js';

// A fake textarea with a native-like undo/redo stack of full values. Like a
// browser, every native undo/redo (execCommand or Ctrl+Z) fires an input event.
function fakeEditor(initial) {
  const ta = { value: initial };
  const undo = [];
  const redo = [];
  let tracker = null;
  const edit = (v) => { undo.push(ta.value); redo.length = 0; ta.value = v; };
  const step = (from, to, type) => {
    if (!from.length) return false;
    to.push(ta.value);
    ta.value = from.pop();
    tracker?.onInput(type, ta);
    return true;
  };
  const exec = jest.fn((cmd) => (cmd === 'undo' ? step(undo, redo, 'historyUndo') : step(redo, undo, 'historyRedo')));
  const ctrlZ = () => step(undo, redo, 'historyUndo');
  const ctrlY = () => step(redo, undo, 'historyRedo');
  const attach = (r) => { tracker = r; return r; };
  return { ta, edit, exec, ctrlZ, ctrlY, attach };
}

// base -> typed -> typed+stamp, as after an autosave.
function afterAutosave() {
  const e = fakeEditor('base');
  const r = e.attach(createRestampUndo(e.exec));
  e.edit('base typed');
  e.edit('base typed [stamp]');
  r.noteRestamp('base typed', 'base typed [stamp]');
  return { e, r };
}

describe('createRestampUndo', () => {
  test('one toolbar undo after a restamp removes the typed text, redo restores it', () => {
    const { e, r } = afterAutosave();
    expect(r.undo(e.ta)).toBe(true);
    expect(e.ta.value).toBe('base');
    expect(r.redo(e.ta)).toBe(true);
    expect(e.ta.value).toBe('base typed [stamp]');
  });

  test('one native Ctrl+Z after a restamp removes the typed text, Ctrl+Y restores it', () => {
    const { e, r } = afterAutosave();
    expect(e.ctrlZ()).toBe(true);
    expect(e.ta.value).toBe('base');
    e.ctrlY();
    expect(e.ta.value).toBe('base typed [stamp]');
    expect(r).toBeDefined();
  });

  test('a user edit after the restamp makes undo a plain single step', () => {
    const { e, r } = afterAutosave();
    e.edit('base typed [stamp]!');
    r.onInput('insertText', e.ta);
    r.undo(e.ta);
    expect(e.ta.value).toBe('base typed [stamp]');
    expect(e.exec).toHaveBeenCalledTimes(1);
  });

  test('a restamp already undone is forgotten: the next undo is one step', () => {
    const { e, r } = afterAutosave();
    r.undo(e.ta);
    e.edit('again');
    e.edit('again!');
    e.exec.mockClear();
    r.undo(e.ta);
    expect(e.ta.value).toBe('again');
    expect(e.exec).toHaveBeenCalledTimes(1);
  });

  test('undo not reverting exactly the restamp: no second undo', () => {
    const e = fakeEditor('base');
    const r = e.attach(createRestampUndo(e.exec));
    e.edit('t!'); // browser merged typing and restamp into one step
    r.noteRestamp('t', 't!');
    r.undo(e.ta);
    expect(e.ta.value).toBe('base');
    expect(e.exec).toHaveBeenCalledTimes(1);
  });

  test('a restamp that changed nothing is not tracked', () => {
    const e = fakeEditor('base');
    const r = e.attach(createRestampUndo(e.exec));
    e.edit('t');
    r.noteRestamp('t', 't');
    r.undo(e.ta);
    expect(e.ta.value).toBe('base');
    expect(e.exec).toHaveBeenCalledTimes(1);
  });

  test('a second undo does not eat further history', () => {
    const e = fakeEditor('base');
    const r = e.attach(createRestampUndo(e.exec));
    e.edit('one');
    e.edit('one two');
    e.edit('one two [stamp]');
    r.noteRestamp('one two', 'one two [stamp]');
    r.undo(e.ta);
    expect(e.ta.value).toBe('one');
    r.undo(e.ta);
    expect(e.ta.value).toBe('base');
  });

  test('execCommand throwing or unavailable is a safe no-op', () => {
    const ta = { value: 'x' };
    const r = createRestampUndo(() => { throw new Error('nope'); });
    r.noteRestamp('w', 'x');
    expect(r.undo(ta)).toBe(false);
    expect(r.redo(ta)).toBe(false);
    expect(ta.value).toBe('x');
  });

  test('redo without a preceding double undo is one native step', () => {
    const e = fakeEditor('base');
    const r = e.attach(createRestampUndo(e.exec));
    e.edit('t');
    r.undo(e.ta);
    r.redo(e.ta);
    expect(e.ta.value).toBe('t');
    expect(e.exec).toHaveBeenCalledTimes(2);
  });

  test('reset drops the remembered text so nothing lingers after the editor closes', () => {
    const { e, r } = afterAutosave();
    r.reset();
    // A later undo that happens to land on the old pre-restamp text must not
    // be treated as a restamp undo, and no second native undo runs.
    e.exec.mockClear();
    e.ctrlZ();
    expect(e.exec).not.toHaveBeenCalled();
  });
});
