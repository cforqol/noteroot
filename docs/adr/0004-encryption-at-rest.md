# ADR 0004 — Per-notebook encryption at rest

**Status:** accepted (phase 1 shipped; phase 2 open — see Limitations)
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

- **Format** (`internal/crypt`): `NRENC\0` magic, version byte `1`, 16-byte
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
  Covered: vault notes, trash notes (`.md`), local resource blobs. The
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
  <dir>` writes a decrypted copy of `vault/`, `trash/` and `resources/`,
  never modifying the source.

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
- `.git` is the sharp edge. History written **before** enable stays
  plaintext in `.git`; only new commits contain ciphertext. Enabling does
  not rewrite history.

## Limitations (phase 2, #93 stays partly open)

Not encrypted today: pre-enable git history; the search index (`index.db`),
`state.db`, drafts, the image transform cache and thumbnails, plugin and
integration data, `platform.db`; file names, tree structure and sizes; S3
backend blobs (not converted). An unlocked session caches notes in the
browser (the offline cache is purged on enable and on lock). Exporting an
unlocked notebook yields plaintext (and `.git` if included). Backups carry
ciphertext only for commits made after enable.

## Rejected

- **End-to-end / zero-knowledge** — the server needs plaintext to index,
  render and commit; this stays deferred (README, Deferred).
- **Full-disk or filesystem-level encryption inside the app** — operator
  territory (LUKS, ZFS); this ADR is for the notebook-scoped case where
  that is not available or not enough.
- **Reusing the content lock** — it is a gate in the UI, not a cryptographic
  boundary, and its password is verify-only (a hash).
