# ADR 0004 — Per-notebook encryption at rest

**Status:** accepted (phases 1 and 2 shipped; residual limits below)
**Date:** 2026-12
**Issue:** #93

## Context

Until now a stolen disk, volume snapshot or backup held every note in clear
text; the only mitigation was the operator's own disk encryption. The
content lock (`internal/state/contentlock.go`, UI-only) hides content behind
a password but is explicitly **not** encryption: the bytes stay plaintext on
disk, in git, in the search index and in backups.

README still listed end-to-end (zero-knowledge) encryption as deferred, on
the grounds that it would roughly double the code paths. That stays true:
the server must still be able to render, search, index and commit notes
while a notebook is unlocked. What is wanted is narrower — files at rest in
a notebook are ciphertext, and the key exists only while the owner has
unlocked the notebook.

## Decision

Opt-in, **per notebook**, from Settings → Encryption. Not the content lock,
and independent of it.

- **Format** (`internal/crypt`; version `2` since #208, see ADR 0006, adds a
  sealed meta block and size padding, version `1` stays readable):
  `NRENC\0` magic, version byte `1` (`2` since ADR 0006), 16-byte
  random nonce prefix, then 64 KiB plaintext chunks each sealed with
  XChaCha20-Poly1305. The chunk nonce is the prefix plus the chunk counter;
  the AAD is the header plus a final-chunk flag, so reordering, truncation
  and moving a chunk or file elsewhere are all detected.
- **Key**: derived from a per-notebook password with argon2id (defaults
  t=3, 64 MiB, 4 threads, 16-byte salt; minimum password length 8). The
  `[encryption]` table in `notebook.toml` stores `enabled`, `pending`
  (`encrypt`/`decrypt` while a run is unfinished), `salt`, the KDF
  parameters and `key_check` — an HMAC-SHA256 of the key — so a wrong
  password is told apart from corruption. **No password or key is ever
  written to disk.**
- **Keyring** (`crypt.Keys`): unlocked keys live in server memory only,
  keyed by vault root and resources root. A restart locks every notebook.
- **Transparent layer**: `vault.Vault` and `resources.LocalStore` encrypt on
  write and decrypt on read when their root is in the keyring. Locked means
  `crypt.ErrLocked`, surfaced as HTTP 423 with code `encryption_locked`.
  Covered: vault notes, trash notes, local resource blobs (their on-disk
  names: ADR 0006). The
  resource sha is the sha of the **plaintext**, so dedup is unchanged.
- **Plaintext stays readable** inside an enabled notebook. An interrupted
  conversion therefore never strands or loses data; reads accept either
  form.
- **Conversion** (`notebooks.ConvertNotebook`): `crypt.ConvertFile` rewrites
  one file atomically in place (temp file, fsync, rename; mode and mtime
  kept; idempotent). The runner repeats passes until one changes nothing
  (at most 5), supports cancel on shutdown and resume, and records the
  `pending` marker in the manifest so an unfinished run survives a restart.
  While it runs, and while an encrypted notebook is locked, non-GET
  requests to the notebook are refused with 423 + `Retry-After`.
- **Recovery without the server**: `noteroot decrypt <notebook-dir> --out
  <dir>` writes a decrypted copy of `vault/`, `trash/`, `resources/`,
  `backups/` and `history/`, never modifying the source.
- **Git history (phase 2)**: on enable, once files are converted, the whole
  old history is bundled (`git bundle --all`) and written encrypted to
  `.notebook/history/pre-encryption.bundle` (0600; a temp file read back
  through the decryptor and hash-checked before rename). Only then is
  `vault/.git` removed and a fresh repository created with a single commit
  ("noteroot: history before encryption archived") of the already-encrypted
  files. The step is resumable and idempotent: a crash after the archive
  finishes the swap without touching it, and a failed archive leaves the old
  repository intact and the job failed ("could not move the git history;
  resume to retry"). Autocommit is paused around the swap and git runs with
  `GIT_CEILING_DIRECTORIES` so a missing `.git` never resolves to a parent
  repository. Decrypt turns the archive back into an ordinary bundle at the
  same path.
- **Search index (phase 2)**: an encrypted notebook's `index.db` is never
  written to disk. A shared in-memory SQLite is rebuilt lazily by the next
  search or update after unlock, dropped on lock, removed from disk on enable
  and at startup, and switched back to disk on decrypt.
- **Transform cache and downloads (phase 2)**: thumbnails and posters are
  stored as ciphertext, plaintext leftovers are never served, and the cache
  is wiped on enable and on lock. ffmpeg sources exist only in a RAM-backed
  directory (`/dev/shm`); without one, images serve the original and posters
  answer 503. Attachment downloads are served from memory with Range
  support. Locked: attachment and thumbnail GETs answer 423.
- **Backups (phase 2)**: enable converts existing backups. New backups of an
  unlocked encrypted notebook are sealed (`backup.Seal`: bundle and state
  snapshot encrypted, manifest sha256 refreshed to the ciphertext, so S3
  upload ships ciphertext; relevant to #46). A manual backup of a locked
  notebook is refused (423); the scheduler still backs it up, with a bundle
  of ciphertext commits only. Decrypt converts backups back.
- **Staged transfers (phase 2)**: `.notebook/transfers` (chunked uploads,
  import data, built exports) is wiped on enable and on lock.

## Consequences

- A thief of the disk, a volume snapshot or a backup taken after enable
  cannot read the notebook's notes and local attachments.
- A **forgotten password is unrecoverable.** There is no escrow, no reset
  and (yet) no password change or key rotation.
- A compromised *running* server while a notebook is unlocked is not
  defended against: plaintext and the key are in process memory.
- Search, diff and other plaintext-needing features depend on the unlock:
  search answers 423 while locked, and note diff answers 409 for encrypted
  notebooks (the git objects are ciphertext for new commits).
- Git history from before enable is no longer plaintext in `.git`, but it is
  no longer browsable either: it lives in an encrypted archive and is
  restored (as a bundle) only on decrypt. Commits made while encrypted hold
  ciphertext.

## Limitations

File and folder names, tree, sizes and mtimes are hidden by ADR 0006
(#192, implemented in #205-#217): notes are random ids on disk, names live in
the sealed headers, sizes are bucketed, `state.db` paths and upload names are
sealed, the audit log and commit messages carry no paths. Notebooks encrypted
before that release keep plain names until converted on request (#218,
`POST .../encryption/hide-names`; its second history archive is
`pre-opaque-layout.bundle`).

Still visible: the number of notes, bucketed sizes, coarse write and commit
timing, equal names being visibly equal inside `state.db`; `state.db`
(metadata only: content-lock hashes and salts, identity map; no note text);
plugin and integration config and `platform.db` (audit log without paths;
webhook secrets). The
unlocked server holds plaintext and the key in memory (the in-memory index
is freed, not zeroed, on lock) and an unlocked browser session caches notes
(the offline cache is purged on enable and on lock). Exporting an unlocked
notebook is plaintext by the user's choice. S3-backend attachment blobs are
not converted (use S3 SSE). Freed disk blocks of deleted plaintext files are
not securely wiped (filesystem/SSD dependent). Importing an archive with a
git history bundle into an encrypted notebook skips the history. No password
change or key rotation.

## Tested by

`web/e2e/encryption.spec.js` (#173) runs enable, lock/unlock, restart,
decrypt, offline `noteroot decrypt` and the wrong-attempt throttle against
the real binary, and checks that plaintext and the password never reach disk
(`.git` objects excluded, they are compressed), URL, console, storage, DOM or
server log. `web/e2e/encryption-conversion.spec.js` (#184) covers what a quick
seed cannot: E10 (a save during a running conversion is refused with 423 and
changes nothing; it works afterwards) and E11 (a server killed mid-run comes
back locked with an unfinished run, Resume... refuses a wrong password and the
right one finishes with no note or attachment lost or duplicated). It seeds
1500 notes on disk so the real conversion runs for seconds, polls the job
status, and fails with a clear message if the machine ever finishes first.

## Rejected

- **End-to-end / zero-knowledge** — the server needs plaintext to index,
  render and commit; this stays deferred (README, Deferred).
- **Full-disk or filesystem-level encryption inside the app** — operator
  territory (LUKS, ZFS); this ADR is for the notebook-scoped case where
  that is not available or not enough.
- **Reusing the content lock** — it is a gate in the UI, not a cryptographic
  boundary, and its password is verify-only (a hash).
