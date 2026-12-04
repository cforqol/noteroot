import { jest } from '@jest/globals';
import { TABLE_MENU, cursorLineCol, offsetOf, tableMenuItems, applyTableEdit } from '../../lib/table-tools.js';
import { findTables } from '../../lib/tables.js';

const T = ['| Name  | Age |', '| ----- | --- |', '| Alice | 30  |'].join('\n');
const DOC = `intro\n\n${T}\n\noutro`;

function area(value, pos) {
  const ta = document.createElement('textarea');
  document.body.replaceChildren(ta);
  ta.value = value;
  ta.setSelectionRange(pos, pos);
  return ta;
}

describe('cursorLineCol / offsetOf (#86, #170)', () => {
  test('translate between offsets and line/column', () => {
    expect(cursorLineCol('ab\ncd', 4)).toEqual({ line: 1, col: 1 });
    expect(cursorLineCol('ab\r\ncd', 5)).toEqual({ line: 1, col: 1 });
    expect(offsetOf('ab\ncd', 1, 1)).toBe(4);
    expect(offsetOf('ab\r\ncd', 1, 1)).toBe(5);
    expect(offsetOf('ab', 9, 0)).toBe(2);
  });
});

describe('tableMenuItems (#86, #170)', () => {
  test('lists the seven operations, all disabled outside a table', () => {
    const items = tableMenuItems('just text', 3, () => {});
    expect(items.map((i) => i.label)).toEqual(TABLE_MENU.map((m) => m.label));
    expect(items).toHaveLength(7);
    expect(items.every((i) => i.disabled)).toBe(true);
  });

  test('enabled inside a table; header-only operations stay disabled on the header', () => {
    const inBody = tableMenuItems(DOC, DOC.indexOf('Alice'), () => {});
    expect(inBody.every((i) => !i.disabled)).toBe(true);
    const inHeader = tableMenuItems(DOC, DOC.indexOf('Name'), () => {});
    const byLabel = Object.fromEntries(inHeader.map((i) => [i.label, i.disabled]));
    expect(byLabel['Add row above']).toBe(true);
    expect(byLabel['Delete row']).toBe(true);
    expect(byLabel['Add row below']).toBeFalsy();
  });

  test('selecting an item reports its op', () => {
    const pick = jest.fn();
    tableMenuItems(DOC, DOC.indexOf('Alice'), pick).find((i) => i.label === 'Delete table').onSelect();
    expect(pick).toHaveBeenCalledWith('delete-table');
  });
});

describe('applyTableEdit (#86, #170)', () => {
  test('rewrites the table in the textarea, moves the cursor and reports success', () => {
    const ta = area(DOC, DOC.indexOf('Alice'));
    const onChange = jest.fn();
    const r = applyTableEdit(ta, 'add-row-below', { onChange });
    expect(r.ok).toBe(true);
    expect(findTables(ta.value)[0].rows).toHaveLength(2);
    expect(ta.value.startsWith('intro\n\n')).toBe(true);
    expect(ta.value.endsWith('\n\noutro')).toBe(true);
    expect(cursorLineCol(ta.value, ta.selectionStart).line).toBe(5);
    expect(onChange).toHaveBeenCalledTimes(1);
  });

  test('goes through the browser edit command when available (one undo step)', () => {
    const ta = area(DOC, DOC.indexOf('Alice'));
    const calls = [];
    document.execCommand = jest.fn((cmd, _ui, text) => {
      calls.push([cmd, text]);
      ta.setRangeText(text, ta.selectionStart, ta.selectionEnd, 'end');
      return true;
    });
    applyTableEdit(ta, 'add-col-after', { onChange: () => {} });
    delete document.execCommand;
    expect(calls).toHaveLength(1);
    expect(calls[0][0]).toBe('insertText');
    expect(findTables(ta.value)[0].header).toEqual(['Name', '', 'Age']);
  });

  test('a refused operation leaves the text alone and reports the reason', () => {
    const ta = area(DOC, DOC.indexOf('Name'));
    const onChange = jest.fn();
    const r = applyTableEdit(ta, 'delete-row', { onChange });
    expect(r).toEqual({ ok: false, error: expect.stringMatching(/header/i) });
    expect(ta.value).toBe(DOC);
    expect(onChange).not.toHaveBeenCalled();
  });

  test('delete table removes it', () => {
    const ta = area(DOC, DOC.indexOf('Alice'));
    applyTableEdit(ta, 'delete-table', { onChange: () => {} });
    expect(ta.value).toBe('intro\n\noutro');
  });
});
