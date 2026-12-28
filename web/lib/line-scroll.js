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
  if (!container?.querySelectorAll || !Number.isInteger(from) || !Number.isInteger(to) || from < 1 || to < from) return [];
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
  const hits = blocksForLines(container, text, from, to);
  if (!hits.length) return 0;
  for (const el of hits) el.classList.add(CLASS);
  hits[0].scrollIntoView?.({ block: 'center' });
  win.setTimeout?.(() => hits.forEach((el) => el.classList.remove(CLASS)), HOLD_MS);
  return hits.length;
}
