import { buildTableGrid, readTableGrid, editTableAid } from '../../lib/table-dialog.js';
import { findTables } from '../../lib/tables.js';

const T = ['| Name  | Age |', '| ----- | --- |', '| Alice | 30  |'].join('\n');
const TWO = `${T}\n\ntext\n\n| X | Y |\n| --- | --- |\n| 1 | 2 |`;

const tick = () => new Promise((r) => setTimeout(r, 0));
const dialog = () => document.querySelector('.dialog');
const submit = () => dialog().querySelector('form').dispatchEvent(new Event('submit', { cancelable: true }));
const cancel = () => dialog().querySelector('.dialog-buttons .btn:not(.primary)').click();

beforeEach(() => { document.body.replaceChildren(); });

describe('buildTableGrid / readTableGrid (#86, #171)', () => {
  const [table] = findTables(T);

  test('renders one input per cell and an alignment select per column', () => {
    const grid = buildTableGrid(table);
    expect(grid.querySelectorAll('input.tg-cell')).toHaveLength(4);
    expect(grid.querySelectorAll('select.tg-align')).toHaveLength(2);
    expect(grid.querySelector('input[aria-label="Header, column 1"]').value).toBe('Name');
    expect(grid.querySelector('input[aria-label="Row 1, column 2"]').value).toBe('30');
  });

  test('reads edits, alignment and structure changes back', () => {
    const grid = buildTableGrid(table);
    grid.querySelector('input[aria-label="Row 1, column 1"]').value = 'Zed';
    const sel = grid.querySelector('select[aria-label="Alignment, column 2"]');
    sel.value = 'right';
    sel.dispatchEvent(new Event('change'));
    expect(readTableGrid(grid)).toEqual({
      header: ['Name', 'Age'], aligns: [null, 'right'], rows: [['Zed', '30']],
    });
  });

  test('Add row and Add column grow the grid and keep typed text', () => {
    const grid = buildTableGrid(table);
    grid.querySelector('input[aria-label="Header, column 1"]').value = 'Who';
    grid.querySelector('.tg-add-row').click();
    grid.querySelector('.tg-add-col').click();
    expect(readTableGrid(grid)).toEqual({
      header: ['Who', 'Age', ''], aligns: [null, null, null], rows: [['Alice', '30', ''], ['', '', '']],
    });
  });

  test('deleting a column drops that cell from every row', () => {
    const grid = buildTableGrid(table);
    grid.querySelector('.tg-del-col').click();
    expect(readTableGrid(grid)).toEqual({ header: ['Age'], aligns: [null], rows: [['30']] });
  });

  test('delete buttons remove a row or a column, but never the last column', () => {
    const grid = buildTableGrid(table);
    grid.querySelector('.tg-del-row').click();
    expect(readTableGrid(grid).rows).toEqual([]);
    grid.querySelector('.tg-del-col').click();
    expect(readTableGrid(grid).header).toEqual(['Age']);
    expect(grid.querySelector('.tg-del-col').disabled).toBe(true);
  });
});

describe('editTableAid (#86, #171)', () => {
  test('no tables: reports it without opening a dialog', async () => {
    expect(await editTableAid('just text', {})).toEqual({ error: 'No tables found in this note.' });
    expect(dialog()).toBeNull();
  });

  test('options are optional', async () => {
    expect(await editTableAid('none')).toEqual({ error: 'No tables found in this note.' });
  });

  test('with the cursor in a table it edits that table and writes it back formatted', async () => {
    const p = editTableAid(TWO, { cursorLine: 6 });
    await tick();
    const grid = dialog().querySelector('.table-grid');
    expect(grid.querySelector('input[aria-label="Header, column 1"]').value).toBe('X');
    grid.querySelector('input[aria-label="Row 1, column 2"]').value = 'two';
    submit();
    const r = await p;
    expect(r.content).toContain('| X   | Y   |');
    expect(r.content).toContain('| 1   | two |');
    expect(r.content.startsWith(T)).toBe(true);
  });

  test('Cancel changes nothing', async () => {
    const p = editTableAid(T, { cursorLine: 0 });
    await tick();
    cancel();
    expect(await p).toBeNull();
  });

  test('a single table needs no picker even without a cursor (Vim)', async () => {
    const p = editTableAid(T, {});
    await tick();
    expect(dialog().querySelector('.table-grid')).not.toBeNull();
    cancel();
    await p;
  });

  test('several tables and no cursor show a picker first', async () => {
    const p = editTableAid(TWO, {});
    await tick();
    const select = dialog().querySelector('select[name="table"]');
    expect([...select.options].map((o) => o.textContent)).toEqual([
      'Table 1 (line 1): Name | Age',
      'Table 2 (line 7): X | Y',
    ]);
    select.value = '1';
    submit();
    await tick();
    expect(dialog().querySelector('input[aria-label="Header, column 1"]').value).toBe('X');
    cancel();
    expect(await p).toBeNull();
  });

  test('cancelling the picker returns null', async () => {
    const p = editTableAid(TWO, {});
    await tick();
    cancel();
    expect(await p).toBeNull();
  });

  test('a cursor outside any table falls back to the picker', async () => {
    const p = editTableAid(TWO, { cursorLine: 3 });
    await tick();
    expect(dialog().querySelector('select[name="table"]')).not.toBeNull();
    cancel();
    await p;
  });
});
