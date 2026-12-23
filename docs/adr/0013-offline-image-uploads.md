# ADR 0013 - Offline image uploads: a sha-addressed placeholder, sealed blobs, an `upload` operation

**Status:** provisional (scope from the owner's comment on #157; the size caps are defaults)
**Date:** 2026-12
**Scope:** pasting or dropping **images** into the main editor while offline (#157).
Amends [ADR 0009](0009-offline-editing-and-sync.md) ("Exclusions", the #157 bullet:
deferred). Related: ADR 0009 (outbox, sync engine, encryption of the local store),
#117 (chunked, resumable upload), #118 (offline reading of attachments), #356 and
#357 (passphrase lock, sealing of local data).

## Context

ADR 0009 deferred offline attachment upload: an upload waited for a connection and
the note could not refer to the file until then. The owner moved #157 to 0.7.0
with a small first scope: images only, size capped, the blob kept in the offline
store, uploaded before the note edit on reconnect. Not in scope: other file types,
the split pane (offline split editing is disabled), the attachment manager,
"Replace...", Slink (a user with Slink configured queues to Noteroot storage; Slink
is never used for a queued image).

Attachments are content-addressed: the server stores the sha256 of the bytes and
checks it at `complete` (`X-Content-SHA256`). So the final reference
`/n/<slug>/resources/<sha>` is known offline, once the browser has hashed the file.

## Decision

1. **Placeholder.** The editor gets `![name](nr-upload:<sha>)` (label escaped as an
   uploaded image's is; `<sha>` is 64 lowercase hex). It is a pending form of the
   final link, so completion is a scheme swap (`nr-upload:<sha>` becomes
   `/n/<slug>/resources/<sha>`) that never depends on a server answer; a server sha
   that differs from the local one fails the operation. The same image dropped twice
   (or into two notes of one notebook) gives the same token and one stored blob.
   Invariant: **a text containing the token of an image kept on this device is never
   sent to the server**, by the sync engine (4) and by the page's own save path (see
   "Online save guard"). The label (the file name) is flattened to one line and its
   markdown characters (`\ [ ] ( ) < > ``) are escaped in the placeholder and in the
   discard text, so a crafted name cannot become a live link.
2. **Blobs.** IndexedDB schema 2 becomes 3 (`MIGRATIONS[3]`, additive; a tab on older
   code fails to open the database and stays online-only, as for version 2): a new
   store `blobs` (keyPath `id`, indexes `slug` and `state`). The clear fields are
   random id, slug, `state` (`queued` or `done`), size and timestamps; the sealed
   payload is `{sha, name, mime}`; the bytes are a separate field sealed with the
   codec's new `sealBytes` and `openBytes` (AES-GCM `iv` and `ct`; JSON plus base64
   of 10 MiB would be wasteful). Blobs follow the same key as the rest of the store
   (device key or passphrase key); `clear()`, `clear(slug)`, the account takeover
   and `rekey` include them. Without a sealing key (a plain-http page, a store with
   no codec) nothing is queued: the image bytes are never written unsealed.
3. **Outbox.** A new operation type `upload` (sealed payload: `blobId`, `sha`, `name`,
   `size`, `uploadId`, and the first note's `path` for the list). `holdOp`, `discardOp`,
   the counts and the state machine are reused. The note edit is the ordinary
   `update` or `create`; its text holds the placeholder. The bytes and the operation
   are written in one transaction (`enqueueUpload`); only after that succeeds does
   the app insert the placeholder, so a refused write (quota) leaves the note
   untouched.
4. **Replay.** `upload` operations are offered before the other operations of a run
   whatever their `seq` (the edit that holds the placeholder may be older), and a
   send-time gate makes the invariant hold even then: an `update` or `create` whose
   text holds a token waits (back to `pending`, no attempt used) while that image is
   still queued, is substituted when the image is `done`, and a token with
   no image record is ordinary text (see "Literal tokens"). A failed upload therefore holds the note's edit:
   the text is safe locally with the placeholder in it. The upload asks the server
   first (presign: an image it has is stored zero times, "dedup"), then sends the
   bytes in one request or chunked. **Resume:** the id of a chunked upload is kept
   in the sealed operation, so a cut transfer asks the server for its offset and
   continues. Refusals fail the operation with a reason code (never server text):
   413 too large, 415 type, 507 quota (never retried automatically), 422 checksum,
   423 locked, 400 rejected; 429, 5xx and network errors back off as for notes.
5. **Completion** (`completeUpload`): in one transaction the operation goes, the blob
   becomes `done` (metadata only, bytes freed, kept 7 days so a late autosave that
   still carries the token can be rewritten, then swept) and every local copy of the
   notebook that holds the token gets the final link (staying dirty, `baseSha`
   kept). The engine fires `nr:attachment-resolved` and the open editor is rewritten
   so its next autosave cannot bring the token back: a plain-text editor keeps its
   caret; a Vim buffer is read and put back whole (Vim restarts on it, so a keystroke
   typed in that instant can be lost; a buffer without the token is not touched). If
   Vim cannot be read the buffer keeps the token, which the save guard below queues
   instead of sending.
6. **Discard** removes the operation and the blob and turns the placeholder into plain
   text `[image not uploaded: name]` in every local copy: nothing dangles and nothing
   is lost silently. An image no note refers to any more (the placeholder was deleted
   or undone) is dropped at replay without sending a byte, once it is five minutes
   old (the autosave of the text that holds it may be on its way).
7. **Guards at queue time** (all before anything is written): image types only by
   magic number (PNG, JPEG, GIF, WebP, AVIF; SVG is not allowed; the extension and
   the browser's type are not trusted), at most 10 MiB per file and 50 MiB queued per
   device, the same refusals as an offline edit (excluded, locked, encrypted or
   unchecked notebook; another account's unsynced changes), `crypto.subtle` present,
   and `navigator.storage.estimate()` showing room for twice the size plus 5 MiB.
   The browser's file name is kept ("image.png" for a pasted screenshot).

## Online save guard

The engine's gate covers replay only; a page that is online also saves (autosave,
`saveNote` -> PUT), and an autosave can run before the upload ends, or an image can fall
back to the queue on a network error while the page believes it is online. So
`notes-api.saveNote` checks the text: if it holds the token of an image this device
keeps for that notebook (any state, queued or `done`), nothing is sent; the edit is
queued as an offline update (`queueUpdate`, the result is `{queued: true}`) and the
engine sends it, with the final link, once the image is up. A write that cannot be
queued (`createOnly`, `force`, `queueOffline: false`) is refused with an offline-style
error instead of sent. Every caller of the note PUT goes through `saveNote`.

`notes-api.createNote` has the same guard: a text holding such a token is queued as a
create (or refused when `queueOffline: false`), never sent. The sync panel's "Discard,
keep text as a new note" also runs `discardHeldTokens` on the kept text first, so the
new note holds `[image not uploaded: name]` instead of a placeholder. A save or create
held back this way announces itself (`nr:image-held`); the engine then runs at once
when online, so a note whose image is already `done` is not left waiting for the next
run. Offline the run waits for the connection as for any queued change.

## Literal tokens

A note can legitimately contain the text `nr-upload:<64 hex>` (documentation of this
feature, an import). A token with no image record in this notebook's `blobs` is plain
text: the save guard and the engine send it unchanged, and replayed edits never fail
for it (an earlier draft failed them as `missing-attachment`; that state is gone). The
limitation: a token of an image that *is* kept here (queued, or uploaded within the
last 7 days) cannot be written literally: the text is held back and the link
substituted. Nothing is lost; the edit waits or the token becomes the link. The
substitution is to the link of the same bytes, also inside a code block; this is
cosmetic. Past the 7 days the record is swept and a token is plain text again, so the
guard cannot protect a note copy that still holds one then. That is reachable only when
the copy was not rewritten at completion (another tab saved concurrently); the result
is a visibly broken image link, not a leak or a loss of text.

## Retention of uploaded-image metadata

After an upload the bytes are freed, but the record of the image (sha, name, type, in
the sealed payload; notebook, size and timestamps in clear) stays 7 days
(`DONE_KEEP_MS`) so a late autosave that still holds the token can be rewritten. It is
sealed like everything else in the store, swept at the next completion after its time,
and cleared with the rest of the store on sign-out, lock, encrypt and `clear`.

## Alternatives

- **Insert the final URL at once, no placeholder.** Simplest, but a failed or
  discarded upload leaves a silent dangling link and nothing marks "pending".
- **A server-minted id as the placeholder.** Needs a round trip: impossible offline.
- **The blob in Cache Storage or OPFS.** Separate key handling, no atomic link to the
  operation; the quota error could no longer leave nothing behind.
- **A base64 image inside the note.** Bloats notes, defeats dedup, breaks search and
  git history.
- **Send the text with the token replaced by `[image not uploaded]` when an upload
  fails.** Considered for the failure case; rejected: it would publish a degraded
  text the user did not write. The edit is held with Retry and Discard in the Pending
  list instead.

## Consequences

- IndexedDB schema 3; one new module (`web/lib/offline-attach.js`); `upload.js` gains
  `uploadBlob` and its errors carry `status` and `retryAfter`.
- A failed upload blocks that note's sync (and that note only) until the user
  retries or discards.
- The device quota now includes images; Settings, Offline shows the queued images and
  Clear cache and the lock or encrypt confirmations name them (they are unsynced work).
- A quota refusal on the server (`fitsQuota` at presign, `reserveQuota` at begin)
  cannot happen while offline; it is met at replay and fails the upload with the
  `quota` reason. Content locks are an advisory read gate, so a replay is an ordinary
  authenticated write; a 423 is the only lock signal.
- EXIF and GPS data in a photo are not stripped (same as an online upload).
- Static cache `noteroot-static-v15-...` (the new module is precached).
- No server change.
