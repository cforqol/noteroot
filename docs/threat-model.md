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
| Git history | High — the primary recovery mechanism |
| `state.db` | Low — rebuildable |

## Adversaries

1. **Network attacker** — mitigated by Traefik TLS. Assumes a valid cert chain.
2. **Unauthenticated internet** — mitigated by forward-auth. Only `/healthz` and
   `/readyz` are open, and they expose nothing sensitive.
3. **Disk theft / decommissioned hardware** — partially mitigated. LUKS at
   rest is the operator's job; backups are plaintext local files
   (encrypted offsite backup is deferred), so anyone holding the disk
   holds the notes.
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

## Explicitly out of scope

- **Hostile server operator.** We are the operator. This is the primary reason
  `zk` (zero-knowledge) is deferred.
- **Multi-user isolation.** One user, one trust domain.
- **Public sharing.** Everything is private; note and resource routes require auth.
- **Supply chain.** Go modules are pinned via `go.sum` but not vendored.
- **Side channels.** No defence against timing or cache attacks.

## Consequences

- `zk` is deferred; at-rest encryption plus encrypted backups are sufficient
  for the stated adversary set. Revisit if the server moves to a shared host.
- Backups are plaintext and local-only today; they must be encrypted
  (or kept on encrypted storage) because a stolen disk yields them with
  the notes. Encrypted offsite backup is deferred work, not a shipped
  mitigation.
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
- Every response carries a Content-Security-Policy (`default-src 'none'`,
  `script-src 'self' 'wasm-unsafe-eval' https://cdn.jsdelivr.net`,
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
  folder's contents) and the worker never keeps those, a `423` evicts what
  that request cached earlier, and engaging or re-engaging a lock purges the
  whole notebook's copies — so locked content is not readable offline at
  all. Otherwise the posture is that of
  adversary 3: whoever holds the device's browser profile holds what was
  read on it. Originals, exports and backups are never cached, and offline
  is read-only — nothing is written or queued locally.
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
  length. One deliberate exception: a failed plugin command answers with the
  plugin's own error text. See [architecture.md](architecture.md),
  "Logging".
- The log is also somewhere untrusted text lands, so what reaches it is
  bounded and attributed honestly. The request log's `user` is only an
  identity forward-auth or a bearer token established, never a raw
  `X-Auth-User` header on a route nothing authenticates or in auth mode
  `none`; `ip` is what `X-Forwarded-For`/`X-Real-IP` claim (there is no
  trusted-proxy setting, so treat it as a claim) and `remote_addr` is the
  peer that actually connected. `POST /api/v1/client-errors` writes
  browser-supplied text into the server log and, through the recent-errors
  ring, into the diagnostics bundle: it requires the same access as any
  mutation (forward-auth, CSRF checks), accepts one small fixed JSON shape
  (8 KiB body; message clipped to 2048 bytes, page to 256), is limited to 30
  requests per minute server-wide, and its text is JSON-escaped in the log
  and quoted in `recent-errors.log`, so a report can neither forge a log
  line nor flood the log. A Lua plugin's `print` is bounded the same way
  (4096 bytes per call, 50 lines per second per plugin).
- `/healthz` stays unauthenticated, accepting that it reveals that the service
  is running.
