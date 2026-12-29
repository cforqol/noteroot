// Scroll the read view to a cited line range (#379). The server tags rendered
// paragraphs, headings and tight list items with data-sl="first-last": 0-based
// lines of the note body (frontmatter excluded). A citation names 1-based
// lines of the whole file, so the frontmatter's line count bridges the two.
import { splitFrontmatter } from './frontmatter.js';

const lineCount = (s) => {
  let n = 0;
  for (let i = 0; i < s.length; i += 1) if (s[i] === '\n') n += 1;
  return n;
};

/** Lines taken by the frontmatter block (delimiters included); 0 without one. */
export function frontmatterLines(text) {
  const sp = splitFrontmatter(text);
  return sp.ok ? lineCount(sp.head) + lineCount(sp.block) + lineCount(sp.close) : 0;
}

const parseSl = (v) => {
  const m = /^(\d+)-(\d+)$/.exec(v || '');
  return m ? [Number(m[1]), Number(m[2])] : null;
};

/**
 * The tagged blocks of `container` that overlap the cited lines (1-based,
 * inclusive, of the whole file `text`), in document order. Outer blocks that
 * merely contain an inner one are dropped, so a list item wins over nothing
 * but a paragraph inside it is not doubled.
 */
export function blocksForLines(container, text, from, to) {
  if (!container?.querySelectorAll || !Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from < 1 || to < from) return [];
  const off = frontmatterLines(text);
  const a = from - 1 - off;
  const b = to - 1 - off;
  const hits = [];
  for (const el of container.querySelectorAll('[data-sl]')) {
    const r = parseSl(el.getAttribute('data-sl'));
    if (r && r[0] <= b && r[1] >= a) hits.push(el);
  }
  return hits.filter((el) => !hits.some((o) => o !== el && el.contains(o)));
}

const CLASS = 'cite-hit';
const HOLD_MS = 4000;

/** Scroll to and briefly highlight the cited lines. Returns how many blocks matched. */
export function scrollToLines(container, text, from, to, { win = globalThis } = {}) {
  for (const el of container?.querySelectorAll?.(`.${CLASS}`) || []) el.classList.remove(CLASS);
  let hits = blocksForLines(container, text, from, to);
  // Code blocks and tables carry no data-sl: fall back to the closest tagged block.
  if (!hits.length) {
    const near = nearestBlock(container, text, from, to);
    hits = near ? [near] : [];
  }
  if (!hits.length) return 0;
  for (const el of hits) { revealBlock(el); el.classList.add(CLASS); }
  hits[0].scrollIntoView?.({ block: 'center' });
  win.setTimeout?.(() => hits.forEach((el) => el.classList.remove(CLASS)), HOLD_MS);
  return hits.length;
}

/**
 * The source of a note as lines for the local-draft view (#383): each body line
 * is a span with the same data-sl the server gives rendered blocks (0-based body
 * line), so scrollToLines finds it. Frontmatter lines stay untagged. `escape`
 * must HTML-escape; the text and the newlines come back unchanged.
 */
export function sourceLinesHtml(text, escape) {
  const off = frontmatterLines(text);
  return String(text).split('\n').map((line, i) => (
    i < off ? escape(line) : `<span data-sl="${i - off}-${i - off}">${escape(line)}</span>`
  )).join('\n');
}

/** Offsets [start, end) of 1-based lines from..to of `text`, clamped to the end; null if from is past it. */
export function lineRange(text, from, to) {
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from < 1 || to < from) return null;
  let start = 0;
  for (let n = 1; n < from; n += 1) {
    const i = text.indexOf('\n', start);
    if (i < 0) return null;
    start = i + 1;
  }
  let end = start;
  for (let n = from; n <= to; n += 1) {
    const i = text.indexOf('\n', end);
    if (i < 0) return { start, end: text.length };
    end = n === to ? i : i + 1;
  }
  return { start, end };
}

/** Select the cited lines in a textarea and scroll them near the top third. False when out of range. */
export function focusTextareaLines(ta, from, to) {
  const r = ta ? lineRange(ta.value, from, to) : null;
  if (!r) return false;
  ta.focus?.();
  ta.setSelectionRange(r.start, r.end);
  const lh = parseFloat(globalThis.getComputedStyle?.(ta)?.lineHeight) || 20;
  ta.scrollTop = Math.max(0, (from - 1) * lh - (ta.clientHeight || 0) / 3);
  return true;
}

/** Unfold every collapsed heading section that hides `el`. */
export function revealBlock(el) {
  let last = null;
  for (let guard = 0; el?.classList?.contains('fold-hidden') && guard < 50; guard += 1) {
    let h = el.previousElementSibling;
    while (h && !(/^H[1-6]$/.test(h.tagName) && h.classList.contains('folded'))) h = h.previousElementSibling;
    const caret = h?.querySelector('.fold-caret');
    if (!caret) return;
    if (h === last) return; // clicked already and still hidden: do not toggle it back
    last = h;
    caret.click();
  }
}

/** The tagged block closest to the cited lines (a citation into code or a table), or null. */
export function nearestBlock(container, text, from, to) {
  if (!container?.querySelectorAll || !Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from < 1 || to < from) return null;
  const off = frontmatterLines(text);
  const a = from - 1 - off;
  const b = to - 1 - off;
  let best = null;
  let bestD = Infinity;
  for (const el of container.querySelectorAll('[data-sl]')) {
    const r = parseSl(el.getAttribute('data-sl'));
    if (!r) continue;
    let d = 0;
    if (r[1] < a) d = a - r[1];
    else if (r[0] > b) d = r[0] - b;
    if (d < bestD) { bestD = d; best = el; }
  }
  return best;
}
