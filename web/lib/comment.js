/**
 * Comments on selected text (#363). A comment is an ordinary note, `DIR/_comments/ID.md`, and the
 * commented text becomes the existing wikilink `[[ID|selected text]]` in the note source: links resolve
 * by the durable frontmatter `id`, so renaming or moving either note keeps the comment attached.
 *
 * A wikilink label is plain text without `[`, `]`, `|` or a line break, so only a selection whose
 * source slice is exactly its rendered text can be wrapped; a selection across bold, links, marks or
 * code is refused, as a highlight over markup is. Blocks are found and aligned like highlights
 * (highlight.js): the selection is looked for only in the source lines of its own `data-sl` block.
 *
 * Pure functions on strings; the page code that reads the DOM is in comment-ui.js.
 */

import { alignBlock, blockOf, MAX_BLOCK } from './highlight.js';
import { isValidId, yamlString, localDateTime } from './frontmatter.js';

/** The most characters of the selected text kept as the comment's `quote`. */
export const QUOTE_MAX = 200;
const TITLE_QUOTE = 40;
const COMMENTS_DIR = '_comments';

const isWs = (c) => c === ' ' || c === '\t' || c === '\n' || c === '\r' || c === '\f';
const collapse = (s) => s.replace(/\s+/g, ' ').trim();
const cut = (s, n) => Array.from(s).slice(0, n).join('');

/** Where the comment note with `id` lives for a note at `notePath`, or null. */
export function commentPathFor(notePath, id) {
  if (!notePath || !isValidId(id)) return null;
  const slash = String(notePath).lastIndexOf('/');
  const dir = slash < 0 ? '' : notePath.slice(0, slash + 1);
  return `${dir}${COMMENTS_DIR}/${id}.md`;
}

/** The comment id of a path `.../_comments/ID.md`, or null for any other path. */
export function commentIdOf(path) {
  const m = new RegExp(`(?:^|/)${COMMENTS_DIR}/([^/]+)\\.md$`).exec(String(path ?? ''));
  return m && isValidId(m[1]) ? m[1] : null;
}

/** Whether `path` is a comment note path. */
export function isCommentPath(path) {
  return commentIdOf(path) !== null;
}

/**
 * The source of a new comment note.
 * @param {string} o.id     id minted with frontmatter.mintId
 * @param {string} o.quote  the commented text
 * @param {string} [o.body] the comment, Markdown
 * @param {string} [o.now]  timestamp for created and updated (default: now)
 * @returns {string|null} null for a bad id
 */
export function newCommentText({ id, quote, body = '', now = localDateTime() }) {
  if (!isValidId(id)) return null;
  const q = cut(collapse(String(quote ?? '')), QUOTE_MAX);
  const title = `Comment: ${cut(q, TITLE_QUOTE)}`.trim();
  const head = [
    '---',
    `id: ${id}`,
    `title: ${yamlString(title)}`,
    'type: comment',
    `quote: ${yamlString(q)}`,
    `created: ${now}`,
    `updated: ${now}`,
    '---',
    '',
  ].join('\n');
  if (body === '') return head;
  return `${head}\n${body}${body.endsWith('\n') ? '' : '\n'}`;
}

/** The [start, end) ranges of the code spans of `src` (an unclosed run of backticks is literal text). */
function codeRanges(src) {
  const ranges = [];
  let i = 0;
  while (i < src.length) {
    if (src[i] !== '`') {
      i += 1;
      continue;
    }
    let run = 1;
    while (src[i + run] === '`') run += 1;
    const close = src.indexOf('`'.repeat(run), i + run);
    if (close < 0) {
      i += run;
      continue;
    }
    ranges.push([i, close + run]);
    i = close + run;
  }
  return ranges;
}

/** Whether source index `at` of `src` sits inside `[...]` (a link, an image alt, a wikilink) or a code span. */
function insideLinkOrCode(src, at) {
  let depth = 0;
  for (let i = 0; i < at; i += 1) {
    if (src[i] === '[') depth += 1;
    else if (src[i] === ']') depth = Math.max(0, depth - 1);
  }
  return depth > 0 || codeRanges(src).some(([from, to]) => at >= from && at < to);
}

/**
 * Wrap the selected part of a block in `[[id|...]]`.
 * @param {string} text   the whole note source
 * @param {string} sl     the block's data-sl
 * @param {string} rendered  the block's rendered text (without nested blocks)
 * @param {number} selStart  selection start in `rendered`
 * @param {number} selEnd    selection end in `rendered`
 * @param {string} id     the comment's id
 * @param {boolean[]} [skip]  per rendered character: true where it must not be commented (code, a link, a mark)
 * @returns {{ok: true, text: string, id: string, quote: string}|{ok: false, reason: 'place'|'markup'|'nothing'}}
 */
export function planComment(text, sl, rendered, selStart, selEnd, id, skip = []) {
  const block = blockOf(text, sl);
  if (!isValidId(id) || !block || block.to - block.from > MAX_BLOCK) return { ok: false, reason: 'place' };
  const src = text.slice(block.from, block.to);
  const map = alignBlock(src, rendered);
  if (!map) return { ok: false, reason: 'place' };
  let a = selStart;
  let b = selEnd;
  if (a < 0 || b > rendered.length) return { ok: false, reason: 'nothing' };
  while (a < b && isWs(rendered[a])) a += 1;
  while (b > a && isWs(rendered[b - 1])) b -= 1;
  if (a >= b) return { ok: false, reason: 'nothing' };
  for (let i = a; i < b; i += 1) if (skip[i]) return { ok: false, reason: 'markup' };
  const from = map.start[a];
  const to = map.end[b - 1];
  const label = src.slice(from, to);
  const shown = rendered.slice(a, b);
  if (/[[\]|\r\n]/.test(label) || collapse(label) !== collapse(shown) || insideLinkOrCode(src, from)) {
    return { ok: false, reason: 'markup' };
  }
  const out = `${src.slice(0, from)}[[${id}|${label}]]${src.slice(to)}`;
  return {
    ok: true,
    text: text.slice(0, block.from) + out + text.slice(block.to),
    id,
    quote: cut(collapse(shown), QUOTE_MAX),
  };
}

/** `src` with every code span blanked out (same length), so links inside code are not counted. */
function maskCode(src) {
  let out = src;
  for (const [from, to] of codeRanges(src)) out = out.slice(0, from) + ' '.repeat(to - from) + out.slice(to);
  return out;
}

/**
 * Take one comment link out of a block: the nth `[[id|label]]` of that id (in source order) becomes
 * its `label`. The comment note itself is not touched.
 * @param {number} [count] how many links of this id the page showed in the block; a different number
 *   in the source means the text changed since and the edit is refused
 * @returns {{ok: true, text: string, count: 1, label: string}|{ok: false, reason: 'place'}}
 */
export function planUnlink(text, sl, id, nth, count) {
  const block = blockOf(text, sl);
  if (!isValidId(id) || !block) return { ok: false, reason: 'place' };
  const src = text.slice(block.from, block.to);
  const re = new RegExp(`\\[\\[${id}\\|([^\\]\\n]+)\\]\\]`, 'g');
  const found = [...maskCode(src).matchAll(re)];
  if ((count !== undefined && found.length !== count) || !Number.isInteger(nth) || nth < 0 || nth >= found.length) {
    return { ok: false, reason: 'place' };
  }
  const m = found[nth];
  const label = src.slice(m.index + 2 + id.length + 1, m.index + m[0].length - 2);
  const out = src.slice(0, m.index) + label + src.slice(m.index + m[0].length);
  return { ok: true, text: text.slice(0, block.from) + out + text.slice(block.to), count: 1, label };
}

/** A copy of a tree without its `_comments` folders (comment notes are reached through their links, not the tree). */
export function withoutCommentFolders(node) {
  if (!node.children) return node;
  const children = node.children
    .filter((c) => !(c.isDir && String(c.path).split('/').pop() === COMMENTS_DIR))
    .map(withoutCommentFolders);
  return { ...node, children };
}
