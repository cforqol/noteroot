// Scratchpad (#22): a new note that lives only in the editor until it is
// saved as a normal note. Pure helpers; the editor session is in app.js.
import {
  splitFrontmatter, firstH1, replaceH1, ensureH1, setFrontmatterTitle,
} from '/lib/frontmatter.js';
import { countWords, stripFrontmatter } from '/lib/stats.js';

/** Key for the scratchpad's local crash pad. Starts with a dot, so it can never be a note path. */
export const SCRATCH_PATH = '.scratchpad';

/** What a fresh scratchpad starts with: a heading ready to be typed into. */
export const SCRATCH_START = '# ';

/** True for text worth nothing: blank, or only the untouched starter heading. */
export function scratchIsEmpty(text) {
  const t = String(text ?? '').trim();
  return t === '' || t === '#';
}

/** The scratchpad's own title: its first H1, '' when it has none. */
export function scratchTitle(text) {
  const sp = splitFrontmatter(String(text ?? ''));
  return firstH1(sp.ok ? sp.body : String(text ?? ''));
}

/** A heading made safe as a file name: no separators, no leading dots, tidy spaces. */
export function scratchFileName(title) {
  return String(title ?? '')
    .replace(/[\\/]+/g, '-')
    .replace(/^[-.\s]+|[-.\s]+$/g, '')
    .replace(/\s+/g, ' ')
    .replace(/^-+|-+$/g, '');
}

/**
 * The text to store for the new note: the chosen `name` is its H1 (added,
 * or replacing a different one) and, when frontmatter exists, its title.
 */
export function scratchNoteContent(text, name) {
  const src = String(text ?? '');
  const sp = splitFrontmatter(src);
  // The untouched starter heading ("# " with nothing after it) is not content.
  const body = (sp.ok ? sp.body : src).replace(/^#[ \t]*(?:\r?\n\s*|$)/, '');
  const current = firstH1(body);
  const newBody = current ? (current === name ? body : replaceH1(body, name)) : ensureH1(body, name);
  const out = sp.ok ? `${sp.head}${sp.block}${sp.close}${newBody}` : newBody;
  return sp.ok ? setFrontmatterTitle(out, name) : out;
}

/** Words in the scratchpad body, frontmatter excluded. */
export function scratchWords(text) {
  return countWords(stripFrontmatter(text));
}

/** Whether the "save now?" prompt is due: a positive minimum that the text has reached. */
export function thresholdReached(text, min) {
  const n = Number(min);
  return Number.isFinite(n) && n > 0 && scratchWords(text) >= n;
}
