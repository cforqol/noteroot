/**
 * jsdom integration tests: the remaining touch/mouse gesture and
 * drag-and-drop edge cases of the tree renderer (#335).
 */
import { jest } from '@jest/globals';
import { renderTree } from '../../lib/tree-view.js';

const tree = () => ({
  isDir: true,
  children: [
    { name: 'work', path: 'work', isDir: true, children: [{ name: 'plan.md', path: 'work/plan.md' }] },
    { name: 'empty', path: 'empty', isDir: true },
    { name: 'top.md', path: 'top.md' },
  ],
});

let el;
beforeEach(() => {
  document.body.innerHTML = '<nav id="t"></nav>';
  el = document.getElementById('t');
});

// jsdom has no real DataTransfer; types/getData/setData are what the
// listeners use.
function dragEvent(type, data = {}) {
  const ev = new Event(type, { bubbles: true, cancelable: true });
  ev.dataTransfer = {
    get types() { return Object.keys(data); },
    getData: (k) => data[k] || '',
    setData: (k, v) => { data[k] = v; },
    effectAllowed: '',
    dropEffect: '',
  };
  return ev;
}

describe('touch gesture edge cases', () => {
  const touch = (x, y) => new TouchEvent('touchstart', { touches: [{ clientX: x, clientY: y }] });
  const move = (x, y) => new TouchEvent('touchmove', { touches: [{ clientX: x, clientY: y }], cancelable: true });

  beforeEach(() => jest.useFakeTimers());
  afterEach(() => {
    jest.useRealTimers();
    delete document.elementFromPoint;
  });

  function setup() {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress });
    return { onLongPress, onDropNote, note: el.querySelector('[data-path="top.md"]') };
  }

  test('a multi-touch start (pinch) does not arm the long-press', () => {
    const { onLongPress, note } = setup();
    note.dispatchEvent(new TouchEvent('touchstart', {
      touches: [{ clientX: 1, clientY: 1 }, { clientX: 50, clientY: 50 }],
    }));
    jest.advanceTimersByTime(500);
    expect(onLongPress).not.toHaveBeenCalled();
    expect(note.classList.contains('long-pressed')).toBe(false);
  });

  test('a touchmove without a preceding touchstart is ignored', () => {
    const { onLongPress, onDropNote, note } = setup();
    const ev = move(5, 500);
    note.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(false);
    expect(onLongPress).not.toHaveBeenCalled();
    expect(onDropNote).not.toHaveBeenCalled();
  });

  test('a small wobble before the hold elapses does not cancel the long-press', () => {
    const { onLongPress, note } = setup();
    note.dispatchEvent(touch(100, 100));
    note.dispatchEvent(move(103, 104)); // within the 10px threshold
    jest.advanceTimersByTime(500);
    expect(onLongPress).toHaveBeenCalledWith('top.md');
  });

  test('dragging without document.elementFromPoint finds no drop target and drops nothing', () => {
    const { onDropNote, note } = setup();
    expect(document.elementFromPoint).toBeUndefined();
    note.dispatchEvent(touch(100, 100));
    jest.advanceTimersByTime(500);
    const ev = move(100, 300);
    note.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(true); // page scroll is blocked while dragging
    expect(note.classList.contains('touch-dragging')).toBe(true);
    expect(el.querySelector('.drop-target')).toBeNull();
    note.dispatchEvent(new Event('touchend'));
    expect(onDropNote).not.toHaveBeenCalled();
  });

  test('dragging over something that is not a folder or the root highlights nothing', () => {
    const { onDropNote, note } = setup();
    document.elementFromPoint = jest.fn().mockReturnValue(el.querySelector('[data-path="work/plan.md"]'));
    note.dispatchEvent(touch(100, 100));
    jest.advanceTimersByTime(500);
    note.dispatchEvent(move(100, 300));
    expect(el.querySelector('.drop-target')).toBeNull();
    note.dispatchEvent(new Event('touchend'));
    expect(onDropNote).not.toHaveBeenCalled();
  });

  test('a matching folder outside any .row is not a drop target', () => {
    const { onDropNote, note } = setup();
    const orphan = document.createElement('button');
    orphan.className = 'node dir';
    orphan.dataset.path = 'orphan';
    document.elementFromPoint = jest.fn().mockReturnValue(orphan);
    note.dispatchEvent(touch(100, 100));
    jest.advanceTimersByTime(500);
    note.dispatchEvent(move(100, 300));
    expect(el.querySelector('.drop-target')).toBeNull();
    note.dispatchEvent(new Event('touchend'));
    expect(onDropNote).not.toHaveBeenCalled();
  });

  test('a locked folder under the finger is not a drop target', () => {
    const onDropNote = jest.fn();
    const onLongPress = jest.fn();
    renderTree(el, {
      isDir: true,
      children: [
        { name: 'secret', path: 'secret', isDir: true, locked: true },
        { name: 'top.md', path: 'top.md' },
      ],
    }, { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="top.md"]');
    document.elementFromPoint = jest.fn().mockReturnValue(el.querySelector('[data-path="secret"]'));
    note.dispatchEvent(touch(100, 100));
    jest.advanceTimersByTime(500);
    note.dispatchEvent(move(100, 300));
    note.dispatchEvent(new Event('touchend'));
    expect(onDropNote).not.toHaveBeenCalled();
  });

  test('staying over the same folder keeps its highlight; moving off it clears it', () => {
    const { onDropNote, note } = setup();
    const folder = el.querySelector('[data-path="empty"]');
    const folderRow = folder.closest('.row');
    const at = jest.fn().mockReturnValue(folder);
    document.elementFromPoint = at;
    note.dispatchEvent(touch(100, 100));
    jest.advanceTimersByTime(500);
    note.dispatchEvent(move(100, 200));
    note.dispatchEvent(move(100, 210)); // second move, same target and already dragging
    expect(folderRow.classList.contains('drop-target')).toBe(true);
    expect(el.querySelectorAll('.drop-target')).toHaveLength(1);
    expect(note.classList.contains('touch-dragging')).toBe(true);

    at.mockReturnValue(null);
    note.dispatchEvent(move(100, 400));
    expect(folderRow.classList.contains('drop-target')).toBe(false);
    note.dispatchEvent(new Event('touchend'));
    expect(onDropNote).not.toHaveBeenCalled();
  });

  test('touchcancel ends a long-press drag without dropping', () => {
    const { onLongPress, onDropNote, note } = setup();
    const folder = el.querySelector('[data-path="empty"]');
    document.elementFromPoint = jest.fn().mockReturnValue(folder);
    note.dispatchEvent(touch(100, 100));
    jest.advanceTimersByTime(500);
    note.dispatchEvent(move(100, 300));
    expect(note.classList.contains('long-pressed')).toBe(true);
    expect(note.classList.contains('touch-dragging')).toBe(true);

    note.dispatchEvent(new Event('touchcancel'));
    expect(note.classList.contains('long-pressed')).toBe(false);
    expect(note.classList.contains('touch-dragging')).toBe(false);
    expect(folder.closest('.row').classList.contains('drop-target')).toBe(false);
    expect(onLongPress).toHaveBeenCalledTimes(1);
    expect(onDropNote).not.toHaveBeenCalled();
  });
});

describe('mouse gesture edge cases', () => {
  const down = (x, y) => new MouseEvent('mousedown', { clientX: x, clientY: y, button: 0, bubbles: true });
  const mmove = (x, y) => new MouseEvent('mousemove', { clientX: x, clientY: y, bubbles: true });

  beforeEach(() => jest.useFakeTimers());
  afterEach(() => jest.useRealTimers());

  test('a small mouse wobble keeps the press armed', () => {
    const onLongPress = jest.fn();
    renderTree(el, tree(), { onDropNote: jest.fn(), onLongPress });
    const note = el.querySelector('[data-path="top.md"]');
    note.dispatchEvent(down(100, 100));
    document.dispatchEvent(mmove(103, 102)); // within the 10px threshold
    jest.advanceTimersByTime(500);
    expect(onLongPress).toHaveBeenCalledWith('top.md');
  });

  test('moving the mouse after the hold fired does not cancel it', () => {
    const onLongPress = jest.fn();
    renderTree(el, tree(), { onDropNote: jest.fn(), onLongPress });
    const note = el.querySelector('[data-path="top.md"]');
    note.dispatchEvent(down(100, 100));
    jest.advanceTimersByTime(500);
    document.dispatchEvent(mmove(100, 400));
    expect(note.classList.contains('long-pressed')).toBe(true);
    expect(onLongPress).toHaveBeenCalledTimes(1);
  });

  test('mouse movement after the press was released is ignored', () => {
    const onLongPress = jest.fn();
    renderTree(el, tree(), { onDropNote: jest.fn(), onLongPress });
    const note = el.querySelector('[data-path="top.md"]');
    note.dispatchEvent(down(100, 100));
    document.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
    document.dispatchEvent(mmove(100, 400));
    jest.advanceTimersByTime(500);
    expect(onLongPress).not.toHaveBeenCalled();
  });
});

describe('native drag end', () => {
  test('dragend removes the dragging class from a note and from a folder', () => {
    renderTree(el, tree(), { onDropNote: jest.fn(), onDropFolder: jest.fn() });
    for (const path of ['top.md', 'work']) {
      const node = el.querySelector(`[data-path="${path}"]`);
      node.dispatchEvent(dragEvent('dragstart'));
      expect(node.classList.contains('dragging')).toBe(true);
      node.dispatchEvent(new Event('dragend'));
      expect(node.classList.contains('dragging')).toBe(false);
    }
  });
});

describe('drop handling on folder rows', () => {
  const NOTE = 'text/x-noteroot-path';
  const FOLDER = 'text/x-noteroot-folder-path';

  test('an unrelated drag (no noteroot data type) over a folder row is not accepted', () => {
    renderTree(el, tree(), { onDropNote: jest.fn(), onDropFolder: jest.fn() });
    const row = el.querySelector('[data-path="work"]').closest('.row');
    const over = dragEvent('dragover', { 'text/plain': 'x' });
    row.dispatchEvent(over);
    expect(over.defaultPrevented).toBe(false);
    expect(row.classList.contains('drop-target')).toBe(false);
  });

  test('a drop carrying neither data type calls nothing and clears the highlight', () => {
    const onDropNote = jest.fn();
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropNote, onDropFolder });
    const row = el.querySelector('[data-path="work"]').closest('.row');
    row.classList.add('drop-target');
    const drop = dragEvent('drop', {});
    row.dispatchEvent(drop);
    expect(drop.defaultPrevented).toBe(true);
    expect(row.classList.contains('drop-target')).toBe(false);
    expect(onDropNote).not.toHaveBeenCalled();
    expect(onDropFolder).not.toHaveBeenCalled();
  });

  test('a dropped folder is ignored when only onDropNote is wired', () => {
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote });
    const row = el.querySelector('[data-path="work"]').closest('.row');
    row.dispatchEvent(dragEvent('drop', { [FOLDER]: 'empty' }));
    expect(onDropNote).not.toHaveBeenCalled();
  });

  test('a dropped note is ignored when only onDropFolder is wired', () => {
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropFolder });
    const row = el.querySelector('[data-path="work"]').closest('.row');
    row.dispatchEvent(dragEvent('drop', { [NOTE]: 'top.md' }));
    expect(onDropFolder).not.toHaveBeenCalled();
  });
});

describe('drop handling on the root row', () => {
  const NOTE = 'text/x-noteroot-path';
  const FOLDER = 'text/x-noteroot-folder-path';
  const rootRow = () => el.querySelector('.root-node').closest('.row');

  test('dropping a note on the root calls onDropNote with an empty destination', () => {
    const onDropNote = jest.fn();
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropNote, onDropFolder });
    rootRow().dispatchEvent(dragEvent('drop', { [NOTE]: 'work/plan.md' }));
    expect(onDropNote).toHaveBeenCalledWith('work/plan.md', '');
    expect(onDropFolder).not.toHaveBeenCalled();
  });

  test('dropping a folder on the root calls onDropFolder with an empty destination', () => {
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropNote: jest.fn(), onDropFolder });
    rootRow().dispatchEvent(dragEvent('drop', { [FOLDER]: 'work' }));
    expect(onDropFolder).toHaveBeenCalledWith('work', '');
  });

  test('a drop with no noteroot data, or with data nobody handles, calls nothing', () => {
    const onDropNote = jest.fn();
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropNote });
    rootRow().dispatchEvent(dragEvent('drop', {}));
    rootRow().dispatchEvent(dragEvent('drop', { [FOLDER]: 'work' })); // no onDropFolder
    expect(onDropNote).not.toHaveBeenCalled();
    expect(onDropFolder).not.toHaveBeenCalled();

    renderTree(el, tree(), { onDropFolder });
    rootRow().dispatchEvent(dragEvent('drop', { [NOTE]: 'top.md' })); // no onDropNote
    expect(onDropFolder).not.toHaveBeenCalled();
  });

  test('dragleave keeps the highlight while still inside the row and clears it outside', () => {
    renderTree(el, tree(), { onDropNote: jest.fn() });
    const row = rootRow();
    row.dispatchEvent(dragEvent('dragover', { [NOTE]: 'top.md' }));
    expect(row.classList.contains('drop-target')).toBe(true);

    const inside = new Event('dragleave', { bubbles: true });
    inside.relatedTarget = row.querySelector('.label');
    row.dispatchEvent(inside);
    expect(row.classList.contains('drop-target')).toBe(true);

    const outside = new Event('dragleave', { bubbles: true });
    outside.relatedTarget = document.body;
    row.dispatchEvent(outside);
    expect(row.classList.contains('drop-target')).toBe(false);
  });
});
