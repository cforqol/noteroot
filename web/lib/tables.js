/**
 * Auto-format GFM pipe tables on save: pad every cell to its column's
 * widest cell (header or data), normalize the delimiter row's dashes
 * and alignment markers, and add a leading/trailing pipe on every row.
 * Lines inside a fenced code block are left untouched — a `|` there is
 * not a table.
 */

const FENCE_RE = /^\s*(`{3,}|~{3,})/;

/**
 * Split one table row into trimmed cell strings, honoring a leading
 * and/or trailing pipe (either is optional) and `\|` as a literal pipe
 * inside a cell rather than a separator.
 */
function splitTableRow(line) {
  let s = line.trim();
  if (s.startsWith('|')) s = s.slice(1);
  if (s.endsWith('|') && !s.endsWith('\\|')) s = s.slice(0, -1);
  const cells = [];
  let cur = '';
  for (let i = 0; i < s.length; i += 1) {
    const c = s[i];
    if (c === '\\' && i + 1 < s.length) {
      cur += c + s[i + 1];
      i += 1;
    } else if (c === '|') {
      cells.push(cur.trim());
      cur = '';
    } else {
      cur += c;
    }
  }
  cells.push(cur.trim());
  return cells;
}

function isDelimiterRow(line) {
  if (!line.includes('-')) return false;
  const cells = splitTableRow(line);
  return cells.length > 0 && cells.every((c) => /^:?-+:?$/.test(c));
}

/** 'left' | 'right' | 'center' | null (no explicit alignment) from a delimiter cell. */
function alignmentOf(cell) {
  const left = cell.startsWith(':');
  const right = cell.endsWith(':');
  if (left && right) return 'center';
  if (right) return 'right';
  if (left) return 'left';
  return null;
}

function padCell(text, width, align) {
  const pad = Math.max(0, width - text.length);
  if (align === 'right') return ' '.repeat(pad) + text;
  if (align === 'center') {
    const left = Math.floor(pad / 2);
    return ' '.repeat(left) + text + ' '.repeat(pad - left);
  }
  return text + ' '.repeat(pad);
}

function renderRow(cells, widths, aligns) {
  return `| ${cells.map((c, i) => padCell(c, widths[i], aligns[i])).join(' | ')} |`;
}

function renderDelimiter(widths, aligns) {
  const cells = widths.map((w, i) => {
    const a = aligns[i];
    if (a === 'center') return `:${'-'.repeat(Math.max(1, w - 2))}:`;
    if (a === 'left') return `:${'-'.repeat(Math.max(1, w - 1))}`;
    if (a === 'right') return `${'-'.repeat(Math.max(1, w - 1))}:`;
    return '-'.repeat(w);
  });
  return `| ${cells.join(' | ')} |`;
}

/** Pad/truncate a row to exactly ncols cells, same as CommonMark's table rule. */
function fitRow(cells, ncols) {
  const r = cells.slice(0, ncols);
  while (r.length < ncols) r.push('');
  return r;
}

const MIN_COL_WIDTH = 3; // the shortest valid delimiter cell is "---"

/**
 * @param {string} src
 * @returns {{content: string, changed: boolean}}
 */
export function formatPipeTables(src) {
  const text = String(src ?? '');
  const eol = text.includes('\r\n') ? '\r\n' : '\n';
  const lines = text.split(/\r\n|\n/);
  const out = [];
  let inFence = false;
  let changed = false;
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];
    if (FENCE_RE.test(line)) {
      inFence = !inFence;
      out.push(line);
      i += 1;
      continue;
    }
    const header = !inFence && line.includes('|') ? splitTableRow(line) : null;
    const delimLine = i + 1 < lines.length ? lines[i + 1] : '';
    if (
      header && header.length > 1 && !inFence && isDelimiterRow(delimLine)
      && splitTableRow(delimLine).length === header.length
    ) {
      const ncols = header.length;
      const aligns = splitTableRow(delimLine).map(alignmentOf);
      const dataLines = [];
      let j = i + 2;
      while (j < lines.length && lines[j].trim() !== '' && lines[j].includes('|') && !FENCE_RE.test(lines[j])) {
        dataLines.push(lines[j]);
        j += 1;
      }
      const dataRows = dataLines.map((l) => fitRow(splitTableRow(l), ncols));

      const widths = new Array(ncols).fill(MIN_COL_WIDTH);
      for (const row of [header, ...dataRows]) {
        for (let c = 0; c < ncols; c += 1) widths[c] = Math.max(widths[c], row[c].length);
      }

      const newHeader = renderRow(header, widths, aligns);
      const newDelim = renderDelimiter(widths, aligns);
      const newData = dataRows.map((row) => renderRow(row, widths, aligns));

      out.push(newHeader, newDelim, ...newData);
      if (newHeader !== line || newDelim !== delimLine || newData.some((l, idx) => l !== dataLines[idx])) {
        changed = true;
      }
      i = j;
      continue;
    }
    out.push(line);
    i += 1;
  }

  return { content: out.join(eol), changed };
}

// --- table editing (#86): locate a table and add/delete rows and columns ---

function renderTable(header, aligns, rows) {
  const ncols = header.length;
  const widths = new Array(ncols).fill(MIN_COL_WIDTH);
  for (const row of [header, ...rows]) {
    for (let c = 0; c < ncols; c += 1) widths[c] = Math.max(widths[c], row[c].length);
  }
  return [
    renderRow(header, widths, aligns),
    renderDelimiter(widths, aligns),
    ...rows.map((row) => renderRow(row, widths, aligns)),
  ];
}

// Index of the first line after YAML frontmatter, or 0 when there is none.
function bodyStart(lines) {
  if (lines[0] !== '---') return 0;
  for (let i = 1; i < lines.length; i += 1) {
    if (lines[i] === '---' || lines[i] === '...') return i + 1;
  }
  return 0;
}

/**
 * Every pipe table in `src`, skipping fenced code and frontmatter.
 * `start`/`end` are line indexes (end exclusive); `header`, `aligns` and
 * `rows` hold the parsed cells, rows fitted to the header's width.
 */
export function findTables(src) {
  const lines = String(src ?? '').split(/\r\n|\n/);
  const tables = [];
  let inFence = false;
  let i = bodyStart(lines);
  while (i < lines.length) {
    const line = lines[i];
    if (FENCE_RE.test(line)) {
      inFence = !inFence;
      i += 1;
      continue;
    }
    const delim = i + 1 < lines.length ? lines[i + 1] : '';
    if (!inFence && line.includes('|') && isDelimiterRow(delim)) {
      const header = splitTableRow(line);
      const delimCells = splitTableRow(delim);
      if (delimCells.length === header.length) {
        let j = i + 2;
        while (j < lines.length && lines[j].trim() !== '' && lines[j].includes('|') && !FENCE_RE.test(lines[j])) j += 1;
        tables.push({
          start: i,
          end: j,
          header,
          aligns: delimCells.map(alignmentOf),
          rows: lines.slice(i + 2, j).map((l) => fitRow(splitTableRow(l), header.length)),
        });
        i = j;
        continue;
      }
    }
    i += 1;
  }
  return tables;
}

/** The table covering line index `line`, or null. */
export function tableAtLine(src, line) {
  return findTables(src).find((t) => line >= t.start && line < t.end) ?? null;
}

// Which column a character offset in a table row falls in.
function columnAt(lineText, col, ncols) {
  let pipes = 0;
  for (let i = 0; i < Math.min(col, lineText.length); i += 1) {
    if (lineText[i] === '\\') i += 1;
    else if (lineText[i] === '|') pipes += 1;
  }
  if (lineText.trim().startsWith('|') && lineText.indexOf('|') < col) pipes -= 1;
  return Math.min(Math.max(pipes, 0), ncols - 1);
}

/**
 * Apply one structural edit to the table under the cursor.
 * `op`: add-row-above | add-row-below | add-col-before | add-col-after |
 * delete-row | delete-col | delete-table. `line` is the cursor's 0-based
 * line, `col` its character offset in that line.
 * @returns {{ok: true, content: string, line: number} | {ok: false, error: string}}
 */
export function editTable(src, { op, line, col = 0 }) {
  const text = String(src ?? '');
  const eol = text.includes('\r\n') ? '\r\n' : '\n';
  const lines = text.split(/\r\n|\n/);
  const table = tableAtLine(text, line);
  if (!table) return { ok: false, error: 'The cursor is not inside a table.' };

  const header = table.header.slice();
  const aligns = table.aligns.slice();
  const rows = table.rows.map((r) => r.slice());
  const inHeader = line - table.start <= 1;
  const dataIdx = line - table.start - 2;
  const ci = columnAt(lines[line], col, header.length);
  let cursor = line;

  switch (op) {
    case 'add-row-above':
      if (inHeader) return { ok: false, error: 'A row cannot be added above the header.' };
      rows.splice(dataIdx, 0, new Array(header.length).fill(''));
      break;
    case 'add-row-below': {
      const at = inHeader ? 0 : dataIdx + 1;
      rows.splice(at, 0, new Array(header.length).fill(''));
      cursor = table.start + 2 + at;
      break;
    }
    case 'delete-row':
      if (inHeader) return { ok: false, error: 'The header row cannot be deleted; delete the table instead.' };
      rows.splice(dataIdx, 1);
      cursor = Math.min(line, table.start + 1 + rows.length);
      break;
    case 'add-col-before':
    case 'add-col-after': {
      const at = op === 'add-col-before' ? ci : ci + 1;
      header.splice(at, 0, '');
      aligns.splice(at, 0, null);
      rows.forEach((r) => r.splice(at, 0, ''));
      break;
    }
    case 'delete-col':
      if (header.length === 1) return { ok: false, error: 'The last column cannot be deleted; delete the table instead.' };
      header.splice(ci, 1);
      aligns.splice(ci, 1);
      rows.forEach((r) => r.splice(ci, 1));
      break;
    case 'delete-table': {
      lines.splice(table.start, table.end - table.start);
      const blankBefore = table.start === 0 || lines[table.start - 1].trim() === '';
      if (blankBefore && table.start < lines.length && lines[table.start].trim() === '') lines.splice(table.start, 1);
      return { ok: true, content: lines.join(eol), line: Math.max(0, Math.min(table.start, lines.length - 1)) };
    }
    default:
      return { ok: false, error: `Unknown table operation: ${op}` };
  }

  lines.splice(table.start, table.end - table.start, ...renderTable(header, aligns, rows));
  return { ok: true, content: lines.join(eol), line: cursor };
}

/**
 * Replace `table` (from findTables) with edited cells, formatted like
 * format-on-save. Everything outside the table is left untouched.
 */
export function replaceTable(src, table, { header, aligns, rows }) {
  const text = String(src ?? '');
  const eol = text.includes('\r\n') ? '\r\n' : '\n';
  const lines = text.split(/\r\n|\n/);
  const n = header.length;
  const fittedAligns = fitRow(aligns, n).map((a) => a || null);
  lines.splice(table.start, table.end - table.start,
    ...renderTable(header, fittedAligns, rows.map((r) => fitRow(r, n))));
  return lines.join(eol);
}
