# ADR 0009 — Offline editing with an IndexedDB store and an outbox

**Status:** accepted for the architecture. Conflict handling: decided
provisionally by #175 (`status: provisional`; autopilot decision, no owner
reply was available, the owner may overturn it). The local data at rest
mechanism (#158) was decided by the owner in 0.6.0 (the device key below,
built in `web/lib/device-codec.js`); the exclusions and clearing of #158 are
implemented (see the Exclusions section). Supersedes
[ADR 0001](0001-no-local-first.md).
**Date:** 2026-12
**Issue:** #149. Epic: #148. The tickets #148 and #149 call this record
"ADR 0005"; that number is taken (login auth mode) and ADR 0006 and 0008 are
used too, so this record uses the next free number, 0009. Decision records: #175 (conflicts), #158 (data at
rest). Builds on #118 (read-only offline cache), #119, #125, #127.
Related: ADR 0004 and ADR 0006 (encrypted notebooks), #88 (login mode),
#290 (installable PWA shell), #177/#180 (plugin precache).

## Context

Offline today is read-only (#118):

- `web/sw.js` keeps opened notes, the tree, tags, folder prefs, resized
  thumbnails and the notebook list in the Cache Storage bucket
  `noteroot-offline-v2` (network first, cached copy only when the network
  fails, served with `X-Noteroot-Served-From: offline-cache`). Static assets
  are precached in `noteroot-static-v7-<hash>`.
- `web/lib/notes-api.js` `request()` is the mutation chokepoint: every
  non-GET call made while `isOnline()` is false throws `OfflineError`
  (`OFFLINE_WRITE_MESSAGE`, `web/lib/offline.js`) before reaching the network.
  The chunked import upload (`appendImportChunk`) has its own `isOnline()`
  guard; imports are excluded from offline editing anyway.
  A failed request never flips the app offline by itself.
- Notes are saved through `saveNote(slug, path, content, {baseSha, createOnly,
  force})`, which sends `If-Match: "<sha256>"` (or `If-None-Match: *`). The
  server's ETag is the sha256 of the exact bytes served; a mismatch answers
  412 with `currentSha`. Before 0.5.0 there was no merge and no diff3 anywhere (the offline
  three-way merge came with #316, see the update under Conflict handling); the
  editor shows a conflict banner with force overwrite.
- The only local write buffer is the localStorage crash pad
  (`nr.pad.<slug>.<path>`, `web/lib/prefs.js`).

ADR 0001 deferred local-first and said to revisit "if editing happens
regularly on mobile or flaky networks". That is now the goal (#148). ADR 0001
also split the term in two: local **write buffering** and a full local
**replica**. This ADR takes the first and rejects the second. ADR 0001's two
cheap-option constraints held: all writes go through `saveNote`, and writes
use a content-hash `If-Match`. The design below relies on both.

Constraints: files on disk remain the source of truth and git autocommit is
unchanged; auth is forward-auth (or login mode, #88), so an expired session
may redirect a replayed request to a login page; `web/lib` has no bundler and
keeps its 100% function/line and 95% branch coverage gate.

## Decision

Users can create, edit, rename, move and delete notes and folders offline.
Changes are written to an **IndexedDB local store** and an **outbox** of
operations, and replayed on reconnect **once per operation, in order**. The
server stays the source of truth; the browser holds a cache of the notes it
has seen plus pending changes, not a replica of the vault.

1. **Local store.** A `web/lib` module (vanilla ES module, fake-IndexedDB
   testable) owns the stores below (#150).
2. **Chokepoint.** The `saveNote` chokepoint (and the structural calls of
   #152) queues instead of throwing when offline or when a request fails with
   a network error; it resolves with a distinguishable `queued` result (#151).
   Online behaviour (If-Match, 412 `currentSha`) is unchanged. Non-note
   mutations (settings, tokens, plugins, trash empty, imports, locks) keep
   throwing `OfflineError`.
3. **Exactly once.** Each outbox operation has a client operation id. The
   server de-duplicates on it (#159), so a retry after a lost response has
   its effect once. Header name: `Idempotency-Key`, on note PUT, PATCH,
   DELETE and folder routes; optional, so requests without it behave as
   today. The server keeps the id and the first result for a bounded
   retention in `internal/state` (proposed: 7 days, configurable); after
   expiry a replay is a normal request, which the `If-Match` / `If-None-Match`
   preconditions still make safe. The CSRF Origin/Referer check and auth run
   before the key is looked at; the key is not a secret but is never logged
   with note content. Update (#237): the AI sidecar no longer needs this
   header; this feature stands on its own.
4. **No change cursor in v1.** The sync engine does not need a "changes since"
   endpoint: it replays its own outbox and refreshes the tree and the cached
   notes through the existing GET routes. Not added (#159 stays limited to
   idempotency).
5. **Guard.** Updates carry `If-Match` with the `baseSha` the edit started
   from (kept across coalescing, see below). Creates carry `If-None-Match: *`
   (`createOnly`). Deletes are guarded by the sha they were issued against.
   Force overwrite is never sent by the engine; it stays a manual action
   behind a confirmation.

### Data model (#150)

Database `noteroot-offline`, integer schema version with an `onupgradeneeded`
upgrade path per version (records preserved; a `meta` store holds the
version and the per-device record counters). Stores:

| Store | Key | Holds |
| --- | --- | --- |
| `notes` | random record id (index on `slug`; the path is inside the sealed payload, see data at rest) | `content` (markdown source), `baseSha` (sha the copy was fetched or last synced at), `dirty`, `tempId` (offline-created, no server id yet), `serverId` (ULID once known), `updatedAt` |
| `tree` | `slug` | last tree and tags snapshot, for rendering the sidebar offline (#156) |
| `outbox` | `seq` (auto increment) | one record per pending operation (shape below) |
| `conflicts` | `id` | unresolved conflicts with both versions (remote and local text) until the user resolves or dismisses them (#154) |
| `meta` | name | schema version, wrapped key record (see data at rest) |

Outbox record:

```
{ seq, opId,                       // opId: client generated, unique, becomes the Idempotency-Key
  type,                            // create | update | rename | move | delete (note or folder)
  slug, path, newPath?, tempId?,   // identity the operation started from; path and newPath are
                                   // part of the sealed payload (see data at rest), slug is in clear
  baseSha?, createOnly?,           // guards sent on replay
  state,                           // pending | inflight | paused | conflict | failed
  attempts, nextAttemptAt, lastError?: {kind, status},
  createdAt }
```

Implementation note (#150, `web/lib/offline-store.js`): in v1 the `notes`
records carry `slug`, `dirty` and `updatedAt` in clear and `path`, `content`,
`baseSha`, `tempId` and `serverId` in the sealed payload; the outbox keeps
`type`, `slug`, `state`, `attempts`, `nextAttemptAt` and `createdAt` in clear
and `path`, `newPath`, `tempId`, `serverId`, `folder`, `baseSha`,
`createOnly`, `lastError` and, since #316, `baseContent` sealed (`serverId` and `folder` arrived with
#152). The `notes` record has no `baseContent` (see Conflict handling), and `meta`
holds only `schemaVersion`; the wrapped key record and per-device counters
arrive with #158.

Content is not duplicated in the outbox: an `update` or `create` points at
the `notes` record, which holds the latest text. No note content, paths or
tokens go to logs; log lines carry `opId`, `type` and a run id only.

Rules:

- **Coalescing.** Consecutive edits to a note with a *pending* (not
  in-flight) update keep one operation: latest content, original `baseSha`.
  An in-flight operation is never edited; a later edit queues a successor
  whose `baseSha` is filled in from the in-flight response's new sha. Edits
  to an unsynced offline-created note update the pending create in place.
  Create then delete cancels out; create then rename folds into the create.
- **Identity.** An offline-created note or folder gets a `tempId` and a
  temporary path. The server assigns the ULID on the first successful write;
  replay reconciles the response `{path, id, sha}` into the `notes` record
  and into any queued follow-up operations, and drops the `tempId`.
- **Quota and unavailability.** A write to the stores is one IndexedDB
  transaction, so a `QuotaExceededError` leaves nothing partial; it surfaces
  as a typed error and the editor keeps the text in memory. Dirty copies and
  outbox records are never evicted automatically. Clean cached copies are not evicted
  automatically either (no LRU, #324); they stay until sign-out, a lock,
  encryption, a notebook delete or Settings → Offline →
  Clear cache (the button is from #118, the size readout from #126). Today it
  only deletes the Cache Storage copy; extending it to the local store is new
  design here: it keeps unsynced changes unless the user confirms.
  When IndexedDB is unavailable (private mode, blocked), the app falls back
  to today's online-only behaviour with `OfflineError` and one informational
  message.
- **Crash pad.** On first open the localStorage crash pad entries are
  imported as dirty copies; the old key is removed only after the import is
  confirmed.

### Tab safety

Exactly one tab drains the outbox. The primary mechanism is **Web Locks**
(`navigator.locks.request('noteroot-outbox', ...)`), held while draining;
where Web Locks is missing the engine falls back to **BroadcastChannel**
leader election with a heartbeat, taking over when the leader goes silent.
Other tabs observe state through the channel and the store. The lock is an
efficiency measure, not the correctness guarantee: an operation is removed
from the outbox in the same transaction that records its result, only after a
successful response, and the server de-duplicates by operation id, so a
double delivery (a leader dying mid-request, a fallback election race) is
harmless. Local writes from several tabs are IndexedDB transactions on the
same records; the editor tab compares the record's `updatedAt` before
overwriting it.

Two tabs can each queue a create of the same path: the write queue is per
connection, so neither sees the other's operation. That is accepted (#317):
the first create to reach the server wins, the second gets a 412 on replay and
is settled by the sync engine as a create-create conflict (a conflict copy,
see Conflict handling), never as an overwrite.

### Sync engine rules (#153)

- **Triggers:** `whenOnline`, the connectivity heartbeat (#127), app start,
  and Background Sync where available (feature detected, never required).
- **Ordering:** operations of one note replay in `seq` order. A folder create
  precedes operations on its children (parent before child). An operation
  that needs attention (conflict, failed, paused on one note) stops *that
  note's* queue only; other notes continue. Operations are removed only after
  a successful response and never dropped on error.
- **Retries:** network errors and 5xx back off exponentially with jitter;
  429 honours `Retry-After`; the operation stays queued between attempts and
  `attempts` / `nextAttemptAt` are persisted so a reload does not reset the
  schedule. Other 4xx are not retried: the operation moves to `failed` with
  the error and waits for the user (retry or discard). Tests never sleep in
  real time: the engine takes an injected clock, scheduler (`setTimeout`
  replacement) and random source, so Jest advances time explicitly.
- **Auth expiry:** a replayed request answered by a login redirect, a
  non-JSON (HTML) body on an API route, or 401 is treated as **paused,
  needs login**. The outbox is unchanged, the engine stops, the status says
  "sign in again" and offers a sign-in action; the in-flight operation is
  kept as it was and replayed after login (its operation id makes this safe).
  This covers forward-auth redirects and the login mode of #88 alike. It is
  never counted as success, never as a conflict, and a 403 that carries a
  JSON error body (a CSRF or permission refusal) is a normal `failed`
  operation. Session expiry does **not** wipe local data; only an explicit
  sign-out does (see data at rest).
- **Never silent loss:** every outcome either applies the operation, keeps it
  queued, or preserves the local text in a visible conflict or failed entry.
  Discarding an operation needs confirmation and offers to keep the local
  text as a new note.
- **Logging:** per the logging standard, with a correlation id per run and no
  content or tokens.

### Conflict handling (#154, #175) — provisional decision (`status: provisional`)

Decided provisionally in #175 as an autopilot decision: no owner reply was
available, and the owner may overturn it. Options considered in #175:

1. **Conflict copy.** On 412 keep the remote version and save the local one
   as `<name> (conflict <date>).md`. No merge logic and nothing lost; the user
   reconciles by hand. Needs no base content stored.
2. **Three-way merge (diff3).** Base = content at the queued `baseSha`,
   local, remote; clean merges apply automatically, overlaps become
   conflicts. Needs the base stored per dirty note, a merge implementation
   and a resolution UI.
3. **Both.** Try diff3; fall back to a conflict copy when the base is missing
   or the merge is not clean.

**Decision (provisional, v1; extended in 0.5.0 by the update below): v1 is option 1, the conflict copy.** On a conflict
the remote version is kept and the local text is saved as
`<name> (conflict <YYYY-MM-DD>).md` next to it, plus a `conflicts` store entry
holding both versions until the user resolves or dismisses it. No base content
is stored in v1, so the `baseContent` field of `notes` is **not created in
v1**; it is added with the schema upgrade when diff3 ships. Option 3 (try
diff3 first, copy on overlap or missing base) is an additive later step,
deferred to a version after the offline epic ships; when it is built, a small
in-house diff3 (no new dependency) is preferred over a library. If the owner
picks otherwise, only this section and the `baseContent` field change.

**Update (0.5.0, #316): option 3 is built.** A queued `update` keeps
`baseContent`, the text of its `baseSha`, in the sealed operation payload, but
only when the local copy it replaces is clean and at exactly that version
(otherwise there is no base). It is not stored on the `notes` record, so the
note schema did not change. On a 412 for an edit with a base, the engine reads
the remote text and runs the in-house line merge (`web/lib/merge3.js`, no
dependency). When the two sides changed different parts of the base it sends
the merged text with `If-Match` set to the remote version and the key
`<opId>:merge`, the local copy becomes the merged text (clean), and
`nr:note-merged` fires (the app shows a notice). Anything else, meaning changes
that overlap or touch (a single unchanged line between them is enough), no
base, a text too large to compare (about 4 million line pairs), a remote that
changes again (412 or 404 on the merged send) or a remote without a version,
takes the conflict copy path unchanged, so nothing is lost. A transient
failure of the merged send leaves the edit queued and it is merged again on the
retry. Later queued updates of the same note lose their `baseContent` when
their `baseSha` moves forward.

**Resolution UI (v1).** Each conflict has an entry in the pending-conflicts
list with a read-only two-pane view (remote | local). Actions:

- **Keep both** (default; already done by the copy).
- **Use local**: force overwrite, behind a confirmation.
- **Use remote**: discard the local text after a confirmation, offering to
  keep it as a new note.
- **Dismiss**, available once the copy exists.

Unresolved conflicts survive reloads through the `conflicts` store. The
invariant "never silently lose data" is unchanged, and force overwrite is
never sent by the engine.

Collision outcomes under the decision (the invariant holds for every
row: no text from either side is dropped without an explicit user choice):

| Collision | Replay sees | Outcome (provisional) |
| --- | --- | --- |
| edit-edit | 412 `currentSha` on update | Remote stays. Local text saved as a conflict copy next to it. A conflict entry records both and shows in the pending list. Since #316: merge first (`merge3.js`), copy on overlap or missing base. |
| edit-delete (local edit, remote deleted) | 404 / note in trash | Local text recreated as a new note (conflict copy name if the path is taken); the user is told. |
| delete-edit (local delete, remote changed) | 412 on guarded delete | The delete is **not** applied. The note stays; a conflict entry asks "delete anyway" or "keep". |
| rename-edit (local edit, remote renamed) | 404 on the old path | Treated like edit-delete: the local text is saved as a conflict copy at the original path's name. No id-following in v1 (provisional, #175). |
| rename-edit (local rename, remote edit) | 412 or success | Renames do not change content, so nothing is lost: applied; a target path collision (409/412) becomes a `failed` operation shown to the user. |
| create-create | 412 on `If-None-Match: *` | The remote note is untouched. The offline note is saved under a non-colliding name (conflict copy name) and the user is told. |

As built (#154, #152): the engine settles edit-edit (412) and edit-delete /
rename-edit (404) of an `update`, create-create (412 of a queued create) and
delete-edit (412 of a queued delete) itself; the store and the resolution API
(`web/lib/conflicts.js`) serve all four kinds. On 412 the engine reads the remote note; a 404 there is
treated as edit-delete. The copy is saved at `<name> (conflict YYYY-MM-DD).md`
(numbered when taken) and the copy, the entry and the op removal are settled
together. Resolution API `createConflictApi`: `keepBoth`, `useLocal`,
`useRemote`, `deleteAnyway`, `dismiss`. Destructive choices need
`confirmed: true` (else `ConflictError` `confirm-required`) and are guarded by
the entry's `remoteSha`: if the remote moved since, nothing is overwritten.
Each resolution fires `nr:conflicts-changed` on `window` with the remaining
count. On a 404 the text always goes to the conflict-copy name (a deleted
and a renamed original look the same). The conflict entry replaces the old
`conflict` operation state: the operation is removed in the same transaction
that records the entry, and `counts.conflict` counts entries. The resolution
dialog is part of #155.

Unresolved conflicts persist in the `conflicts` store with all versions, so a
reload or a closed tab loses nothing. Force overwrite stays available behind
a confirmation and is never automatic.

### Local data at rest — decided and built for the IndexedDB store (#158)

Owner decision: local browser data (note store, outbox, cached copies) must
be protected at rest.

**Decision (0.6.0, owner, #158): option A, a device key.** The records of the
IndexedDB store are sealed with AES-GCM 256 under a non-extractable
`CryptoKey` kept in its own database (`noteroot-offline-key`), created on
first use (two tabs at once end up with one key). The key is generated by the
page, not derived from a user secret, so no prompt appears and a cold start
offline works. It protects the storage files: a copy of the profile directory,
a disk image or a `grep` of the browser's data shows ciphertext only. It does
not stop script running in the page (an injected one uses the key like the app
does) or malware that runs the live profile. Records written before are sealed
when the store opens (`store.protect()`, no data is lost; a record that changed
meanwhile or cannot be read is left for the next run). WebCrypto exists only in
a secure context: on a plain http page the store stays unencrypted and
Settings → Offline says "Not encrypted" with the reason.

**What stays in clear** in each record: the record id, the notebook slug, the
state, dirty flag, attempt counters, operation type and id (the Idempotency-Key)
and the timestamps; the path, text, shas and all fields of a payload are inside the
ciphertext. **Failure behaviour.** A record that cannot be decrypted is left out
of the lists (logged), never fatal. If the key database was lost while the notes
survive, a new key is made and, when the store opens, the records that cannot
be read are removed and counted: the page says so (an unsynced edit among them
is gone, there is no way to read it). If creating the key fails, offline editing
is off (the page does not fall back to a plain store, which could overwrite
ciphertext), and a page without WebCrypto refuses a store that holds sealed
records. The schema version is 2 so that a tab running older code cannot open the
store and overwrite sealed records. **Integrity.** The payloads carry no
additional authenticated data and the clear fields are not signed: someone who can
write to the browser profile can move or replay sealed payloads between records,
or add plain records that are then sealed and replayed. That attacker can already
act as the signed-in user through the live profile, the server still checks every
request, and binding payloads to their records would not stop plain
injection, so this is accepted and not mitigated. Old IndexedDB log segments may
hold earlier plain text until the browser compacts them. A damaged record under
a valid key is skipped and kept (a tree snapshot is replaced by the next put). If
the key database is evicted while another tab is still running, that tab's later
records stay unreadable and hidden: accepted, the cause is the browser clearing
only part of the site's data.

Filed for 0.7.0 and built there: the service worker's read cache and the crash
pads are sealed with the same key (#357), and an optional passphrase lock (option
B, #356): the key derived from a passphrase typed once per tab, for shared
computers. The lock uses PBKDF2-SHA-256 (600 000 rounds, random salt) into a
non-extractable AES-GCM key; the key database keeps only the salt, the rounds
and a sealed check value. While it is on there is no device key, so the worker
keeps no read cache. Switching it on or off re-seals the store and the pads
(`store.rekey`, `rekeyPads`) with a `target` marker that makes a switch cut
short resumable. A forgotten passphrase removes the local data (no recovery).
The original proposal follows; its
"key at sign-in" and "wiped on sign-out" parts were not adopted: the device key
stays (a codec in another tab keeps working) and the records are what is
cleared.

- **Key.** At sign-in the page generates an AES-GCM 256 `CryptoKey` with
  WebCrypto, `extractable: false`, and keeps it in IndexedDB (a `CryptoKey`
  can be stored there without its bytes ever being exposed to script).
- **What is sealed.** The record payload (content, path, names, operation
  fields) of `notes`, `tree`, `outbox` and `conflicts` is sealed per record
  with a fresh 96-bit IV; the stored index fields are only what lookups need
  (random record id, slug, state, timestamps). The tree and local search
  decrypt into memory on demand. Cache Storage entries written by the service
  worker (#118) are not covered by this and have their own rules (below).
- **Lifetime.** The key and every record are wiped on explicit sign-out (after
  a confirmation when unsynced changes exist), on notebook delete and on
  notebook lock, and with Settings → Offline → Clear cache. The key does not
  expire with the server session, otherwise a session that lapses while the
  user is offline would strand queued edits; expiry pauses the engine (above)
  and nothing is lost.
- **What unlocks it.** Forward-auth provides no user secret, so in this
  proposal **nothing unlocks it**: the key is device-held and the browser
  profile is the trust boundary.
- **Limits, stated plainly.** This is obfuscation-grade protection, not a
  defence against a determined local attacker. The statements below follow
  from how browsers store keys and have not been tested in a browser:
  - **Protects against:** reading note text in the stored records by casual
    inspection (DevTools, storage viewers; acceptance test: no note text is
    readable in the stored records), and access from other origins (the
    same-origin policy).
  - **Does not protect against a copy of the browser profile files.** A
    non-extractable `CryptoKey` stored in the origin's IndexedDB is persisted
    by the engine in the same profile storage as the data, so a copy of the
    origin's IndexedDB directory very likely carries the key too, and
    whoever can run that profile can decrypt. Whether the key is additionally
    wrapped by an OS keystore is browser dependent and not relied on. Backups
    and sync tools that copy the profile are in the same position.
  - **Does not protect against XSS.** Any script running in the origin can use
    the key to decrypt. The CSP (#130) is only a partial mitigation:
    `script-src` allows `https://cdn.jsdelivr.net` (removed by #345 in 0.6.0) and `'wasm-unsafe-eval'`
    and `img-src` allows `https:` (`internal/httpapi/middleware.go`), so it
    does not close this gap; the sanitising rules in #158's threat-model section
    are the other control.
  - **In clear:** `slug`, record count, outbox `state`, timestamps and the
    random record id. Paths (`path`, `newPath`), names and content are inside
    the sealed payload. Consequently the `notes` store cannot be keyed or
    looked up by path: a lookup by path goes through the in-memory index built
    by decrypting the notebook's records (acceptable at the size of a personal
    vault; the alternative is a keyed hash of the path as a store key, which
    leaks equality of paths but not their text, and is an open question).
  - **Shared devices:** wipe on sign-out is the control; a user who never signs
    out leaves the data in place, as with any logged-in web app.
  - **Alternatives that would change the file-copy case, for the owner to
    weigh (not decided, #158):** (a) a key derived from a user secret, for
    example an optional passphrase through PBKDF2 or similar in WebCrypto
    that wraps the key, which gives a real unlock step at the price of a
    prompt on every cold start; (b) not persisting the key at all and
    re-deriving or re-fetching it after each login, which cannot work while
    the user is offline with an expired session and would strand queued edits
    unless a secret is available locally. Without one of these, the honest
    claim is the first bullet only.
- **Service-worker cache.** The read cache keeps its existing policy: a
  response with `X-Noteroot-Offline-Cache: deny` or a 423 is never stored and
  evicts earlier copies (`purgeOfflineNotebook`). Cache Storage holds server
  responses as served and is not sealed by this scheme; note that offline
  editing reads the sealed local store, not Cache Storage. Notes opened online
  sit unsealed in the read cache, but explicit sign-out already deletes that
  cache (`caches.delete` of `noteroot-offline-v2`, `web/app.js`; the Settings
  text says so). A plain-notebook delete purges that notebook's entries (#324), and the
  server sends the deny header for every read from an encrypted notebook.
  **Changed in 0.6.0 (#346, owner decision):** a session that the server reports as
  expired (a login redirect or 401 in login mode, confirmed by the session
  endpoint) now removes the read copies, as a sign-out does: the service worker's
  read cache, the clean notes of the local store and the "checked plain" markers.
  Unsynced work (dirty notes, queued operations, conflicts) and crash pads stay and
  replay after the next sign-in of the same account. Offline the check never runs,
  so a user without a connection keeps reading offline until the server answers.
  Before this change an expired session kept everything. Another tab's explicit
  sign-out makes this tab drop its
  clean copies and the read cache, keeping unsynced work. Not covered: a
  user who never signs out (open question 4).

### Exclusions (v1)

- **Encrypted and locked notebooks (#158, #93).** A notebook answering 423 or
  carrying `X-Noteroot-Offline-Cache: deny` is not cached, not queued and not
  editable offline: the write is refused with an explanation and nothing is
  stored. Ciphertext and locked plaintext never enter the local store. On
  lock, enabling encryption and notebook delete, local records of that
  notebook are removed after warning about unsynced changes.
  **Implemented (#158)** in `web/lib/offline-policy.js` and `web/app.js`.
  Decision: the exclusion list is **memory-only**. Paths of protected items
  must not be written to localStorage in clear, and an excluded scope has no
  local copy to protect after a reload (it was never stored, or was cleared
  when the lock took effect). The list is rebuilt from the notebook list, the
  lock and encryption status and every response. The records are cleared after
  the server accepted the action, also on sign-out; a confirmation names the
  unsynced changes first and declining stops the action. The at-rest codec
  (sealing, key) is decided and built (see "Local data at rest").
- **A stale "checked plain" marker (#326).** The marker `nr.offline.plain` says that an
  online check once found the notebook neither locked nor encrypted. Offline,
  nothing can tell that it was locked or encrypted elsewhere since: the client
  still treats the notebook as plain and keeps edits of it (readable, as plaintext,
  in the local store) until the next online contact learns the new state (notebook
  list, status check, a 423 or a deny header) and clears the records. Accepted for
  v1, without expiry: an expiry would make the marker lapse exactly when the user
  is offline for long, i.e. refuse offline editing where it is most needed, while
  it cannot see a remote change either. The window is the time the device is
  offline; the copies were plain when stored.
- **Attachments (#157)**: out of v1, deferred to a later version (owner
  decision, labelled `deferred`). A note that references an attachment can
  still be edited; uploading while offline stays unavailable and keeps
  failing as today (a chunked upload waits on `whenOnline`, #117).
  *Amended by [ADR 0013](0013-offline-image-uploads.md) (0.7.0): pasting or
  dropping an image offline is built (images only, size capped); every other
  attachment still waits for a connection.*
- **Settings, tokens, plugins, trash empty, notebook-level operations,
  imports and exports**: not offline; they keep throwing `OfflineError`.
- **Search.** Server FTS5 is unavailable offline. A **local title and content
  search over cached notes** with the label "offline: cached notes only" is in
  v1 (#156, owner decision). Ranking is simple; no FTS parity.
- **Multi-notebook:** each notebook's records are separate; excluded
  notebooks are skipped individually.
- **Real-time collaboration and a change-feed:** not built.

### Service worker upgrade safety (#160) — implemented

Decisions as built (static cache `noteroot-static-v7-<hash>`):

- `web/lib/offline-store.js` (dynamically imported) and the new
  `web/lib/sw-update.js` are in `STATIC_ASSETS`; `sw.test.js` checks that
  dynamically imported offline modules are listed.
- `install` no longer calls `skipWaiting()`; the worker listens for
  `{type:'SKIP_WAITING'}`. `sw-update.js` posts it at once when
  `isReplaying()` is false, else after the `nr:replay-finished` window event;
  it fires `nr:update-waiting` ({replaying}) and exposes `acceptUpdate()` for a
  "Reload now" choice. #153 supplies the real `isReplaying`.
- After takeover the page shows a dismissible banner and never reloads by
  itself. (The sessionStorage reload stamp was removed in #325: nothing
  reloads on its own except after the user's "Update now", so it guarded
  nothing.)
- #325 QA-1.3 dismissed: a tab loaded without a controller has no old worker
  to replace and runs the freshest assets from the network, so a silent claim
  changes nothing for the user.
- #325 QA-1.4 fixed: a worker already installing at registration is tracked
  like a later `updatefound`.
- #325 QA-1.5 fixed: a page without a controller but with an active worker
  (hard reload) releases a waiting worker through the same replay check; it
  takes over silently (no notice, no reload).
- #325 QA-1.6 fixed: `isKeepable` compares the content type case-insensitively.
- #325 QA-1.7 fixed by removal: the reload stamp and `storage`/`now` options
  of `createSwUpdater` are gone.
- #325 QA-1.8 fixed: `pwa.spec.js` runs a forwarding server that serves
  `/sw.js` with changed bytes and triggers the browser's own update check.
- Schema upgrades must be backward compatible within a page lifetime;
  `offline-store.js` closes its connection on `versionchange` (already so,
  covered by an existing test).
- Cache cleanup never touches IndexedDB (tripwire test); mutations are never
  intercepted; redirected or HTML answers for note URLs are never cached.
- Open question 7 is resolved: wait for replay end, plus an explicit accept.
- E2E: a second worker version is simulated by registering a second script
  URL (`sw.js` with a query string) in the same scope, because Playwright
  cannot rewrite the worker update fetch.

Original plan:

- New `web/lib` modules are added to `STATIC_ASSETS` in `web/sw.js`
  (`cache.addAll` is all-or-nothing, so a missing entry breaks install for
  every file); the static cache version is bumped and old caches are removed
  in `activate`. The plugin precache list generated by #180 must keep these
  modules in it.
- IndexedDB lives outside Cache Storage; `activate` only deletes cache keys
  other than the two known names and never touches the database.
- Mutating requests (POST, PUT, PATCH, DELETE) are never cached and never
  served from a cache, and the login redirect page is never cached or served
  for a note URL.
- A new worker does not interrupt a running replay: it activates after the
  replay finishes or after the user accepts a reload (today `install` calls
  `skipWaiting()`, which this changes). The database schema is versioned; a
  page loaded from old assets against a newer schema prompts for a reload
  instead of writing.

### Offline note updates (#151) — implemented

Decisions as built (`web/lib/offline-writes.js`, `notes-api.js`, `app.js`):

- `saveNote` queues only an update (no `createOnly`, no `force`, not opted out
  with `queueOffline: false`, which `ensureFrontmatter`'s background header fix
  uses): when `isOnline()` is false nothing is sent, and when a request fails
  with a network `TypeError` although the app believed it was online the same
  path is taken. The result is `{queued: true, path, sha: null}`; the editor
  keeps its `baseSha`, shows "Saved on this device, will sync when online" and
  treats it as neither failure nor conflict. 4xx, 5xx and 412 are never queued.
- Coalescing lives in `queueUpdate`: a pending `update` op of the note keeps its
  `baseSha` and only the dirty copy changes; an in-flight op is not edited.
- Reads prefer the dirty copy (`getSource`, `openNote`). **Read view choice:**
  the app has no client-side markdown renderer (the server renders), so a note
  with an unsynced edit is shown as source in a preformatted view under the
  banner "Showing your unsynced edit"; the formatted view returns once the edit
  has synced.
- An online save of a note that has queued updates supersedes them (the queued
  update would only conflict with what the server holds now); the copy becomes
  clean at the new sha. "Reload (lose mine)" discards the local edit; the textarea's undo history goes with it (#395), so Ctrl+Z cannot bring it back.
- Protection: `assertOfflineEligible` runs before queueing. A notebook must also
  be *known plain*: an online check (`verifyNotebook`: notebook list lock state
  plus `encryptionStatus`) leaves a marker of notebook slugs in localStorage;
  an unknown notebook fails closed for offline writes. This reconciles
  "memory-only exclusion list" with "rebuild before the first offline write
  after a reload": the list is rebuilt from the cached notebook list (locks),
  and the marker only ever says "this notebook was found unprotected", never
  which things are protected. Exclusions are shared between tabs over a
  `BroadcastChannel` (`lib/exclusion-sync.js`), in memory only.
- Fetched notes are kept as clean copies through `storeFetchedNote` when the
  user opens them (bounded to opened notes); it never overwrites a dirty copy.
- The store opens lazily after the notebook list is known, with the crash-pad
  import enabled; the import skips drafts of notebooks that are excluded or not
  known plain (`accept` option), which stay in localStorage.
- Edit is no longer gated offline for eligible notes; new, today's note, split
  edit, rename, move and delete stayed gated until #152, which lifted the gate
  for all of them except today's note and the split pane's editor.
- Static cache is now `noteroot-static-v7-<hash>`; `offline-writes.js` and
  `exclusion-sync.js` are in `STATIC_ASSETS`.

### Sync engine (#153) — implemented

Decisions as built (`web/lib/sync-engine.js`, `sync-lock.js`, `notes-api.js`
`replayUpdate`, `offline-store.js` `completeUpdate`):

- **Send path.** `replayUpdate` shares header building with `saveNote` (same
  `If-Match` baseSha), adds `Idempotency-Key` = opId and `redirect: 'manual'`
  (a cross-origin login redirect would otherwise fail as an opaque network
  error). It never goes through `saveNote`, whose online-save reconciliation
  would drop the queued op. The server's replayed answer (`Idempotent-Replayed`)
  is an ordinary 2xx and counts as success.
- **Login wall.** Redirect, opaque redirect, 401, a non-JSON content type on a
  non-5xx/429 answer, or a 2xx body that is not JSON throws `AuthRequiredError`:
  engine state `needs-sign-in`, the op returns to `pending` with attempts unchanged.
  `resume()` continues; app.js calls it on a login-form success and when the tab
  becomes visible again while in that state.
- **Completion.** `store.completeUpdate` is one transaction: delete the op, make
  the local copy clean at the response sha unless it holds text newer than what
  was sent (then it stays dirty and a successor update is queued), and give
  later updates of the same note the new sha as `baseSha`.
- **Backoff.** delay = min(5 min, 2 s x 2^(attempt-1)), "equal jitter" (half fixed,
  half random); a longer `Retry-After` (seconds or date, clamped to 1 h) wins;
  stored as `attempts`/`nextAttemptAt`. A network error ends the run (the
  connection is likely gone); 429/5xx hold back only that note. A run with only
  waiting ops ends and sets one timer; the lock is not held while waiting. The
  `online` and manual triggers ignore stored schedules, `start` and the timer respect them.
  No cap on attempts: an op is never dropped.
- **States.** Engine: `idle | running | paused | needs-sign-in | offline` + counts
  (`total, pending, inflight, conflict, failed, paused`). Op states reuse the
  store's: other 4xx set `failed` and stay queued, blocking only their note. A 412
  no longer leaves an op in state `conflict` (#154): the op is replaced by a
  `conflicts` entry (see conflict handling), and `counts.conflict` counts
  unresolved entries.
- **Replay caveat: a save that landed before the connection dropped (#326).** The
  request of an offline-queued save may reach the server and its answer be lost.
  The local copy still holds the old `baseSha`, so the replay's `If-Match` no
  longer matches and the server answers 412. The engine does not look for this
  case: it treats it as any edit-edit conflict (`keepAsCopy`). It reads the
  remote text, saves the local text as a conflict copy next to the note and
  records a `conflicts` entry with both texts. When the remote text is the very
  text that was queued, the user finds a conflict copy that equals the note and
  resolves it by keeping either one; no data is lost and nothing is duplicated on
  the server, but the engine does not detect the identical text and settle it
  silently. Detecting it (equal remote and local text: complete the op, no copy)
  is possible later and is not part of v1.
- **In-flight recovery rule.** An op is marked `inflight` before its request. Only
  the run-lock holder replays, so an `inflight` op seen at the start of a run
  belongs to a dead or answer-less run: it is sent again with the same
  Idempotency-Key (server stored result, or applied now). Past the 7-day retention
  `If-Match` yields a 412 (conflict), never a double apply.
- **Tabs.** Web Lock `noteroot-outbox`, requested without `ifAvailable` or
  `steal`: waiting tabs queue and the browser hands the lock over when the holder
  finishes or dies. Fallback: BroadcastChannel `noteroot-sync` election (claim
  window 250 ms, lowest (rank, id) wins, heartbeat 2 s, leader timeout 6 s). A
  tie or lost message can only cause a double send, which idempotency absorbs.
  State, counts, finished and pause/resume messages travel on the same channel
  (no content, paths or slugs). Pause is shared by all tabs.
- **Service worker hand-off (#160).** `isReplaying()` is `navigator.locks.query` for
  the run lock (any tab; own state without Web Locks); `createSwUpdater` accepts a
  sync or async predicate (a failing one counts as replaying) and re-asks it when
  `nr:replay-finished` arrives. Every tab dispatches that event when any tab's run
  ends (via the channel), including empty runs, after the lock was released.
- **Clearing.** `engine.stop()` is awaited before the local copies are cleared
  (sign-out, lock, encryption, delete). It ends this tab's run for **every**
  notebook; an operation that was being prepared but has not left yet is put
  back to `pending` and not sent. After clearing **one** scope the app calls
  `engine.restart()` (a normal run: backoff schedules respected), so other
  notebooks' queued edits go on without another connectivity event; after
  sign-out (clear everything) there is no restart. A vanished op is detected
  (`updateOp`/`completeUpdate` return null) and writes nothing.
- **Coalescing and keys (QA rounds 1 and 2).** A pending update that was already tried
  (`attempts > 0`, so a send may have landed with its answer lost) gets a **new
  opId** when a later offline save coalesces into it, with the **original
  baseSha** kept. Otherwise the same key would carry different text and the
  server answers 422 (`idempotency.go`: "Idempotency-Key was already used for a
  different request"). Consequence, accepted: if the first send had landed, the
  retry's baseSha no longer matches and the replay ends in a **412 conflict**
  (never a duplicate); #154 should recognise "remote text equals local text"
  and resolve it silently. An op recovered from `inflight` can likewise carry
  newer text than its first send. The engine therefore treats exactly that 422
  as "key reused": it rotates the opId **once**, keeps the baseSha and sends
  again at once; a second 422 is a `failed` op. Other 422s are plain failures.
  If the op finished meanwhile (another tab replayed it, `updateOp` finds nothing)
  the edit is queued as a new operation instead of only changing the copy.
  The unique `opId` index is safe: the rotation is a serialized `updateOp`; a
  duplicate id is rejected by the index, never stored.
- **Accounts (QA rounds 1 to 3).** The store's `meta` records the owner, the session
  user (`fetchSession().user`; null in modes without accounts, then nothing is
  checked). The owner **follows the account that works on the device**
  (`store.claimAccount(user)`): unowned, it is recorded; the same user, nothing
  changes; another owner with **no unsynced work** (no queued ops, dirty copies
  or conflicts) is replaced silently and that account's clean local copies are
  cleared with it; another owner **with** unsynced work stays and the call
  reports `foreign`. It is called when the store opens (`claimOwner()`), before
  every run (also empty ones) and before an offline edit is queued
  (`offline-writes`, using the session user the page read last, `currentUser()`;
  null means no accounts and no check). A full `clear()` (sign-out, Discard)
  removes the owner; clearing one notebook keeps it. `claimAccount` is **atomic**: the owner read, the count of unsynced work
  (dirty copies, queued ops, conflicts) and the clear are one readwrite
  transaction over `notes`, `tree`, `outbox`, `conflicts` and `meta`, inside the
  store's serialized writer. IndexedDB orders it against another tab's
  transaction, so an edit queued meanwhile is either counted (`foreign`, nothing
  cleared) or written after the clear; it is never wiped.
  **A replace also clears what the previous account left elsewhere** (QA-3.1): the
  service worker's read cache `noteroot-offline-v2` (plaintext notes, tree,
  pictures, not partitioned by account) is deleted through the same
  `deleteOfflineCache()` helper as sign-out and Discard, injected into the lib
  modules as `onAccountReplaced` (engine: per-run claim and store-open claim;
  `offline-writes`: queue-time claim); the static cache stays. This **reverses the
  round 2 choice** not to touch Cache Storage on a replace "because the user may
  be offline": a replace only happens after the new account's session was read
  online, and the previous account's privacy wins. In-memory markers of the
  previous account are reset too: the dirty-note set and the plain-notebook marker
  (the app re-verifies the open notebook at once; the edited notebook stays
  checked). The exclusion list is deliberately **not** reset: it only ever adds
  protection (locked and encrypted notebooks), is rebuilt from the notebook list,
  and clearing it mid-session would let a locked notebook be queued until the
  next reload.
  Queueing under `foreign` throws `AccountMismatchError` (an `OfflineError`, so the
  editor shows its message like the other offline refusals: "Unsynced changes
  from another account are stored on this device. Resolve them before editing
  offline.") and tells the app, which opens the Keep/Discard question. Before every run that has queued ops (also after
  `resume()` from `needs-sign-in`) the engine asks `getIdentity()`; a different
  user than the owner means **nothing is sent**: state `account-mismatch`, outbox
  untouched, `nr:replay-finished` fired (outcome `account-mismatch`), other tabs
  halted over the channel. Triggers, `replayNow()` and the visibility handler do
  not lift it. An identity that cannot be read (`mode: unknown`, a failed or hung session
  call) does not end the run for good: nothing is sent, the ops stay, and the run
  is parked like the offline case: retried by a backoff timer (same schedule as
  sends) and at the next online event; a run with no queued ops ignores it. app.js asks: "Unsynced changes from another account are stored on this
  device. Keep them (they stay unsent) or discard them." The question names the owner (the user name only, never content) and says that
  Discard also removes this device's offline copies. **Discard** clears the
  local store through `dropLocalCopies(null)` **and** the service worker's read
  cache `noteroot-offline-v2` (one helper shared with sign-out; the static cache
  stays), records the new owner and resumes; **Keep** changes nothing; the question is not asked again in the same page
  lifetime (a later refused edit only shows its message) until the halted engine
  has left `account-mismatch`, and it is asked again after a reload. After Keep, the owner signing in
  again (login form or returning to the tab) resumes replay: the app compares the
  session user with the stored owner and calls `resume()`, which re-checks. With no queued ops
  nothing is checked: clean cached copies of the previous account stay until
  sign-out (open question 4 remains).
- **Background Sync: not used.** The engine needs the page (store, auth wrapper),
  the triggers above cover every open-app case, and the service worker is unchanged
  apart from the precache list. Static cache is now `noteroot-static-v8-<hash>`
  (`sync-engine.js`, `sync-lock.js` precached).
- **Structural op types** (create, rename, move, delete) are replayed since
  #152, see "Offline structure changes (#152)" below; an operation of a type
  this version does not know stays queued and holds back its note. **Not
  here:** status UI and the resolution dialog (#155). Conflict handling is #154, above.
- **Low findings fixed (#327).** An HTML 400, 404 or 413 from a proxy is a
  refusal of that operation (`failed`), not a login wall: only a redirect, a
  401, a 403 page that is not the API's JSON (an auth proxy) and a 2xx that is
  not the API's JSON pause the engine (`loginWall`, `notes-api.js`). Such an
  answer is marked `nonApi`, and a 404 so marked is a plain `failed`, never
  "the note is gone": a proxy's 404 page must not complete a queued delete. A 2xx answer without `sha` reads the note back once and takes
  its sha only when the text is the one just sent; otherwise the base stays
  unknown, with a warning (a sha of someone else's version would hide a
  conflict). A throwing `onAccountReplaced` is logged and the claim goes on (the
  store is the new account's by then and would answer `same` next time, so the
  hook would never be retried). The `online` trigger forces a run (ignores
  backoff) only in the tab that got there first: a tab that waited behind another
  tab's run, or saw one running, honours the backoff that run stored (a
  `sync:run-ended` message is sent before the run lock is released, `sync:finished`
  still after it, which the service worker updater needs). Best effort: two
  tabs asking in the very same instant can both force once. Manual replay and
  retry still force in every tab. The integration test waits on conditions.
- **Accepted limits (#327).**
  - A failed or conflicted op is never retried by itself: retrying is the user's
    call, and #154/#155 provide it (conflict resolution, "retry" and "discard" in
    the pending-changes list), so nothing is lost silently.
  - The owner is the session user name: after a rename the old name no longer
    matches. The effect is a `foreign` verdict (Keep or Discard question), never a
    send under the wrong account; an account id would need a server change.
  - Crash-pad drafts (localStorage) carry no account: they hold text typed
    before a crash and are never sent by the engine; the user restores them by
    hand, so no text reaches another account's server without being looked at.
  - Clearing the store and deleting the offline cache cannot be one atomic step
    (two storage systems). If the tab closes between them the old account's
    cache stays until the next sign-out or replace; the order (store first) makes
    sure no queued text outlives its owner.
  - `stop()` waits for a PUT in flight without a timeout: abandoning it would
    let the write land after the clear, which is worse than a slow sign-out; the
    browser's own request timeout ends a dead connection.
  - `stop()` and the identity check are per tab and per run: another tab's run
    is not stopped, and a session that changes in the middle of a run is seen at
    the next run (the server's cookie decides the account of each request).
  - An empty run still asks for the session. It is how a sign-in as another
    account with nothing queued replaces the stale owner and clears the previous
    account's read cache (QA-2.1, QA-3.1); skipping it would leave that cache.
    Cost: one small request per run.
  - Exclusions (locked and encrypted notebooks) are intentionally not reset on
    an account replace (see above): they only add protection.
- **Review of the account re-check loop (#339).** `claimAccount` claims for the
  session user, re-reads the session and accepts a verdict other than `same`
  only if the user is unchanged; at most `IDENTITY_CHECKS` (3) rounds, so it
  always ends. Findings: (1) when all rounds saw a changing session the last,
  stale verdict was returned, which could halt the engine in `account-mismatch`
  for a user who is not signed in. Fixed: it now throws, which the run treats as
  an unreadable session (nothing sent, backoff retry); `claimOwner` logs it. The
  replace hook may still have run in an earlier round for a user who then signed
  out: it only clears the read cache, and the next run claims again. (2) A throwing replace hook aborted the
  loop after the store had changed hands: fixed, see above. (3) `same` is
  accepted without a re-read: the window is one request, and a send always uses
  the cookie's account; the per-run limit above covers it. (4) Races between tabs
  are settled by the store's atomic `claimAccount`, so two tabs claiming for
  different users end with one owner and no lost work.

### Offline structure changes (#152) — implemented

Creating, renaming, moving and deleting notes and folders offline are kept on
the device and queued, then replayed by the engine. As built
(`web/lib/offline-structure.js`, `notes-api.js`, `sync-engine.js`,
`offline-store.js`, `app.js`):

- **Queueing.** `createNote`, `moveNote`, `deleteNote`, `createFolder`,
  `moveFolder` and `deleteFolder` in `notes-api.js` queue when the app is
  offline or the request fails with a network error although it believed it was
  online; a refusal by the server is never queued, and `queueOffline: false`
  opts out (conflict resolution does, it acts on what the server holds now).
  Each call runs the same protection and account checks as an offline edit
  (`prepareQueue`): excluded, locked, encrypted and unchecked notebooks are
  refused. Operations: `create` (`createOnly: true`, with `tempId`; a folder
  create has no text), `rename`/`move` (`{path, newPath, baseSha?}`) and
  `delete` (`{path, baseSha?}`); folder operations carry `folder: true`. The
  local copy follows a rename or move at once, and a delete removes it at once.
- **Folding.** What is still `pending` is changed instead of adding an
  operation: an edit of a note still to be created updates its create; renaming
  one changes the create's path; create then delete cancels both; renaming
  again changes the pending rename (and drops it when the note is back at its
  first path); deleting a renamed note deletes it at its first path; deleting a
  note drops its pending edit; a pending edit follows a rename and is queued
  again behind it. An operation that is in flight (or failed) is never changed:
  the call fails with a "busy" error and nothing is queued or lost. The store's
  `commit` does a fold in one transaction and re-checks that every touched
  operation is still pending, so another tab's engine sending one meanwhile
  stops the change.
- **Refusals.** A target that is already claimed (a note here or a queued
  create or move onto it) is refused like the server would (412 for notes, 409
  for folders). A folder is not moved into its own subtree. A folder that
  exists on the server and has unsynced work beneath it cannot be renamed,
  moved or deleted until that is synced, because the queued operations of its
  notes name the paths as they are now; a folder that is itself still to be
  created takes everything beneath it along. **An offline delete of a note
  whose version this device does not know is refused** with an explanation
  (open it once while online, or delete it when back online): the delete is
  guarded by `If-Match` of the version the user saw (their pending edit's base,
  the rename's base, the caller's `baseSha` or the copy's `baseSha`), and
  without one the replay would delete whatever the server holds by then.
- **Replay.** The engine replays `create`, `update`, `rename`, `move` and
  `delete` in queue order, so a folder's create comes before what is made in it;
  a folder operation that needs attention holds back everything beneath it (and
  a note operation the note's path and its target path). Requests are the online
  ones plus `Idempotency-Key` = opId and no redirect following: a note create is
  the create-only PUT (`If-None-Match: *`), a delete the guarded `If-Match`
  DELETE, and `replayMove`, `replayCreateFolder`, `replayMoveFolder` and
  `replayDeleteFolder` the rename, move and folder calls. A change to an
  operation that was already tried gives it a new opId, since its request
  differs now.
- **Identity.** A queued create keeps `tempId` until the server answers; then
  `completeUpdate` drops the op, makes the copy clean at the answered sha with
  the server's ULID as `serverId` (the text gets that id in its frontmatter
  unless it already has one, as the server mints one for a text without) and
  gives the same id and sha to updates queued behind the create.
- **Outcomes.** A 412 of a create is **create-create**: the remote note is left
  alone and the new note is saved under a conflict copy name with a conflict
  entry. A 412 of a delete is **delete-edit**: the note changed since the user
  deleted it, so the delete is not applied, the note stays and an entry offers
  "delete anyway" or "keep" (a 404 on reading it back means it is gone, and the
  delete is done). A 404 on a delete, and a 409 on a folder create, mean the
  server is already in the wanted state and the op is simply completed. Any
  other refusal of a rename, move or folder change (the target exists, the
  source is gone) marks the operation `failed`.
- **Local view.** `overlayTree` applies the queue to the server's tree
  (`getTree` does it when the notebook may have queued changes): created items
  appear (with missing parent folders), renamed and moved ones are shown at
  their new path, deleted ones are gone, and every touched item has
  `unsynced: true`. The sidebar shows it in italics with a dot and the tooltip
  "Not synced yet…" (`.node.unsynced`). After a replay that sent something or
  drained the queue, `app.js` refreshes the tree.
- **Gating.** The offline gate in `app.js` now covers only today's note (it
  reads before it creates) and the split pane's editor; new note, the ▾ menu,
  rename, move and delete are available offline for eligible notebooks.
- Static cache is now `noteroot-static-v10-<hash>`; `offline-structure.js` is
  in `STATIC_ASSETS`. Logs carry operation ids and types, never paths or text.

As built (#155): `lib/sync-status.js` turns the engine snapshot into the
topbar indicator (idle, N pending, syncing, N failed, N conflicts, sign in to
sync with a sign-in button, other account, paused, offline) and announces
changes through a polite live region (counts only, no names or text).
`lib/sync-panel.js` is the pending-changes dialog (type, note, age, last error,
Retry, Discard) and the conflict dialog (read-only server | local panes; Keep
both, Use local, Use remote, Delete anyway, Dismiss, the destructive ones
confirmed through `createConflictApi`). Engine additions: `listOps()`,
`retryOp(seq)` (back to `pending`, attempts and error cleared, sent at once)
and `discardOp(seq, {keep})` (`keep` saves the local text as a new note under
a conflict-copy name first; if it fails nothing is removed; an edit's discard
also drops the note's other queued edits and its local copy; an operation in
flight is refused). Queueing outside a run fires `nr:outbox-changed` so the
counts follow. Offline notice: "Offline: changes will sync" for notebooks kept
on this device, "Offline: read-only" for locked, encrypted or unchecked ones.
The unsynced marker in the tree also carries "(not synced yet)" for screen
readers. `engine.canKeepText()` is false in `account-mismatch` or while the
session is unread; the panel then hides the keep option. Static cache is now
`noteroot-static-v11-<hash>`.

### Offline reads: local copies, tree, search, cache size (#156) — implemented

What #151/#152 already kept (a clean copy of every opened note through
`rememberFetched`, dirty copies, the outbox) is now also *read*:

- **Note copies.** `getSource` offline (or after a network error) returns the
  local copy, clean or dirty, with `sha` = the copy's `baseSha`, so the editor
  starts from it and a save is guarded by the sha it was fetched at. When the
  rendered view is not in the service worker cache either, `openNote` shows the
  copy as source with an "offline copy" banner (no client-side renderer
  exists). "Cache all notes for offline" also stores each note (source plus
  sha) through `rememberFetched`, so every cached note is editable offline.
- **Tree and tags.** The `tree` store (record `slug`, sealed `{tree, tags}`)
  keeps the server's last tree and tag map (`putTreeData`/`getTreeData`), written
  after every successful online read for a notebook known plain. Offline (or on a
  network error) `getTree` and `listTags` answer from it, and the queued
  structure operations of #152 are applied on top (`overlayTree`); the service
  worker's cached answer is only the fallback when nothing is kept. The
  snapshot is the server's, never the overlaid tree.
- **Search.** `lib/local-search.js`: case-insensitive, every query word must
  occur in title, path or text; title matches first, then by path; results are
  rendered with `textContent` under the label "offline: cached notes only". Used
  by the search box and the live search while offline or after a network error.
- **Settings > Offline.** The cached size adds `store.usage()` (size of the
  sealed note and tree records). "Clear cache" calls `store.clearClean()` (clean
  copies and tree snapshots); unsynced work (dirty copies, queued operations,
  conflicts) stays unless the user confirms the dialog that lists it (default:
  keep), in which case everything is cleared through the sign-out path
  (`lib/offline-cache.js`).
- **Exclusions.** All of it goes through the existing eligibility and "known
  plain" checks; `storeFetchedNote` now also drops a clean copy of a scope that
  became excluded. Excluded notebooks store and show nothing.
- **Owner.** Offline reads are blocked only when the session names a
  **different known** account than the store's owner (`meta`): then nothing is
  read (the network answer or error stands) and nothing is overwritten. When
  the session user is unknown (offline cold start, session unreadable, or a
  login-mode session that reports no user because the server is unreachable)
  the stored owner's data is readable: cached notes, tree, search and the
  unsynced draft. Writes are not newly enabled by this (the account guard of
  #153 returns early for an unknown user and still decides when the store
  changes hands). On a shared browser, signing out is the control: it clears
  the local data (#158). Without it, the browser storage (IndexedDB and the
  `noteroot-offline-v2` service worker cache) is readable by any local user
  anyway, so this rule adds no exposure beyond that model.
- **Exclusion filtering.** Tree and tag snapshots are filtered by folder and
  note level exclusions both when stored and when read, and trimmed when an
  exclusion is added. Excluded or locked notes are therefore not listed in the
  offline tree (nor found by offline search).
- **Ordering.** An older tree or tag response never overwrites a newer
  snapshot (a slow response that returns late is dropped).
- **Size.** The cached size counts UTF-8 bytes of the sealed records, not
  string length.
- **Precache.** `lib/local-search.js` and `lib/offline-cache.js` are on the
  static precache; the static cache is now `noteroot-static-v12-<hash>`.

## Consequences

- Supersedes ADR 0001: its Status becomes "superseded by 0009". The README
  list of ADRs gains this entry. The 0001 "revisit" trigger is met (mobile and
  flaky networks).
- Adds an IndexedDB layer, an outbox, a sync engine, tab coordination and
  idempotent server writes: the "roughly 1500+ lines" ADR 0001 estimated,
  now accepted. Not a replica: no batch `/sync`, no delta protocol, no
  leader-elected full vault.
- Divergence becomes normal, so conflict handling is part of the product, not
  an edge case (decided provisionally in #175).
- Notes are stored in the browser for as long as they are cached or dirty;
  the threat model (`docs/threat-model.md`) needs a browser-at-rest section
  (#158, #162).
- A single note's server state can advance while the browser holds an older
  `baseSha`; the 412 path is the only place it is reconciled.
- The server gains one optional header and a small bounded table of operation
  ids; requests without it are unchanged.
- `web/lib` coverage gate and `-race` Go tests apply to all of it.

## Alternatives considered

- **Stay online-only (ADR 0001).** Cheapest; but offline is read-only, the
  crash pad is the only buffer, and mobile and flaky networks are the stated
  reason to revisit. Rejected by #148.
- **Full local-first replica.** The browser holds the whole vault, with a
  delta protocol, batch `/sync`, and leader election. Large, duplicates the
  server's index, and conflicts with "files on disk are the source of truth",
  encrypted notebooks and the quota of mobile browsers. ADR 0001's rejection
  stands for this variant.
- **CRDT notes (for example Yjs).** Merges without conflicts but changes the
  storage model: notes are plain markdown files edited by other tools and
  committed to git, so the document would need a parallel CRDT state that can
  diverge from the file. Heavy dependency and server component for a
  single-user tool. Rejected; diff3 on plain text is the extension path.
- **Last-writer-wins / force overwrite on replay.** Simple; silently loses
  data. Rejected by the invariant.
- **Outbox in localStorage.** Synchronous, 5 MB, no transactions, no index.
  Rejected; the crash pad is migrated away from it.
- **Background Sync as the only trigger.** Not available on every browser;
  used as an additional, feature-detected trigger only.

## Downstream tickets

| Ticket | Section it implements |
| --- | --- |
| #149 | this ADR |
| #150 | Data model: stores, schema versioning, quota, crash pad import. Implemented in `web/lib/offline-store.js` (data layer only; no network, no UI, nothing calls it yet). v1 creates no `baseContent` field (provisional #175) and `meta` holds only `schemaVersion`; the sealing codec is the identity until #158 |
| #151 | Decision 2 (chokepoint queues instead of `OfflineError`), coalescing. **Implemented**, see "Offline note updates (#151)" below |
| #152 | Data model: identity (`tempId` to ULID), structural operations, folding and ordering rules. **Implemented**, see "Offline structure changes (#152)" |
| #153 | Sync engine rules; Tab safety. **Implemented**, see "Sync engine (#153)" |
| #154 | Conflict handling (conflict copy, `conflicts` store, resolution API; provisional per #175). **Implemented** for edit-edit, edit-delete, create-create and delete-edit in the engine (the last two with #152); the resolution dialog is #155 |
| #155 | Sync engine rules (status states: pending, syncing, paused needs login, conflicts, failed); uses `state` of the outbox |
| #156 | Exclusions (local search fallback in v1); Data model (`notes`, `tree`) |
| #157 | Exclusions: deferred, out of v1; built for images in 0.7.0 (outbox type `upload`, store `blobs`, schema 3): [ADR 0013](0013-offline-image-uploads.md) |
| #158 | Exclusions (encrypted and locked notebooks): implemented, exclusion list memory-only; Local data at rest: device key built for the IndexedDB store (0.6.0); read cache and crash pads sealed with the same key in 0.7.0 (#357); passphrase lock built in 0.7.0 (#356) |
| #159 | Decision 3 and 4 (`Idempotency-Key`, retention, no change cursor) |
| #160 | Service worker upgrade safety |
| #161 | Tested end to end across all sections (Playwright); depends on #160 |
| #162 | Documentation (README, architecture, api, ui-guide, threat-model) of all sections |
| #175 | Conflict handling: decided provisionally (conflict copy in v1, diff3 later; owner may overturn); diff3 built in 0.5.0 (#316) |

Scope changes forced on tickets: #154 follows the provisional decision in
#175 (conflict copy in v1; the three-way-merge criteria apply only when diff3
ships later); #158 implements the at-rest
mechanism the owner decides (proposed above), and its "optional" and "out of scope" lines are
superseded by the owner's decision on #158; #159 is limited to
`Idempotency-Key` handling (no change cursor); #160 changes `skipWaiting()`
behaviour; #157 is deferred.

## Open questions

1. **Conflict strategy (#175): answered provisionally.** Conflict copy in v1;
   diff3 deferred to a version after the offline epic, in-house and without a
   new dependency (built in 0.5.0, #316); resolution UI as described above. Autopilot decision, the
   owner may overturn it.
2. **At-rest mechanism (#158):** is the proposed non-extractable AES-GCM key
   in IndexedDB, wiped on sign-out, acceptable given that it does not stop a
   copy of the profile files? Is a stronger variant wanted (a passphrase
   wrapper, i.e. a key derived from a user secret, at the price of a prompt on
   every cold start)? Paths sealed (proposed) or a keyed hash of the path as
   store key? Which index fields stay in clear?
3. **Rename-edit: answered provisionally.** Treated as edit-delete in v1, no
   id-following (autopilot decision in #175, the owner may overturn it).
4. **Service-worker cache at rest:** sign-out already wipes the read cache.
   Answered: a plain-notebook delete wipes it (#324) and, since 0.6.0, so does
   a session the server reports as expired (#346, owner decision). Open: a
   browser that stays offline after the session ended, and a user who never
   signs out.
5. **Idempotency retention:** 7 days proposed; configurable? Maximum body
   size stored with the first result?
6. **Quota policy numbers:** eviction threshold for clean cached copies, and
   whether to warn before dirty data approaches the quota.
7. **`skipWaiting()` change (#160):** wait for replay end, or prompt the user
   in every case?
8. **Folders:** rename or delete of a folder with unsynced children: queue as
   one operation or expand to per-note operations?
9. **Deferred:** offline attachment upload (#157) to a later version; a
   change feed and a full replica not planned.
