/**
 * jsdom integration tests: tree rendering, decorations, counts,
 * collapse state, and the interaction callbacks.
 */
import { jest } from '@jest/globals';
import { renderTree } from '../../lib/tree-view.js';

const tree = () => ({
  isDir: true,
  children: [
    { name: 'work', path: 'work', isDir: true, children: [
      { name: 'plan.md', path: 'work/plan.md' },
      { name: 'deep', path: 'work/deep', isDir: true, children: [{ name: 'x.md', path: 'work/deep/x.md' }] },
    ] },
    { name: 'empty', path: 'empty', isDir: true },
    { name: 'top.md', path: 'top.md' },
  ],
});

let el;
beforeEach(() => {
  document.body.innerHTML = '<nav id="t"></nav>';
  el = document.getElementById('t');
});

test('renders folders, notes, counts in brackets and returns totals', () => {
  const totals = renderTree(el, tree());
  expect(totals).toEqual({ notes: 3, folders: 3 });
  const dirs = [...el.querySelectorAll('.node.dir')];
  expect(dirs.map((d) => d.querySelector('.label').textContent)).toEqual(['work', 'deep', 'empty']);
  expect(dirs.map((d) => d.querySelector('.count').textContent)).toEqual(['[2]', '[1]', '[0]']);
  const notes = [...el.querySelectorAll('.node:not(.dir)')];
  expect(notes.map((n) => n.textContent)).toEqual(['plan', 'x', 'top']);
  expect(notes[0].dataset.path).toBe('work/plan.md');
  expect(dirs[0].getAttribute('aria-expanded')).toBe('true');
  expect(dirs[0].querySelector('.caret').dataset.fa).toBe('caret-down');
  expect(dirs[0].querySelector('.icon').dataset.fa).toBe('folder-open');
});

describe('offline cache status dot (#119)', () => {
  const treeWithModTimes = () => ({
    isDir: true,
    children: [
      { name: 'fresh.md', path: 'fresh.md', modTime: 1000 },
      { name: 'stale.md', path: 'stale.md', modTime: 2000 },
      { name: 'uncached.md', path: 'uncached.md', modTime: 1000 },
      { name: 'work', path: 'work', isDir: true, children: [
        { name: 'plan.md', path: 'work/plan.md', modTime: 1000 },
      ] },
    ],
  });

  test('omitted entirely when ctx.cacheTimestamps is not provided', () => {
    renderTree(el, treeWithModTimes());
    expect(el.querySelector('.cache-dot')).toBeNull();
  });

  test('reflects fresh/stale/uncached per note when ctx.cacheTimestamps is provided, and is not shown on folders', () => {
    const cacheTimestamps = new Map([
      ['fresh.md', 1000 * 1000], // cached at (or after) the server mtime
      ['stale.md', 1000 * 1000], // cached before the server's later mtime (2000)
      // 'uncached.md' intentionally absent
    ]);
    renderTree(el, treeWithModTimes(), { cacheTimestamps });

    const dotFor = (path) => el.querySelector(`[data-path="${path}"] .cache-dot`);
    expect(dotFor('fresh.md').classList.contains('cache-fresh')).toBe(true);
    expect(dotFor('stale.md').classList.contains('cache-stale')).toBe(true);
    expect(dotFor('uncached.md').classList.contains('cache-uncached')).toBe(true);
    expect(dotFor('work')).toBeNull(); // folders never get one
  });

  test('sits to the left of the note title (immediately before the label)', () => {
    renderTree(el, treeWithModTimes(), { cacheTimestamps: new Map() });
    const main = el.querySelector('[data-path="fresh.md"]');
    const dot = main.querySelector('.cache-dot');
    const label = main.querySelector('.label');
    expect(dot.nextElementSibling).toBe(label);
  });

  test('still appears, after the lock icon, on a locked note', () => {
    renderTree(el, { isDir: true, children: [
      { name: 'v.md', path: 'v.md', locked: true, modTime: 1000 },
    ] }, { cacheTimestamps: new Map() });
    const main = el.querySelector('[data-path="v.md"]');
    const lock = main.querySelector('.lock-icon');
    const dot = main.querySelector('.cache-dot');
    expect(lock.nextElementSibling).toBe(dot);
    expect(dot.nextElementSibling).toBe(main.querySelector('.label'));
  });
});

test('indents by depth', () => {
  renderTree(el, tree());
  expect(el.querySelector('[data-path="work"]').style.paddingLeft).toBe('0px');
  expect(el.querySelector('[data-path="work/plan.md"]').style.paddingLeft).toBe('12px');
  expect(el.querySelector('[data-path="work/deep/x.md"]').style.paddingLeft).toBe('24px');
});

test('collapsed folders hide children and show closed icon', () => {
  renderTree(el, tree(), { collapsed: new Set(['work']) });
  expect(el.querySelector('[data-path="work/plan.md"]')).toBeNull();
  const work = el.querySelector('[data-path="work"]');
  expect(work.getAttribute('aria-expanded')).toBe('false');
  expect(work.querySelector('.caret').dataset.fa).toBe('caret-right');
  expect(work.querySelector('.icon').dataset.fa).toBe('folder');
  expect(work.querySelector('.count').textContent).toBe('[2]');
});

test('user decorations override icon and color; selected and active are marked', () => {
  renderTree(el, tree(), {
    current: 'top.md',
    selected: 'empty',
    decorations: { work: { emoji: '💼', color: '#ff0000' }, empty: { emoji: '', color: '' } },
  });
  const work = el.querySelector('[data-path="work"]');
  expect(work.querySelector('.icon').textContent).toBe('💼');
  expect(work.querySelector('.label').style.color).toBe('rgb(255, 0, 0)');
  expect(el.querySelector('[data-path="empty"]').classList.contains('selected')).toBe(true);
  expect(work.classList.contains('selected')).toBe(false);
  expect(el.querySelector('[data-path="top.md"]').classList.contains('active')).toBe(true);
  expect(el.querySelector('[data-path="work/plan.md"]').classList.contains('active')).toBe(false);
});

test('clicks call onOpen for notes and onToggle (inverted state) for folders', () => {
  const onOpen = jest.fn();
  const onToggle = jest.fn();
  renderTree(el, tree(), { collapsed: new Set(['empty']), onOpen, onToggle });
  el.querySelector('[data-path="top.md"]').click();
  expect(onOpen).toHaveBeenCalledWith('top.md', el.querySelector('[data-path="top.md"]'), expect.anything());
  el.querySelector('[data-path="work"]').click();
  expect(onToggle).toHaveBeenLastCalledWith('work', true);
  el.querySelector('[data-path="empty"]').click();
  expect(onToggle).toHaveBeenLastCalledWith('empty', false);
});

test('the ⋯ button and right-click both open the node menu', () => {
  const onMenu = jest.fn();
  const onToggle = jest.fn();
  renderTree(el, tree(), { onMenu, onToggle });
  const row = el.querySelector('[data-path="work"]').parentElement;
  const btn = row.querySelector('.row-menu');
  expect(btn.getAttribute('aria-label')).toBe('Actions for work');
  btn.click();
  expect(onMenu).toHaveBeenCalledTimes(1);
  expect(onMenu.mock.calls[0][0]).toMatchObject({ path: 'work', isDir: true, noteCount: 2 });
  expect(onToggle).not.toHaveBeenCalled(); // menu click must not toggle

  const ev = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 7, clientY: 9 });
  el.querySelector('[data-path="top.md"]').dispatchEvent(ev);
  expect(ev.defaultPrevented).toBe(true);
  expect(onMenu).toHaveBeenLastCalledWith(expect.objectContaining({ path: 'top.md' }), 7, 9);
});

test('an empty notebook shows a hint', () => {
  const totals = renderTree(el, { isDir: true, children: [] });
  expect(totals).toEqual({ notes: 0, folders: 0 });
  expect(el.querySelector('.tree-empty').textContent).toMatch(/No notes yet/);
  renderTree(el, { isDir: true });
  expect(el.querySelector('.tree-empty')).not.toBeNull();
});

test('re-rendering replaces previous content', () => {
  renderTree(el, tree());
  renderTree(el, { isDir: true, children: [{ name: 'only.md', path: 'only.md' }] });
  expect(el.querySelectorAll('.node')).toHaveLength(1);
});

test('interactions are safe without any callbacks', () => {
  renderTree(el, tree());
  expect(() => {
    el.querySelector('[data-path="top.md"]').click();
    el.querySelector('[data-path="work"]').click();
    el.querySelector('.row-menu').click();
    el.querySelector('.row').dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }));
  }).not.toThrow();
});

test('a locked folder is dimmed, shows a lock and hides its children', () => {
  const lockedTree = {
    isDir: true,
    children: [
      { name: 'secret', path: 'secret', isDir: true, locked: true, noteCount: 2 },
      { name: 'open.md', path: 'open.md' },
    ],
  };
  renderTree(el, lockedTree);
  const dir = el.querySelector('[data-path="secret"]');
  expect(dir.classList.contains('locked')).toBe(true);
  expect(dir.querySelector('.icon').dataset.fa).toBe('lock');
  expect(dir.querySelector('.count').textContent).toBe('');
  expect(el.querySelector('[data-path="secret/x.md"]')).toBeNull();
});

test('a locked note carries a lock glyph and the locked class', () => {
  renderTree(el, {
    isDir: true,
    children: [{ name: 'vault.md', path: 'vault.md', locked: true }],
  });
  const note = el.querySelector('[data-path="vault.md"]');
  expect(note.classList.contains('locked')).toBe(true);
  expect(note.querySelector('.lock-icon').dataset.fa).toBe('lock');
  expect(note.querySelector('.label').textContent).toBe('vault');
});

test('items that exist only on this device are marked unsynced (#152)', () => {
  renderTree(el, {
    isDir: true,
    children: [
      { name: 'new', path: 'new', isDir: true, unsynced: true, children: [{ name: 'n.md', path: 'new/n.md', unsynced: true }] },
      { name: 'old.md', path: 'old.md' },
    ],
  });
  const marked = [...el.querySelectorAll('.node.unsynced')].map((n) => n.dataset.path);
  expect(marked).toEqual(['new', 'new/n.md']);
  expect(el.querySelector('[data-path="new/n.md"]').title).toMatch(/Not synced yet/);
  expect(el.querySelector('[data-path="old.md"]').classList.contains('unsynced')).toBe(false);
  expect(el.querySelector('[data-path="old.md"]').title).toBe('');
  // Screen readers get the same fact as the dot gives sighted users.
  expect(el.querySelector('[data-path="new/n.md"] .sr-only').textContent).toBe(' (not synced yet)');
  expect(el.querySelector('[data-path="old.md"] .sr-only')).toBeNull();
});

test('marks the split pane note and multi-selected notes', () => {
  renderTree(el, tree(), {
    current: 'top.md',
    splitPath: 'work/plan.md',
    multi: new Set(['work/plan.md', 'top.md']),
  });
  const top = el.querySelector('[data-path="top.md"]');
  expect(top.classList.contains('active')).toBe(true);
  expect(top.classList.contains('multi')).toBe(true);
  const plan = el.querySelector('[data-path="work/plan.md"]');
  expect(plan.classList.contains('split-open')).toBe(true);
  expect(plan.getAttribute('aria-selected')).toBe('true');
  const other = el.querySelector('[data-path="work/deep/x.md"]');
  expect(other.classList.contains('split-open')).toBe(false);
  expect(other.getAttribute('aria-selected')).toBe('false');
});

describe('touch long-press (#84): neither modifier-click nor native drag exist on touch', () => {
  const touch = (x, y) => new TouchEvent('touchstart', { touches: [{ clientX: x, clientY: y }] });
  const move = (x, y) => new TouchEvent('touchmove', { touches: [{ clientX: x, clientY: y }], cancelable: true });

  beforeEach(() => jest.useFakeTimers());
  afterEach(() => {
    jest.useRealTimers();
    delete document.elementFromPoint;
  });

  test('held still past the threshold calls onLongPress, not onDropNote', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="top.md"]');

    note.dispatchEvent(touch(100, 100));
    jest.advanceTimersByTime(500);
    expect(note.classList.contains('long-pressed')).toBe(true);
    // Fires the moment the hold elapses, finger still down (#84
    // follow-up), not deferred to touchend.
    expect(onLongPress).toHaveBeenCalledWith('top.md');
    note.dispatchEvent(new Event('touchend'));

    expect(onLongPress).toHaveBeenCalledTimes(1); // not fired again on release
    expect(onDropNote).not.toHaveBeenCalled();
    expect(note.classList.contains('long-pressed')).toBe(false);
  });

  test('moving before the long-press timer fires is treated as a plain scroll: neither callback fires', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="top.md"]');

    note.dispatchEvent(touch(100, 100));
    note.dispatchEvent(move(100, 160)); // well past the 10px threshold, before 450ms
    jest.advanceTimersByTime(500);
    note.dispatchEvent(new Event('touchend'));

    expect(onLongPress).not.toHaveBeenCalled();
    expect(onDropNote).not.toHaveBeenCalled();
  });

  test('long-press then drag onto a folder calls onDropNote with that folder; onLongPress already fired when the hold elapsed', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="top.md"]');
    const folder = el.querySelector('[data-path="empty"]');
    const folderRow = folder.closest('.row');

    document.elementFromPoint = jest.fn().mockReturnValue(folder);
    note.dispatchEvent(touch(100, 100));
    jest.advanceTimersByTime(500);
    // Multi-select toggles the moment the hold elapses (#84 follow-up),
    // not deferred to release — already fired here, before any drag.
    expect(onLongPress).toHaveBeenCalledWith('top.md');
    note.dispatchEvent(move(100, 300));
    expect(note.classList.contains('touch-dragging')).toBe(true);
    expect(folderRow.classList.contains('drop-target')).toBe(true);

    note.dispatchEvent(new Event('touchend'));
    expect(onDropNote).toHaveBeenCalledWith('top.md', 'empty');
    expect(onLongPress).toHaveBeenCalledTimes(1); // not fired again on release
    expect(folderRow.classList.contains('drop-target')).toBe(false);
    expect(note.classList.contains('touch-dragging')).toBe(false);
  });

  test('long-press then drag onto the root zone moves to root (empty path)', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="work/plan.md"]');
    const rootNode = el.querySelector('.root-node');

    document.elementFromPoint = jest.fn().mockReturnValue(rootNode);
    note.dispatchEvent(touch(50, 50));
    jest.advanceTimersByTime(500);
    note.dispatchEvent(move(50, 10));
    note.dispatchEvent(new Event('touchend'));

    expect(onDropNote).toHaveBeenCalledWith('work/plan.md', '');
  });

  test('a locked note gets no long-press wiring at all', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, { isDir: true, children: [{ name: 'v.md', path: 'v.md', locked: true }] }, { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="v.md"]');
    note.dispatchEvent(touch(0, 0));
    jest.advanceTimersByTime(500);
    expect(note.classList.contains('long-pressed')).toBe(false);
  });

  test('without onLongPress, no touch listeners are attached (desktop-only mouse drag still works)', () => {
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote });
    const note = el.querySelector('[data-path="top.md"]');
    expect(note.draggable).toBe(true);
    note.dispatchEvent(touch(0, 0));
    jest.advanceTimersByTime(500);
    expect(note.classList.contains('long-pressed')).toBe(false);
  });

  test('a long-press release is followed by a click (as a real browser would dispatch); onOpen must not fire', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    const onOpen = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress, onOpen });
    const note = el.querySelector('[data-path="top.md"]');

    note.dispatchEvent(touch(100, 100));
    jest.advanceTimersByTime(500);
    note.dispatchEvent(new Event('touchend'));
    // A real touchend is typically followed by a synthetic click.
    note.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));

    expect(onLongPress).toHaveBeenCalledWith('top.md');
    expect(onOpen).not.toHaveBeenCalled();
  });
});

describe('mouse long-press (#84 follow-up): "left-click and hold" is the desktop equivalent of a touch long-press', () => {
  const down = (x, y, button = 0) => new MouseEvent('mousedown', { clientX: x, clientY: y, button, bubbles: true });
  const move = (x, y) => new MouseEvent('mousemove', { clientX: x, clientY: y, bubbles: true });
  const up = () => new MouseEvent('mouseup', { bubbles: true });
  const click = () => new MouseEvent('click', { bubbles: true, cancelable: true });

  beforeEach(() => jest.useFakeTimers());
  afterEach(() => jest.useRealTimers());

  test('held still past the threshold calls onLongPress and suppresses the click that follows, not onOpen', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    const onOpen = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress, onOpen });
    const note = el.querySelector('[data-path="top.md"]');

    note.dispatchEvent(down(100, 100));
    jest.advanceTimersByTime(500);
    expect(note.classList.contains('long-pressed')).toBe(true);
    // Fires the moment the hold elapses, button still down (#84
    // follow-up), not deferred to mouseup.
    expect(onLongPress).toHaveBeenCalledWith('top.md');
    note.dispatchEvent(up());
    expect(note.classList.contains('long-pressed')).toBe(false);
    note.dispatchEvent(click()); // the browser's own click, right after mouseup

    expect(onLongPress).toHaveBeenCalledTimes(1); // not fired again on release
    expect(onOpen).not.toHaveBeenCalled();
  });

  test('a plain quick click (released well under the threshold) opens the note as before', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    const onOpen = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress, onOpen });
    const note = el.querySelector('[data-path="top.md"]');

    note.dispatchEvent(down(100, 100));
    jest.advanceTimersByTime(100);
    note.dispatchEvent(up());
    note.dispatchEvent(click());

    expect(onLongPress).not.toHaveBeenCalled();
    expect(onOpen).toHaveBeenCalledWith('top.md', note, expect.anything());
  });

  test('moving the mouse before the threshold fires cancels the timer; no onLongPress even if the mouse is released later', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="top.md"]');

    note.dispatchEvent(down(100, 100));
    document.dispatchEvent(move(100, 160)); // past the 10px threshold
    jest.advanceTimersByTime(500);
    note.dispatchEvent(up());

    expect(onLongPress).not.toHaveBeenCalled();
    expect(note.classList.contains('long-pressed')).toBe(false);
  });

  test('a release anywhere in the document is tracked, not just on the row (unlike touch, mouseup is not pinned to mousedown\'s target)', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="top.md"]');

    note.dispatchEvent(down(100, 100));
    jest.advanceTimersByTime(500);
    document.body.dispatchEvent(up()); // released after moving off the row

    expect(onLongPress).toHaveBeenCalledWith('top.md');
  });

  test('a native dragstart cancels the pending long-press (the move was a real drag, not a held-still press)', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="top.md"]');

    note.dispatchEvent(down(100, 100));
    const dragstart = new Event('dragstart');
    dragstart.dataTransfer = { setData() {} }; // jsdom's Event has no real DataTransfer
    note.dispatchEvent(dragstart);
    jest.advanceTimersByTime(500);
    note.dispatchEvent(up());

    expect(onLongPress).not.toHaveBeenCalled();
    expect(note.classList.contains('long-pressed')).toBe(false);
  });

  test('right/middle mousedown is ignored', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="top.md"]');

    note.dispatchEvent(down(100, 100, 2)); // right button
    jest.advanceTimersByTime(500);
    expect(note.classList.contains('long-pressed')).toBe(false);
  });

  test('a locked note gets no mouse long-press wiring either', () => {
    const onLongPress = jest.fn();
    const onDropNote = jest.fn();
    renderTree(el, { isDir: true, children: [{ name: 'v.md', path: 'v.md', locked: true }] }, { onDropNote, onLongPress });
    const note = el.querySelector('[data-path="v.md"]');

    note.dispatchEvent(down(0, 0));
    jest.advanceTimersByTime(500);
    expect(note.classList.contains('long-pressed')).toBe(false);
  });
});

describe('dragging a folder (#112): same gesture as a note, moving everything under it', () => {
  // jsdom has no real DataTransfer; a plain object with the bits the
  // listeners actually use (types/getData/setData) stands in, same
  // trick the existing native-dragstart test above already relies on.
  function dragEvent(type, data = {}) {
    const ev = new Event(type, { bubbles: true, cancelable: true });
    const store = { ...data };
    ev.dataTransfer = {
      get types() { return Object.keys(store); },
      getData: (k) => store[k] || '',
      setData: (k, v) => { store[k] = v; },
      effectAllowed: '',
      dropEffect: '',
    };
    return ev;
  }

  test('a folder is draggable; dragstart sets the folder-path data type, not the note one', () => {
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropFolder });
    const folder = el.querySelector('[data-path="work"]');
    expect(folder.draggable).toBe(true);

    const ev = dragEvent('dragstart');
    folder.dispatchEvent(ev);
    expect(folder.classList.contains('dragging')).toBe(true);
    expect(ev.dataTransfer.getData('text/x-noteroot-folder-path')).toBe('work');
    expect(ev.dataTransfer.getData('text/x-noteroot-path')).toBe('');

    folder.dispatchEvent(new Event('dragend', { bubbles: true }));
    expect(folder.classList.contains('dragging')).toBe(false);
  });

  test('dropping a folder onto another folder calls onDropFolder, not onDropNote', () => {
    const onDropNote = jest.fn();
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropNote, onDropFolder });
    const row = el.querySelector('[data-path="empty"]').closest('.row');

    const over = dragEvent('dragover', { 'text/x-noteroot-folder-path': 'work' });
    row.dispatchEvent(over);
    expect(over.defaultPrevented).toBe(true);
    expect(row.classList.contains('drop-target')).toBe(true);

    row.dispatchEvent(dragEvent('drop', { 'text/x-noteroot-folder-path': 'work' }));
    expect(onDropFolder).toHaveBeenCalledWith('work', 'empty');
    expect(onDropNote).not.toHaveBeenCalled();
    expect(row.classList.contains('drop-target')).toBe(false);
  });

  test('dragleave clears the drop-target highlight when the pointer actually leaves the row', () => {
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropFolder });
    const row = el.querySelector('[data-path="empty"]').closest('.row');

    row.dispatchEvent(dragEvent('dragover', { 'text/x-noteroot-folder-path': 'work' }));
    expect(row.classList.contains('drop-target')).toBe(true);

    const leaveInside = new Event('dragleave', { bubbles: true });
    leaveInside.relatedTarget = row.querySelector('.node');
    row.dispatchEvent(leaveInside);
    expect(row.classList.contains('drop-target')).toBe(true); // still inside the row

    const leaveOutside = new Event('dragleave', { bubbles: true });
    leaveOutside.relatedTarget = document.body;
    row.dispatchEvent(leaveOutside);
    expect(row.classList.contains('drop-target')).toBe(false);
  });

  test('dropping a note onto a folder still calls onDropNote, not onDropFolder (dual data types on the same row)', () => {
    const onDropNote = jest.fn();
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropNote, onDropFolder });
    const row = el.querySelector('[data-path="empty"]').closest('.row');

    row.dispatchEvent(dragEvent('drop', { 'text/x-noteroot-path': 'top.md' }));
    expect(onDropNote).toHaveBeenCalledWith('top.md', 'empty');
    expect(onDropFolder).not.toHaveBeenCalled();
  });

  test('the root zone accepts a dropped folder too, and highlights only while something draggable is over it', () => {
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropFolder });
    const rootRow = el.querySelector('.root-node').closest('.row');

    const over = dragEvent('dragover', { 'text/x-noteroot-folder-path': 'work/deep' });
    rootRow.dispatchEvent(over);
    expect(over.defaultPrevented).toBe(true);
    expect(rootRow.classList.contains('drop-target')).toBe(true);
    const leave = new Event('dragleave', { bubbles: true });
    leave.relatedTarget = document.body;
    rootRow.dispatchEvent(leave);
    expect(rootRow.classList.contains('drop-target')).toBe(false);

    rootRow.dispatchEvent(dragEvent('drop', { 'text/x-noteroot-folder-path': 'work/deep' }));
    expect(onDropFolder).toHaveBeenCalledWith('work/deep', '');
  });

  test('the root zone ignores an unrelated drag (e.g. a file from outside the app)', () => {
    const onDropFolder = jest.fn();
    renderTree(el, tree(), { onDropFolder });
    const rootRow = el.querySelector('.root-node').closest('.row');

    const over = dragEvent('dragover', {});
    rootRow.dispatchEvent(over);
    expect(over.defaultPrevented).toBe(false);
    expect(rootRow.classList.contains('drop-target')).toBe(false);
  });

  test('a locked folder is neither draggable nor a drop target', () => {
    const onDropFolder = jest.fn();
    const lockedTree = {
      isDir: true,
      children: [{ name: 'secret', path: 'secret', isDir: true, locked: true, noteCount: 0 }],
    };
    renderTree(el, lockedTree, { onDropFolder });
    const folder = el.querySelector('[data-path="secret"]');
    expect(folder.draggable).toBe(false);
    const row = folder.closest('.row');
    const over = dragEvent('dragover', { 'text/x-noteroot-folder-path': 'anywhere' });
    row.dispatchEvent(over);
    expect(over.defaultPrevented).toBe(false);
  });

  test('without onDropFolder, a folder is not draggable (onDropNote alone does not add it)', () => {
    const onDropNote = jest.fn();
    renderTree(el, tree(), { onDropNote });
    expect(el.querySelector('[data-path="work"]').draggable).toBe(false);
  });

  describe('touch and mouse long-press, same as a note row', () => {
    const touch = (x, y) => new TouchEvent('touchstart', { touches: [{ clientX: x, clientY: y }] });
    const move = (x, y) => new TouchEvent('touchmove', { touches: [{ clientX: x, clientY: y }], cancelable: true });
    const mdown = (x, y) => new MouseEvent('mousedown', { clientX: x, clientY: y, button: 0, bubbles: true });
    const mmove = (x, y) => new MouseEvent('mousemove', { clientX: x, clientY: y, bubbles: true });
    const mup = () => new MouseEvent('mouseup', { bubbles: true });
    const click = () => new MouseEvent('click', { bubbles: true, cancelable: true });

    beforeEach(() => jest.useFakeTimers());
    afterEach(() => {
      jest.useRealTimers();
      delete document.elementFromPoint;
    });

    test('touch long-press then drag from one folder onto another calls onDropFolder', () => {
      const onDropFolder = jest.fn();
      renderTree(el, tree(), { onDropFolder });
      const source = el.querySelector('[data-path="empty"]');
      const target = el.querySelector('[data-path="work"]');

      document.elementFromPoint = jest.fn().mockReturnValue(target);
      source.dispatchEvent(touch(100, 100));
      jest.advanceTimersByTime(500);
      expect(source.classList.contains('long-pressed')).toBe(true);
      source.dispatchEvent(move(100, 300));
      expect(source.classList.contains('touch-dragging')).toBe(true);
      source.dispatchEvent(new Event('touchend'));

      expect(onDropFolder).toHaveBeenCalledWith('empty', 'work');
    });

    test('a long-press release with no drag does not toggle the folder open/closed (click is suppressed, same as a note opening)', () => {
      const onDropFolder = jest.fn();
      const onToggle = jest.fn();
      renderTree(el, tree(), { onDropFolder, onToggle });
      const folder = el.querySelector('[data-path="work"]');

      folder.dispatchEvent(mdown(100, 100));
      jest.advanceTimersByTime(500);
      folder.dispatchEvent(mup());
      folder.dispatchEvent(click()); // the browser's own click, right after mouseup

      expect(onDropFolder).not.toHaveBeenCalled();
      expect(onToggle).not.toHaveBeenCalled();
    });

    test('a plain quick click on a folder still toggles it (long-press wiring does not interfere)', () => {
      const onDropFolder = jest.fn();
      const onToggle = jest.fn();
      renderTree(el, tree(), { onDropFolder, onToggle });
      const folder = el.querySelector('[data-path="work"]');

      folder.dispatchEvent(mdown(100, 100));
      jest.advanceTimersByTime(100); // well under the threshold
      folder.dispatchEvent(mup());
      folder.dispatchEvent(click());

      expect(onToggle).toHaveBeenCalledWith('work', true); // 'work' starts expanded; a click collapses it
    });

    test('a locked folder gets no long-press wiring at all', () => {
      const onDropFolder = jest.fn();
      const lockedTree = {
        isDir: true,
        children: [{ name: 'secret', path: 'secret', isDir: true, locked: true, noteCount: 0 }],
      };
      renderTree(el, lockedTree, { onDropFolder });
      const folder = el.querySelector('[data-path="secret"]');
      folder.dispatchEvent(touch(0, 0));
      jest.advanceTimersByTime(500);
      expect(folder.classList.contains('long-pressed')).toBe(false);
    });
  });
});

describe('root row actions menu (#144)', () => {
  const noop = () => {};

  test('the root row gets a ⋯ button that opens the root menu at the button', () => {
    const onRootMenu = jest.fn();
    renderTree(el, tree(), { onDropNote: noop, onRootMenu });
    const btn = el.querySelector('.root-zone .row-menu');
    expect(btn).not.toBeNull();
    expect(btn.getAttribute('aria-label')).toBe('Actions for the notebook root');
    btn.getBoundingClientRect = () => ({ left: 7, bottom: 9 });
    btn.click();
    expect(onRootMenu).toHaveBeenCalledWith(7, 9);
  });

  test('right-clicking the root row opens the same menu at the pointer', () => {
    const onRootMenu = jest.fn();
    renderTree(el, tree(), { onDropNote: noop, onRootMenu });
    const ev = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 3, clientY: 4 });
    el.querySelector('.root-zone').dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(true);
    expect(onRootMenu).toHaveBeenCalledWith(3, 4);
  });

  test('the row is shown for the menu alone, without drag handlers', () => {
    renderTree(el, tree(), { onRootMenu: noop });
    expect(el.querySelector('.root-zone')).not.toBeNull();
  });

  test('no menu button without an onRootMenu handler', () => {
    renderTree(el, tree(), { onDropNote: noop });
    expect(el.querySelector('.root-zone .row-menu')).toBeNull();
  });

  test('clicking the button does not bubble into a row click', () => {
    const onRootMenu = jest.fn();
    renderTree(el, tree(), { onDropNote: noop, onRootMenu });
    const rowClick = jest.fn();
    el.querySelector('.root-zone').addEventListener('click', rowClick);
    el.querySelector('.root-zone .row-menu').click();
    expect(rowClick).not.toHaveBeenCalled();
  });
});
