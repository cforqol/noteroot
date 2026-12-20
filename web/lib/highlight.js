/**
 * Highlights in the reader (#362): a selection in the rendered note becomes
 * `==text==` in the markdown source, and a highlight can be taken out again.
 *
 * The server tags paragraphs, headings and tight list items with
 * `data-sl="first-last"` (0-based source lines of the note body), so a selection
 * is looked for only in the source lines of its own block: repeated text in
 * other blocks is never mistaken for it. Inside the block the rendered characters
 * are laid over the source one by one, skipping markdown syntax (emphasis marks,
 * link targets, image syntax, list and quote markers, entities); a source
 * character that is neither the next rendered character nor such syntax makes the
 * alignment fail and the highlight is refused rather than put in the wrong place.
 * Text across inline markup is wrapped piece by piece (`==a== **==b==** ==c==`),
 * so the marks never cross the boundary of bold, italics or a link.
 *
 * Pure functions on strings; the page code that reads the DOM is in app.js.
 */

import { splitFrontmatter } from './frontmatter.js';

const MARKUP = new Set([...'*_~`#>[]()!|\\<=-+']);
const isWs = (c) => c === ' ' || c === '\t' || c === '\n' || c === '\r' || c === '\f';
const ENTITY = /^&(?:#\d+|#x[0-9a-f]+|[a-z][a-z0-9]*);/i;
// A block longer than this is not highlighted, and a link target or image is looked for within SCAN
// characters only: the work stays small however a note is written.
export const MAX_BLOCK = 20000;
const SCAN = 2000;

let decoder = null;
function decodeEntity(entity) {
  if (typeof document === 'undefined') return null;
  decoder ??= document.createElement('textarea');
  decoder.innerHTML = entity;
  return decoder.value;
}

/** Where `src` really starts: the list marker, heading marks, quote marks and task box that precede the text. */
function leadingSyntaxEnd(src) {
  const m = /^[ \t]*(?:>[ \t]*)*(?:(?:[-*+]|\d+[.)])[ \t]+(?:\[[ xX]\][ \t]+)?|#{1,6}[ \t]+)?/.exec(src);
  return m ? m[0].length : 0;
}

/** Index after the `)` that closes a `](` at `k` (the `]`), or -1. */
function skipLinkTarget(src, k) {
  if (src[k] !== ']' || src[k + 1] !== '(') return -1;
  let depth = 0;
  for (let i = k + 1; i < src.length && i < k + SCAN; i += 1) {
    if (src[i] === '(') depth += 1;
    else if (src[i] === ')') {
      depth -= 1;
      if (depth === 0) return i + 1;
    } else if (src[i] === '\n' && src[i + 1] === '\n') return -1;
  }
  return -1;
}

/** Index after an image `![alt](target)` starting at `k`, or -1. */
function skipImage(src, k) {
  if (src[k] !== '!' || src[k + 1] !== '[') return -1;
  let depth = 0;
  for (let i = k + 1; i < src.length && i < k + SCAN; i += 1) {
    if (src[i] === '[') depth += 1;
    else if (src[i] === ']') {
      depth -= 1;
      if (depth === 0) return skipLinkTarget(src, i);
    }
  }
  return -1;
}

/**
 * Lay the rendered characters of a block over its source.
 * @returns {{start: number[], end: number[]}|null} for each rendered character the source
 *   range [start, end) it came from, or null when it cannot be placed
 */
export function alignBlock(src, rendered) {
  const start = new Array(rendered.length);
  const end = new Array(rendered.length);
  let j = leadingSyntaxEnd(src);
  for (let i = 0; i < rendered.length; i += 1) {
    const c = rendered[i];
    let k = j;
    let found = false;
    while (k < src.length && !found) {
      const s = src[k];
      const entity = s === '&' ? ENTITY.exec(src.slice(k, k + 12))?.[0] : undefined;
      if (entity && decodeEntity(entity) === c) {
        start[i] = k;
        end[i] = k + entity.length;
        found = true;
      } else if (s === c || (isWs(c) && isWs(s))) {
        start[i] = k;
        end[i] = k + 1;
        found = true;
      } else if (s === '!' && skipImage(src, k) > 0) {
        k = skipImage(src, k);
      } else if (s === ']' && skipLinkTarget(src, k) > 0) {
        k = skipLinkTarget(src, k);
      } else if (s === '[' && src[k + 1] === '[') {
        // [[target|label]]: only the label (or the target) is shown
        const m = /^\[\[([^\]\n]+?)\]\]/.exec(src.slice(k, k + 300));
        if (!m) return null;
        const pipe = m[1].indexOf('|');
        k += pipe >= 0 ? 2 + pipe + 1 : 2;
      } else if (isWs(s) || MARKUP.has(s)) {
        k += 1;
      } else {
        return null;
      }
    }
    if (!found) return null;
    j = end[i];
  }
  // All of the block must be accounted for: what is left may only be syntax.
  for (let k = j; k < src.length;) {
    const s = src[k];
    if (s === ']' && skipLinkTarget(src, k) > 0) k = skipLinkTarget(src, k);
    else if (isWs(s) || MARKUP.has(s)) k += 1;
    else return null;
  }
  return { start, end };
}

const PUNCT = /[!-/:-@[-`{-~\p{P}\p{S}]/u;
const isPunct = (c) => c !== undefined && PUNCT.test(c);

/** The `==` pairs of a block's source, as [open, close] index pairs of the first `=` of each token. */
export function markPairs(src) {
  const tokens = [];
  let i = 0;
  while (i < src.length) {
    const c = src[i];
    if (c === '`') {
      // a code span: its content is never a mark
      let run = 1;
      while (src[i + run] === '`') run += 1;
      const fence = '`'.repeat(run);
      const close = src.indexOf(fence, i + run);
      i = close < 0 ? i + run : close + run;
    } else if (c === '\\') {
      i += 2;
    } else if (c === '=') {
      let run = 1;
      while (src[i + run] === '=') run += 1;
      if (run === 2) {
        // the emphasis flanking rules decide whether a run can open or close a mark
        const prev = src[i - 1] ?? ' ';
        const next = src[i + 2] ?? ' ';
        const left = !isWs(next) && (!isPunct(next) || isWs(prev) || isPunct(prev));
        const right = !isWs(prev) && (!isPunct(prev) || isWs(next) || isPunct(next));
        tokens.push({ at: i, open: left, close: right });
      }
      i += run;
    } else {
      i += 1;
    }
  }
  const pairs = [];
  const open = [];
  for (const t of tokens) {
    if (t.close && open.length) pairs.push([open.pop(), t.at]);
    else if (t.open) open.push(t.at);
  }
  return pairs.sort((a, b) => a[0] - b[0]);
}

/** Whether a `==` placed before src[a] could open a mark (left-flanking). */
function canOpen(src, a) {
  const prev = src[a - 1] ?? ' ';
  const next = src[a];
  return !isWs(next) && (!isPunct(next) || isWs(prev) || isPunct(prev));
}

/** Whether a `==` placed after src[b - 1] could close a mark (right-flanking). */
function canClose(src, b) {
  const prev = src[b - 1];
  const next = src[b] ?? ' ';
  return !isWs(prev) && (!isPunct(prev) || isWs(next) || isPunct(next));
}

/** The source of one block of `text` (the whole note, frontmatter included), or null. */
export function blockOf(text, sl) {
  const m = /^(\d+)-(\d+)$/.exec(String(sl ?? ''));
  if (!m) return null;
  const first = Number(m[1]);
  const last = Number(m[2]);
  const { body } = splitFrontmatter(text);
  if (!text.endsWith(body)) return null;
  const bodyStart = text.length - body.length;
  const starts = [0];
  for (let i = 0; i < body.length; i += 1) if (body[i] === '\n') starts.push(i + 1);
  if (first > last || last >= starts.length) return null;
  let to = last + 1 < starts.length ? starts[last + 1] - 1 : body.length;
  if (body[to - 1] === '\r') to -= 1;
  return { from: bodyStart + starts[first], to: bodyStart + to };
}

/**
 * Wrap the selected part of a block in `==`.
 * @param {string} text   the whole note source
 * @param {string} sl     the block's data-sl
 * @param {string} rendered  the block's rendered text (without nested blocks)
 * @param {number} selStart  selection start in `rendered`
 * @param {number} selEnd    selection end in `rendered`
 * @param {boolean[]} [skip]  per rendered character: true where it must not be wrapped (code, an existing highlight)
 * @returns {{ok: true, text: string}|{ok: false, reason: string}}
 */
export function planHighlight(text, sl, rendered, selStart, selEnd, skip = []) {
  const block = blockOf(text, sl);
  if (!block || block.to - block.from > MAX_BLOCK) return { ok: false, reason: 'place' };
  const src = text.slice(block.from, block.to);
  const map = alignBlock(src, rendered);
  if (!map) return { ok: false, reason: 'place' };
  const segments = [];
  let cur = null;
  for (let i = selStart; i < selEnd; i += 1) {
    if (skip[i]) {
      cur = null;
      continue;
    }
    if (cur && map.start[i] === cur[1]) cur[1] = map.end[i];
    else {
      cur = [map.start[i], map.end[i]];
      segments.push(cur);
    }
  }
  let out = src;
  let n = 0;
  let unwrappable = false;
  for (const [a0, b0] of segments.reverse()) {
    let a = a0;
    let b = b0;
    while (a < b && isWs(src[a])) a += 1;
    while (b > a && isWs(src[b - 1])) b -= 1;
    // `==` must be able to open and close under the emphasis flanking rules, or it would stay literal:
    // drop punctuation from the ends of the piece until it can.
    while (a < b && !canOpen(src, a)) a += 1;
    while (b > a && !canClose(src, b)) b -= 1;
    if (a >= b) {
      if (src.slice(a0, b0).trim()) unwrappable = true;
      continue;
    }
    out = `${out.slice(0, a)}==${out.slice(a, b)}==${out.slice(b)}`;
    n += 1;
  }
  if (!n) return { ok: false, reason: unwrappable ? 'syntax' : 'nothing' };
  return { ok: true, text: text.slice(0, block.from) + out + text.slice(block.to), count: n };
}

/**
 * Take highlights out of a block: the `marks` (indexes among the block's rendered
 * <mark> elements, in order) lose their `==`.
 * @returns {{ok: true, text: string}|{ok: false, reason: string}}
 */
export function planRemove(text, sl, markCount, marks) {
  const block = blockOf(text, sl);
  if (!block) return { ok: false, reason: 'place' };
  const src = text.slice(block.from, block.to);
  const pairs = markPairs(src);
  if (pairs.length !== markCount || marks.some((m) => m < 0 || m >= pairs.length)) return { ok: false, reason: 'place' };
  const cut = [];
  for (const m of marks) cut.push(...pairs[m]);
  cut.sort((a, b) => b - a);
  let out = src;
  for (const at of cut) out = out.slice(0, at) + out.slice(at + 2);
  return { ok: true, text: text.slice(0, block.from) + out + text.slice(block.to), count: marks.length };
}
