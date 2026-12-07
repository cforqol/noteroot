# ADR 0006 — Opaque names, sizes and metadata for encrypted notebooks

**Status:** accepted (design; implementation tracked in #206–#211)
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
every encrypted notebook; no toggle. Existing encrypted notebooks convert
on request (Settings → Encryption → "Hide file names"); new enables do it
as part of the conversion.

1. **Layout.** An encrypted notebook stores each note, daily note and
   trash entry as `<id>` with no extension, in a flat or lightly sharded
   directory (`ab/abcdef…`), where `id` is 128 random bits (hex), never
   derived from the name. Folders do not exist on disk.
2. **Header carries the truth.** Each file's encrypted header payload holds
   the original relative path, the real mtime and the type. Format version
   byte becomes `2`; version `1` files stay readable (ADR 0004 reads accept
   either form, so conversion is resumable).
3. **Manifest is a cache.** An encrypted `manifest` file (id → path) is
   written for fast listing. It is rebuildable by scanning headers (ADR
   0002 spirit): losing it costs a rescan, never data. Rename and move edit
   the manifest only; the file keeps its id.
4. **Sizes and mtimes.** Plaintext is padded to size buckets (powers of two
   from 4 KiB; large attachments to the next 1 MiB) before sealing; the
   padding length is in the header. File mtimes on disk are normalized to a
   fixed epoch; the real value is restored from the header after unlock.
   Shipped in #208 as format version 2 (`internal/crypt/format2.go`): the
   header carries a sealed meta block (mtime, path), the plaintext is
   followed by zero padding and an 8-byte length, and version 1 files stay
   readable. Plaintext size and the real mtime come from `crypt.Inspect`, so
   they need the key (a locked notebook shows the disk's values).
   **Exception:** local resource blobs keep their on-disk mtime, because the
   attachment GC ages unreferenced blobs by it; the upload time of an
   attachment therefore stays visible until #209 moves that into the header.
5. **Metadata stores.** Shipped in #207 and #212. The audit log of an
   encrypted notebook records the event and the notebook, no path or detail,
   and log lines about its notes print `<redacted>` for the path (the event
   bus carries a `Redacted` flag for plugins). `state.db` (identity map,
   edit locks, content locks and their sessions, upload file names) stores
   names through `crypt.PathCodec`: deterministic sealing (SIV style, the
   nonce is an HMAC of the padded name, names padded to 32 bytes), so
   equality lookup and primary keys still work and rows decode with the key.
   Prefix renames and ordering move into Go for sealed rows. Opening goes
   through `state.OpenFor(path, root)`, which reads the keyring: unlocked
   seals, locked fails path operations with `crypt.ErrLocked` (HTTP 423).
   Enable and decrypt convert the rows as the first conversion unit
   (idempotent, resumable, followed by `VACUUM` and a WAL truncate, because
   an UPDATE leaves the old value in unused page space); until a row is
   converted, lookups match both forms, so a content lock is never missed
   mid-run. Equal names are visibly equal in the file, which is the price of
   lookup.
6. **Git.** Commit messages carry action and actor only (shipped, #206).
   Tree objects hold only opaque ids.
7. **Recovery.** `noteroot decrypt` restores original names and tree from
   the headers, also when the manifest is lost and for the current (v1)
   layout (#210). Decrypt of a notebook restores names the same way.

## Alternatives

- **A — document only.** Free, but leaves the stated threat (disk theft
  reveals the subject matter). Rejected for the sensitive-notebook use.
- **B — encrypt each path segment.** No manifest needed, but tree shape,
  depth and name lengths leak, and rename of a folder rewrites every child.
- **D — filesystem or volume encryption.** Rejected as the app's mechanism
  in ADR 0004; it remains the operator's complement.

## Consequences

- **Still leaks:** file count, bucketed sizes, coarse commit and write
  timing, the existence of the notebook, and the manifest's size.
- Storage overhead from padding (about 25% on average for small notes).
- Listing and tree building need the manifest, so they require unlock;
  locked notebooks already answer 423.
- Conversion is a rewrite of every file and must be crash-safe and
  resumable (temp file, fsync, rename; manifest written last, scan on
  recovery).
- #108 (resources and drafts into the vault), #46 (backups, restore drills)
  and #105 (storage switch) must use the same layout and id scheme.

## Open points

- Padding bucket sizes may be tuned after measuring real notebooks.
- Number clash: #149 (offline editing) also calls its ADR "0005"; this ADR
  is 0006 to avoid a third clash.
