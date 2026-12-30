// Table editing aid (#86, #171): a grid dialog for pipe tables that works
// the same for the plain editor and Vim, which has no cursor to act on.
import { setIcon } from '/lib/icons.js';
import { formDialog } from '/lib/dialog.js';
import { findTables, tableAtLine, replaceTable } from '/lib/tables.js';

function node(tag, className, text) {
  const e = document.createElement(tag);
  if (className) e.className = className;
  if (text !== undefined) e.textContent = text;
  return e;
}

function iconButton(className, icon, label) {
  const b = node('button', `btn small icon-btn ghost ${className}`);
  setIcon(b, icon);
  b.type = 'button';
  b.setAttribute('aria-label', label);
  b.title = label;
  return b;
}

/** Current cell values of a grid built by buildTableGrid. */
export function readTableGrid(grid) {
  const header = [...grid.querySelectorAll('.tg-head .tg-cell')].map((i) => i.value);
  const aligns = [...grid.querySelectorAll('.tg-align')].map((s) => s.value || null);
  const rows = [...grid.querySelectorAll('.tg-row')].map((r) => [...r.querySelectorAll('.tg-cell')].map((i) => i.value));
  return { header, aligns, rows };
}

function renderGrid(grid, { header, aligns, rows }) {
  const ncols = header.length;
  const table = node('table', 'tg-table');

  const head = node('tr', 'tg-head');
  header.forEach((text, c) => {
    const td = node('td');
    const input = node('input', 'tg-cell');
    input.type = 'text';
    input.value = text;
    input.setAttribute('aria-label', `Header, column ${c + 1}`);
    td.append(input);
    head.append(td);
  });
  head.append(node('td'));

  const alignRow = node('tr', 'tg-align-row');
  aligns.forEach((a, c) => {
    const sel = node('select', 'tg-align');
    for (const [value, label] of [['', 'Default'], ['left', 'Left'], ['center', 'Center'], ['right', 'Right']]) {
      const o = node('option', '', label);
      o.value = value;
      sel.append(o);
    }
    sel.value = a || '';
    sel.setAttribute('aria-label', `Alignment, column ${c + 1}`);
    const td = node('td');
    td.append(sel);
    alignRow.append(td);
  });
  alignRow.append(node('td'));

  const delCols = node('tr', 'tg-del-cols');
  for (let c = 0; c < ncols; c += 1) {
    const td = node('td');
    const b = iconButton('tg-del-col', 'xmark', `Delete column ${c + 1}`);
    b.disabled = ncols === 1;
    b.addEventListener('click', () => {
      const s = readTableGrid(grid);
      s.header.splice(c, 1);
      s.aligns.splice(c, 1);
      s.rows.forEach((r) => r.splice(c, 1));
      renderGrid(grid, s);
    });
    td.append(b);
    delCols.append(td);
  }
  delCols.append(node('td'));

  const body = rows.map((cells, r) => {
    const tr = node('tr', 'tg-row');
    cells.forEach((text, c) => {
      const td = node('td');
      const input = node('input', 'tg-cell');
      input.type = 'text';
      input.value = text;
      input.setAttribute('aria-label', `Row ${r + 1}, column ${c + 1}`);
      td.append(input);
      tr.append(td);
    });
    const td = node('td');
    const b = iconButton('tg-del-row', 'xmark', `Delete row ${r + 1}`);
    b.addEventListener('click', () => {
      const s = readTableGrid(grid);
      s.rows.splice(r, 1);
      renderGrid(grid, s);
    });
    td.append(b);
    tr.append(td);
    return tr;
  });

  table.append(head, alignRow, ...body, delCols);

  const add = node('div', 'tg-actions');
  const addRow = node('button', 'btn small tg-add-row', '+ Row');
  addRow.type = 'button';
  addRow.addEventListener('click', () => {
    const s = readTableGrid(grid);
    s.rows.push(new Array(ncols).fill(''));
    renderGrid(grid, s);
  });
  const addCol = node('button', 'btn small tg-add-col', '+ Column');
  addCol.type = 'button';
  addCol.addEventListener('click', () => {
    const s = readTableGrid(grid);
    s.header.push('');
    s.aligns.push(null);
    s.rows.forEach((r) => r.push(''));
    renderGrid(grid, s);
  });
  add.append(addRow, addCol);

  grid.replaceChildren(table, add);
}

/** A grid editor (header, alignment and body cells) for a findTables() table. */
export function buildTableGrid(table) {
  const grid = node('div', 'table-grid');
  renderGrid(grid, { header: table.header, aligns: table.aligns, rows: table.rows });
  return grid;
}

const label = (t, i) => `Table ${i + 1} (line ${t.start + 1}): ${t.header.join(' | ')}`;

/**
 * Let the user edit one pipe table of `text` in a grid. The table under
 * `cursorLine` is used when there is one; otherwise a single table is
 * taken as is and several are offered in a picker first.
 * @returns {Promise<{content: string}|{error: string}|null>} null on cancel
 */
export async function editTableAid(text, { cursorLine = null } = {}) {
  const tables = findTables(text);
  if (tables.length === 0) return { error: 'No tables found in this note.' };

  let table = cursorLine === null ? null : tableAtLine(text, cursorLine);
  if (!table && tables.length === 1) [table] = tables;
  if (!table) {
    const pick = await formDialog({
      title: 'Edit table',
      message: 'Which table do you want to edit?',
      fields: [{
        name: 'table', label: 'Table', type: 'select', value: '0',
        options: tables.map((t, i) => ({ value: String(i), label: label(t, i) })),
      }],
      okLabel: 'Next',
    });
    if (!pick) return null;
    table = tables[Number(pick.table)];
  }

  const grid = buildTableGrid(table);
  const ok = await formDialog({
    title: 'Edit table', extra: grid, okLabel: 'Apply', wide: true,
  });
  if (!ok) return null;
  return { content: replaceTable(text, table, readTableGrid(grid)) };
}
