/**
 * Three-way text merge (diff3), by lines, no dependency (#316).
 *
 * Used by the offline sync before it falls back to a conflict copy: the text
 * the edit started from (`base`), the local edit and the remote text merge
 * when they changed different parts of the note. Anything doubtful is a
 * refusal, never a guess: changes that overlap or touch, a note too big to
 * compare cheaply. Both sides' lines are kept; nothing is dropped.
 */

// The comparison table has (base lines + 1) x (other lines + 1) cells after
// the common start and end are cut off. Beyond this many the merge is refused.
const MAX_CELLS = 4_000_000;

/**
 * The changes that turn `base` into `other`: `{s, e, lines}` replaces the base
 * lines from `s` up to `e` (an insertion has `s === e`) with `lines`. Sorted,
 * and apart from each other by at least one unchanged line. `null` when the
 * texts are too different to compare cheaply.
 */
function hunks(base, other) {
  let p = 0;
  while (p < base.length && p < other.length && base[p] === other[p]) p += 1;
  let bEnd = base.length;
  let oEnd = other.length;
  while (bEnd > p && oEnd > p && base[bEnd - 1] === other[oEnd - 1]) {
    bEnd -= 1;
    oEnd -= 1;
  }
  const a = base.slice(p, bEnd);
  const b = other.slice(p, oEnd);
  const n = a.length;
  const m = b.length;
  if ((n + 1) * (m + 1) > MAX_CELLS) return null;
  const w = m + 1;
  const lcs = new Uint32Array((n + 1) * w);
  for (let i = n - 1; i >= 0; i -= 1) {
    for (let j = m - 1; j >= 0; j -= 1) {
      lcs[i * w + j] = a[i] === b[j] ? lcs[(i + 1) * w + j + 1] + 1 : Math.max(lcs[(i + 1) * w + j], lcs[i * w + j + 1]);
    }
  }
  const out = [];
  let cur = null;
  let i = 0;
  let j = 0;
  while (i < n || j < m) {
    if (i < n && j < m && a[i] === b[j]) {
      cur = null;
      i += 1;
      j += 1;
    } else {
      if (!cur) {
        cur = { s: p + i, e: p + i, lines: [] };
        out.push(cur);
      }
      if (j >= m || (i < n && lcs[(i + 1) * w + j] >= lcs[i * w + j + 1])) {
        i += 1;
        cur.e = p + i;
      } else {
        cur.lines.push(b[j]);
        j += 1;
      }
    }
  }
  return out;
}

const sameHunk = (x, y) => x.s === y.s && x.e === y.e && x.lines.length === y.lines.length && x.lines.every((l, k) => l === y.lines[k]);

/**
 * Merge two edits of `base`. Resolves to `{ok: true, text}` when they changed
 * different parts (identical changes count once), else `{ok: false}`.
 *
 * @param {string} base    the text both edits started from
 * @param {string} local   the local edit
 * @param {string} remote  the remote edit
 */
export function merge3(base, local, remote) {
  if (local === remote || remote === base) return { ok: true, text: local };
  if (local === base) return { ok: true, text: remote };
  const lines = base.split('\n');
  const mine = hunks(lines, local.split('\n'));
  const theirs = hunks(lines, remote.split('\n'));
  if (!mine || !theirs) return { ok: false };
  const out = [];
  const add = (ls) => {
    for (const l of ls) out.push(l);
  };
  let pos = 0;
  let i = 0;
  let j = 0;
  while (i < mine.length || j < theirs.length) {
    const x = mine[i];
    const y = theirs[j];
    let h;
    if (!y || (x && x.e < y.s)) {
      h = x;
      i += 1;
    } else if (!x || y.e < x.s) {
      h = y;
      j += 1;
    } else if (sameHunk(x, y)) {
      h = x;
      i += 1;
      j += 1;
    } else {
      return { ok: false }; // overlapping or adjacent changes: a person decides
    }
    add(lines.slice(pos, h.s));
    add(h.lines);
    pos = h.e;
  }
  add(lines.slice(pos));
  return { ok: true, text: out.join('\n') };
}
