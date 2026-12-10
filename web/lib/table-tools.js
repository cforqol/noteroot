// Edit toolbar Table menu (#86, #170): runs the pipe table model from
// lib/tables.js against the plain-text editor's textarea.
import { editTable, tableAtLine } from '/lib/tables.js';

export const TABLE_MENU = [
  { op: 'add-row-above', label: 'Add row above' },
  { op: 'add-row-below', label: 'Add row below' },
  { op: 'add-col-before', label: 'Add column before' },
  { op: 'add-col-after', label: 'Add column after' },
  { op: 'delete-row', label: 'Delete row' },
  { op: 'delete-col', label: 'Delete column' },
  { op: 'delete-table', label: 'Delete table' },
];

const LINE_END = /\r\n|\n/g;

/** 0-based line and column of character offset `pos` in `value`. */
export function cursorLineCol(value, pos) {
  const before = value.slice(0, pos);
  const starts = [0];
  for (const m of before.matchAll(LINE_END)) starts.push(m.index + m[0].length);
  const line = starts.length - 1;
  return { line, col: pos - starts[line] };
}

/** Character offset of line/column, clamped to the end of `value`. */
export function offsetOf(value, line, col) {
  let start = 0;
  let n = 0;
  for (const m of value.matchAll(LINE_END)) {
    if (n === line) break;
    start = m.index + m[0].length;
    n += 1;
  }
  return n === line ? Math.min(start + col, value.length) : value.length;
}

/**
 * Menu items for the cursor at `pos`: enabled only inside a pipe table,
 * and without the operations the header row can't take.
 */
export function tableMenuItems(value, pos, onPick) {
  const { line } = cursorLineCol(value, pos);
  const table = tableAtLine(value, line);
  const inHeader = table ? line - table.start <= 1 : false;
  return TABLE_MENU.map(({ op, label }) => ({
    label,
    disabled: !table || (inHeader && (op === 'add-row-above' || op === 'delete-row')),
    onSelect: () => onPick(op),
  }));
}

/**
 * Replace the textarea's text with `content`, touching only the changed
 * span and going through the browser's insertText command where it exists
 * so the whole edit is one undo step.
 */
export function replaceText(ta, content) {
  const old = ta.value;
  let a = 0;
  while (a < old.length && a < content.length && old[a] === content[a]) a += 1;
  let b = 0;
  while (b < old.length - a && b < content.length - a
    && old[old.length - 1 - b] === content[content.length - 1 - b]) b += 1;
  const insert = content.slice(a, content.length - b);
  ta.focus();
  ta.setSelectionRange(a, old.length - b);
  const done = typeof document.execCommand === 'function' && document.execCommand('insertText', false, insert);
  if (!done) ta.setRangeText(insert, a, old.length - b, 'end');
}

/**
 * Apply `op` to the table under the textarea's cursor. `onChange` runs
 * after a successful edit (mark dirty, refresh status).
 * @returns {{ok: true} | {ok: false, error: string}}
 */
export function applyTableEdit(ta, op, { onChange }) {
  const { line, col } = cursorLineCol(ta.value, ta.selectionStart);
  const r = editTable(ta.value, { op, line, col });
  if (!r.ok) return r;
  replaceText(ta, r.content);
  const pos = offsetOf(ta.value, r.line, 0);
  ta.setSelectionRange(pos, pos);
  onChange();
  return { ok: true };
}
