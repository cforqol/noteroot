import { findTables, tableAtLine, editTable, replaceTable, formatPipeTables } from '../../lib/tables.js';

const T = [
  '| Name  | Age |',
  '| ----- | --- |',
  '| Alice | 30  |',
  '| Bob   | 7   |',
].join('\n');

const doc = (body) => `intro\n\n${body}\n\noutro\n`;

describe('findTables / tableAtLine (#86, #169)', () => {
  test('finds a table with its line range and parsed content', () => {
    const [t] = findTables(doc(T));
    expect(t).toMatchObject({ start: 2, end: 6 });
    expect(t.header).toEqual(['Name', 'Age']);
    expect(t.rows).toEqual([['Alice', '30'], ['Bob', '7']]);
    expect(t.aligns).toEqual([null, null]);
  });

  test('ignores tables in fenced code and in frontmatter', () => {
    const src = ['---', 'a: x | y', '---', '', '```', T, '```', '', '~~~', T, '~~~'].join('\n');
    expect(findTables(src)).toEqual([]);
  });

  test('an unclosed frontmatter fence is not treated as frontmatter', () => {
    expect(findTables(`---\n${T}`)).toHaveLength(1);
  });

  test('finds several tables', () => {
    expect(findTables(`${T}\n\ntext\n\n${T}`)).toHaveLength(2);
  });

  test('tableAtLine returns the table covering a line, or null', () => {
    const src = doc(T);
    expect(tableAtLine(src, 3).start).toBe(2);
    expect(tableAtLine(src, 5).end).toBe(6);
    expect(tableAtLine(src, 0)).toBeNull();
    expect(tableAtLine(src, 6)).toBeNull();
  });
});

describe('editTable (#86, #169)', () => {
  const at = (op, line, col = 2) => editTable(doc(T), { op, line, col });

  test('add row below a data row inserts an empty row and keeps the layout', () => {
    const r = at('add-row-below', 4);
    expect(r.ok).toBe(true);
    expect(r.content).toBe(doc([
      '| Name  | Age |', '| ----- | --- |', '| Alice | 30  |',
      '|       |     |', '| Bob   | 7   |',
    ].join('\n')));
    expect(r.line).toBe(5);
  });

  test('add row above a data row', () => {
    const r = at('add-row-above', 4);
    expect(r.content.split('\n').slice(4, 6)).toEqual(['|       |     |', '| Alice | 30  |']);
  });

  test('add row below the header lands first in the body; above the header is refused', () => {
    expect(at('add-row-below', 2).content.split('\n')[4]).toBe('|       |     |');
    expect(at('add-row-below', 3).content.split('\n')[4]).toBe('|       |     |');
    expect(at('add-row-above', 2)).toEqual({ ok: false, error: expect.stringMatching(/header/i) });
  });

  test('add column before/after the cursor column', () => {
    const after = at('add-col-after', 3, 3);
    expect(findTables(after.content)[0].header).toEqual(['Name', '', 'Age']);
    const before = at('add-col-before', 3, 3);
    expect(findTables(before.content)[0].header).toEqual(['', 'Name', 'Age']);
    expect(findTables(before.content)[0].rows[0]).toEqual(['', 'Alice', '30']);
  });

  test('the column follows the cursor position, not just the first column', () => {
    const r = at('add-col-after', 3, 12);
    expect(findTables(r.content)[0].header).toEqual(['Name', 'Age', '']);
  });

  test('delete row removes a data row; the header cannot be deleted', () => {
    const r = at('delete-row', 5);
    expect(findTables(r.content)[0].rows).toEqual([['Alice', '30']]);
    expect(at('delete-row', 2).ok).toBe(false);
    expect(at('delete-row', 3).ok).toBe(false);
  });

  test('delete column removes it; the last remaining column is refused', () => {
    const r = at('delete-col', 4, 2);
    expect(findTables(r.content)[0].header).toEqual(['Age']);
    const one = editTable('| A |\n| --- |\n| 1 |', { op: 'delete-col', line: 0, col: 1 });
    expect(one).toEqual({ ok: false, error: expect.stringMatching(/last column/i) });
  });

  test('delete table removes it and the blank line left behind', () => {
    const r = at('delete-table', 4);
    expect(r.content).toBe('intro\n\noutro\n');
    expect(findTables(r.content)).toEqual([]);
  });

  test('alignment and escaped pipes are preserved', () => {
    const src = '| a | b \\| c |\n| :-- | --: |\n| 1 | 2 |';
    const r = editTable(src, { op: 'add-row-below', line: 2, col: 1 });
    const t = findTables(r.content)[0];
    expect(t.aligns).toEqual(['left', 'right']);
    expect(t.header[1]).toBe('b \\| c');
    expect(t.rows).toHaveLength(2);
  });

  test('the result equals what format-on-save would produce', () => {
    const r = at('add-col-after', 4, 2);
    expect(formatPipeTables(r.content).changed).toBe(false);
  });

  test('CRLF line endings are preserved', () => {
    const src = T.replace(/\n/g, '\r\n');
    const r = editTable(src, { op: 'add-row-below', line: 2, col: 1 });
    expect(r.content).toContain('\r\n');
    expect(r.content.replace(/\r\n/g, '')).not.toContain('\n');
  });

  test('refuses outside a table, with unknown ops, and inside code fences', () => {
    expect(at('add-row-below', 0).ok).toBe(false);
    expect(at('bogus', 3).ok).toBe(false);
    const fenced = '```\n' + T + '\n```';
    expect(editTable(fenced, { op: 'add-row-below', line: 3, col: 1 }).ok).toBe(false);
  });

  test('rows without outer pipes and short rows are normalised', () => {
    const src = 'a | b\n--- | ---\n1 |';
    const r = editTable(src, { op: 'add-row-below', line: 2, col: 0 });
    expect(findTables(r.content)[0].rows).toEqual([['1', ''], ['', '']]);
  });
});

describe('edge cases (#86, #169)', () => {
  test('nullish input and a missing column offset are tolerated', () => {
    expect(findTables(undefined)).toEqual([]);
    expect(tableAtLine(null, 0)).toBeNull();
    expect(editTable(undefined, { op: 'delete-row', line: 0 }).ok).toBe(false);
    expect(editTable(T, { op: 'add-col-after', line: 2 }).ok).toBe(true);
    const [t] = findTables(T);
    expect(replaceTable(undefined, { start: 0, end: 0 }, { header: ['a'], aligns: [], rows: [] })).toContain('| a');
    expect(t.start).toBe(0);
  });

  test('a delimiter whose width differs from the header is not a table', () => {
    expect(findTables('| a | b |\n| --- |\n| 1 | 2 |')).toEqual([]);
  });

  test('an escaped pipe before the cursor does not count as a column break', () => {
    const src = '| a \\| x | b |\n| --- | --- |\n| 1 | 2 |';
    const r = editTable(src, { op: 'add-col-before', line: 0, col: 8 });
    expect(findTables(r.content)[0].header).toEqual(['', 'a \\| x', 'b']);
  });

  test('delete table at the very top and when no blank line follows', () => {
    expect(editTable(`${T}\n\nrest`, { op: 'delete-table', line: 0 }).content).toBe('rest');
    expect(editTable(`text\n${T}`, { op: 'delete-table', line: 1 }).content).toBe('text');
    expect(editTable(`text\n\n${T}`, { op: 'delete-table', line: 2 }).content).toBe('text\n');
  });
});

describe('replaceTable (#86, #171)', () => {
  test('swaps a table for edited cells, formatted, leaving the rest alone', () => {
    const src = doc(T);
    const [t] = findTables(src);
    const out = replaceTable(src, t, { header: ['X', 'Y', 'Z'], aligns: ['left', null, 'right'], rows: [['1', '2', '3']] });
    expect(out).toBe(doc(['| X   | Y   |   Z |', '| :-- | --- | --: |', '| 1   | 2   |   3 |'].join('\n')));
  });

  test('an empty header still yields a valid table', () => {
    const [t] = findTables(T);
    const out = replaceTable(T, t, { header: ['', ''], aligns: [null, null], rows: [] });
    expect(findTables(out)).toHaveLength(1);
  });
});
