// What an autosave writes back into the plain editor (#389).
//
// A save sends the buffer after normalizeNote restamped the frontmatter
// (`updated`, `id`, `created`). Writing that stamp into the textarea, even
// through execCommand, puts a step of its own on the native undo stack, so
// Undo and Redo stopped matching what the user typed. The stamp is not the
// user's text: the next save derives it again from the editor's noteId /
// created / updated, so the buffer keeps its old header (or none) and only
// body differences are written back.

import { splitFrontmatter, changedRange } from './frontmatter.js';

/**
 * @param {string} live the textarea value
 * @param {string} sent the text that is saved (normalized)
 * @returns {{range: ({start:number,end:number,text:string}|null), raw: string}}
 *   `range` is the single edit to apply to `live` (null: write nothing);
 *   `raw` is the buffer after that edit, what "nothing unsaved" compares with.
 */
export function planBufferSync(live, sent) {
  if (live === sent) return { range: null, raw: live };
  const a = splitFrontmatter(live);
  const b = splitFrontmatter(sent);
  // Without a header on the sent side there is no stamp to leave out.
  if (!b.ok) return { range: changedRange(live, sent), raw: sent };
  if (a.body === b.body) return { range: null, raw: live };
  const range = changedRange(a.body, b.body);
  const off = live.length - a.body.length; // the old header stays as it is
  const shifted = { start: range.start + off, end: range.end + off, text: range.text };
  return {
    range: shifted,
    raw: live.slice(0, shifted.start) + shifted.text + live.slice(shifted.end),
  };
}
