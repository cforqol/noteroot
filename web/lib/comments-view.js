/**
 * The lists of comments (#363): the sidebar "Comments" section and the split of a note's outgoing links
 * into comments and other links for the note panel. Rows are built with textContent only.
 */
import { isCommentPath } from './comment.js';

const TITLE_PREFIX = /^Comment:\s*/;

/** @returns {{total: number, orphans: number}} */
export function summarizeComments(comments) {
  return { total: comments.length, orphans: comments.filter((c) => c.orphan).length };
}

/** A note's outgoing links as {comments, rest}: links to comment notes and all others, in order. */
export function splitCommentLinks(outgoing) {
  const comments = [];
  const rest = [];
  for (const l of outgoing || []) (isCommentPath(l.path) ? comments : rest).push(l);
  return { comments, rest };
}

/**
 * Draw the comments of a notebook.
 * @param {Element} container
 * @param {{path: string, id: string, title?: string, linkedFrom: string[], orphan: boolean}[]} comments
 * @param {object} o
 * @param {string|null} [o.current]  the open note
 * @param {(path: string) => void} o.onOpen  open a note by path
 */
export function renderCommentsList(container, comments, { current = null, onOpen }, doc = container.ownerDocument) {
  container.replaceChildren();
  if (!comments.length) {
    const p = doc.createElement('p');
    p.className = 'muted small';
    p.textContent = 'No comments yet. Select text in a note and press Comment.';
    container.append(p);
    return;
  }
  const open = (path) => (e) => {
    e.preventDefault();
    onOpen(path);
  };
  for (const c of comments) {
    const row = doc.createElement('div');
    row.className = `comment-item${c.path === current ? ' active' : ''}`;
    row.dataset.path = c.path;
    row.setAttribute('role', 'listitem');
    const link = doc.createElement('a');
    link.href = '#';
    link.className = 'comment-item-link';
    link.textContent = (c.title || '').replace(TITLE_PREFIX, '') || c.id;
    link.title = c.path;
    link.addEventListener('click', open(c.path));
    row.append(link);
    if (c.orphan) {
      const badge = doc.createElement('span');
      badge.className = 'badge badge-orphan';
      badge.textContent = 'not linked';
      badge.title = 'No text links to this comment. Attach it to selected text, or delete it.';
      row.append(badge);
    }
    if (c.linkedFrom.length) {
      const note = doc.createElement('a');
      note.href = '#';
      note.className = 'comment-item-note muted small';
      note.textContent = c.linkedFrom[0];
      note.addEventListener('click', open(c.linkedFrom[0]));
      row.append(note);
    }
    container.append(row);
  }
}
