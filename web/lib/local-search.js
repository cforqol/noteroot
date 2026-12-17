/**
 * Search without the server (#156, ADR 0009): title and content search over
 * the note copies kept on this device. The server's full-text index is not
 * reachable offline, so this is a plain, case-insensitive match (every word
 * of the query must occur in the title or the text) with no ranking beyond
 * "title matches first". Results say that they come from cached notes only.
 *
 * Everything reaches the page as text (`textContent`): note text is user
 * data and a snippet is never parsed as markup.
 */

import { readFrontmatter, deriveTitle } from './frontmatter.js';
import { listLocalNotes } from './offline-writes.js';

/** The label shown above offline results. */
export const LOCAL_SEARCH_LABEL = 'offline: cached notes only';

const SNIPPET_RADIUS = 40;
const squash = (s) => s.replace(/\s+/g, ' ');

/** The query's words, lower-cased, without empties. */
export function queryTerms(query) {
  return String(query ?? '').toLowerCase().split(/\s+/).filter(Boolean);
}

/**
 * A snippet around the first match of `term`, as text parts `{before, match,
 * after}` (the page makes `match` bold). Newlines become spaces. A text
 * without the term gives its start with an empty match.
 */
export function snippetAround(text, term) {
  const flat = squash(text);
  const at = flat.toLowerCase().indexOf(term);
  if (at < 0) return { before: '', match: '', after: flat.slice(0, SNIPPET_RADIUS * 2) };
  const from = Math.max(0, at - SNIPPET_RADIUS);
  const end = at + term.length;
  return {
    before: (from > 0 ? '\u2026' : '') + flat.slice(from, at),
    match: flat.slice(at, end),
    after: flat.slice(end, end + SNIPPET_RADIUS) + (end + SNIPPET_RADIUS < flat.length ? '\u2026' : ''),
  };
}

/**
 * Match `notes` (`[{path, content}]`) against `query`: `[{path, title,
 * snippet}]`, notes whose title matches first, then by path, at most
 * `limit`. A blank query matches nothing.
 */
export function searchNotes(notes, query, { limit = 50 } = {}) {
  const terms = queryTerms(query);
  if (!terms.length) return [];
  const hits = [];
  for (const n of notes) {
    const title = readFrontmatter(n.content).title || deriveTitle(n.content, n.path);
    const inTitle = title.toLowerCase();
    const body = n.content.toLowerCase();
    const hay = `${inTitle}\n${n.path.toLowerCase()}\n${body}`;
    if (!terms.every((t) => hay.includes(t))) continue;
    const titled = terms.every((t) => inTitle.includes(t));
    const term = terms.find((t) => body.includes(t)) || terms[0];
    hits.push({ path: n.path, title, titled, snippet: snippetAround(n.content, term) });
  }
  hits.sort((a, b) => (Number(b.titled) - Number(a.titled)) || a.path.localeCompare(b.path));
  return hits.slice(0, limit).map(({ path, title, snippet }) => ({ path, title, snippet }));
}

/** Search the cached copies of notebook `slug` on this device. */
export async function searchLocal(slug, query, opts) {
  return searchNotes(await listLocalNotes(slug), query, opts);
}

function el(tag, className, text) {
  const e = document.createElement(tag);
  e.className = className;
  if (text !== undefined) e.textContent = text;
  return e;
}

/** One result button; the snippet is text parts, the match in a <b>. */
export function renderLocalHit(hit, onOpen) {
  const b = el('button', 'node hit');
  b.type = 'button';
  const snippet = el('div', 'hit-snippet');
  const { before, match, after } = hit.snippet;
  snippet.append(before);
  if (match) snippet.append(el('b', '', match));
  snippet.append(after);
  b.append(el('div', 'hit-title', hit.title), snippet, el('div', 'muted', hit.path));
  b.addEventListener('click', () => onOpen(hit.path));
  return b;
}

/**
 * Fill `box` with local results under the "offline: cached notes only"
 * label. `hits` null (a blank query) clears the box.
 */
export function renderLocalResults(box, hits, query, onOpen) {
  if (!hits) {
    box.replaceChildren();
    return;
  }
  const label = el('p', 'muted small local-search-label', LOCAL_SEARCH_LABEL);
  label.setAttribute('role', 'status');
  const summary = el('p', 'muted', hits.length
    ? `${hits.length} result${hits.length === 1 ? '' : 's'} for \u201c${query}\u201d.`
    : `No matches for \u201c${query}\u201d.`);
  box.replaceChildren(label, summary, ...hits.map((h) => renderLocalHit(h, onOpen)));
}
