# Workspace UI guide

How the browser UI behaves. Most of what follows is per browser: preferences
live in `localStorage` and are never sent to the server. The exception is
per-folder emoji/color (see Sidebar, below), which is notebook-scoped server
state, not a browser preference.

## Interface terminology

Shared vocabulary for the layout regions referenced elsewhere in this guide
and in code comments:

- **Sidebar** (`#sidebar`) — the notebook tree, Daily Notes, Tags, Collections and Trash;
  see Sidebar, below.
- **Note panel** (`#note` in the main view, `#split-note` in the split
  pane) — the pane that renders one open note's content in read mode. A
  split view has two note panels, each with its own gutter and numbering.
- **Note content column** — the area inside a note panel where the note's
  own text/blocks render, and where most attachments fill: the panel's full
  width *minus* its gutter (see below) and minus the panel's own left/right
  inset (the margin that centers prose to a comfortable reading width).
  Images and other inline content stay inside it; the PDF viewer is a
  deliberate exception (see PDF, under Attachments, below).
- **Gutter** — the line/block-number column immediately left of a note
  panel's content column in read mode, one per panel. Numbers here are
  fixed at a large, legible size that never changes with heading level,
  theme, or zoom. Distinct from the **editor line-number gutter**
  (`#editgutter`/`#splitgutter`), a different feature that numbers *lines*
  of raw markdown while editing, not rendered *blocks* while reading.
- **Status bar** (`#statusbar`) — the footer strip showing word count,
  selection, cursor position and save state while editing; see Status bar,
  below.
- **Attachment embed** — the `<iframe>`/`<video>`/`<audio>`/`<div>` an
  uploaded file's link is rewritten into inline (see Attachments, below).
  An embed never crosses the gutter on its left; the PDF viewer is the one
  embed allowed to break out past the content column on its right, up to
  the panel's own outer edge.

## Sidebar

- **Folders** collapse and expand on click; the state is remembered per notebook.
  `⊞` / `⊟` expand or collapse everything.
- Each folder shows a **`[n]`** badge — the number of notes anywhere beneath
  it, visible even when collapsed. The line under the sidebar reads
  `N notes · M folders` for the whole notebook.
- **Hidden folders** (Settings → Sidebar): a comma-separated list of folder
  names (not paths) the tree hides at any depth, matched case-insensitively;
  a folder that holds the open note stays visible, and the count line below
  the tree covers the visible folders only. The default is
  `resources, drafts`; an empty list shows every folder. Only the sidebar tree
  changes: search, links and the API still see those folders. Stored per
  browser, like the other sidebar settings.
- **Icon and name color** are assigned by you: ⋯ (or right-click) →
  *Icon & color…*. Unset folders show 📁 / 📂 by state. *Reset* clears both.
  Decorations are stored server-side, per notebook (`GET`/`PUT
  /n/{slug}/folder-prefs`, in `.notebook/folder-prefs.json` — not a
  `state.db` table, since that data has no vault-derived source and the
  rebuild path wipes anything that isn't reconstructible), so the same
  decoration shows in every browser. Decorations follow a folder when you
  rename or move it and are dropped when you delete it. The picker shows
  ~300 icons split across 10 named category tabs (Files, Docs, Work, Tech,
  Creative, Life, Fitness, Travel, Nature, Symbols) plus an *All* tab. A
  filter input above the tabs narrows the grid as you type.
- The folder you last clicked is underlined and is where **+ Note** and
  **+ Folder** create things; otherwise they use the open note's folder, then
  the notebook root.
- Each **note** row (not folders) carries a small offline-cache status dot to
  the left of its title — see [Offline mode](#offline-mode), below.
- The **`/ root`** row at the top of the tree has its own ⋯ button and
  right-click menu with **Cache all notes for offline** — see
  [Offline mode](#offline-mode), below.
- **Daily Notes** entries behave like tree notes: the same cache-status dot,
  plus a ⋯ button and right-click menu that is the regular note menu (Open,
  Open in split pane (not on phones), Pin, Rename, Move, Set source URL, Download, the lock
  items, *Delete note…*). Deleting moves the note to the trash with the
  usual confirmation, and the Daily Notes list, its count and the Trash
  section update.

### Keyboard navigation

Shortcuts are listed in **Settings → Shortcuts** (rebindable, conflicts
checked) and in the help dialog.

- **Switch focus** (`switch-focus`, default `Tab`; #10): while *reading* it
  moves focus from the note pane (or an unfocused page) to the sidebar, and
  from a sidebar row back to the note pane (only when a note is open). The
  target row is the last focused row, else the open note's row, else the
  first row; the sidebar is shown first if hidden or if the phone drawer is
  closed. In the editor, with a dialog, menu or search popup open, in an
  input, or on top bar buttons, `Tab` behaves as usual. `Ctrl+B` ("Focus
  sidebar") is unchanged.
- **Arrow keys in the sidebar** (`web/lib/sidebar-nav.js`; #185): the sidebar
  is one tab stop (roving `tabindex` over pins, tree notes and folders, the
  Daily Notes / Tags / Collections / Trash headers, tags, collection names, daily notes and trash entries).
  Inline buttons such as the row menu stay reachable with `Tab`.

  | Key | Action |
  |---|---|
  | `↑` / `↓` | previous / next visible row, across sections |
  | `Home` / `End` | first / last row |
  | `→` | expand a folder or section header, or step into it if open |
  | `←` | collapse a folder or section header, or go to the parent folder |
  | `Enter` / `Space` | activate rows that are not native buttons or links |

  `Esc` is not handled by the sidebar: on a focused row it keeps its global
  *Close or back* meaning (e.g. back to the startpage). Press `Tab` to return
  to the note pane.

  Keys with `Ctrl`/`Cmd`/`Alt`/`Shift` are ignored, so multi-select and
  shortcuts are unchanged. Focus returns to the same row after the tree
  redraws. The note pane (`#note`) is programmatically focusable
  (`tabindex="-1"`).

### Hiding sections

Settings → Sidebar has a **Sidebar sections shown** group of checkboxes
(#277), one per section: Daily Notes, Tags, Collections, and any section added
later. Each is a labelled checkbox you can reach with the keyboard; clear it
to remove that section's entry from the sidebar. **Trash** is always shown:
its checkbox is checked, disabled and described as *Always shown*. On phones this also removes the section's tab from the dock
([Appearance and layout](#appearance-and-layout)). Hiding only
removes the sidebar entry; the notes, routes, search and links keep working.

The choice is stored per user on the server (`user-prefs.json` in the data
directory; `GET`/`PUT /api/v1/user/sidebar`, see [api.md](api.md)), so it
follows you to other devices. The browser keeps a copy (`nr.sidebarHidden`)
only to avoid a flash at load. A new section appears in Settings shown by
default; stored ids the app does not know are ignored when drawing.

## Collections

The **Collections** sidebar section lists saved searches (#260, parent #40).
By default it sits between Tags and Trash. You can rearrange the sidebar
sections; an order saved before this section existed gets Collections
appended at the end.

- The header button folds and unfolds the section. The fold is remembered in
  this browser (`nr.collectionsCollapsed`).
- The plus button in the header opens a form for a new collection: a name (up
  to 80 characters) and a search query (up to 500 characters). The query
  field is prefilled from the top search box.
- With no collections, the section shows an empty state and a **Create a
  collection** button.
- Each row has three buttons. The name opens the collection, edit renames it
  and/or changes its query, and delete removes it after a confirmation.
  Deleting a collection never deletes any notes.
- Opening a collection fills the note pane with the notes its query matches
  right now, laid out like search results: the match count, the query and a
  snippet per hit. Click a hit to open the note.
- The open list refreshes after a note is saved, renamed, moved or deleted,
  and after the collection itself is edited. Deleting the open collection
  clears its list.
- A failed save keeps the form open with what you typed and shows the
  server's message (for example, a name already in use). A failed load shows
  an error line in the section. A failed delete keeps the collection and
  shows a message.
- A locked notebook (content lock or encryption) shows no Collections section
  and no collection names, and nothing is requested from the server until the
  notebook is unlocked.
- Keyboard: the header and each collection name are rows of the sidebar arrow
  key navigation (see Keyboard navigation, above). The edit and delete
  buttons are reached with `Tab` and have labels. The list has the `list`
  role and a label.

The section uses the session routes described under Collections in
[api.md](api.md#collections-saved-searches).

## Near-duplicate notes

Settings > Data has a **Near-duplicate notes** row with a **Find
near-duplicates…** button (`#dup-open`, in `#set-data`). The row says it lists
notes whose text is almost identical, such as accidental copies, that it does
not find related or linked notes, and that it changes nothing. The button used
to be in the sidebar Tags section; it moved to Settings in #312. Nothing is
requested from the server until the button is clicked (#263, parent #43).

Clicking the button closes Settings and opens the report dialog. With no
notebook open it does nothing. With a locked notebook it shows the toast
`Unlock this notebook to look for near-duplicate notes.` and requests nothing.

The dialog is titled **Near-duplicate notes** and starts with the line `Notes
whose text is almost identical, such as accidental copies. This is not a list
of related or linked notes.` It asks the
duplicates endpoint (see `docs/api.md`, "Notebook duplicates") and shows one
of these states:

- **Loading**: a status line while the request is running.
- **Indexing**: `Indexing notes... X of Y` while the server answers 202 with
  progress while the first index build runs. The request is repeated every
  second. Polling stops when the dialog closes or the notebook changes.
- **Error**: an alert with the server's message. The rest of the app stays
  usable.
- **Empty**: `No near-duplicate notes were found.`
- **Report**: one labelled group per set of similar notes (aria-label
  `Group N of M, K notes`). Each note is a button showing its title (the
  path when it has no title), its path, and its similarity: `identical text`
  when the fingerprints are equal, otherwise `NN% similar`, computed from the
  64-bit Hamming distance. When a group has more notes than the 20 listed,
  the group ends with `and N more`.

Choosing a note closes the dialog and opens that note. The dialog states that
notes are only reported and that nothing is merged or deleted, and it offers
no merge or delete action. All text from the server (titles, paths,
messages) is inserted as text, never as HTML.

The code is in `web/lib/duplicates.js` (`similarityLabel`, `renderReport`,
`renderStatus`), `listDuplicates` in `web/lib/notes-api.js`, and
`showDuplicates` in `web/app.js`. Tests: `web/__tests__/unit/duplicates.test.js`
and `web/__tests__/integration/duplicates-report.test.js`.

## AI assistant panel

With the optional AI sidecar running (`NOTEROOT_AI_URL`), the sidebar shows an
**Assistant** section; without it nothing is shown. Type a question and press
**Ask**. The notes the answer is grounded on appear first as source cards
(`path:lines`), then the answer streams in as plain text, followed by
citation buttons. Clicking a source or citation opens that note in the read
view, scrolls to the cited lines and highlights them for 4 s (class
`cite-hit`, #379). **Stop** ends a running answer. A "lexical only" badge means semantic search was
unavailable; a banner explains a locked notebook, a missing provider or a
reached limit. The current note is sent as the anchor of the question.

The panel is cleared (running answer stopped, question, sources and
citations removed) when you switch notebook and whenever a notebook, folder or
note is locked. Answers and questions are never cached offline or stored in
the browser. At most 12 sources and 20 citations are shown; a path that is not
a plain relative note path is shown as text, not as a button.

#### Jump to cited lines

A citation or source card names 1-based lines of the whole file. The server
tags rendered paragraphs, headings and list items with `data-sl="first-last"`
(0-based lines of the body, frontmatter excluded); `web/lib/line-scroll.js`
subtracts the frontmatter's line count, finds the tagged blocks that overlap the
cited lines (an outer block that only contains another hit is skipped), scrolls
the first one to the centre and adds `cite-hit` to all of them for 4 s.

- Code blocks and tables carry no `data-sl`: a citation inside one scrolls to
  and highlights the nearest tagged block instead.
- A highlighted block inside a collapsed heading unfolds that section.
- A citation of a note already open in the editor keeps you in the editor
  (#380). In the textarea editor the cited lines are selected and scrolled into
  view. In the Vim editor the cursor goes to the first cited line (as `:N`); the
  number is capped at 10,000,000 and must be a safe integer.

- A note shown as a local draft (an unsynced local edit, displayed as source)
  scrolls and highlights too (#383): `sourceLinesHtml` tags each body line with
  `data-sl`. Frontmatter lines are not highlighted; a citation into them falls
  back to the nearest line.

### Save to note

When an answer is finished, **Save to note** appears under it. It opens a
preview of the note that would be written (provenance frontmatter, then the
answer) with an editable **name** (a path under `ai/`, filled in for you).
**Save** creates the note; **Cancel** closes the preview and writes nothing.
After a save, **Open** opens the new note. A save never overwrites: if another
note already has that name you are asked to choose a different one, and saving
the same answer twice is harmless. The note is tagged `ai-unreviewed` and
stays out of the assistant's index until you review it.

The preview also shows a **Confidence** line: `grounded` (every paragraph of
the answer cites a retrieved note), `partial` (some do) or `speculative` (none
do). The server works this out itself from the citations; the model never
supplies it. The same value is saved in the note's frontmatter.

If the preview or the write fails, the panel shows the reason. **Download .md**,
which saves the answer text as a file instead, is offered only when the error is
`write_failed`, `write_refused`, `save_unavailable` or a network error. It is
never offered when the notebook is locked or encrypted (`423`,
`encryption_locked`, `409 encrypted`, `ai_encrypted_unsupported`), nor for
`unknown_run`, `nothing_to_save` or `bad_request`: those get the message only.

### Review queue and Mark reviewed (#244)

Under the question box, **Review queue** toggles a list of the notes in the
notebook that still carry the `ai-unreviewed` tag (it shows "Nothing to review."
when there are none). Each row has two buttons:

- **Open** opens the note so you can read and edit it.
- **Mark reviewed** removes the `ai-unreviewed` tag **and** the `source: ai`
  line from the note's frontmatter and sets `reviewed: <today's local date>`.
  Once both markers are gone the note may be indexed, but only after you move
  it out of `ai/`: the indexer skips everything under `ai/`, reviewed or not.
  The row leaves the queue when the save succeeds.

The note is saved with the version you listed (`If-Match`). If someone or
something edited it in between, the save is refused with `412`, the row stays
and the message "This note changed since you opened it. Reload the queue and
try again." appears on it. **Mark reviewed** is also refused, with a message,
when the note has unsynced local changes on this device: open it and let it
sync first. It is never queued offline; without a connection it fails and you
retry later. Other failures show their message on the row and keep it too.

### Cost line

Once the assistant is reachable, and again after each finished answer, the
panel shows one line from the server's ledger, for example
`Today: 3 runs of 200, $0.12. This month: $1.40 of $15.00`. Days and months
are UTC, the same boundaries the limits count from. A limit of 0 means none and
is left out of the line (`Today: 3 runs, $0.12. This month: $1.40`). The line is
hidden when the usage cannot be read.

## Trash

A **Trash** section sits in the sidebar alongside Daily Notes and Tags —
outside the notebook tree, always visible, and collapsible the same way
(fold state remembered per browser). Its header shows a count and, right
aligned: a sort button, a direction toggle (↑/↓), and a red **Empty
trash** button.

- Each trashed note is a flat row: a `(#)` days-left-until-delete prefix
  (hidden when retention is **Never**), the note's original path, a
  restore button, and a permanent-delete button. There is no per-folder
  grouping or bulk folder restore/delete — every entry stands on its own.
- **Sort** offers by title (numeric-aware — `2` sorts before `13`, not
  lexicographically) or by days left; "days left" is only offered when the
  notebook's retention isn't **Never**. The choice and direction persist
  per browser.
- **Empty trash** asks for confirmation (red *Delete* / *Cancel*) before
  permanently purging everything in the trash.
- `Ctrl`/`Cmd+Shift+T` ("Reveal trash section" in Settings → Shortcuts)
  unfolds the section and focuses it.

### Viewing a trashed note

Click a trashed note's title (or focus it and press `Enter`/`Space`) to open
it **for viewing only**, without restoring it. It is rendered from the
server's `GET /n/{slug}/trash/note` preview, so wikilinks appear as plain
text. A banner above it reads *In the trash — read-only. `<path>` · deletes
in N days* and carries **Restore** and **Delete permanently** buttons.

- The note is not the current note: the **Edit** button and edit shortcut,
  the note menu, history, copy and reload, and saving are all unavailable;
  task-list checkboxes stay disabled; no write request can be made from
  this view.
- **Restore** puts the note back and reopens it as a normal, editable note.
  **Delete permanently** asks for confirmation first.
- The row stays highlighted while its note is open. Opening any other note,
  or pressing `Esc`, leaves the trash view. If you were editing, that
  session is saved first, exactly as when opening another note.

## Create, rename, move, delete

| Action | How | Notes |
|---|---|---|
| New note | **+ Note**, shortcut `N` (`new-note`), ⋯ → *New note here*, or the empty-state **New note** button | Opens a **scratchpad** (#22): a plain-text editor session (no Vim) holding `# `. It exists only in the browser: no file, no git commit, no tree entry, no autosave, no edit lock. Its text is kept in a local crash pad (key `.scratchpad`) and offered back on the next scratchpad after a reload or crash. **Save** (button, Ctrl/Cmd+S, or via the leave prompt) opens *Save as a note* with **Name** (prefilled from the first H1, empty if none) and **Folder** (the folder it was started from). The name becomes the file name (`ideas/todo` creates any missing folders) and, without an H1, the first heading; frontmatter `title` is set to it. An existing name is refused with a toast and the scratchpad stays open; cancelling keeps it open; after saving, the editor continues on the new note. Leaving it (Done, opening another note, switching notebook) drops an empty scratchpad silently, otherwise asks *Save this scratchpad?* with **Save…** / **Discard** (Discard clears the crash pad). Optional auto-offer (#189): Settings → Writing → Editor → *Offer to save a scratchpad* (`data-setting="scratchMinWords"`, per device) is **Never** (default), 25, 50, 100, 200 or 500 words; once the body (frontmatter excluded) reaches that count, *Save as a note* opens by itself, once per scratchpad. Cancelling keeps the scratchpad and it is not offered again for that scratchpad. |
| New note with a name | `Shift+N` (`new-note-named`), or **+** caret menu → *New note with name…* | The original name-and-folder dialog: creates the file immediately and opens it in the editor. Fails if the note exists. |
| Rebind | Settings → Shortcuts | *New note (scratchpad)* and *New note with a name* are both configurable. |
| New folder | **+ Folder**, or ⋯ → *New folder here* | Empty folders are real and show in the sidebar. |
| Rename / move | ⋯ → *Rename / move…* | Type the new full path; slashes move between folders. Folders move with all contents; note ids (and so wikilinks) are preserved. |
| Delete | ⋯ → *Delete…* | Notes go to the trash. A folder's notes are trashed individually and the folder is removed. |
| Restore | Trash section (sidebar) → restore icon, or the banner's *Restore* while viewing a trashed note | Puts the note back at its original path, recreating folders as needed. |
| Retention | ⚙ Settings → *Trash* | Choose how long trashed notes are kept: **Never** (retain forever), a fixed number of **days** (default 30), or **After 3650 days** (~10 years). Trashed notes matching their expiry are automatically removed. The Trash section shows each entry's days left and offers restore and permanent-delete buttons per row. |

**Drag-and-drop a note to a folder**: grab any note row in the sidebar and drop it onto any folder row to move it there. The note keeps its filename; if a file with the same name already exists in the target folder the server returns an error and the tree is unchanged.

A note that is open in the editor cannot be renamed or deleted until you close
the editor. Names may not start with a dot, contain `..`, or (for folders) end
in `.md`; paths are limited to five levels.

## Importing and downloading notes

The sidebar's ⋮ menu (next to +) has **Import file…**. It accepts `.md`,
`.markdown`, `.txt` and archives (`.zip`, `.tar`, `.tar.gz`, `.tgz`), through
the same pipeline as Settings → Import and drag-and-drop (#191). An
unsupported file, no open notebook or a failed import always shows a toast
(and an `[import]` console message). Archives from noteroot's **Download as
zip…** keep each attachment's original filename and type; the zip itself holds
the notes unchanged, with attachments at the paths the notes link to (#190).

## Status bar

| Field | Meaning |
|---|---|
| Mode | `Read`, `Plain` (textarea) or `Vim` |
| Ln:Col | cursor position (plain editor only) |
| Words / Selected | whole-note and selection word counts (frontmatter excluded) |
| Chars | characters excluding whitespace |
| Paras | blank-line separated paragraphs |
| Read | estimated reading time at 200 words/min |
| Size | UTF-8 size of the file, human readable |

vim.wasm does not expose its buffer, cursor or selection. In Vim mode the bar
shows statistics for the last synced buffer (when the editor opens and after
each `:w`/save) and no line:column.

## New version notice

When a new app version has taken over (#160), a dismissible banner (`update-banner`, `role="status"`) says *A new version is ready. Reload to use it.* with a **Reload** button; the page never reloads by itself. While a sync is running in any tab the banner reads *It installs when syncing has finished.* with **Update now**. A tab opened without a controlling worker (first visit) gets no notice; a hard-reloaded tab activates a waiting version quietly (#325).

## Read-only notes banner

With the notes in the object store (`NOTEROOT_S3_NOTES`), a banner (`storage-banner`, `role="status"`, `aria-live="polite"`, hidden by default) appears when the server has switched notes to read-only because the store keeps failing. It says that notes are read-only, can still be read, that saving resumes by itself, and that text being edited stays in the editor. The banner text is set a moment after the banner is shown so screen readers announce it. When the store comes back and the banner clears, an open note with unsaved text is saved at once without another keystroke. A save refused with `storage_read_only` keeps the text and writes the scratchpad copy as for any failed save, and refreshes the status at once. The page polls `GET /api/v1/storage/status` every 60 s, every 10 s while read-only, and not at all when notes are not in the object store or the server has no such route. Done, `Esc` and `:wq` do not close the editor when the save fails (read-only storage, conflict, network): it stays open with the typed text. A Vim that has already quit still closes; its text is in the scratchpad copy. The second-pane (split) editor still closes after a failed save (its text goes to the draft pad), tracked in #301. Covered by `web/e2e/storage-readonly-banner.spec.js` (#282).

## Attachments

The editor toolbar has a **📎 Attach** menu (it only exists while editing and
works in both the plain and Vim editors):

- **Upload file…** — picks one or more files, uploads them and inserts the
  embed at the cursor (images become `![name](…)`, everything else
  `[name](…)`). Drag-and-drop and clipboard paste keep working as before.
  Pasting or dragging an image straight from a web page (rather than an
  OS file) carries only a generic placeholder name (`image`/`image.png`);
  the editor recovers the source's real filename from the page's `<img>`
  tag and uploads under that name instead.
- **Draw…** (#354) — a freehand drawing pad. Pen and eraser, seven colours,
  three line sizes, **Undo** and **Redo** (buttons, `Ctrl/⌘+Z`, with
  `Shift` for redo) and **Clear** (which Redo takes back). It works with a
  mouse, a finger or a pen (pointer events, `touch-action: none`, so the
  page does not scroll while drawing) and the sheet fits a phone screen
  (4:3, at most 800 px wide). **Insert** saves the picture as a PNG
  (`drawing-YYYYMMDD-HHMMSS.png`) through the normal upload and puts
  `![drawing-….png](/n/<notebook>/resources/<sha>)` at the cursor; an empty
  sheet is refused. No SVG is ever stored. A saved drawing is a plain image
  attachment: it cannot be re-opened in the pad yet. Covered by
  `web/e2e/drawing.spec.js`.
- **Record voice…** (#94) — records from the microphone into the note. The browser asks for
  the microphone only when you press **Record**. **Pause**, **Resume**, **Stop**, then listen in
  the preview; **Discard** throws it away, **Insert** uploads it and puts
  `[Voice recording 14:03](/n/<notebook>/resources/<sha>)` at the cursor (the reader shows an
  audio player). A recording stops by itself at 30 minutes or 25 MiB and is kept. Closing with an
  unsaved take asks first. Offline, nothing is queued: keep the dialog open (it saves when you are
  back) or press **Download**. The entry is hidden where the browser cannot record or the page is
  not https. **New note ▾ → Voice note** does the same into a new note named
  `Voice note YYYY-MM-DD HHmm` (editable): a heading and the link; if the name exists or the
  folder is locked the take stays open to retry. Covered by `web/e2e/voice.spec.js`.
 `http`, `https`, `mailto` or a
  relative path (`/n/…`, `../x.md`, `#anchor`). `javascript:`/`data:` URLs are
  rejected. The dialog previews the exact markdown as you type; spaces and
  parens in the target are percent-encoded, brackets in the label escaped.
- **Link to note…** — a picker over every note in the notebook. Type to
  filter; a full path, a path without `.md`, or a unique file name anywhere in
  the sidebar all resolve (several notes sharing a name do not). Inserts a
  wikilink `[[path]]` — or `[[path|label]]` when you give the link a label —
  so it resolves through the notebook's index like any other wiki link.

**Large files**: a file over 4 MiB is uploaded in 4 MiB pieces instead of in
one request, so a dropped connection costs the piece in flight rather than
the whole file. While it runs, the save-status line of the editor (or of the
split pane) shows *Uploading name… NN%*. A piece that fails is retried, up
to five times in a row with a growing pause, after asking the server how
much it already holds; while the app knows it is offline the upload waits
for the connection instead. If it still gives up — or the page is reloaded
mid-upload — pick the same file again and it continues from where the
server got to rather than from zero. Resuming that way needs a browser that
can hash the file (in practice an HTTPS or `localhost` address), and the
server keeps an unfinished upload for 48 hours. A refusal — too large, type
not allowed, quota full, corrupted in transit — ends the upload at once
with the server's message. This applies wherever a file is uploaded
(drop, paste, **Upload file…**, the manager, **Replace…**, note import);
the 50 MiB per-file limit is unchanged, and files sent directly to S3 are
not split.

**Playback**: links to uploaded video and audio render as HTML players
(`<video>`/`<audio>` with controls, plus a poster frame for video) instead of
plain links — the server adds them after sanitizing the note. Video is fixed
at 640×360 and shrinks with the reading column. Seeking works: resource
serving honours HTTP byte ranges (`Range` → `206`). Images already render as
resized thumbnails; links to other file types stay download links.

**PDF**: a link to an uploaded PDF renders as an embedded viewer frame wider
than the note content column (see Interface terminology, above) — a PDF
needs its own page width to stay legible, not the prose measure text wraps
to, so the frame breaks out through the panel's own right-hand inset to its
outer edge. It never breaks out to the left, so it never crosses the
gutter in read mode, in either panel of a split view. An "Open in new tab"
link always sits right below the frame, so the document stays reachable if
the frame itself ever fails to render (e.g. a browser or proxy that blocks
even same-origin framing). **Epub** links render as a small icon-and-name
row instead of an embed; there is no in-browser reader for them yet.

**PDF reader pane (#364).** Each PDF embed in the note panel has an **Open
beside note** button. It opens the document in a reader pane (`#pdf-pane`):
on a screen wider than 720 px the PDF sits to the right of the note, on a
phone it sits below it. The note stays readable and editable while the PDF is
open. The divider (`#pdf-divider`, `role="separator"`) is dragged with a
pointer or moved 5 % at a time with the arrow keys (left/right side by side,
up/down stacked); the PDF takes 20 % to 80 % of the area. The divider position
is remembered per browser, and so is the open document per notebook (its path,
not its name): it returns when the notebook is opened again and is open (a
locked or encrypted notebook brings it back after the unlock), until the ✕
closes it or you sign out. Locking a scope or the notebook closes the pane.
Home and End on the divider give the PDF its smallest and largest share. The second
pane and the reader share the room: opening one closes the other. Only the
notebook's own attachment URLs (`/n/<notebook>/resources/<sha>`) can be shown;
the frame carries no referrer, and the server serves a PDF as a passive
`application/pdf` (any other type is a download), so a document cannot run
script in the app. The same notebook rules apply as for any attachment
(protected and encrypted notebooks need their sign-in or password). Covered by
`web/e2e/pdf-pane.spec.js`. EPUB is a follow-up.

**Manager**: Settings → *Attachments* → **Open manager…** lists every
committed attachment as a scrollable, full-width row (not a fixed-width card
grid, so long filenames no longer get clipped), 50 rows per page. Each row
has, in order: a status icon, a thumbnail, name/mime/size/sha8, and its
action buttons (**Insert**, **Open**, **Copy URL**, **References**,
**Replace…**, **Delete**).

- **Pages**: only the current page's rows are built as DOM, so a vault with
  hundreds of committed attachments doesn't mean hundreds of thumbnails,
  action buttons and listeners rendered at once. **Prev** / **Page X of Y**
  / **Next** controls appear below the list once there's more than one
  page; nothing renders there at all when everything fits on one. The page
  resets to 1 whenever the search box or type filter changes, or when the
  manager is reopened. It's clamped back into range instead of reset if a
  filter or a row deletion leaves it past the new last page — so, for
  example, deleting a row near the end doesn't unexpectedly bounce you back
  to page 1.
- The **status icon** is a gray question-mark circle (not yet verified this session), a green
  check circle (verified against its recorded hash), a red cross circle (missing or corrupted), or
  a question-mark circle (the verify request itself failed — network or server error, not a
  statement about the file). Desktop gets a native tooltip; tapping a bad/`?`
  icon toggles an inline text line instead, since touch has no reliable
  hover.
- **Verify…**, next to *Open manager…*, re-hashes every committed attachment
  one at a time against the new `GET /n/{slug}/resources/{sha}/verify`
  endpoint (below), driving a real `done/total (pct%)` progress bar — not a
  simulated one — and ends with a summary toast. Results are cached in
  memory per sha for the rest of the page session (cleared on reload) and
  are what the status icons read; opening the manager alone does not verify
  anything.
- **References** expands an in-place panel listing every note that links to
  the attachment, each as its own link — nothing is truncated even past 50
  references. The panel itself scrolls (capped height) instead of growing,
  so one heavily-referenced attachment doesn't push the rest of the list
  off-screen. Clicking **References** again (now **Hide references**)
  collapses it.
- **Replace…** opens a file picker for any file type — the new file need
  not match the old one's type. It uploads the chosen file, looks up every
  note across the vault that links to the row's sha (the same lookup
  **References** shows), rewrites and saves each one to point at the new
  sha instead, and reloads the note if it's open in the main view or the
  split pane. The markdown embed syntax is rewritten to match the new file,
  so an image replaced by a non-image loses its `![…]` image marker (and
  vice versa) rather than becoming a broken embed; video and audio playback
  itself always follows the server's sniffed MIME at render time,
  independent of that marker. A note that was edited elsewhere since (its
  save conflicts, HTTP 412) is skipped rather than clobbered. The old
  attachment is only deleted once every referencing note was successfully
  rewritten — if any were skipped, the summary toast reports how many, and
  the old file is left in place, still linked from those notes. If the
  uploaded file hashes to the *same* sha as the attachment being replaced
  (e.g. re-uploading the original to repair a missing/corrupted blob), there
  is nothing to rewrite — the upload still happens, so a genuinely missing
  blob is restored, but the toast reports it as a no-op rather than a
  failure. This is the same vault-wide rewrite the broken-attachment
  recovery card below uses, so replacing from either entry point keeps every
  referencing note consistent.

Because the row list above is read from the upload journal, which records
one row per upload event (including a dedup hit — a re-upload of bytes
already stored, including one triggered by repairing a missing blob via
**Replace…**), a repeated upload of the same file could otherwise appear as
two rows for one attachment; the manager keeps only the newest row per sha
before rendering.

**Broken attachment recovery**: in a rendered note (the main reader or the
split pane), an `<img>` pointing at this notebook's own `/resources/{sha}`
storage that fails to load gets an inline recovery card in place of a dead
image icon, instead of silently failing, with two actions:

- **Open attachment manager** — opens the manager pre-filtered to that sha.
- **Replace…** — a file picker that uploads the chosen file as a new
  resource and repoints every note across the vault that links to the old
  sha at it, using the same vault-wide rewrite as the manager's own
  **Replace…** above (including the same identical-content no-op handling
  and conflict-skip behavior) — not just the one note showing the broken
  image. Resources are content-addressed, so there is no in-place replace
  at a fixed URL.

An image whose `src` is not one of this notebook's own resources (an
external URL, say) is left alone — no recovery card.

## Task-list checkboxes

Task-list items in a note (`- [ ] …` / `- [x] …`) render as real interactive
checkboxes in read mode. Clicking one immediately:

1. Fetches the note's raw markdown.
2. Toggles the nth `[ ]` / `[x]` pattern (positional — first checkbox is index 0).
3. Saves the result back with a conflict-safe `If-Match` header.

No editor required. The change appears in git history with your user identity.
If the save fails the checkbox reverts and a toast appears.

## Editor mode switch

A **Use Vim** / **Use plain text** button appears in the reading toolbar whenever
a note is open for editing. It swaps the live buffer between Vim (vim.wasm) and
the plain textarea without saving or losing content. If Vim is not yet enabled
in Settings → Editor, the button is disabled with a tooltip pointing there.

After Vim's `:w`, the save's header fix (the frontmatter `updated` line) no
longer restarts Vim at once (#287). `VimEditor.replaceWhenIdle`
(`web/lib/vim-editor.js`) waits until 1.5 s pass without keystrokes, reads the
live buffer and restarts Vim on it with only the fixed frontmatter block
swapped in. The block stays as typed if the frontmatter was edited since; the
restart is skipped if the buffer can't be read or a newer write came. Known
limit: the restart resets Vim's mode, cursor and undo history, and keys typed
during Vim's boot are lost.

In the plain editor an autosave or save never writes the header stamp
(`updated`, `id`, `created`) into the text box (#389): the file gets it, the
box keeps the header it had, so Undo and Redo only ever step through what was
typed (one Undo after an autosave removes the typed text, caret and scroll stay).
The next save stamps the header again from the note's known values. Changes to
the body that a save makes (table alignment, trailing spaces, a synced title)
are still written into the box. A note opened without a header keeps showing
none until it is reopened.

## Note history

**History** in the note bar opens the History window: the commits of the open
note, newest first, with the change each one made. A change shows up after the
next git flush. Restore this version and Done ask the server to flush at once,
so those changes show up right away; other saves (autosave, bulk operations)
still wait for the batching window of about 60 s. A commit's subject names the
action and path (`noteroot: write h.md`), with the user name before the action
when the notebook has sign-in.

- **Restore this version** puts the old text back by saving it as a **new**
  revision. History is append-only: the version you replaced stays in the list,
  so a restore can itself be undone by restoring the earlier entry.
- A restore is refused while the note is open in the editor ("Close the editor
  on this note first"); close the editor, then restore.
- A note or folder behind a closed content lock has no history until it is
  opened.

## Edit toolbar: Copy, Paste and Table

- **Copy** copies the selection, or the whole note when nothing is selected,
  and shows a toast. In Vim mode it copies the whole buffer (the button is
  disabled while the buffer is being read).
- **Paste** reads the system clipboard (`navigator.clipboard.read`, falling
  back to `readText`) and inserts at the cursor (or the Vim insert point). It
  decides like the paste event (`lib/paste.js` `decidePaste`, #286): images are
  uploaded and embedded, rich HTML is converted to Markdown, plain text is
  inserted as it is. The split pane paste uses the same decision. An empty
  clipboard shows *Clipboard is empty.*; denied clipboard access shows an
  error toast. Unlike the paste event, the button does not archive URLs via
  Karakeep. The browser may show its own clipboard-read prompt.
- **▦ Table** (visible while editing). In the plain editor it opens a menu
  with add row above/below, add column before/after, delete row, delete
  column and delete table, enabled only while the cursor is inside a pipe
  table, followed by **Edit table…**. The header row and the last column
  can't be deleted and no row can be added above the header; tables inside
  code fences or frontmatter are ignored. Each action is one undo step and the
  table is reformatted as on save. In Vim mode the menu has only
  **Edit table…**.
- **Edit table…** opens a grid dialog: edit cells, set each column's
  alignment, **+ Row** / **+ Column**, delete a row or column. It edits the
  table under the cursor, or asks which table when the note has several (Vim
  has no cursor access, so it always asks). **Apply** writes the formatted
  table back; in Vim the buffer is replaced, which restarts Vim on the note
  (cursor and undo history reset) and a toast says so. **Cancel** changes
  nothing.

## Plain-text editor: automatic formatting

Settings → *Editor* has a few toggles specific to the plain-text editor
(Vim mode is configured through the user's own vimrc instead):

- **Format pipe tables on save** (default on) and **Remove trailing spaces on
  save** (default off — two trailing spaces are a Markdown hard line break,
  so this isn't safe to force on) both run once, on save, the same way the
  frontmatter `updated` stamp does; the visible buffer is corrected in place.
- **Backspace removes a whole indent** (default on): when the cursor sits
  right after a run of spaces inserted by Tab, at a tab-stop column, Backspace
  removes the whole run instead of one space. Has no effect when Tab key is
  set to "Moves focus" or "Inserts a tab".
- **Markers** (default off, plain-text editor only — Vim's canvas can't be
  styled this way): an **End-of-line marker** and a **Space marker**, each
  with its own toggle, draw a light, user-changeable character and color
  over line endings and/or spaces. Either can be on without the other.
  Purely visual; never changes the note's text.

## Plugins

Plugins are internal extensions of the app, geared toward the front end; a
plugin may or may not use an integration with an external service.
**Integrations** (S3, Slink, Karakeep, webhooks) are a different thing: they
connect noteroot to external services and are configured on the server — see
Settings → Integrations and [Plugins vs
integrations](architecture.md#plugins-vs-integrations). A *widget* is not a
separate concept: Calendar and Pomodoro are plugins that happen to show a
floating widget.

To write a new front-end plugin, see [Writing a front-end plugin](writing-a-plugin.md).
The in-app help (the ? button) has a **Plugins & integrations** section that
says the same in short.

Settings → Extensions → **Plugins** lists the two kinds of plugin there are
today under two subheadings: **Front-end plugins** (browser-side) and
**Server-side (Lua) plugins**. Its intro text says plugins extend noteroot from
the inside and points at Settings → Integrations for connections to external
services (Karakeep, Slink, S3, webhooks).

### Front-end plugins

Browser-side, optional extensions shipped with noteroot (not part of the core UI, which includes the status bar, sidebar sections and note panel). Enabled per notebook (state is browser-local). Takes effect immediately.

| Plugin | What it does |
|---|---|
| **HTML renderer** | Replaces ` ```html ` fenced blocks in read mode with sandboxed `<iframe>` previews. A "Show source / Show rendered" toggle appears below each frame. The iframe uses `sandbox="allow-scripts"` — no parent-page access. |
| **Calendar** | Adds a 📅 button to the top bar that opens a floating draggable monthly calendar. Navigate months with ‹/›; *Today* jumps back. Drag by the title bar. |
| **Pomodoro timer** | Adds a stopwatch button to the top bar that opens a floating timer in three rows: the phase buttons *Work / Short / Long* across the top, the countdown (SVG ring) in the middle, *Start / Reset* underneath (Start toggles Pause/Resume). Phases default to 25 / 5 / 15 min and completed pomodoros are counted for the session. Drag by the title bar. The ⚙ button opens the settings panel with the phase lengths (whole minutes, 1–180 per phase) and the notifications: **Sound** (off by default) and **Flash widget** (on by default — blinks the widget window for ~3 s when a phase ends). Everything is saved to your plugin preferences the moment you change it (see below). Changing the length of the phase on screen re-arms the countdown if it has not started, or re-scales it (never longer than the new length) if it is already running. Hiding the widget never stops the countdown: the host-built stopwatch button (`host.setRunning`, #322) then carries a running indicator (pulsing accent dot, hover text *running*). If a phase ends while the widget is hidden and flashing is enabled, a small **⏰ Time is up** dialog appears instead (OK, or Esc, dismisses it); with flashing off you only get the beep. |

### Server-side (Lua) plugins

Server-side. Lists every server-side (Lua) plugin found in `.notebook/plugins/` for the current notebook,
with a status badge: *loaded*, *error* (the plugin has a problem; shown as
`Error: <problem>`) or *disabled* (not loaded, no problem). A broken plugin
that has no name is listed as *(unnamed plugin)*. These plugins can publish status panels to the
status strip at the foot of the window. **Reload server-side plugins** rescans the
directory on-the-fly — no server restart needed after editing a plugin.

A server-side plugin cannot enter a password, so it sees only the notes that no
content lock covers. A note, folder or notebook you have locked is invisible to
plugins even while you have it unlocked: a plugin reading it gets "not found" and
a plugin writing into it gets an error. This is intended; it keeps locked text
out of what a plugin produces. Unlocking does not change it; only removing the
lock does.

Exports and imports honour locks too: an export leaves out the notes behind a
lock you have not opened and says how many ("N notes behind a closed lock were
left out"; the git history is also left out while any lock is closed), and an
import refuses entries that would land under one. When the server cannot read the
lock list (a damaged state database) imports, folder moves and deletes answer
"lock state unavailable" and nothing is changed.

## Startpage

Settings → *Startpage* names any note in the current notebook to act as its
start page. It opens automatically:

- on startup,
- after switching notebooks, and
- whenever you press **Esc** to leave a note.

so its wikilinks work as a dashboard. The section offers **Set to current
note** (adopts whatever you are reading), a free-text path field
(`Home.md`, `dash/start.md`; it reads `_blank` while unset), and **Clear** to return to the usual
"Nothing open" screen. Esc while already on the startpage does nothing.
A path whose file no longer exists falls back to the empty state. Stored
per notebook in the browser (`nr.homepage`).

## Settings

The ⚙ button opens the Settings dialog. Its left-hand nav (a scrolling row on
phones) groups the sections under six non-clickable headings, and the dialog
body lists the sections in the same order (#145):

| Group | Sections |
|---|---|
| Interface | Appearance, Localization, Sidebar, Top bar, Status bar, Startpage |
| Writing | Editor, Shortcuts, Templates, Daily notes, Attachments |
| Notebook | Data, Trash, Offline |
| Security | Lock, Encryption |
| Extensions | Integrations (external services, server-configured), Plugins (internal extensions) |
| System | Server, About |

The headings are labels only; each section keeps its name, `set-*` id and
contents.

### Encryption

Settings → *Encryption* (`#set-encryption`) enables, locks, unlocks and
decrypts a notebook's encryption at rest (#93); an info line shows the state.
With the S3 notes opt-in and visible note names (encryption status
`keysVisible: true`, #269) a warning (`encryption-keys-warning`, a polite live
region: `role="note"`, `aria-live="polite"`, `aria-label`) is shown. Plain
notebook: names, folder structure and sizes are object keys readable by whoever
operates the bucket; encrypting hides the names and folders, approximate sizes
stay visible. Encrypted notebook with plain names: use *Hide file names* to
hide names and folders (when locked: unlock first).

Choosing a locked encrypted notebook in the notebook dropdown opens the *Unlock
encrypted notebook* dialog at once, every time you choose it (also after you
cancelled it before). Its message is written as short lines, one sentence each
("This notebook is encrypted on the server." / "Enter its password to open it.",
and "Wrong password." / "Try again." after a wrong try). Any dialog message that
contains line breaks is shown the same way, one line per paragraph.

- **Cancel run** (#278) appears while a conversion is going. It stops the run
  (the job text then reads "canceled. Resume to finish."); the pending marker
  stays, so *Resume* finishes it later, and writes are allowed again in the
  meantime. While a run waits for the object store the job text reads "paused:
  waiting for the storage to come back".
- **Hide file names…** (#218) converts a notebook that was encrypted before
  the opaque layout, so its note names are still visible on disk. The button
  appears only when encryption is enabled, no conversion is pending and the
  status reports `namesHidden: false`. Until the conversion is done the info
  line says "File names are still visible on the server." The dialog shows
  the estimate, asks for confirmation and for the notebook password (always
  required; wrong passwords are rejected and repeated attempts throttled like
  unlock), then runs the same background job as enabling, with live progress.
  Writes are paused while it runs; an interrupted run is finished with
  the ordinary resume of an interrupted conversion. The notebook's git history so far is archived encrypted as
  `.notebook/history/pre-opaque-layout.bundle` and restored on decrypt.

### Integrations

Settings → *Integrations* (`#set-integrations`) reports on the external
services noteroot is connected to. Its intro says integrations are
connections to external services, configured on the server, and are not
plugins (extensions of noteroot itself are under Plugins); no row in this
section is labelled as a plugin. See [Plugins vs
integrations](architecture.md#plugins-vs-integrations) for how these differ
from plugins.

- **Status**: S3 / MinIO, Slink and Karakeep each show *Configured* or *Not
  configured*, re-checked every time Settings opens.
- **Status badge**: only a configured service gets a badge: *Checking…*
  first, then *Enabled* (green) or *Disabled: <reason>* (red; the state is
  also spelled out in text, not conveyed by colour alone). A service that is
  not configured shows just the text *Not configured*: no badge and no
  connection check. A configured service is probed with the existing
  `GET /api/v1/integrations/{s3,slink,karakeep}/test` endpoint, once at app
  start and again each time Settings opens or *Test connection* is pressed:
  ok gives *Enabled*; an error, HTTP failure or network failure gives
  *Disabled* with the server's redacted reason. The last result is remembered
  per service. The logic is `probeIntegration` in `web/lib/services.js`; each
  check logs `[integrations] check` (`{name, state, ms}`) to the console at
  debug level, never any secret.
- **Disabled integrations (#197)**: a configured service whose last check
  failed is treated as disabled until a check succeeds. A check that has not
  finished yet never blocks anything.
  - Slink image uploads (editor and split editor) fall back to the notebook's
    own resource storage and show an error toast, "Slink is disabled
    (<reason>): Slink upload is unavailable."
  - Karakeep URL archiving on paste is skipped with the same kind of toast,
    and the "Archive this page via Karakeep" checkbox in *New note from URL*
    is not offered.
  - In Settings the *Use Slink…* and *Use Karakeep…* toggles and the
    *Bookmarks…* button are disabled, with the reason as hover title.
  - Each blocked use logs `[integrations] blocked` (`{name, feature,
    reason}`) to the console at info level, never any secret.
  - Re-running *Test connection* updates the badge and re-enables the
    features without a reload; any successful check re-enables them.
  - S3 is display-only: S3 being disabled does not change storage behaviour
    (open question on #193).
- **Test connection**: one button per service, enabled only when that service
  is configured. It shows *Testing…*, then *✓ Connected* or *✗ Failed*, with a
  toast carrying the error on failure.
- **Use Slink for image uploads**: when Slink is configured, pasted, dropped
  or attached images upload to Slink and embed its link instead of using the
  notebook's own storage.
- **Archive pasted URLs with Karakeep**: when Karakeep is configured, pasting
  a plain URL archives it and adds an "(archived)" link beside it.
- **Bookmarks…**: opens the Karakeep bookmarks manager. It works with
  archiving turned off (it lists what is already archived in notes) but is
  disabled when Karakeep is not configured.

Nothing is configured here. S3, Slink and Karakeep are set by server
environment variables (`NOTEROOT_S3_*`, `NOTEROOT_SLINK_URL`/`_KEY`,
`NOTEROOT_KARAKEEP_URL`/`_KEY`) and a change needs a server restart. Webhooks
are file-configured (`.notebook/integrations/` and `.notebook/hooks/`) and are
not shown or editable in the UI (`web/index.html` has no webhook controls).

Settings → Integrations also has an *S3 capabilities* row (#236): a text list of what works or is missing (with the reason) and the probe time, a *Probe again* button (`POST /api/v1/integrations/s3/probe`) and a polite live region that announces the result (the live region only, no toast). Without S3 it reads *Not probed yet* and the button is disabled.

### Top bar customization

Settings → *Top bar* (`#set-topbar`, rendered by `renderTopbarSettings` in
`lib/topbar-settings.js`, #167) is a flat list (no groups) of only the configurable items (#172): the Theme
button, the Help (?) button, and the 📅 Calendar / 🍅 Pomodoro buttons while
their plugin is enabled. Each row has its icon, name, a visibility checkbox
and ↑/↓ buttons. Rows can be reordered by drag-and-drop, or from the keyboard
with `Alt+ArrowUp` / `Alt+ArrowDown` on a focused row. **Reset to default**
restores the stock order and visibility. Every change is saved at once to
`nr.topbarLayout` (see below), applied live to the header via the
`nr:topbar-layout` window event, and the list re-renders. The layout is
per-device.

All other top bar controls are fixed and not listed: sidebar toggle,
connectivity dot, name/version, notebook dropdown, notebook lock, search, note
options, split pane, note panel and the settings gear (so there is no longer a
"Settings cannot be hidden" special case). Layouts saved earlier that mention
now-fixed items are ignored for those items.

The Calendar and Pomodoro buttons (#168) are mounted by their front-end plugins only
while enabled, so they are listed here only then (`isAvailable`; unlisted items
keep their saved position). A plugin button hidden here stays hidden
everywhere while the plugin keeps running. Enabling or disabling a plugin
(`syncPlugins()` in `app.js`) re-applies the layout and refreshes this list.

On phones (≤ 720 px) all the right-aligned icons (note options, note panel,
theme, help, settings, plugin buttons) collapse into one ⋮ **More** button
(`#morebtn`, `lib/topbar-menu.js`). Its dropdown lists the currently visible
icons with icon and name (hidden items are not listed; split pane is not
offered); choosing one activates it. Plugin entries come from the plugin
registry, so the menu lists only plugins that are enabled and not hidden in
Settings → Top bar (Calendar and Pomodoro today). This replaces the Plugins-only 🧩 menu
(`#pluginsbtn`) of #168.

## Appearance and layout

- **Theme**: the header button cycles *auto → light → dark → auto*; settings
  has the same three choices (a stored legacy `solarized-*` value falls back
  to *auto*). *Auto* follows the OS (or a theme plugin); an explicit choice
  overrides both.
- **Show icon labels** (Settings → Appearance, #400): on by default. Off
  hides the text beside or under icons (phone dock, Edit, Copy, History,
  Reload, Scroll, Undo, Redo, Attach, Table); icons stay, the names stay as
  accessible names and tooltips, and menus keep their text. Per device, stored
  in the browser only. The chrome is compact: top bar 39 px (41 on a phone),
  tree tools 39 px (51), phone dock 45 px (41 without labels); on a phone
  every control keeps at least a 40 px touch target.
- **Sidebar placement** (settings): left, right, or hidden. ☰ hides the sidebar and
  brings it back on the side it was on.
- **Phones (≤ 720 px)**: the sidebar is a slide-in drawer (from the side chosen in
  settings) opened with ☰. It covers the full viewport width (#296), so there
  is no outside area to tap: close it with ☰, **Esc**, or by opening a note.
  The app opens on the note list. The status bar drops characters,
  paragraphs and reading time. Row actions (⋯) are always visible on touch.
  Also on phones (#83):
  - The top-bar search box becomes a 🔍 button that opens a search dialog
    (`#search-popup`). Results update as you type (debounced); choosing one
    opens the note and closes the dialog, as do **Esc** and **✕**.
  - Split view is unavailable: the ◫ button is hidden, **Open in split pane**
    is missing from the note menu, the split shortcut does nothing, and an
    open split closes when the window narrows to phone width.
  - The notebook picker moves from the top bar into the top of the sidebar
    drawer (`#sidebar-notebook`), and returns to the top bar on wider windows.
  - The drawer also has a live search box (`#sidebar-q`) right below the
    notebook picker (#146). Results (`#sidebar-results`) update as you type
    (debounced, same search endpoint as the dialog); choosing a hit opens the
    note and closes the drawer. The top-bar 🔍 button and its dialog still
    work. The box is hidden on wider windows.
  - The note path in the read-mode action bar is visually hidden but stays
    available to screen readers (#297).
  - The notebook selector and the new-note and download carets share one size
    token, `--dropdown-size` (#298): at least 44×44 px on phones and touch
    (coarse pointer) devices, at least 28 px high on desktop.
  - The in-app help states that split view is desktop-only (#147).
  - On an open note the note bar shows **Copy**, **Reload** and **Edit** as
    icon-only buttons in one row (#403); **History** and **Scroll** fold into
    the **⋯** dropdown (`#noteactionsbtn`), which opens in the middle of the
    screen. On wider windows all of them are separate buttons with labels.
  - **One view at a time** ([ADR 0011](adr/0011-phone-sheet-dock.md)). The
    drawer and the note panel each show a single view and switch between
    them on a bottom tab bar (the dock: 56 px tabs with icon and label, an
    accent bar on the selected tab, clear of the home-indicator area).
    - **Drawer:** *Notes* is the main view and takes the whole sheet: pins,
      the multi-select bar, tree tools and the notebook tree. *Daily*, *Tags*,
      *Collections* and *Trash* are the other tabs, each a full view.
    - **Note panel** (full width on phones): *Contents* (table of contents,
      main view), *Links* (outgoing links and backlinks), *Tags* and *Info*
      (source and frontmatter).
    - A tab is shown only while its section has something to show and is not
      switched off in Settings → Sidebar ([Hiding sections](#hiding-sections));
      with fewer than two views the bar is hidden. If the open view
      disappears, the first available one is shown.
    - The tabs form a tab list: **←**/**→** move between tabs (wrapping),
      **Home**/**End** jump to the first/last.
    - The fold toggles of Daily, Tags, Collections and Trash are ignored on
      phones (a view is always shown open); the saved state applies again on
      wider windows. A sheet opens on its main view after a reload.

## Offline mode

What you have already read stays readable without a connection, and an
opened note can be **edited offline** (#151): the edit is saved on this device
and queued, and sent to the server when you are back online (#153). You can
also **create, rename, move and delete** notes and folders offline (#152):
those changes are queued the same way and sent in order.

- **What is kept**: the app itself, the notebook list and — every time you
  open them while online — a note, its notebook's folder tree, tags and folder
  icons/colors, and the resized images and video posters the note shows.
  Never an attachment's original file, and never search, history, the trash
  list, exports or backups: those need a connection. While the server is
  reachable a saved copy is never shown in place of the live note; it is only
  the fallback once the network fails. Code highlighting and Mermaid
  diagrams are served by noteroot itself (vendored, no CDN) and are part of the
  saved app, so they work offline after one online visit. This includes the very first note you ever open in a fresh
  browser (#125, reopened): that first page load can't yet be handled by the
  service worker it just registered, so the app saves that one itself
  instead of relying on the worker — you don't need to reload or reopen a
  note a second time for it to count as cached.
- **Notes that are not listed offline.** Notes behind a content lock and notes
  of an encrypted notebook are never kept on the device, so the offline
  sidebar leaves them out. A short line under the note list says so while you
  are offline (#341); it never names the hidden notes.
- **Encrypted notebooks.** Enabling or locking encryption at rest (Settings
  → Encryption, #93) purges the notebook's offline copies; while the notebook
  is unlocked, notes you open are still cached for reading like any others,
  but an encrypted notebook is never kept in the browser's local note store
  (see *Local copies and unsynced changes* below). File names and the
  tree are hidden on disk (notes are stored under random ids; notebooks
  encrypted before this release keep plain names until you convert them, see
  [Encryption](#encryption)); git history from before encryption (and, after a
  conversion, from before names were hidden) is kept as encrypted archives and
  restored when you decrypt.
  While locked, attachments and thumbnails answer "locked" and search is
  unavailable until you unlock (the search index is rebuilt in memory then).
- **Locked content is never kept.** A note behind a content lock — its own,
  its folder's or the notebook's — is not saved for offline reading even
  while you have it unlocked, and setting or re-engaging a lock discards the
  copies that notebook already had. A notebook or folder you have unlocked
  has no offline folder tree either, since the tree would list what the lock
  hides.
- **Local copies and unsynced changes (#158).** Besides the read cache, the
  browser keeps a local note store for offline editing (ADR 0009). A locked
  or encrypted notebook (and a note or folder behind a content lock) is
  **never stored there** and cannot be edited offline: the edit is refused with
  an explanation. Signing out, locking or re-locking, enabling or locking
  encryption, and deleting a notebook clear its local copies. If that would
  discard changes that have not reached the server yet, you are first asked
  in a **Unsynced offline changes** dialog that lists them (unsaved note
  copies, queued changes, unresolved conflicts); **Cancel** stops the action,
  **Discard them** goes ahead. The copies are removed only after the server
  accepted the action, so a refused lock or a failed sign-out keeps them.
  Signing out clears a shared browser at once; an expired session (seen online,
  in login mode) removes the read copies of the notes too, but keeps what you
  wrote and has not synced yet. See the [threat model](threat-model.md).
- **While offline** the top bar shows an offline notice: **Offline: changes
  will sync** in a notebook whose changes are kept on this device, **Offline:
  read-only** in one that is locked, encrypted or not checked yet (#155). 📅 *Today's note* and the
  split pane's **Edit** are disabled; **+** (new note) and its ▾ menu work. **Edit** stays on for a note of a
  notebook that is not locked or encrypted and that this browser has checked
  while online (otherwise it explains why not). Saving (autosave, **Done**,
  **Save**) shows **Saved on this device, will sync when online**; that is not
  an error and not a conflict. Further saves of the same note keep one queued
  update with your latest text, still guarded by the version you started from.
  Reopening the note offline shows your unsynced text, not the older cached
  copy. There is no markdown renderer in the browser, so it appears as source
  text under the banner **Showing your unsynced edit**; the formatted view is
  back once the edit has synced (the open note reloads by itself after the
  replay, no click needed). A note you only read before (or cached with
  **Cache all notes for offline**) also opens offline from the copy kept on
  this device, as source under **Showing the copy of this note kept on this
  device**, and Edit starts from it. The sidebar's folders, notes and tags are
  drawn from what was last seen online, with your queued changes on top, and
  the search box looks through the kept notes only, saying **offline: cached
  notes only** above the results (title and text match, no ranking). Settings →
  Offline counts these copies in **Cached size**; **Clear cache** removes the
  clean ones, and asks before it removes changes that have not synced (Cancel
  keeps them). Locked and encrypted notebooks keep nothing, and
  neither do locked or excluded folders and notes: they are not listed in the
  offline sidebar and not found by the offline search. Copies kept by another
  account on this browser are not read. Everything else that writes — restore,
  locking and unlocking, import, settings, tokens, plugins, notebook
  create/rename/delete — is refused with *"You're offline —
  notebooks are read-only until you're back online."* A locked or encrypted
  notebook is never kept or queued: the edit is refused with an explanation.
  A save that fails with a network error although the app thought it was
  online is queued the same way. Everything comes back by itself when the
  connection does.
- **Creating, renaming, moving and deleting offline (#152).** New notes and
  folders, renames, moves and deletes of notes and
  folders are saved on this device and queued, in a notebook that is not locked
  or encrypted and that this browser has checked while online. The sidebar
  shows the result at once: a new item appears, a renamed or moved one is at
  its new place, a deleted one is gone. An item that exists on this device only
  (new, renamed or moved) is shown in *italics* with a small dot, and its
  tooltip says **Not synced yet. It is saved on this device and will sync when
  you are back online.** Screen readers hear the same as "(not synced yet)"
  after the title. Some changes are refused with an explanation instead
  of being queued: a name that is already taken; moving a folder into itself;
  renaming, moving or deleting a folder while notes in it still have changes
  that are not synced (reconnect so they sync, then try again); changing an
  item that is being sent right now or needs attention (try again in a moment);
  and **deleting a note this browser has never opened while online**, because
  the delete could remove a newer version made elsewhere (open it once while
  online, or delete it when you are back online). Creating a note and deleting
  it again before reconnecting cancels both, and renaming a new note just
  gives it the new name.
- **Back online (#153).** Edits saved on this device are sent by themselves,
  oldest first, as soon as the app can reach the server again (also when the
  page is opened with edits still waiting). Nothing is removed from the queue
  until the server has accepted it, a failed send is tried again after a
  growing pause, and with several tabs open only one of them sends. Once an
  edit has gone through, the note shows its formatted view again. If your
  session has expired, sending stops and the edits stay queued; sign in again
  (or return to the tab after signing in elsewhere) and sending continues from
  the first edit not yet sent. A note that was changed elsewhere in the
  meantime is not overwritten: its queued edit is kept aside, kept as a
  conflict copy (`<name> (conflict YYYY-MM-DD).md`) next to the current note
  and listed as an unresolved conflict until you resolve it (see *Sync status,
  pending changes and conflicts* below); your other edits still
  go through. Structure changes follow the same rule: a new folder is created
  before the notes made in it, and a folder that cannot be created keeps what is
  inside it waiting. A new note whose name the server already has (made
  elsewhere meanwhile) never overwrites it; yours is saved as a conflict copy.
  A note you deleted offline that was changed elsewhere in the meantime is **not
  deleted**: it stays, and an unresolved conflict offers *delete anyway* or
  *keep* (see below). A rename or move whose target now exists,
  or whose source is gone, is shown as failed and needs attention. Once
  everything is sent, the tree is refreshed from the server.
- **Sync status, pending changes and conflicts (#155).** A sync indicator
  sits in the top bar next to the connectivity dot. It shows just the
  ⟳ icon when everything is synced, and otherwise one of: **N pending**
  (also offline), **Syncing…**, **N failed**, **N conflicts**, **Sign in to
  sync** (with a **Sign in** button next to it), **Other account** (unsynced
  changes of another account are stored here and are not sent), **Sync
  paused**, or **Offline**. Failures outrank conflicts, which outrank
  pending. Its tooltip and accessible name spell the state out, and changes
  are announced politely to screen readers (counts and states only, never note
  names or text). Click it to open **Pending changes**:
  - Each queued change shows its type (*Edit*, *New note*, *Rename*, *Move*,
    *Delete*, and the folder forms), the note, its age, its state and, when
    it needs attention, why. **Retry** sends it again now; **Discard** asks
    first and, for an edit or a new note, has **Keep my text as a new note**
    ticked by default (saved as `<name> (conflict YYYY-MM-DD).md`; if that
    cannot be saved nothing is discarded). Discarding an edit also drops the
    note's other queued edits and its local copy. A change being sent right
    now cannot be discarded. **Sync now** replays at once. While the account
    is not confirmed the text is not offered for keeping, and in *Other
    account* that account's changes and conflicts are not listed.
  - Each unresolved conflict has **Review**, which opens a dialog with the
    server's version and your local version side by side (stacked on a phone),
    read-only. Actions: **Keep both** (the default: nothing changes, both
    versions stay), **Use local** (your text replaces the server note; asks
    first), **Use remote** (asks first, with an option to keep your text as a
    new note instead of the trash), **Dismiss** (clears the entry), and
    **Close**. For a note you deleted that changed on the server, only the
    server side is shown, with **Keep note** and **Delete anyway** (asks
    first; the note goes to the trash). If the server note changed again in
    the meantime the action is refused and the dialog reopens with the newest
    text.
  - Escape or the backdrop closes the list; Tab stays inside it, and focus
    returns to the indicator.
- Unlike that badge, which only appears once you're offline, a small
  **connectivity dot** just left of the *noteroot* title in the top bar is
  always visible: green while online, red once the browser/service worker
  says otherwise.
- Each note's row in the sidebar tree (not folders) carries its own small
  **cache-status dot** to the left of its title, showing whether *this
  note* has a usable offline copy and whether it's current: green
  **fresh** (cached, and at least as new as the server's copy), yellow
  **stale** (cached, but the note has changed on the server since — e.g.
  edited in another browser or by someone else — since it was last opened
  here), or grey **uncached** (never opened in this browser, or the offline
  cache was cleared). It updates after the tree loads, after a notebook
  switch, after you open a note (which just cached it), and after *Clear
  cache* below. This is the same fresh/stale/missing-style convention as
  the attachment manager's own status icons (see Attachments → Manager,
  above), though the two track unrelated things: this dot is about whether
  *this browser* has a current offline copy of the note, not about the
  attachment's integrity on the server. Daily Notes entries carry the same
  dot with the same tooltips, and it updates when notes get cached.
- **Cache all notes for offline** — the `/ root` row's ⋯ button or
  right-click menu. It fetches every note's rendered view and source, three
  at a time, so the service worker keeps a copy of each and the dots turn
  green. Progress and result toasts report how it went. While it runs the
  menu item reads *Stop caching (n of N)*; only one job runs at a time, and
  stopping keeps what was already cached. The item is disabled, with the
  reason shown, while offline or when the notebook is locked (content lock,
  or encrypted and locked). Notes that cannot be read (locked or removed)
  are counted in the result toast but do not stop the job. It stops by
  itself if the connection drops or you switch notebook. It is safe to
  re-run — that refreshes the copies. The resulting size shows under
  Settings → Offline.
- **Install app** (#292, #293): needs HTTPS or `localhost`.
  - **Desktop Chrome/Edge**: Settings → *Offline* → **Install…** (shown only
    when the browser offers installation), or the browser's own install icon
    in the address bar.
  - **Android Chrome**: the same **Install…** button, or the browser menu →
    *Install app*.
  - **iOS Safari**: Share → *Add to Home Screen*. Safari never offers the
    button, so the app shows a hint saying so; **Dismiss** is remembered in
    `localStorage` (`noteroot.installHintDismissed`). iOS also needs HTTPS or
    `localhost` for the service worker.
  - Nothing is offered when the app already runs standalone, minimal-ui or
    fullscreen. Offline, an installed app opened on a route the cache lacks
    shows the cached shell.
- Offline editing, replay, conflicts and their resolution are described
  above ([ADR 0009](adr/0009-offline-editing-and-sync.md), epic #148).
- A note you never opened in this browser shows a **You're offline** screen
  rather than an error. An image that was never loaded shows a *Not available
  offline* placeholder instead of the broken-attachment recovery card (above),
  and opening an image full-size falls back to its saved thumbnail.
- **⟳ Reload**, in the bar above an open note, fetches the note from the
  server again and refreshes its saved copy. The service worker's write to
  that copy is guaranteed to have already landed by the time the reload's
  own fetch resolves on screen (#125), so the sidebar's cache-status dot
  above never has to race it.
- **Settings → *Offline*** shows the total size of everything saved —
  **Cached size**, next to **Clear cache** — and updates it right after
  Clear cache runs. Best-effort like the rest of this page: a cache entry
  missing size information is sized by reading its body, and any Cache
  Storage error reads as `0 B` rather than showing an error.
- **Settings → *Offline* → Clear cache** deletes every saved note and image
  copy from this browser. The app itself stays available offline. Changes
  that have not synced yet are kept unless you confirm the dialog that lists
  them.
- **Images offline** (#157, [ADR 0013](adr/0013-offline-image-uploads.md)): paste or
  drop a PNG, JPEG, GIF, WebP or AVIF image into the editor while offline. It is
  kept on this device (sealed like the rest of the offline data), the note gets
  `![name](nr-upload:...)` where it goes and the save state says "Image saved on
  this device, will upload when online". When the connection is back the image is
  uploaded first (a cut upload resumes where the server stopped; an image the
  server already has is not sent again), the placeholder becomes the real link (in the plain editor and in
  Vim mode) and then the note is sent; while an image is still waiting, saving the
  note online keeps the text on the device instead of sending the placeholder, and
  it goes up right after the image. Text that merely quotes `nr-upload:` followed by
  64 hex digits, with no image behind it, is ordinary text. At most 10 MiB per image and 50 MiB waiting on the device;
  other file types, SVG and the split pane are not accepted offline, and neither is
  anything in a locked, encrypted or unchecked notebook. If the browser has no room
  you are told and the note is not changed. Settings → Offline counts the queued
  images and *Clear cache* asks before it removes them. The browser's file name is
  kept (a pasted screenshot is `image.png`), and EXIF data such as GPS position is
  not removed from a photo, as for an online upload. In the *Pending changes* list
  an image row shows its name, size and progress. If the server refuses it (too
  large, type not allowed, storage quota full, notebook locked) the row says why
  with **Retry** and **Discard**; the placeholder stays in the note and the note's
  own edit waits ("Waiting for image upload") so nothing is lost. **Discard** turns
  the placeholder into the plain text `[image not uploaded: name]`.
- **Not supported offline:** uploading other attachments (they wait until you are
  back online), search over notes you have not opened (offline search covers
  the kept notes only), and anything in a locked or encrypted notebook.

Connectivity is read from the browser's own online/offline signal, corrected
both ways by reads (a note served from its saved copy switches the app to
offline, and any read the server answers switches it back), and by a small
heartbeat that pings the server every 30 seconds on its own (paused while the
tab is in the background, with one ping as soon as you return to it) — so the dot and
badge above also catch a dead or recovered connection between note reads,
e.g. the network interface staying up while the server itself isn't
answering. Offline reading needs a browser that runs
service workers — in practice an HTTPS (or `localhost`) address.

## Stored in the browser

| Key | Content |
|---|---|
| `nr.theme` | `auto` / `light` / `dark` |
| `nr.treePlacement`, `nr.treeLast` | `left` / `right` / `hidden`, and the last visible side |
| `nr.treeCollapsed` | `{notebook: [collapsed folders]}` |
| `nr.topbarLayout` | `{order: [item ids], hidden: [item ids]}` — per-device top bar item order and visibility (#82). Applied to the top bar by `applyTopbarLayout` in `lib/topbar.js` (#166): registry items are reordered within the `header.topbar` slots (spacers/separators stay put) and hidden items get the `topbar-hidden` class (`display:none !important`), so handlers and keyboard shortcuts still work. Applied at boot, after every `syncPhoneLayout()`, and on the `nr:topbar-layout` window event (dispatched by Settings → Top bar, #167). No saved layout leaves the top bar unchanged; nodes outside the header (phone-view notebook picker) are untouched; plugin buttons (calendar/pomodoro, #168) are built and removed by the host from `topbarItem` (#322) and only exist while their plugin is enabled. Unknown/duplicate ids are dropped (ids of a plugin that is only unregistered are kept; ids of a plugin that is gone for good are pruned on the next save from Settings → Top bar once the plugins have loaded, #321, see [Writing a front-end plugin](writing-a-plugin.md)), new items slot in after their default predecessor, and a corrupt value falls back to the default. Only the configurable items (theme, help, calendar and pomodoro buttons) are kept; ids of now-fixed items in an older saved layout are ignored (#172) |
| `nr.homepage` | `{notebook: note path}` — the start page, if any |
| `nr.scratchMinWords` | word count (`0` = Never, default; 25/50/100/200/500) at which a scratchpad auto-opens *Save as a note* (#189) |
| `nr.editorPref`, `nr.vimMode` | editor preference and the Vim circuit breaker |
| `noteroot_uiplugins_<slug>` | per-notebook front-end plugin enabled state (`{html-renderer: true, …}`) |
| `noteroot_uipluginprefs` | per-user front-end plugin preferences, e.g. `{"pomodoro":{"work":50,"short":10,"long":15,"sound":true,"flash":false}}` — not tied to a notebook, so a duration or notification you set applies everywhere and survives a restart |
| `noteroot_upload_<slug>_<sha>` | id of an unfinished chunked upload of the file with that SHA-256 (see Attachments → Large files), so picking the file again resumes it; removed once the file is stored. Not a preference: never exported, imported or reset |
| `nr.trashRetention` | **server-side**: notebook‑level auto‑delete after N days (default 30) or never; stored in `notebook.toml`, not in localStorage |
| `nr.sidebarHidden` | copy of the sidebar sections you hid (#277), kept only to avoid a flash at load; the truth is server-side per user (`user-prefs.json`) |
| `nr.collectionsCollapsed` | fold state of the sidebar Collections section |
| `nr.trashCollapsed` | fold state of the sidebar Trash section |
| `nr.trashSortBy`, `nr.trashSortDir` | Trash section sort field (`title` / `expires`) and direction (`asc` / `desc`); defaults to title, ascending |

Settings → *Data* can **Export preferences** (a dated `.json` snapshot of the
keys above plus the editor/status/font choices) and **Import preferences…**
back into any browser. Only allowlisted preference keys are ever written:
drafts (`nr.pad.*`), sessionStorage and unknown keys in the file are counted
as skipped and ignored. **Reset preferences** still only clears the listed
keys in the current browser.

Unsaved drafts (`nr.pad.*`) are sealed with the browser's device key since 0.7.0, like the offline store: the
text is not readable in `localStorage` (the note name in the key is). The offline copies (see Offline mode, above) are not `localStorage` keys: they
live in the browser's Cache Storage, with sealed bodies (`noteroot-offline-v2` for notes and
images, `noteroot-static-v21-…` for the app itself). Exporting, importing or
resetting preferences does not touch them; Settings → *Offline* → **Clear
cache** empties the first.

## Server storage

Settings → *Server* reports, for the open notebook:

| Row | Meaning |
|---|---|
| Backend | `local` filesystem or `s3` |
| Used | bytes of committed uploads (attachments — note text is not counted) |
| In-flight uploads | bytes reserved by browser uploads still in progress (row only appears when non-zero) |
| Quota | `used of quota`, or *unlimited* |
| Pending uploads | number of in-flight journal entries |

The quota is the per-notebook attachment cap from `NOTEROOT_QUOTA_BYTES`
(env, `0` = unlimited, restart to apply). When full, uploads fail with HTTP
507. Trash retention is also a server setting: once set, the server sweeps
expired trashed notes automatically when it starts, whenever the setting
changes, and at least every `NOTEROOT_GC_INTERVAL` (default 24h). **Purge
expired** applies the schedule right now — it does not replace it — while
**Empty trash…** deletes everything currently trashed.

The build version shows beside *noteroot* in the top bar and in
Settings → *About*, read once from `GET /healthz` (`version` field;
`noteroot --version` prints the same value on the command line). Dev builds
read `X.Y.Z+N` (e.g. `0.3.0+2`); release builds the bare `X.Y.Z` (see README,
"Versioning").

## Signing in (login mode)

When the server runs with `NOTEROOT_AUTH_MODE=login` the page opens with a
**Sign in** form over it (username, password, a *Sign in* button). A wrong
user or password shows "Wrong username or password."; after too many
failures it says to try again in the number of seconds the server asks for.
If the session expires while you are working (8h idle or 7d total by
default), the same form appears over the page; your editor contents stay
where they are, and after you sign in the request that failed (for example a
save) is sent again, so the edit is not lost. Settings → *About* shows
**Signed in** as your user name with a **Sign out** button; signing out also
clears this browser's offline copies of your notes. Under `forward` and
`none` none of this appears. Operator setup is in the README, "Authentication".

## HTTP API (session surface)

| Route | Body / query | Result |
|---|---|---|
| `POST /n/{slug}/folder` | `{"path"}` | 201; 409 if it exists; 400 for hidden / `.md` / invalid names |
| `PATCH /n/{slug}/folder` | `{"from","to"}` | 200; 404 missing source; 409 destination exists or into itself; 400 if the source is a note; moves the folder's decoration (and any descendants') to the new path too |
| `DELETE /n/{slug}/folder?path=` | — | 200 `{"path","trashed":[...]}`; 404 missing; 400 if the path is a note; drops the folder's decoration (and any descendants') |
| `GET /n/{slug}/folder-prefs` | — | 200 `{"prefs": {"projects": {"emoji","color"}}}` — every folder's emoji/color, keyed by path |
| `PUT /n/{slug}/folder-prefs` | `{"path","emoji","color"}` | 200 `{"path","emoji","color"}`; empty emoji and color clears the folder's decoration |
| `GET /n/{slug}/resources/{sha}/verify` | — | 200 `{"sha","status":"ok"\|"missing"\|"corrupted","size"}`; re-hashes the stored blob and compares it to `sha` (the content-addressed key) — catches truncation/bit-rot that a mere existence check would miss |
| `POST /n/{slug}/uploads` | `{"filename","size","mime"}` | 201 `{"id","offset":0,"size","maxChunkSize"}`; begins a resumable upload (size must be positive) — policy and quota are checked and the size reserved before any byte is sent: 413 too large, 415 name/type not allowed, 507 over quota |
| `PATCH /n/{slug}/uploads/{id}` | chunk bytes (max 16 MiB); `X-Noteroot-Offset` header | 200 `{"offset"}`; appends one chunk at that offset; 409 with the true `offset` if it is stale; 413 past the declared size or over 16 MiB; 507 if a lapsed quota reservation no longer fits |
| `GET /n/{slug}/uploads/{id}` | — | 200 `{"id","offset","size"}` — how much has arrived; 404 once finished, cancelled or expired |
| `POST /n/{slug}/uploads/{id}/complete` | optional `X-Content-SHA256` header | 201 `{"id","sha","filename","size","mime","created"}`, the same body as `POST /n/{slug}/resources`; 422 on a checksum mismatch (nothing stored, upload discarded); 409 `{"offset","size"}` if bytes are missing; repeating it after a lost reply returns 200 with `created: false` |
| `DELETE /n/{slug}/uploads/{id}` | — | 200 `{"deleted":true}`; discards the staged bytes and releases the quota reservation |
| `GET /n/{slug}/trash` | — | 200 `{"entries":[...],"retentionDays":N}`; each entry has `name,origPath,actor,sha,size,deletedAt,expiresAt`; `retentionDays` 0 = never, default 30, max 3650 |
| `PUT /n/{slug}/trash/settings` | `{"retentionDays":N}` | 200 `{"retentionDays":N,"purged":M}`; shortens retention immediately, purges stale entries |
| `POST /n/{slug}/trash/purge` | `?all=1` optional | 200 `{"purged":M}`; removes entries past their expiry; `?all=1` empties the entire trash |
| `DELETE /n/{slug}/trash?name=` | — | 200 `{"deleted":name}`; removes one named entry permanently |
| `POST /n/{slug}/trash/restore-folder` | `?path=` or `?all=1` | 200 `{"restored":[...],"skipped":[{name,origPath,error}]}`; restores every trashed note from a folder, or the whole trash |
| `DELETE /n/{slug}/trash/folder?path=` | — | 200 `{"purged":M}`; permanently deletes every trashed note from one folder |
| `POST /api/v1/notebooks` | `{"slug","name"}` | 201 `{"slug","name","profile"}`; 400 bad slug, 409 slug taken; creates dirs + manifest and git-inits the vault |
| `PATCH /api/v1/notebooks/{slug}` | `{"slug"}` | 200 `{"slug","name","profile"}`; renames directory and manifest; 400/404/409 as above |
| `DELETE /api/v1/notebooks/{slug}` | — | 200 `{"deleted","archived"}`; archives to `notebooks/.archive/<slug>-<unixts>` (recoverable by hand) |

Notebook CRUD also lives in the notebook selector as pseudo-options (**＋ New notebook…**, **✎ Rename notebook…**, **🗑 Delete notebook…**); there is no separate topbar button.

## Future work / known gaps

- **Delete confirmation dialog**: The delete operation lacks a warning/confirm dialog showing the number of folders and notes that will be affected. This would improve safety for bulk operations.
- **Vim viewport offset**: The Vim edit window may need a slight bottom offset so the top few lines are not cut off on certain viewports. This requires CSS adjustments to `#vim-container` or the Vim drawing logic.
- **Modified note re-edit**: When a note is modified and the user navigates to another note and back, the note cannot be edited again until the page is refreshed. This is a state management issue that needs fixing.
- **Calendar reminders**: The calendar is display-only. Integration with a reminder or alarm system (e.g. a Lua hook that fires before an event) is deferred.
- **Pomodoro session count**: Phase lengths are saved in your plugin preferences and survive a restart; the session completed count still resets on page reload. A server-side or localStorage-backed counter would preserve it across sessions.

## Settings layout (#311)

The Settings nav is grouped under six headings (Interface, Writing, Notebook,
Security, Extensions, System). Inside a page, related controls sit under
sub-headings with a short description (for example Appearance: Theme and text,
Reading, Side panel; Data: Notes, Backup, This browser). Actions that remove
data (Clear drafts, Reset preferences, Clean up trash, Clear offline copies)
sit in a red-bordered **Danger zone** box at the end of their page; the
Encryption page has a **Conversion** sub-heading for the actions that rewrite
every file. Every page is a labelled region (`aria-labelledby` its heading) and
each danger zone is a labelled group. No setting was removed or renamed; ids,
`data-setting` attributes and persistence are unchanged.

## Offline data on this device (#158)

Settings → Offline shows **Notes kept for editing offline**: "Encrypted with a key
kept by this browser" when the browser offers encryption (an https page or
localhost), otherwise "Not encrypted" with the reason. The notes and the edits
waiting to sync are stored as ciphertext; the key stays in the browser and is
not exportable. Opening the app after an update seals what an older version
had stored. Since 0.7.0 the service worker's cache of notes you opened and the
unsaved-text drafts are sealed with the same key.

### Passphrase lock (#356)

For a shared computer, **Set passphrase…** (Settings → Offline → *Passphrase lock*)
replaces the browser's own key by one made from a passphrase (at least 8
characters, typed twice). The notes kept on this device, the edits waiting to
sync and the unsaved-text drafts are re-sealed under it, and the offline copies
of opened pages are dropped and **not kept while the lock is on**. The passphrase
is never stored. Each tab asks for it when it first needs the notes kept on this
device, shortly after the app opens ("Unlock the notes kept on this device"; a wrong one asks again; **Not now** goes on without the local
notes, and **Unlock…** in the Offline settings asks again). While locked nothing is
read or written locally, so offline reading and offline edits wait for the
passphrase; online work is unaffected, and edits made online are not kept as drafts.

- **Remove passphrase…** asks for it once and returns to the browser's own key.
- **Forgot it…** cannot recover anything: it removes the local notes (including
  edits that were not synced yet), the drafts and the lock. Notes on the server
  are not touched.
- Another tab that is open when the lock changes is told to reload.
- The lock only slows down guessing against a copy of the profile files (PBKDF2,
  600 000 rounds); choose a long phrase. A page that is not https or localhost has
  no encryption and shows no lock.

## Auto-scroll while reading (#299)

The **▶ Scroll** button in the note bar (an item of the **⋯** menu on a phone)
makes the note scroll down by itself, for reading without touching the screen.
The button turns into **⏸ Stop** while it runs. Settings → Appearance → Reading →
**Auto-scroll speed** sets the pace (Slow 15, Medium 30, Fast 60, Very fast 120
pixels per second); a change applies at once. It stops by itself when you take
over (touching or scrolling the note, a scrolling key such as the arrows, Page
Up/Down, Home, End or Space, dragging the scrollbar), at the end of the note,
when the page is hidden, when you open another note and when you start editing.
It does nothing on a note that fits on the screen. The speed is a per-browser
preference and is part of the preferences export.

## Highlights (#362)

`==text==` in a note is drawn as a highlight (a `<mark>`) in the reader, the second
pane and the note panel. It is plain markdown, so it survives editing, export,
import and git. A run of exactly two `=` opens or closes it, with the same rules as
emphasis: `a == b` and `===` stay as typed, and code spans, code blocks and the
frontmatter are never touched.

To highlight, select text in the reader: a small bar appears next to the selection
with **Highlight**. Clicking an existing highlight (or selecting over it) offers
**Remove highlight**, which takes the `==` out and leaves the text. The change is
saved like any edit (conditional write, queued offline, a conflict is reported).

- A selection must stay inside one paragraph, heading or list item. Table cells,
  code and text already highlighted are not marked.
- Across bold, italics or a link the highlight is made piece by piece
  (`==a== **==b==**`), so it never crosses the markup.
- The place in the source is found from the paragraph's own lines, so the same
  words elsewhere in the note are not touched. If the note changed since it was
  drawn, or the text cannot be placed, nothing is saved and the page says so.
- Comments on a selection are a separate feature (#363).

## Comments on selected text (#363)

Select plain text in the reader: the bar next to the selection offers
**Comment** and **Attach comment** beside **Highlight**.

- **Comment** opens a small dialog for the text (Markdown). Saving creates the
  comment as a note, `_comments/<id>.md` in the commented note's folder, and then
  turns the selection into a link `[[<id>|selected text]]`. Cancel creates nothing.
  The two writes are saved in that order, also offline.
- **Attach comment** links the selection to a comment that already exists
  (comments no text links to are listed first); only the link is written.
- A commented text is underlined with a dotted line. Hover it (after a short
  delay), focus it with the keyboard, or tap it: a popup shows the comment as
  rendered text, without its frontmatter. Click or tap pins it; Esc closes it.
  Buttons: **Edit** (a text box with the comment only; a conflicting change is
  reported and nothing is overwritten), **Open** (the comment note), **Remove
  link** (the text stays, the comment note is kept and becomes "not linked"),
  **Delete comment** (to the trash; restore it from there; its links keep their text).
- The sidebar **Comments** section lists the notebook's comments with a "not
  linked" badge for orphans; like the other sections it can be hidden in
  Settings. The note panel has a **Comments** heading for the open note, and the
  Outgoing links and Backlinks lists leave comment notes out.
- The `_comments` folders are not shown in the notebook tree. Comment notes are
  indexed and searchable, and are exported and imported with the notebook.
- A selection across bold, links, highlights or code cannot be commented
  ("Select plain text inside one paragraph").

## D2 diagrams (#353)

A fenced code block with the language `d2` is drawn as a diagram, in the reader,
the split preview and the note panel. D2 is a plain-text diagram language:

````
```d2
direction: right
user: Reader { shape: person }
web: Web app
db: Notes { shape: cylinder }
user -> web: opens
web -> db: reads and writes
```
````

Shapes (rectangle, cylinder, cloud, person, circle, diamond, tables, classes),
containers (a shape with children in braces), labelled arrows, dashed lines and
colours are described in the [D2 tour](https://d2lang.com/tour/intro). The look is
a soft draw.io-like blue in light mode and D2's dark theme in dark mode. A diagram
can choose its own look at the top of the block:

````
```d2
vars: {
  d2-config: {
    sketch: true      # the hand-drawn look
    theme-id: 4       # one of D2's themes, replaces the default colours
  }
}
a -> b
```
````
 A mistake in the source shows the
D2 error above the unchanged code. A note without a `d2` block never loads D2.

The first diagram of a session takes about a second while the engine starts;
diagrams render offline once the engine has been loaded online once. The diagram
is shown as an image: scripts, links and remote images inside it do nothing, so
icons must be local (a `shape: image` needs a host in `NOTEROOT_IMAGE_HOSTS`).
Mermaid blocks keep working as before.
