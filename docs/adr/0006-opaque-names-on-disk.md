# ADR 0006 — Opaque names, sizes and metadata for encrypted notebooks

**Status:** accepted, implemented (#205-#218)
**Date:** 2026-12
**Issue:** #192 (decision #205). Builds on ADR 0004 (#93).

## Context

ADR 0004 encrypts note and attachment content but leaves, "by design",
file and folder names, the tree, sizes and mtimes visible. A thief of the
disk or a backup therefore still learns what the notebook is about
(`taxes/2025-audit.md`, `clients/acme/`), how big it is and when it was
touched. Two further leaks were found while refining #192 and are not in
ADR 0004's list:

- autocommit messages are `noteroot: <actor> <action> <path>`, readable in
  `git log` of the encrypted vault (#206);
- `state.db` (paths, upload names) and the audit log in `platform.db`
  (paths) hold names in clear (#207).

## Decision

**Option C — opaque ids on disk, names inside the ciphertext.** Applies to
every encrypted notebook; no toggle. Enabling encryption produces the opaque
layout directly. A notebook encrypted before this release keeps plain names
until the owner converts it on request (#218, `POST
/n/{slug}/encryption/hide-names`, Settings → Encryption → "Hide file names…").

1. **Layout.** An encrypted notebook stores each note and daily note as
   `vault/<ab>/<id>` (no extension, no folders; `ab` is the first two hex
   characters of the id), where `id` is 128 random bits (hex), never derived
   from the name. Trash entries are `trash/<id>` with a sealed `<id>.json`
   record (original path, deletion data). Attachment blobs keep their ids
   as before.
2. **Header carries the truth.** Each file's sealed header holds the original
   relative path and the real mtime (format version byte `2`,
   `internal/crypt/format2.go`). Version `1` files stay readable (reads
   accept either form, so conversion is resumable).
3. **Manifest is a cache.** `vault/.nr-manifest` (encrypted, id → path) makes
   listing fast. It is rebuilt by scanning the sealed headers (ADR 0002
   spirit): losing it costs a rescan, never data. Rename and move edit the
   manifest only; the file keeps its id, so note history, which follows the
   id file, survives renames. The manifest is rewritten in full on each
   create and rename.
4. **Sizes and mtimes.** Content is padded to power-of-two buckets (from
   4 KiB; whole MiB above 1 MiB) before sealing; the header holds a sealed
   meta block (path, mtime), the plaintext is followed by zero padding and an
   8-byte length. Disk mtimes are normalized. Plaintext size and the real
   mtime come from `crypt.Inspect`, so they need the key. Attachment blobs
   also get a normalized disk mtime; the attachment GC reads the sealed upload
   time from the blob, and a locked or unreadable blob is never swept.
5. **Metadata stores.** The audit log of an encrypted notebook records the
   event and the notebook, no path or detail, and log lines about its notes
   print `<redacted>` for the path (the event bus carries a `Redacted` flag
   for plugins). `state.db` (identity map, edit locks, content locks and
   their sessions, upload file names) stores names through `crypt.PathCodec`:
   deterministic sealing (SIV style, the nonce is an HMAC of the padded name,
   names padded to 32 bytes, `nrn1:` prefix), so equality lookup and primary
   keys still work and rows decode with the key. Prefix renames and ordering
   move into Go for sealed rows. Opening goes through
   `state.OpenFor(path, root)`, which reads the keyring: unlocked seals,
   locked fails path operations with `crypt.ErrLocked` (HTTP 423). Enable and
   decrypt convert the rows as the first conversion unit (idempotent,
   resumable, followed by `VACUUM` and a WAL truncate, because an UPDATE
   leaves the old value in unused page space); until a row is converted,
   lookups match both forms, so a content lock is never missed mid-run. Equal
   names are visibly equal in the file, which is the price of lookup.
6. **Git.** Commit messages carry action and actor only. Tree objects hold
   only opaque ids. Note diff stays unavailable (409) for encrypted
   notebooks. When an older encrypted notebook is converted, its current
   history (whose trees list the old plain names) is archived encrypted into
   a second file, `.notebook/history/pre-opaque-layout.bundle`, and the
   repository restarts with the commit `noteroot: history before names were
   hidden archived`. The first archive, `pre-encryption.bundle`, is never
   overwritten; decrypting restores both as ordinary bundles.
7. **Locked notebooks.** A locked encrypted notebook lists nothing: the tree
   answers 423 `encryption_locked` and the browser asks for the password.
8. **Conversion.** Enabling is crash-safe and resumable: copy each file into
   the opaque layout, save the manifest, then remove the plain copy; orphans
   from an interrupted run are swept. Decrypting restores names, folders and
   mtimes. A notebook encrypted earlier is converted by the same job on
   request (#218): the password is always required (it unlocks the notebook
   and is throttled like unlock), the status gains `namesHidden` once the
   layout is opaque, and an interrupted run is finished with the ordinary
   resume. With the S3 notes opt-in (ADR 0007, #276) the conversion keeps
   the object store in step: converted bytes are put before the local file
   is replaced, old keys are removed after the flush, a final listing removes
   leftovers of a killed run, and a cache not marked complete is filled first
   so a note only the store holds is converted. A store call that fails
   pauses and retries (progress reports `paused`): an outage waits without a
   ceiling until the store returns or the server stops, ten timeouts in a row
   on one step fail the run (resume continues; `POST .../encryption/cancel`, #278, stops a run on request and resume finishes it later), and a
   refusal fails the run. A decrypt resumed after a kill finishes the notes
   it had already decrypted, so no sealed object stays.
9. **Recovery.** `noteroot decrypt` restores original names from the sealed
   headers even without the manifest. Notes that end up with the same path
   keep the later one as `<name>.conflict-<id8>`.
10. **Export and scans.** Notebook tar.gz, HTML zip and selection exports and
    attachment reference scans go through `vault.WalkNotes` / `ReadNote`, so
    they see both layouts.

## Alternatives

- **A — document only.** Free, but leaves the stated threat (disk theft
  reveals the subject matter). Rejected for the sensitive-notebook use.
- **B — encrypt each path segment.** No manifest needed, but tree shape,
  depth and name lengths leak, and rename of a folder rewrites every child.
- **D — filesystem or volume encryption.** Rejected as the app's mechanism
  in ADR 0004; it remains the operator's complement.

## Consequences

- **Residual leaks:** the number of notes, bucketed sizes, coarse write and
  commit timing, the existence of the notebook, the manifest's size, equal
  names being visibly equal inside `state.db`, and the offline cache of an
  unlocked browser.
- The per-folder emoji/color preferences file (`.notebook/folder-prefs.json`)
  names folders, so in an encrypted notebook it is sealed with the notebook
  key. A locked notebook answers 423 for it, never an empty list; enable
  seals an existing file and decrypt restores it (found by the #211 sweep).
- Out of scope, but the operator should know: plugin KV values and
  integration config hold whatever a plugin or integration stores,
  including paths. The name-leak sweep that guards the layout is described
  in [testing](../testing.md).
- Storage overhead from padding (about 25% on average for small notes).
- Listing and tree building need the manifest (or a header scan), so they
  require unlock; locked notebooks answer 423.
- Conversion rewrites every file and is crash-safe and resumable.
- #108 (resources and drafts into the vault), #46 (backups, restore drills)
  and #105 (storage switch) must use the same layout and id scheme.

## Known limits

- Notebooks encrypted before this release keep plain names until the owner
  runs the conversion (#218).
- The manifest is rewritten in full on each create and rename.

## Open points

- Padding bucket sizes may be tuned after measuring real notebooks.
- Numbering: 0005 is the login auth mode, 0006 this ADR. #149 (offline
  editing) also called its ADR "0005"; it must pick another number.
