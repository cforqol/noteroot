# ADR 0012 - Comments are id-linked notes in a per-folder `_comments`

**Status:** accepted
**Date:** 2026-12
**Scope:** comments on selected text in the reader (#363).
Related: #362 (highlights), linking.md (wikilinks resolved by id), ADR 0004
(encryption), the content locks.

## Context

Readers want to attach a comment to a selected piece of text and see it on hover.
The note format is plain Markdown that must stay editable elsewhere, survive
export, import and git, and honour per-folder content locks and per-notebook
encryption. A new inline syntax would need a parser rule, a sanitizer rule, index
rows and export rewriting.

## Decision

A comment is an ordinary note at `DIR/_comments/ID.md` (`DIR` is the folder of the
commented note). The commented text becomes the existing wikilink
`[[ID|selected text]]`; `ID` is the comment note's durable frontmatter `id`, minted
in the browser so it is known before the link is written. Frontmatter: `id`,
`title`, `type: comment`, `quote` (max 200 characters), `created`, `updated`.

- Only plain text inside one paragraph can be commented (a wikilink label cannot
  hold markup or `[ ] |`).
- Orphan = a comment note with no incoming link; "Remove link" keeps the note.
  Nothing is cleaned up automatically. Deleting a comment goes to the trash.
- The tree hides `_comments` segments; index and search include them.
- Server work: one read-only endpoint, `GET /n/{slug}/comments`.
- Creating a comment is two writes in a fixed order (create the note, then the
  guarded link write), so a failure leaves a visible orphan, never a dead link.

## Alternatives considered

- **`[text](comment:ID)` links:** needs a URL scheme allowlist, a second link
  extractor, index rows and export rewriting, and has no id resolution.
- **One root `_comments` or a dot folder:** content locks are path-prefix based, so
  a root folder would expose comments of a locked folder; dot folders are ignored by
  the vault (`vault.Ignored`) and never reach tree, index, export or git.
- **A `comment-on` frontmatter field:** the link is the truth, and one comment can
  have several anchors; a stored back-reference would go stale.
- **A separate database table:** another store to rebuild, back up and secure.

## Consequences

- Rename or move of either note keeps the link (id resolution); export and import
  carry comments as plain notes.
- Comments are refused on a note covered by any content lock: the comment is
  stored outside a note-level lock, so its quote, title and body would be readable
  without the password. The client checks the lock status before offering and again
  before saving; the server hides a comment (list, search, note and raw read,
  export) when any note linking to it is locked and not opened by the session.
- Moving a single note leaves its comments in the old folder's lock scope, and a
  comment moved out of a locked folder is guarded only where the server follows
  backlinks. Round 2 applied that check to every reader of a comment: note
  history and diff, the trash preview, the single-note and bulk exports, the
  note panels, tags, duplicates, attachment refs and Karakeep bookmarks (a route
  table test keeps new GET routes honest). It fails closed when the lock state or
  index cannot be read; the 2 s index throttle is a documented window for edits
  made on disk. Residual: backups and the git history bundle carry the plain
  files (the lock is advisory), a plugin reads notes with the notebook's rights,
  the trash list shows a comment's id, and notebook exports still check only the
  notebook lock for the notes themselves.
- Importing the same archive twice into one notebook duplicates ids, so ambiguous
  links turn dead (existing behaviour for id links).
- The `quote` copies note text into the comment, index and search.
