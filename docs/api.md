# HTTP API for other services

How another program reads and writes a notebook's notes. This is the
bearer-token machine API (#70, #91); the browser UI uses the session routes
(forward-auth header or, in login mode, a session cookie), which are not a
stable interface.

## Authentication

1. A person signed in through the proxy creates a token for **one
   notebook**: `POST /n/{slug}/tokens` with
   `{"name": "ci", "scopes": "note:read search:read"}`. The response
   carries the secret (`nrk_...`) **once**; only its SHA-256 hash is stored,
   so a lost token is revoked (`DELETE /n/{slug}/tokens?id=`) and replaced,
   never recovered. `GET /n/{slug}/tokens` lists names, scopes and last use,
   never secrets.
2. The service sends `Authorization: Bearer nrk_...` on every request. There
   is no forward-auth header, cookie or CSRF token on this surface.
3. A missing, unknown or revoked token is `401 invalid token`. A valid token
   without the route's scope is `403` with `{"error":"forbidden","missing":"note:write"}`.

Writes are attributed to the credential (`token:<name>`) in the audit trail
and on the event bus.

## Health and version

`GET /healthz` and `GET /readyz` are unauthenticated and carry a `version`
field: the build version string (#198). A release build reports the bare
`X.Y.Z`; a dev build reports `X.Y.Z+N` (milestone, build counter), e.g.
`0.3.0+2`. The same value appears in
`noteroot --version`, the diagnostics bundle and Settings → About.

## Login-mode session endpoints

Only meaningful with `NOTEROOT_AUTH_MODE=login` (#88, [ADR 0005](adr/0005-login-auth-mode.md)).
They are for the browser UI, not for other services: a service uses an API
token (above), and a bearer token is not accepted as a UI session. In
`forward` and `none` modes `login` and `logout` answer `404 {"error":"login mode is not enabled"}`.

| Method | Path | Auth |
|---|---|---|
| `GET` | `/api/v1/auth/session` | open |
| `POST` | `/api/v1/auth/login` | open, throttled |
| `POST` | `/api/v1/auth/logout` | session cookie |

**`GET /api/v1/auth/session`**: always `200`
`{"mode":"login","authenticated":true,"user":"alice"}`. `mode` is `forward`,
`none` or `login`; `authenticated` is false (and `user` null) when the
request has no live session, which is how the UI decides to show the
sign-in form.

**`POST /api/v1/auth/login`**: body `{"username","password"}` (JSON, max 4 KiB,
no unknown fields).

| Status | Meaning |
|---|---|
| `204` | Signed in. `Set-Cookie: nr_session=...; HttpOnly; SameSite=Strict; Path=/` (plus `Secure` over HTTPS), `Max-Age` = `NOTEROOT_SESSION_MAX`. |
| `400` | Malformed body. |
| `401` | `{"error":"invalid credentials"}`: the same answer for a wrong user and a wrong password. |
| `429` | `{"error":"too many attempts, try again later"}` with `Retry-After` (seconds). 5 failures per minute per client IP, 30 per minute overall; the check happens before the password is verified. |

**`POST /api/v1/auth/logout`**: no body; `204`, the session is removed and the
cookie cleared. Without a valid session it answers `401 {"error":"unauthenticated"}`.

**Cookie writes.** In login mode every other route answers
`401 {"error":"unauthenticated"}` without a valid `nr_session`. A mutating
request authenticated by the cookie must carry `Origin` or `Referer` (browsers
always do); without either it is `403 {"error":"origin required"}`, on top of
the usual content-type and origin checks. The session slides forward on use
(`NOTEROOT_SESSION_IDLE`, default 8h) up to `NOTEROOT_SESSION_MAX` (default 7d).

## Scopes

`resource:action[:qualifier]`, space or comma separated. `*` may replace the
resource or action. A qualifier narrows the grant: `note:read:projects/*`
reads only notes under `projects/`, and the request must then name a path
the qualifier matches. A path qualifier is matched against the normalized
path (`.`, `..`, `//` and `\` resolved), not the raw `?path=` value, so
`?path=projects/../a.md` does not satisfy `note:write:projects/*`. A path that
cannot be normalized matches no qualified grant, so a qualified token cannot
reach outside its subtree. A malformed scope rejects the whole list (a typo can
never widen access).

## Routes

Every route is under `/api/v1/n/{slug}` and uses the same handler, request
and response shapes as its browser counterpart. "Qualifier" is the request
value the scope's qualifier is matched against.

| Method | Path | Scope | Qualifier |
|---|---|---|---|
| `GET` | `/api/v1/n/{slug}/note` | `note:read` | `path` |
| `PUT` | `/api/v1/n/{slug}/note` | `note:write` | `path` |
| `PATCH` | `/api/v1/n/{slug}/note` | `note:write` | `path` |
| `DELETE` | `/api/v1/n/{slug}/note` | `note:write` | `path` |
| `GET` | `/api/v1/n/{slug}/raw` | `note:read` | `path` |
| `GET` | `/api/v1/n/{slug}/search` | `search:read` | — |
| `GET` | `/api/v1/n/{slug}/tree` | `tree:read` | — |
| `GET` | `/api/v1/n/{slug}/trash` | `trash:read` | — |
| `GET` | `/api/v1/n/{slug}/trash/note` | `trash:read` | `name` |
| `POST` | `/api/v1/n/{slug}/trash/restore` | `trash:write` | `name` |
| `GET` | `/api/v1/n/{slug}/resources` | `resources:read` | — |
| `GET` | `/api/v1/n/{slug}/resources/stats` | `resources:read` | — |
| `GET` | `/api/v1/n/{slug}/resources/{sha}` | `resources:read` | `{sha}` |
| `GET` | `/api/v1/n/{slug}/resources/{sha}/thumb` | `resources:read` | `{sha}` |
| `GET` | `/api/v1/n/{slug}/resources/{sha}/poster` | `resources:read` | `{sha}` |
| `GET` | `/api/v1/n/{slug}/resources/{sha}/refs` | `resources:read` | `{sha}` |
| `GET` | `/api/v1/n/{slug}/resources/{sha}/verify` | `resources:read` | `{sha}` |
| `POST` | `/api/v1/n/{slug}/resources` | `resources:write` | — |
| `DELETE` | `/api/v1/n/{slug}/resources/{sha}` | `resources:write` | `{sha}` |
| `GET` | `/api/v1/n/{slug}/export` | `export:read` | — |
| `GET` | `/api/v1/n/{slug}/note/export/archive` | `export:read` | `path` |
| `POST` | `/api/v1/n/{slug}/export/jobs` | `export:read` | — |
| `GET` | `/api/v1/n/{slug}/export/jobs/{id}` | `export:read` | — |
| `GET` | `/api/v1/n/{slug}/export/jobs/{id}/download` | `export:read` | — |
| `DELETE` | `/api/v1/n/{slug}/export/jobs/{id}` | `export:read` | — |
| `POST` | `/api/v1/n/{slug}/backup` | `backup:write` | — |
| `POST` | `/api/v1/n/{slug}/storage/reconcile` | `backup:write` | — |
| `GET` | `/api/v1/n/{slug}/backup/drill` | `backup:read` | — |
| `POST` | `/api/v1/n/{slug}/backup/drill` | `backup:write` | — |
| `GET` | `/api/v1/n/{slug}/backup/offsite` | `backup:read` | — |
| `GET` | `/api/v1/n/{slug}/collections` | `collections:read` | — |
| `GET` | `/api/v1/n/{slug}/collections/{id}/notes` | `search:read` | — |
| `POST` | `/api/v1/n/{slug}/collections` | `collections:write` | — |
| `PATCH` | `/api/v1/n/{slug}/collections/{id}` | `collections:write` | — |
| `DELETE` | `/api/v1/n/{slug}/collections/{id}` | `collections:write` | — |
| `POST` | `/api/v1/n/{slug}/encryption/cancel` | `encryption:write` | — |

Not on this surface, by design: folder create/move/delete (a path-qualified
scope cannot describe a whole subtree), notebook create/rename/delete,
token management, plugins and integrations. Those need a signed-in person.

A note on words: **integrations** are connections between noteroot and
external services (webhooks, Karakeep, Slink, S3), configured on the server;
they are not plugins. Their session routes keep the `integrations` name
(`/api/v1/integrations/*`, `/n/{slug}/integrations`, `/hooks/{slug}/{name}`):
the routes were not renamed and there are no aliases. Plugins (front-end
plugins, which run in the browser and have no API, and server-side (Lua)
plugins, under `/n/{slug}/plugins`) are a separate thing; see
[ADR 0010](adr/0010-plugins-vs-integrations.md).

### Conditional writes (`If-Match`, `If-None-Match`)

Note `PUT` takes `If-Match: "<sha>"` (the sha of the version the client read) or
`If-None-Match: *` (create only). A mismatch answers `412` with
`{"error": "precondition failed", "currentSha": "<sha>"}` (`"already exists"`
for a create-only write onto an existing path; `currentSha` is the version the
server holds now) and writes nothing. `If-Match: *` requires the note to exist.
`?force=1` on a `PUT` overwrites after a mismatch (the response then carries
`externalChange: true`). Delete to trash requires `If-Match` (`428` without it)
and answers `412` with `currentSha` when the note changed. The offline client
relies on exactly these answers: a `412` is settled as a conflict, never
retried blindly.

### Idempotent writes (`Idempotency-Key`, #159)

Note `PUT`, `PATCH`, `DELETE` and folder `POST`, `PATCH`, `DELETE` accept an
optional `Idempotency-Key` header (1-128 characters of `A-Z a-z 0-9 . _ : -`,
else `400`). Without it nothing changes. Auth, the CSRF Origin/Referer check
and the notebook breaker run before the key is looked at, so a key never
bypasses them.

- The first request with a key runs normally. When it answers 2xx, the status,
  `Content-Type`, `ETag` and body are stored in the notebook's `state.db`
  (the response only, never the request body; it names the note path, so an encrypted notebook ignores the key and keeps nothing).
- The same key with the same request (method, path and query, user,
  `If-Match`/`If-None-Match`, body) returns the stored answer, adds
  `Idempotent-Replayed: true`, and applies nothing again: no second write, no
  second git commit. This includes a delete replayed after the note is in the
  trash.
- The same key with a different request answers `422` and applies nothing.
- A different key for a create that already happened is a new request: with
  `If-None-Match: *` it answers `412` and overwrites nothing.
- An answer over 64 KiB is not stored (a warning is logged), so its replay is applied again.
- Failures (non-2xx) are not stored, so they can be retried with the same key.
- Keys are kept for 7 days and pruned on write. After that a replay is a normal
  request, which `If-Match` / `If-None-Match` still make safe. Keys are not
  secrets but are never logged with note content. The retention is fixed for
  now.
- The web client's offline replay (#153, #152) sends every queued operation
  with its operation id as the key: note create (`If-None-Match: *`), update,
  rename and move (`PATCH`), guarded delete (`If-Match`), and the folder create,
  rename or move, and delete. No server change was needed: a `412` on a
  create-only write or a guarded delete is what the client settles as a
  conflict, and a `404` on a delete or a `409` on a folder create as already
  done. A folder create that meets a file of that name answers `409` with
  `code: "exists_as_file"` (#334); the client keeps that operation as failed.
- Replay semantics in short: the key identifies one logical operation, so a
  retry after a lost answer returns the first result (`Idempotent-Replayed:
  true`); a changed request under the same key is `422` (the client then
  rotates the key once); a different key for work that already happened is
  settled by the `If-Match` / `If-None-Match` guards above (`412`), never by a
  duplicate write.

## AI assistant: tokens, tree flag and proxy route (#239)

Groundwork for the optional AI sidecar ([design](design/ai-assistant.md),
[ADR 0016](adr/0016-ai-assistant-decisions.md)). With `NOTEROOT_AI_URL` unset
none of the routes below exist and nothing else changes.

**Token label and expiry.** `POST /n/{slug}/tokens` takes two more optional
fields: `"expires_in": "720h"` (a Go duration from `1m` to `8784h`; any token
may carry one) and `"label": "ai"`. A token labelled `ai` must have
`expires_in`, may hold only `note:read tree:read search:read note:write:ai/*`
and cannot be minted for an encrypted notebook (`409`). The list and the
create response show `label` and `expires_at`. A token past its expiry gets
`401 {"error":"token expired"}` on every route. Rotation is mint, switch,
revoke; there is no renew. An AI token on a notebook that is encrypted later
is refused (`403`, `code: ai_encrypted_refused`) on every route except the
tree.

**`encrypted` flag.** `GET /n/{slug}/tree` and `GET /api/v1/n/{slug}/tree`
carry an explicit boolean on the root node, `"encrypted": true|false`, and the
header `X-Noteroot-Encrypted: true|false`. A client must treat an absent or
unknown value as encrypted (an older noteroot sends neither).

**Frontmatter check on `ai/`.** A write (`PUT note`) by an AI-labelled token
to a path that normalizes into `ai/` must carry a terminated frontmatter
block with only these keys: `source` (must be `ai`), `model`, `generated_at`
(RFC 3339), `run_id`, `prompt_hash`, `question` (at most 1000 bytes),
`retrieved_from` (at most 50 entries of `path`, `lines: [from, to]`, `etag`),
`confidence` (`grounded`, `partial` or `speculative`), `tags` (at most 20
plain tags), `title`, `id`. `source`, `model`, `generated_at`, `run_id`,
`confidence` and `tags` are required; single-line fields may not hold control
characters. Anything else is `422 {"code":"ai_frontmatter_invalid"}`. Writes by
other tokens and by a signed-in person are not checked.

**Proxy route.** Browser routes (session or forward-auth, CSRF on `POST`, the
notebook breaker check, and `423` for a locked notebook as on every
`/n/{slug}` route):

| Method | Path | Sidecar route |
|---|---|---|
| `GET` | `/n/{slug}/ai/health` | `/health` |
| `GET` | `/n/{slug}/ai/runs?limit=` | `/runs` (only `limit`, up to four digits, is forwarded) |
| `GET` | `/n/{slug}/ai/usage` | `/usage` (no query is forwarded) |
| `POST` | `/n/{slug}/ai/chat` | `/chat` |
| `GET` | `/n/{slug}/ai/chat/{run}/stream` | `/chat/{run}/stream` (SSE) |
| `POST` | `/n/{slug}/ai/chat/{run}/save` | `/chat/{run}/save` |
| `POST` | `/n/{slug}/ai/index/reconcile` | `/index/reconcile` |

`GET /n/{slug}/ai/usage` reads the ledger for the current UTC day and month
(the same boundaries the caps count from) and answers `200`:

```json
{"day_runs": 3, "day_cap": 200, "day_usd": 0.0412,
 "month_runs": 41, "month_usd": 0.87, "month_cap": 15}
```

`day_runs` and `month_runs` count distinct runs, including one that is still
running (its worst case is held until it settles); `day_usd` and `month_usd` sum
the ledger. `day_cap` (runs) and `month_cap` (USD) are the configured limits,
`0` meaning no cap. A failing ledger is `500` with the same message as `runs`;
a notebook without a chat backend is `503`. Like `runs`, it is refused with
`423` when the notebook is locked and with `403` `ai_encrypted_unsupported` for
an encrypted notebook. It needs the same session as the other routes but has no
rate limit of its own (only `chat` and `index/reconcile` are limited).

The list is fixed; `/hook` and anything else is not routed. `{run}` is
`[A-Za-z0-9_-]{1,64}` and the upstream path is built from the template, not
from the request. The sidecar must be on loopback (`http://127.0.0.1:PORT`,
`http://localhost:PORT`, `http://[::1]:PORT`) or a unix socket
(`unix:/abs/dir/ai.sock`, directory mode 0700); anything else fails start.

Forwarded request: only `Content-Type`, `Accept` and `Last-Event-Id` are kept
from the browser; `Cookie`, `Authorization`, forward-auth identity, forwarding
and hop headers and any `X-Noteroot-*` header are dropped. noteroot adds
`X-Noteroot-AI-Secret` (the `NOTEROOT_AI_SECRET` value; the sidecar compares it
in constant time and refuses a request without it), `X-Noteroot-Notebook`
(the slug) and `X-Request-Id`. Response: only `application/json` and
`text/event-stream` pass; the `Content-Type` is rewritten to
`application/json; charset=utf-8` or `text/event-stream`, `nosniff` is set,
and every other upstream header (`Set-Cookie`, CSP, CORS, `Location`) is
dropped. The response is `Cache-Control: no-store` and
`X-Noteroot-Offline-Cache: deny`. A redirect or another type is `502`.

Limits: `POST /chat` is 10 per minute per session (`429`, `Retry-After`); the
request body is at most 64 KiB (`413`); a request gets 30 s (`504`,
`code: ai_timeout`), a stream 5 minutes. SSE is flushed as produced, and a
browser that disconnects cancels the request to the sidecar.

Errors: sidecar down or unreachable `502 {"code":"ai_unavailable"}`; locked
notebook `423` (content lock, or `code: encryption_locked`); an encrypted
notebook that is unlocked `403 {"code":"ai_encrypted_unsupported"}`. A failing
sidecar does not count against the notebook's circuit breaker.

**Save an answer (#243).** `POST /n/{slug}/ai/chat/{run}/save` turns the
answer of a finished run into a note under `ai/`. Body (at most 16 KiB, `413`):

```json
{"question": "the question as asked", "path": "ai/optional-name.md", "preview": false}
```

`question` is required; `path` is optional; `preview: true` renders the note
and writes nothing. Answer: `200 {"path": "ai/...", "created": true,
"confidence": "grounded"}`; a preview adds `"content"` (the whole note,
frontmatter included). `created` is `false` when the note was already there
from an earlier attempt of the same run.

- **Path.** Without `path` the sidecar derives
  `ai/<date>-<slug>-<run8>.md` (UTC date, a slug of the question of at most 40
  characters, the first 8 characters of the run id). A given path must match
  `^ai/[a-z0-9._-]+(/[a-z0-9._-]+)*$`, end in `.md`, be at most 200 bytes and
  5 segments deep, and hold no `..`, `//`, backslash, `%` or segment starting
  with `.`. The model never supplies it.
- **Create-only.** The sidecar writes with its own token, `PUT
  /api/v1/n/{slug}/note?path=...` with `If-None-Match: *`; it never
  overwrites. A `412` whose existing note carries this run's `run_id` counts as
  success (a retry or a double click); a `412` on any other note is
  `path_exists`. `5xx`, `429` and transport failures are retried 3 times with
  jittered backoff.
- **Revalidation.** Before the note is built, every note the answer drew on is
  read again. A locked or removed one purges the run and the save is refused;
  one that changed is dropped from `retrieved_from` and from the notes
  `confidence` counts, so the grade can only fall.
- **Frontmatter** is the set the `ai/` check above accepts: `source`, `model`,
  `generated_at`, `run_id`, `prompt_hash`, `question` (flattened to one line, at
  most 500 bytes), `retrieved_from`, `confidence`, and `tags: [ai-unreviewed]`.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `bad_path` | the path is not an acceptable `ai/` path |
| 404 | `unknown_run` | no such run, or it was purged (a cited note was locked or removed) |
| 409 | `path_exists` | a different note is at the path; choose another name |
| 409 | `nothing_to_save` | the run has no finished answer |
| 409 | `encrypted` | the notebook is encrypted at rest and unlocked; saving is not supported |
| 423 | `locked` | notebook, folder or note content lock (from the sidecar) |
| 423 | `encryption_locked` | the notebook is encrypted and locked (answered by the proxy) |
| 502 | `write_refused` | noteroot refused the write (token scope, frontmatter check) |
| 502 | `write_failed` | noteroot could not be written; download the note instead |
| 503 | `save_unavailable` | saving is not available for this notebook |

**Path normalization differs on the two sides.** noteroot canonicalizes the
`path` query globally, so `ai//x.md` and `ai\x.md` reach it as `ai/x.md` and
can never leave `ai/`. The sidecar does not rely on that: it rejects such
variants as `bad_path` before any request is made.

**Notes list.** `GET /api/v1/n/{slug}/notes` was not built. Measured on 20 000
notes in 220 folders: the tree answers in 2.1 MB; the time (about 3.4 s warm)
is the vault walk, which a flat list with `since` would repeat, so it would
save bytes on loopback and not time. The sidecar's reconcile uses the tree
(`size`, `modTime`). Revisit if a vault of 100 000 notes or more shows the
tree over 10 MB or a sweep over 10 s.

## Archive import (browser API)

`POST /n/{slug}/import/archive` (#140) imports notes and their attachments
from a foreign archive (`.zip`, `.tar`, `.tar.gz`/`.tgz`; RAR and 7z are disabled for now).
It is a forward-auth route used by the UI (CSRF-protected, not on the bearer
token surface above); a noteroot export goes through `POST /n/{slug}/import`
instead.

Query: `dest=<folder>` (target folder inside the notebook, default the root),
`dry_run=true` (preview, nothing written), `name=<filename>` (original file
name, used to pick the format when the body is raw). The body is the raw
archive or a multipart `file` field.

```json
{"dryRun": true, "format": "zip",
 "notes": [{"source": "a/b.md", "path": "dest/b.md", "status": "created",
            "message": "", "attachments": 2, "skippedRefs": 1}],
 "summary": {"notes": 1, "attachments": 2, "skippedRefs": 1, "errors": 0}}
```

- Notes are `.md`, `.markdown`, `.txt`, `.html`, `.htm`. A non-markdown note
  gets a `# <file title>` header followed by the whole original body.
- Attachment references (markdown links/images and `<img src>`) are resolved
  relative to the note, then the archive root, then by file name anywhere in
  the archive, so the resource folder can have any name. Resolved files are
  uploaded through the normal resource pipeline (policy, quota, dedup,
  journal) and the reference is rewritten to the resource link. A reference
  that cannot be resolved is left as written and counted in `skippedRefs`.
- An existing note is never overwritten: the new note's name gets ` (2)`.
- Tags of the other application become noteroot tags (#303). For Markdown
  notes (`.md`, `.markdown`) the frontmatter keys `tags`, `tag`, `keywords`
  and `labels` (a list, or a text split at commas and white space; a leading
  `#` is dropped) and the `#hashtags` of the body (not in fenced code or code
  spans; headings, link anchors and numbers such as `#123` are not tags) are
  merged, without duplicates (case-insensitive, the first spelling wins, at
  most 100), into one `tags` list; the alias keys are removed. The rest of the
  frontmatter keeps its order and comments and the body is not changed. A
  note whose frontmatter is not valid YAML or not a mapping, and a note
  without tags, is written as it is. Notes converted from `.txt` or HTML get
  no tags.
- Staging (#303): the archive is extracted into a fresh directory of the
  notebook's `.notebook/.import` folder (outside the vault, mode 0700), which
  is removed when the request ends; a directory older than a day (a killed
  request) is removed by the next import. An encrypted notebook stages only
  in the memory-backed directory used for transforms (`/dev/shm`), so its
  plaintext never reaches disk; a host without one answers `503` and imports
  nothing.
- Attachment name and type (#191): if the archive contains noteroot's
  `resources.json` manifest (written by the zip download below), each
  attachment keeps its original filename and MIME type. Without it the
  filename is the member's own name and the MIME is taken from the
  extension, then content sniffing (`http.DetectContentType`), then
  `application/octet-stream` (logged at Warn, `attachment type unknown`).
  The manifest is only a hint: a malformed one is ignored with a Warn, the
  MIME is still checked against the resource policy and SVG is still
  rejected. Note links to imported attachments are rewritten to the new
  `/n/<slug>/resources/<sha>`.
- Extraction limits: 10000 entries, 50 MiB per entry, 2 GiB total. Path
  traversal, absolute paths and duplicate entries are rejected; symlinks and
  OS metadata (`__MACOSX`, `.DS_Store`) are ignored; password-protected
  archives are rejected. A bad archive writes nothing.
- Errors: `400` corrupt, unsafe, encrypted or no notes found; `413` too
  large; `415` unsupported type; `503` an encrypted notebook on a host without
  a memory-backed temporary directory; plus `423`/`507` as elsewhere.

## Zip download of notes (browser API)

`GET /n/{slug}/export/selection?attachments=1` (#190) streams the selected
notes as a zip. With `attachments=1`, each referenced resource is written at
exactly the path its note links to: a site-absolute link
`/n/<slug>/resources/<sha>` becomes the entry `n/<slug>/resources/<sha>`, a
relative link is resolved against the note's folder; query and fragment are
dropped and percent-escapes decoded; one entry per distinct path. Path
traversal and entries that collide with a note are rejected (Warn). Notes are
exported unchanged. The legacy `resources/<sha>` entries are no longer
written. `resources.json` (sha, original filename, MIME, size) is still
included and is read back by archive import.

## Notebook tags (browser API)

`GET /n/{slug}/tags` (#222) answers `200` with the tags body once the
notebook's index is up to date. When the first index build is still running
after 500 ms, it answers instead. This holds for plain notebooks and, since
#258, for encrypted notebooks after unlock:

```
202 Accepted
Retry-After: 1
{"building": true, "indexed": 1200, "total": 5100}
```

The build usually already runs by then: opening the notebook (`GET
/n/{slug}/tree`) starts it in the background (#257). Encrypted notebooks are
not warmed that way: their build starts on the first tags request after unlock.

`indexed` is the number of notes read so far and `total` the number found.
It never carries a partial tag list. Repeat the request (the web UI polls
every second); requests join the same build, and the final one answers `200`.
If the build fails, one request gets `500` `{"error":"index update failed"}`
and the next one retries. Locking an encrypted notebook cancels a running
build; unlocking again starts a fresh one. A locked notebook still returns
empty tags. Search and note open are
unchanged and still wait for the index.

## Notebook duplicates (browser API)

`GET /n/{slug}/duplicates` (#262, parent #43) lists groups of near-duplicate
notes found by SimHash fingerprint. It uses the same authentication as the
tags and search endpoints. It is read only: it never writes, merges or
deletes a note.

Query parameters, both optional:

| Parameter  | Range    | Default                   | Meaning |
|------------|----------|---------------------------|---------|
| `distance` | 0 to 16  | 10 (`index.NearDistance`) | Largest Hamming distance between two fingerprints that links two notes |
| `limit`    | 1 to 200 | 50                        | Largest number of groups returned |

A value that is not a whole number or is outside the range answers `400`
`{"error": ...}`.

```
200 OK
{"distance": 10,
 "groups": [
   {"size": 3,
    "notes": [
      {"path": "a/one.md", "title": "One", "distance": 0},
      {"path": "a/two.md", "title": "Two", "distance": 2},
      {"path": "b/three.md", "title": "Three", "distance": 7}]}]}
```

- A group is a set of notes linked by fingerprint distance (single linkage):
  a note joins a group when it is within `distance` of any member, so two
  members of a group can be further apart than `distance`.
- `size` is the real number of notes in the group. `notes` lists at most 20
  of them, in path order, so `size` can be larger than the list.
- `distance` on a note is the Hamming distance to the first note of the
  list, which therefore has distance 0.
- Groups are sorted by size, largest first, then by the path of the first
  note. The answer is fully deterministic for a given index.
- Notes without a fingerprint (under 20 words) are skipped and never appear.

While the first index build is still running, the endpoint answers like the
tags endpoint: `202 Accepted` with `Retry-After: 1` and the body
`{"building": true, "indexed": 1200, "total": 5100}`. Repeat the request
until it answers `200`.

Other answers: `423` `{"error":"encryption_locked"}` for a locked encrypted
notebook (an unlocked encrypted notebook works on its in-memory index), and
`404` for an unknown notebook.

Logging: DEBUG records the notebook slug and counts, WARN records a bad
parameter, ERROR records an index failure. Paths and titles are never
logged.

## Notebook comments (browser API)

`GET /n/{slug}/comments` (#363) lists the comment notes of a notebook. A
comment is an ordinary note at `DIR/_comments/ID.md` (`DIR` is the folder of the
commented note), linked from the commented note by the wikilink
`[[ID|selected text]]`; this endpoint reads the index to list them. It uses the
same authentication as the tags endpoint, is read only, and never returns a
comment's body (open the note for that).

Query parameter, optional: `limit`, 1 to 500, default 500, the largest number
of comment notes returned. A value outside the range answers `400`
`{"error": ...}`.

```
200 OK
{"comments": [
  {"path": "a/_comments/01HV...XYZ.md", "id": "01HV...XYZ",
   "title": "Comment: the selected text",
   "linkedFrom": ["a/note.md"], "orphan": false},
  {"path": "_comments/01HW...ABC.md", "id": "01HW...ABC",
   "title": "Comment: another quote", "linkedFrom": [], "orphan": true}]}
```

- A comment note is a markdown file directly in a folder named `_comments`,
  at any depth. The list is in path order; `[]` when there are none.
- `linkedFrom` names the notes that link to the comment. `orphan` is true when
  no note links to it (the link text was deleted or unlinked; the note is
  kept).
- Content locks: comments are not available on a note covered by any content
  lock (the browser does not offer them). A comment behind an unopened lock is
  left out of the list, and so is a comment that any note linking to it, found by
  the index's backlinks, has behind an unopened lock; so no name of a locked note
  is listed. Every route that answers with the text or title of one requested
  path applies the same rule and answers `404` like a missing note: `GET note`,
  `GET raw`, `GET note/history`, `GET note/diff`, `GET note/at`, `GET note/export`,
  `GET note/export/archive` and `GET trash/note` (a trashed comment is hidden
  while any content lock of the notebook is closed, because the links into the
  trash are gone). Routes that list notes leave a hidden comment out: search and
  collection results, `GET export/selection`, `GET export` and `GET export/html`
  (and the archive an export job builds), the `outgoing` and `backlinks` of a note,
  `GET tags`, `GET duplicates` (a group that falls below two notes is dropped),
  `GET resources/{sha}/refs` and `GET integrations/karakeep/bookmarks`. A comment
  nothing links to is not covered. If the lock state, the lock list or the index
  cannot be read, every comment is treated as locked (the list is empty, a read is
  `404`). The index is refreshed at most every 2 s on these checks: a link written
  behind the server's back (a file edited on disk) shows after up to 2 s, while
  every write through the API refreshes at once. The backups are not filtered
  (advisory lock, see [threat-model.md](threat-model.md)); the git history bundle
  of a notebook export is left out while any lock is closed (see "Content locks
  and bulk routes" below).
- Importing a single-note archive (`POST /n/{slug}/note/import`) applies the lock
  to every path in it, the note and its comments, dry run included: a blocked path
  is an entry with status `error` and is not written, with one message whether or
  not its content is identical. At most 1000 comment notes and 16 MiB of them are
  taken (extras are error entries), and a comment file name must equal the `id`
  in its frontmatter.
- Not filtered here: `outgoing` and `backlinks` of the note endpoint still
  list comment paths; the browser separates them.

While the first index build is still running the endpoint answers `202
Accepted` with `Retry-After: 1` and `{"building": true, "indexed": ..,
"total": ..}`, like the tags endpoint. A locked encrypted notebook answers
`423` `{"error":"notebook is locked","code":"encryption_locked"}`; an unknown
notebook `404`. Logging: DEBUG records the slug and a count, WARN a bad limit,
ERROR an index failure; paths, titles and quotes are never logged.

## Note history (browser API)

Three read routes show the git history of one note. A note's commits appear after
the next git flush, about 60 s after a write unless the client asks for it
sooner with `POST /n/{slug}/git/flush` (below). Commit subjects read
`noteroot: [<actor>] <action> <path>` (actions write, create, move, delete,
restore, import); the actor is omitted when there is no sign-in.

`POST /n/{slug}/git/flush` (CSRF-checked, same auth as other writes) commits
what is pending now and answers `204`; `404` for an unknown notebook. It only
brings a coming commit forward: a clean tree makes no commit, bulk operations
keep batching, and a repository held back while its history is restored from
the store stays held. A git failure is logged and the marks stay queued.
The web client calls it after Restore this version and after Done.

- `GET note/history?path=&limit=&before=` lists the commits of the note, newest
  first. `before=<hash>` pages toward **older** commits: it returns the commits
  behind that one (its parent and earlier), not the newer ones.
- `GET note/diff?path=&from=&to=` returns the diff between two commits. `from`
  may be `<hash>^` (the parent of that commit); for the first commit of a
  repository, which has no parent, the diff shows the whole file as added.
- `GET note/at?path=&hash=` returns `{"text": "...", "hash": "..."}`: the text of
  the note as of that commit. The History window uses it to restore a version:
  the client saves that text with an ordinary `PUT note`, a **new** revision, so
  history is append-only and nothing is rewritten. The route reads one file blob
  only (never a folder listing) and refuses a version over 8 MiB. `400` for a
  missing path or a hash that is not a full commit hash, `404
  {"error":"version unavailable"}` when the path is not a file at that commit
  (or the version is too large), `409` for an encrypted notebook.

`diff` and `at` answer `409` for an encrypted notebook. All three apply the
content locks like `GET note`: a note behind a closed lock is refused and a
hidden comment answers `404` (see "Notebook comments" above). `history` and
`diff` also refuse a path under a closed **folder** lock; `at` reads only the
single file path named in the request.

## Collections (saved searches)

A collection (#259, parent #40) is a saved search: per notebook, `{id, name,
query}`. `id` is 16 hex characters assigned by the server. The same handlers
serve the session routes `/n/{slug}/collections...` and the bearer routes
`/api/v1/n/{slug}/collections...` (see the table above). Scopes: listing needs
`collections:read`; create, patch and delete need `collections:write`;
evaluating needs `search:read`, not `collections:read`, because it returns
note text (titles and snippets).

| Method | Path | Body | Result |
|---|---|---|---|
| `GET` | `/n/{slug}/collections` | — | `200` `{"collections":[{"id","name","query"}]}` |
| `POST` | `/n/{slug}/collections` | `{name, query}` | `201` the collection; `400` invalid; `409` name taken or too many collections |
| `PATCH` | `/n/{slug}/collections/{id}` | `{name}` and/or `{query}` | `200` the collection; `400` when neither is given |
| `DELETE` | `/n/{slug}/collections/{id}` | — | `204`; the notes are untouched |
| `GET` | `/n/{slug}/collections/{id}/notes[?limit=N]` | — | `200` `{"collection":{...},"query":"...","hits":[{"path","title","snippet","rank"}]}` |

Limits:

- `name`: 1 to 80 characters after trimming, unique per notebook ignoring case
  (and after trimming). A duplicate answers `409`.
- `query`: 1 to 500 characters.
- Neither field may contain control characters.
- At most 200 collections per notebook; creating one more answers `409`.
- Unknown JSON fields are rejected with `400`. Request bodies are limited to
  8 KiB.

Errors: `404` for an unknown notebook or collection. `423`
`{"code":"encryption_locked"}` for every collections route while an encrypted
notebook is locked, never an empty list.

**Evaluation.** Membership is by query only. `GET .../{id}/notes` runs the
same search as `GET /n/{slug}/search` with the stored query and the same
`limit` (default 50, maximum 200). Notes in any folder can match. No match
answers `200` with an empty `hits` list. A query that search would reject
answers the same `400` as search. Notes behind a content lock are dropped from
`hits`, as in search.

**Storage.** The list is the file `collections.json` in the notebook's app
directory (`.notebook/`), `{"version":1, ...}`, written atomically. When the
notebook is encrypted the file is sealed with the notebook key, like
`folder-prefs.json`. It is not in `state.db`, so it survives a `state.db` or
index rebuild. A corrupt file, or one with a newer version than the server
knows, is an error (`500`); it is never read as an empty list.

Logging: INFO `collection created`, `collection updated`, `collection deleted`
and `collection evaluated` with the notebook slug, the collection id and
counts only. Names and queries are never logged.

## Hidden sidebar sections (browser API)

The owner can hide sidebar sections (#277). The choice is per user and is
kept on the server, so it follows the user to other devices. These are
session routes only (forward-auth header or, in login mode, a session
cookie; `PUT` also needs the CSRF check like any mutation). They are not on
the bearer-token table and have no scope: a request with an API token is
refused with `401`.

| Method | Path | Body | Result |
|---|---|---|---|
| `GET` | `/api/v1/user/sidebar` | — | `200` `{"hidden":[ids, sorted]}`; empty list when nothing is hidden |
| `PUT` | `/api/v1/user/sidebar` | `{"hidden":[ids]}` | `200` `{"hidden":[ids]}`; replaces the whole list |

The list is a deny list: a section is shown unless its id is in `hidden`, so
a section added to the web registry later is shown by default. Hiding only
removes the sidebar entry; the section's data, routes, search and links keep
working. Ids the web does not know are stored as given and ignored when
drawing.

`400` when:

- the body is not `{"hidden":[...]}` (a missing `hidden` counts);
- an id is not 1 to 32 characters of lowercase letters, digits and hyphens,
  starting with a letter;
- there are more than 32 ids;
- the list names `trash`; the error says the trash section is always visible
  and cannot be hidden.

`500` when the file cannot be read or written; the message is generic and
holds no path.

**Storage.** The file `user-prefs.json` in the data directory
(`internal/userprefs`), keyed by user. Each user sees only their own entry.
With no authentication (`AuthNone`) there is no user, so everyone shares one
entry. Writes to the file are serialized, so concurrent saves do not lose each
other. A file that no longer parses is moved to `user-prefs.json.damaged-<time>` before
the next save and a WARN `user preferences file was unreadable and was set
aside` is logged (file name only). Ids the web does not know are kept as stored
and ignored when drawing.

Logging: INFO `sidebar sections updated` with the count of hidden sections
only; no user name and no ids.

## Notebook rename and delete with the object store (browser API)

`PATCH /api/v1/notebooks/{slug}` (rename) and `DELETE /api/v1/notebooks/{slug}` are session routes, not on the bearer table above. With the S3 notes opt-in (`NOTEROOT_S3_NOTES`, #279, #280) they also move the notebook's objects; without it they make no store call and answer as before.

| Route | Extra answers with the opt-in |
|---|---|
| `POST /api/v1/notebooks` | `409` the notebook would live in the object store (the global default is external) and objects already sit under its slug (left by an earlier notebook of that name that was moved back or deleted on disk; noteroot never deletes from the store, remove them in the bucket); `503`, `504`, `502` as below. A notebook created while the default is disk, or after notebooks were moved one by one, follows the global default, that is disk unless the whole server was switched (#360). |
| `PATCH /api/v1/notebooks/{slug}` | `409` the object store already holds data under the new name; `503`, `504`, `502` store unavailable, timed out or failing (also when the retry of leftovers from an earlier rename or delete fails); `423` the usual store refusal. On any of them the notebook keeps its old slug. |
| `DELETE /api/v1/notebooks/{slug}` | `409` the archive prefix is not empty (a second delete of the same slug in the same second; retry a second later); `503`, `504`, `502`, `423` as above; the notebook stays. On success the objects are under `archived_notebooks/<slug>-<unixtime>`; `archived` names the local archive. |

A failed removal of old objects after a successful rename or delete is not an error answer; it is logged at WARN and the old prefix is recorded in `store-cleanup.json` (data directory). The cleanup is retried at server start and before any notebook is created, renamed or deleted; if it fails, that operation answers 503, 504 or 502, so a slug is never reused over leftovers. A prefix whose notebook is registered again is dropped untouched. Accepted limits: no lock covers a move, so a note deleted during the copy comes back at the new prefix (the reconcile pass removes it), and a request that resolved the old slug just before the rename may leave one orphan object under the old prefix. Details: [ADR 0007](adr/0007-s3-durable-store-local-cache.md).

## Locked notebooks

A content lock (notebook, folder or note password) is a person's gate and
has **no token equivalent**: a service cannot unlock, and the lock password
is never a service credential. Every route above answers `423 Locked`
(`{"error":"locked","path":...}`) for locked content, or leaves it out of
the response. `internal/httpapi/api_lock_audit_test.go` asserts this for
every route in the table with a token holding every scope.

### Content locks and bulk routes

A lock covers its path and everything under it: a notebook lock the whole
notebook, a folder lock `dir/` and what is inside, a note lock one note. "Open"
means this request holds a session for the lock (the per-notebook cookie of a
person who typed the password); a token never does. What each bulk route does
for a lock that is not open (#372):

| Route | Notebook lock | Folder or note lock |
|---|---|---|
| `POST import`, `POST import/jobs/{id}/complete` | every note entry is an `error` entry | the entries under the lock are `error` entries; the others are imported |
| `POST import/archive` | every note is an `error` entry | notes whose destination is under the lock (or whose numbered name is) are `error` entries |
| `GET export`, `GET export/html`, `POST export/jobs`, `GET /api/v1/n/{slug}/export`, `POST /api/v1/n/{slug}/export/jobs` | `423` | the notes under the lock (and the comments of locked notes) are left out |
| `GET export/selection` | `404 nothing to export` | the notes under the lock are left out |
| `PATCH folder`, `DELETE folder`, `POST trash/restore-folder`, `DELETE trash/folder` | `423` | `423` when the folder or an ancestor is locked, or any lock inside it (`path` of the lock in the answer) is not open; a move is checked at its source and at its destination |
| `POST trash/restore` | `423` | `423` when the place the note came from is under the lock |
| `PUT folder-prefs` | `423` | `423` when the folder or an ancestor is locked |
| `GET folder-prefs`, `GET tags`, `GET duplicates`, `GET resources/{sha}/refs`, `GET integrations/karakeep/bookmarks`, `backlinks` and `outgoing` of a note | nothing is listed | a note under the lock is not listed; a tag left with no visible note is dropped; a locked folder itself is still listed in `folder-prefs` (the tree shows it too) |

- Import: the decision is made on the canonical path of each entry, before the
  vault is read, in a dry run and when applying, so an entry under a lock answers
  `error` with the message `locked: unlock it before importing here` whether its
  content is identical to the note's or different, and is not written. The
  bundled git history (`history.bundle`) is not grafted in while any lock is
  closed; the answer then carries `"historySkipped": true`. A lock state that
  cannot be read refuses the whole import, every entry point and a dry run
  included, with `503 {"error":"lock_state_unavailable"}` before the archive is
  looked at (see the table below).
- Export: a skipped note is counted, never named. The streamed exports set
  `X-Noteroot-Export-Skipped: <n>` (a zip of the selection too); an export job
  reports `skipped` and, when the history was left out, `historyOmitted: true` in
  its status. The git history bundle holds every note, so it is omitted while any
  lock is closed for the request (including a lock the request cannot open that
  covers a single note elsewhere): the streamed exports then set
  `X-Noteroot-Export-History: omitted`. A request that holds every lock gets the
  full export with the history. An unreadable lock state skips every note. The
  header and the `skipped` field reveal a count only, never a name; the count
  does depend on what exists behind a lock, so a selection of one path inside a
  locked folder answers `skipped=1` or `404 nothing to export` according to
  whether the note exists (an existence hint of one bit per path, accepted: the
  tree lists a locked folder's name anyway).
- Folder routes: the lock is keyed by path and does not travel with the folder, so
  a move or delete that covers a lock the request has not opened is refused;
  locks are not re-keyed. A request that holds every lock under the folder may
  move it, and the locks then stay at the old paths (the moved notes are no
  longer covered).
- Plugins and hooks run without a session. The note store they use reads only
  notes that no lock covers (a covered path reads as missing) and refuses writes
  to a covered path, whatever the person who triggered the plugin has open. A
  lock that is open for the signed-in person still hides its notes from plugins:
  a plugin cannot enter a password and its output (a note it writes, a list it
  builds) would carry what the lock hides to whoever reads it later. A plugin
  write whose lock list cannot be read fails with an error (closed). The lock
  list is cached for 2 s per notebook and dropped when a lock is set or removed
  through the API.
- Trash: deleting one entry or emptying the whole trash (`DELETE trash`,
  `POST trash/purge?all=1`) needs the locks of the place the note came from (all
  locks, for the whole trash) open, as a restore does.

#### When the lock state cannot be read, and what a client can cause

All lock decisions read the notebook's state database on a context of their own,
detached from the request (`context.WithoutCancel`, bounded at 10 s). A client
that disconnects, half-closes the connection or times out cancels its request
context, and that must never open a lock: the answer to such a request is the
answer the lock gives (`423` and so on), whether or not the client is still
there to read it. The state database is never renamed or recreated because of
such a failure: it is quarantined (`state.db.corrupt`, a new empty database in
its place, an ERROR in the log) only when SQLite itself reports a corrupt or
not-a-database file or a failed integrity check; a cancelled or expired context,
a busy database or an I/O error is returned as the error it is and the file is
left alone. A quarantine still discards the locks, sessions and note identities
it held (recover them from a backup); it cannot be caused through the API.

What is left is a state database that is busy for longer than its 5 s timeout, or
missing or unreadable on disk. Then:

| Route | Lock state unreadable |
|---|---|
| import (`import`, `import/jobs/{id}/complete`, `import/archive`, `note/import`), dry run included | `503 lock_state_unavailable`, nothing read or written |
| `POST folder`, `PATCH folder`, `DELETE folder`, `POST trash/restore-folder`, `DELETE trash/folder`, `POST trash/purge?all=1` | `503 lock_state_unavailable` |
| bulk reads: exports (skipped notes), `folder-prefs`, `tags`, `duplicates`, `resources/{sha}/refs`, `karakeep/bookmarks`, `backlinks` and `outgoing`, comments | nothing is listed, every note skipped |
| `GET search` (and saved searches) | no hit |
| plugin note store (read and write) | an error |
| one-note routes (`GET`, `PUT`, `DELETE note`, `raw`, `history`, `note/export`, rename, single trash restore and delete), `GET tree` | `503 lock_state_unavailable`, nothing read or written (the tree is not served) |
| lock set and remove (`PUT`/`DELETE contentlock`) | `500`, nothing changed |
| attachment and image `Cache-Control` | `no-store` |
| trash retention sweep (boot, schedule, settings save, `POST trash/purge`) | skipped, nothing is purged |

Everything fails closed (SEC-19.1): when nothing says whether a note is locked, no
route guesses. The cost is availability: a notebook whose `state.db` cannot be
read (busy beyond its timeout, an external exclusive lock, permissions, I/O)
answers `503` on every guarded route until that is fixed, whether or not it holds
any lock, because the lock list is what cannot be read. A notebook without a
`state.db`, or whose damaged `state.db` was quarantined and recreated empty, simply
has no locks. To recover, find the WARN log line `lock state unavailable` with its
`reason` (`timeout`, `busy`, `permission`, `io`) and `err`, fix the file named
there (release the lock another process holds, restore permissions, or move a
damaged `state.db` away so it is rebuilt empty, losing its locks, sessions and
identities) and retry; no restart is needed. The integrity check of `state.db`
runs once per process and path (not per request), and is repeated after a failed
open.

The trash retention sweep leaves entries whose original place is covered by a
content lock (open or closed: the sweep has no session) alone; they expire once
the lock is removed (QA-2.1). A notebook that is encrypted and locked answers its usual
`423 encrypted` instead of the `503`.

Lock paths are compared exactly as stored: case-sensitively, like the vault on
Linux. On a case-insensitive filesystem (a macOS or Windows volume mounted under
the vault) `F/g.md` reaches the folder `f`, so a lock on `f` is not enforced for
that spelling; keep the data directory on a case-sensitive filesystem.

Paths and locks: every `path` (query, or `path`, `from` and `to` in a JSON
body) is canonicalised with the function the vault resolves files with
(`vault.Rel`: surrounding whitespace trimmed, `\` read as `/`, dot segments and
repeated separators collapsed) before a lock is looked up, so `a/./b.md`,
`a//b.md`, `a\b.md` and `a/b.md ` get exactly the answer `a/b.md` gets, `423`
included. A path the vault refuses (absolute, `..` out of the vault, `.git`, a
control character, a reserved or trailing-dot or trailing-space segment, more
than 5 levels) answers `400 {"error":"invalid path"}` on a note, raw, history,
diff, export, write, delete, move, rename and folder route; a bearer token
whose scope does not cover it answers `403` first. Folder routes (create, move,
delete, delete from trash) check the folder form, so a lock on a folder also
covers deleting or moving that folder itself. A trailing `/` on a note path
(`a/b.md/`, `a/b.md/./`, `a/b.md//`) is dropped like the other spellings: it names
the note, never a folder, and answers what `a/b.md` answers.

Offline cache header: a response carrying content from behind an opened
content lock, or any note-content `GET /n/{slug}/...` read (note, raw, tree,
tags, search, resources, trash, export) from a notebook with encryption at rest
enabled (unlocked or not, #324), has `X-Noteroot-Offline-Cache: deny`. The
encryption status routes carry no note content and do not set it, and neither
do the bearer routes under `/api/v1/n/...` (browsers do not cache them). The
browser's service worker and local store never keep a response marked this way.

## Encrypted notebooks

A notebook can be encrypted at rest (#93, [ADR 0004](adr/0004-encryption-at-rest.md)).
This is not the content lock above. The key comes from a notebook password
that only a person can supply; **a token cannot unlock, lock, enable or
disable encryption**. None of the routes below is on the bearer surface except
one: `POST /api/v1/n/{slug}/encryption/cancel` (#278, scope `encryption:write`,
see below), which can only stop a running conversion. The status route stays
session only.

While an encrypted notebook is **locked**, and while a conversion
(enable/disable) is **running**, every non-GET request to it is refused with
`423` and `Retry-After` on `/n/{slug}/...`, `/api/v1/n/{slug}/...` and
`/hooks/{slug}/{name}`. A locked notebook's reads, including the tree, answer
`423 {"code":"encryption_locked"}`; the content lock also answers 423 but
without that `code`, so clients should branch on it. Search answers 423 while
locked, `GET .../note/diff` and `GET .../note/at` answer 409 for an encrypted notebook, and
reference scans and export abort when locked instead of returning empty
results. Attachment and thumbnail GETs answer `423` with code
`encryption_locked`; a manual `POST .../backup` of a locked notebook answers
`423` (scheduled backups still run). Thumbnails/posters of an encrypted
notebook need a RAM-backed temp directory (`/dev/shm`): without one, images
serve the original and video posters answer `503`. Attachment downloads
support `Range`. Importing an archive that carries a git history bundle into
an encrypted notebook imports the notes and skips the history. After a server restart every encrypted notebook is locked until a
person unlocks it, so a service using a token sees 423 until then.

Session routes (forward-auth + CSRF, like other mutations; not behind the
notebook circuit breaker):

| Method | Path | Body | Result |
|---|---|---|---|
| `GET` | `/n/{slug}/encryption` | — | `{enabled, locked, pending, namesHidden, keysVisible, job}`; `namesHidden` is `true` once the notebook uses the opaque layout (ADR 0006); `keysVisible` (#269) is `true` when the S3 notes opt-in is on and the notebook is not opaque, or is encrypted with an unfinished conversion (plain names still on disk), i.e. note paths are object keys visible to the bucket operator; it is carried by this status only (the per-notebook settings read), not by the notebook list `GET /api/v1/notebooks`; every encryption action returns the same shape; `job` is `{state: running\|done\|failed\|canceled, direction, done, total, paused, error}`; `paused` is `true` while the run waits for the object store to return (S3 notes opt-in, #276), cleared when the job ends in any state, absent otherwise |
| `GET` | `/n/{slug}/encryption/estimate` | — | `{noteFiles, notesBytes, resourceFiles, resourcesBytes, estimatedSeconds}` |
| `POST` | `/n/{slug}/encryption/enable` | `{password}` | `202`, runs as a background job; password >= 8 chars; `409` if already encrypted or busy |
| `POST` | `/n/{slug}/encryption/unlock` | `{password}` | `403` wrong password; `429` + `Retry-After: 60` after 5 failures in a minute |
| `POST` | `/n/{slug}/encryption/lock` | — | drops the key from memory |
| `POST` | `/n/{slug}/encryption/disable` | `{password, confirm: true}` | `202`, background job |
| `POST` | `/n/{slug}/encryption/resume` | `{password}` | restarts an interrupted conversion; the password is needed unless already unlocked |
| `POST` | `/n/{slug}/encryption/hide-names` | `{password}` | converts a notebook encrypted before the opaque layout; `202` with the encryption status, runs as a background job |
| `POST` | `/n/{slug}/encryption/cancel` | — | stops a running or paused conversion (#278); see below |

`cancel` (#278, relates to #276) stops a running or paused conversion (enable,
disable, resume, hide names) of the notebook. Session: CSRF like the other
encryption routes. Bearer: `POST /api/v1/n/{slug}/encryption/cancel`, scope
`encryption:write` (a new resource); a token still cannot enable, disable,
unlock or lock, only cancel. The pending marker stays, so
`POST .../encryption/resume` finishes the run later; the job in the status
reads `canceled`. Writes are allowed again once the run has stopped (the write
guard refuses only while a job runs), so notes written after a canceled
encryption sit as plain files until resume converts them. Answers: `200` with
the encryption status once stopped (waits up to 5 seconds); `202` if still
stopping (the file being converted finishes first); `200` with the job state
`done` when the run finishes just as the cancel arrives (nothing was left to
cancel); `404` unknown notebook (bearer: `unknown notebook`); `409` when no
conversion is running (a later cancel after that `done` answer); `401`
without a token; `403` with the wrong scope. A server shutdown while a job is
paused is not a cancel: the job ends `failed` as before.

`hide-names` always requires the password (it unlocks the notebook) and is
throttled like unlock: `403` wrong password, `429` too many attempts. It runs
the same resumable job as enable (progress and errors in the status `job`;
writes answer `423` while it runs; an interrupted run is finished with the
ordinary `POST .../encryption/resume`). `409` when the notebook is not
encrypted, a run is already in progress, an unfinished run is pending, or
`namesHidden` is already `true`; `404` for an unknown notebook. The notebook's
current git history, whose trees list the old plain names, is archived
encrypted to `.notebook/history/pre-opaque-layout.bundle` and the repository
restarts with the commit `noteroot: history before names were hidden
archived`; `pre-encryption.bundle` is never overwritten, and decrypting
restores both as ordinary bundles.

A failed job reports `stopped at <notebook-relative path>: <reason>`; absolute
paths are never in the response. Passwords and keys are never logged. Enable
and disable are recorded in the audit trail as `encryption.enabled` and
`encryption.disabled`, and a cancel that stops a run as `encryption.canceled`. Enabling archives the old git history as an encrypted
bundle; a failure reads `could not move the git history; resume to retry`.

Without the server, `noteroot decrypt <notebook-dir> --out <dir>` writes a
decrypted copy, including `backups/` and `history/` (see [architecture.md](architecture.md) §12a).
`noteroot backup-drill <notebook-dir>` checks that a saved backup restores
(see [architecture.md](architecture.md) §11). Its first output line is
`manifest: signed`, `unauthenticated`, `unverified` or `mismatch`; it reads the
backup signing key from `NOTEROOT_BACKUP_SIGNING_KEY` or
`NOTEROOT_BACKUP_SIGNING_KEY_FILE`. A `mismatch` fails the drill at once with
reason `signature_mismatch`; with a key configured, a manifest without an HMAC
fails with `signature_missing` instead of reading as `unauthenticated`. The backup response is unchanged; the same
manifest is now also saved as `<stamp>-manifest.json` next to the backup files.
With a signing key configured it carries two extra optional fields, `keyId` and
`hmac` (#265); the key itself never appears in a manifest or an API response.

### Scheduled restore drill result

With `NOTEROOT_DRILL_SCHEDULE` set (#266), the server drills the latest saved
backup of every notebook on that interval. `GET /n/{slug}/backup/drill`
(signed-in session) and `GET /api/v1/n/{slug}/backup/drill` (bearer scope
`backup:read`) return the last result of that notebook, held in memory only:
`at`, `status` (`pass`, `fail`, `skipped`, `no_backup` or `not_run`), `reason`,
`backup` (manifest file name), `auth`, `checks`, `failed`, `files` and `millis`.
`auth` is how far the manifest could be trusted: `signed` (HMAC verifies),
`unauthenticated` (no HMAC, an old backup or one taken without a key, reported only when no key is configured; only the
sha256 hashes were checked; not a failure), `unverified` (signed but no key is
configured; not a failure) or `mismatch` (HMAC does not verify: the manifest
changed, the HMAC changed or the key is wrong; the drill fails with reason
`signature_mismatch` and runs no further checks). Before the first run, and after a restart, the status is `not_run`. See
[architecture.md](architecture.md) §11 for reasons and limits (15 minutes per
notebook, backups over 2 GiB skipped as `too_large`, locked encrypted
notebooks skipped as `notebook_locked`, a notebook with no saved manifest
`no_backup`).

When the schedule is set, `GET /readyz` also carries a `restore_drill` object
with `status`, `reason` and `at`: the worst status across notebooks, without
notebook names. Without the schedule the field is absent.

### Drill on demand and the offsite copy (#272)

`POST /n/{slug}/backup/drill` (signed-in session, CSRF protected like other
session POSTs) and `POST /api/v1/n/{slug}/backup/drill` (bearer scope
`backup:write`) run a drill now and answer the `DrillResult` JSON (`200`).
Query `source=local` (default) drills the saved local backup; `source=offsite`
drills the copy in the object store. The result is kept as the notebook's last
drill, so `GET backup/drill` shows it. `DrillResult` gains `source` (`local` or
`offsite`); the statuses are unchanged (`pass`, `fail`, `skipped`, `no_backup`,
`not_run`). Errors: `400` bad `source`; `409` when S3 is not configured for
`source=offsite`, or when another drill is running; `423` for a locked
encrypted notebook.

With S3 configured the scheduled sweep alternates the copy per notebook: local
first, then offsite, then local again, so both are exercised over time.
Without S3 it always drills local.

The offsite drill is read only (list, head and get; nothing is written to the
store). It opens the store read only (`objstore.ResolveOptions.ReadOnly`): it
never creates the store marker and never remembers a store id. A server that
never set up a store (no remembered store id) with a bucket without marker
ends as `no_backup` with reason `no_offsite_backup`; a remembered store id
whose marker is gone, a changed store or a refused check ends as `fail` with
the usual reason code (`marker_missing`, `store_mismatch`, ...). It lists the notebook's own backup prefix, takes the newest backup
(complete or not), downloads manifest, bundle and state into a new temporary
directory and checks the manifest signature (`auth`: `signed`,
`unauthenticated`, `unverified`, `mismatch`) and the hashes. It then runs the
same checks as the local drill. For an encrypted notebook the copy is
ciphertext as stored and names are checked with the unlocked key. Temporary
files are removed on every path, including failure and cancel. Manifest names
must belong to the same backup group (stamp) and the notebook's prefix, and a
manifest over 1 MiB is refused. The drill byte limit
(fixed at 2 GiB, not configurable) is enforced while downloading, by
bytes written across bundle and state together, whatever size the remote
reports; a backup over it ends as `skipped` with `too_large` and the temporary
files are removed.

A shipment and an offsite drill never overlap: a gate (one at a time) makes the
drill wait for a running shipment (the manifest is written last, so a drill in
between would see an unfinished backup) and the shipment wait for a running
drill. A drill that waits longer than its timeout (15 minutes by default) ends
as `fail` with reason `timeout`. A shipment waiting for a drill is reported as
failed with reason `canceled` only if the sweep itself is cancelled.

On demand the response write deadline is extended to the drill timeout plus one
minute, because the drill runs synchronously. A client that disconnects cancels
the drill and its result is not recorded. For large backups prefer the
scheduled variant: proxies in front may time out.

Extra reasons: `no_offsite_backup` (status `no_backup`), `offsite_manifest_missing`
(an incomplete shipment, never a pass; a shipment in progress looks the same
until its manifest, written last, appears), `offsite_object_missing`,
`remote_error`, `access_denied`. A refused store start check is reported by its
usual reason code (`store_mismatch` and so on). Results, logs and responses
carry reason classes, counts and timings only, never keys, URLs, endpoints,
bucket names or credentials.

### Note writes with the object store opt-in

With `NOTEROOT_S3_NOTES` (#251) every note write (PUT note, plugin note write,
tar import, archive import; not dry runs) reaches the object store before the
local file changes. The store start check runs at the first note write. A
refusal answers `423` with `code` `store_mismatch`, `marker_missing`,
`marker_corrupt` or `marker_unsupported` and writes nothing; other failures
answer `503` (unavailable), `504` (timeout) or `502` (access denied). No
response names an endpoint or key. A refusal is not cached, so the next write
retries. Start check errors that are not a refusal (for example an unreadable
remembered store id) answer 503, 504 or 502 like any storage failure; the check
is bounded by the default write timeout.

Trash (#247). Trashing a note (`DELETE` note, `DELETE` folder) first stores the
trash entry at `<store id>/<notebook>/trash/<name>` (plain notebook: the
flattened note path, percent-encoded; opaque notebook: the note id) and its
record at the same key plus `.json`, then removes the note's vault object, and
only then moves the local file. Only opaque notebooks upload sealed ciphertext
with opaque names; in an encrypted notebook with visible names the entry file
is sealed but its JSON record and the key carry the note path; plain notebooks
upload the file and record as plain text (the path is in the key, as for vault
objects). A failure before the vault object is removed leaves the note and
every local file as before and answers `503`, `504` or `502`, but the store may
keep the new trash entry next to the still present vault object (a retry
overwrites it); a folder move that fails partway leaves the notes already moved
in the trash (answered with an error; a retry continues). Entries trashed twice
in one second are named `name-1.md` (counter before the extension); entries
named by older versions (`name.md-1`) stay listed and removable. Permanently
deleting a trash entry, emptying the trash, deleting a trash folder and the
retention purge remove the record, then the object, from the store first; a
store failure keeps the local entry and is reported, and the next try finishes
it. A trash folder delete that fails partway answers the storage error, not
`200`. Restore (single and folder): vault object put first, local restore next,
then the trash entry is removed from the store; if that last removal fails the
note is restored and a stale trash entry stays in the store (logged at WARN)
until the next purge or the reconcile pass (#275). Known limit: writes and renames hold a per path lock across the store call. The locks are kept per notebook (64 per vault root, #273), so a hung store delays only writes and renames in the same notebook whose path hashes to the same lock, for at most the per call timeout (30 s default), never other notebooks. The retention sweep looks at local entries
first and does not touch the store when nothing is due. Drafts are not covered:
they stay local by owner decision on #227 and #247 (may be revisited).

Not covered yet: state.db content that cannot be derived from notes, the notebook list and
platform.db (#230), cache eviction. Without the opt-in none of this applies.

### Rename and move with the object store opt-in (#274)

The note rename (PATCH note, session and bearer) and the folder rename (PATCH folder): a plain notebook rename puts the new object under the new key first, then renames locally, then deletes the old key. A failed put changes nothing; a failed local rename drops the new key; a failed delete of the old key is logged at WARN ("stale object after rename") and not returned (the reconcile pass of #275 removes it). A folder rename does the same for every note: the cache is warmed first, each file is copied, all new objects are dropped on any failure, and the old ones are removed after the local rename. A single note rename also fills a cache that is not marked complete first (as the folder rename does), so a name taken only in the store is a conflict (409); a cache marked complete is trusted and makes no store request. A note present only in the store is fetched before its rename. Opaque layout: ids do not change so no object moves, but each renamed note's sealed header is re-sealed with the new name and put to the store before the name index saves; a failure restores the previous object. With the opt-in a store failure answers `503`, `504` or `502` and the note or folder stays where it was.

### Changing the storage location (#252)

Browser API (needs a signed-in person). Credentials are never sent: the candidate location is dialled with the server's `NOTEROOT_S3_ACCESS_KEY` and `NOTEROOT_S3_SECRET_KEY`. A body is `{"endpoint","bucket","region","pathStyle"}`.

| Method | Path | Effect |
|---|---|---|
| `POST` | `/api/v1/storage/change` | Read-only check. Answers `{"state","options":[{"choice","available","reason","plan"}],"location","current"}`; `plan` (`{"objects","bytes","notebooks","estimateSeconds"}`) is present on `migrate` when it is available. `state` is `empty`, `data` (objects, no marker), `same`, `other` (another store), `corrupt` or `unsupported`. Nothing is written or queued. |
| `POST` | `/api/v1/storage/change/confirm` | Body plus `"choice"`: `start_fresh`, `attach` or `migrate`. The first two queue the switch and answer `{"restartRequired":true,"message"}`. `migrate` starts the background copy and answers `202 {"choice","migrating":true,"plan","migration","message"}` (see **Migrate** below). |
| `GET` | `/api/v1/storage/change` | `{"pending","choice","location","current"}`, plus `"migration"` while a migration is recorded. |
| `DELETE` | `/api/v1/storage/change` | Cancels a queued change or a recorded migration (stops the copy, forgets the record); the current location stays. |

- **Start fresh** needs a location with no objects at all. It creates a new store id and marker there; the previous location's objects and marker are not touched, and the answer says so. Otherwise `409`.
- **Attach** adopts the marker already at the location without modifying it. It is refused (`409`, with `problems`) when an encrypted notebook's own key does not match the fingerprint recorded in the location (`<store id>/<slug>/.key-fingerprint`, a hash of the public key check, never key material), or when a notebook that has notes here has none there.
- The switch happens at the next start: `config.Load` applies the queued change (`s3-pending.json` in the data directory) into `s3-location.json` and the expected store id. A broken file stops the start.
- Start-check refusals (`423`, codes `store_mismatch`, `marker_missing`, `marker_corrupt`, `marker_unsupported`) now also carry `"options":["migrate","start_fresh","attach"]` and `"change":"/api/v1/storage/change"`.
- **Migrate (#253, ADR 0007)** copies the whole store to a new, empty location. It is available only when the target is empty (`state` `empty`) and the current location holds this server's own store (its marker matches the remembered store id); otherwise the option carries a `reason`, and a confirm answers `409 migrate_unavailable` (`409 migration_exists` when one is already recorded, `409 change_pending` when a change is queued).
  - The plan counts every object under the store id, every legacy bare-sha attachment blob and a scoped copy of each legacy blob a notebook references: `objects`, `bytes`, `notebooks`, `estimateSeconds` (a rough guide).
  - The copy runs in the background under a **new store id**. Each object is written, read back from the destination and compared (size and sha256) with the source; a mismatch is `verify`. Transient failures are retried 3 times. After the last object the source and destination listings are reconciled (objects shipped to the source meanwhile are carried over; an object whose modification time is within 15 minutes of the local start time, the allowance for a store clock that lags, is compared by sha256 with its copy and copied again when they differ, so a same-size change made during the copy is never missed), then the destination marker is written last and only then is the switch queued in `s3-pending.json` (choice `migrate`).
  - Progress is recorded after every verified object in `s3-migration.json` in the data directory (plan, unit, cursor, counts, `state` `running`, `failed` or `complete`). A killed server resumes at the next start without copying a verified object again. Confirming `migrate` for the same location after a `failed` state resumes it.
  - **Writes are paused.** While a migration is recorded every write (any method but GET, HEAD, OPTIONS) answers `423` with `code`, a `migration` object (`state`, `objects`, `bytes`, `totalObjects`, `totalBytes`, `unit`, `units`, `reason` on failure), `"change"` and `Retry-After: 30`: `storage_migrating` while it runs, `storage_migration_failed` after a failure (reasons such as `verify`, `source_changed`, `timeout`, `access_denied`, `unavailable`, `not_configured`), `storage_migrated_restart` once it is complete. Exempt: the `storage` routes, the `auth` routes and the notebook encryption and content-lock unlock/lock routes. Reads keep working.
  - The owner then restarts onto the new location (`config.Load` applies the queued change and removes `s3-migration.json`) or cancels with `DELETE` on the change route, which stops the copy and lifts the pause; what was copied stays at the destination.
  - The source is only ever read: nothing in it is modified or deleted, so the old location remains as a copy. Responses, logs and the record carry counts and reason codes only, never keys, endpoints, buckets or credentials.
- **Which endpoints may be dialled.** The candidate is contacted with the server's S3 credentials, so the endpoint must be the configured one (another bucket there) or listed in `NOTEROOT_S3_CHANGE_ENDPOINTS` (comma separated); anything else is `403 endpoint_not_allowed` before any request leaves. Answers never name the current or the candidate endpoint or bucket.
- **Failure leaves nothing behind.** If start fresh cannot record its fingerprints or queue the change, the marker and fingerprints it just wrote are removed again, so the location is empty and the call can be repeated.
- **Undoing a completed switch.** After the restart `s3-location.json` in the data directory overrides the environment's endpoint, bucket and region; remove it (and set the environment) to go back. A notebook encrypted after the store was first opened records no fingerprint, so attach refuses it with a message until one is recorded (a known limit).
- Errors never contain a credential, endpoint or presigned URL: `502`, `503` or `504` with a classified `reason`; `409 storage_not_configured` when no credentials are set; `409 same_location`.

### Moving the notes from this server's disks to the object store (#358, ADR 0007)

Session routes (CSRF protected for `POST`, not on the bearer table), under the storage prefix, so they stay open while the writes are paused. The configured location (`NOTEROOT_S3_*`) is the destination; the notebooks on disk are the source. Progress and cancel reuse `GET` and `DELETE /api/v1/storage/change` (the migration there carries `"kind":"to_external"`).

| Method | Path | Effect |
|---|---|---|
| `GET` | `/api/v1/storage/mode` | `{"effective","mode","s3Configured","declined","ask","cleanupOffer"}`, plus `"migration"` while a run is recorded. `effective` is `local` or `external`; `mode` is what `storage-mode.json` says (empty until chosen). `ask` is derived: object storage is configured, its connection test answers (location empty or this server's own store), `mode` is empty, no `declinedAt`, no migration or queued change, and some notebook holds notes, trash or attachments on disk. No secret, endpoint or bucket is returned. |
| `POST` | `/api/v1/storage/to-external/plan` | Read-only. `200 {"objects","bytes","estimateSeconds","notebooks":[{"slug","objects","bytes"}],"reusesStore"}`. Writes nothing. |
| `POST` | `/api/v1/storage/to-external/start` | Body `{"confirm":true}` (`400 confirm_required` otherwise). Starts the background copy: `202 {"migrating":true,"migration","plan","message"}`. A failed run of this kind is resumed (`"resumed":true`) to the same location. |
| `POST` | `/api/v1/storage/to-external/decline` | The owner's "not now": stores `declinedAt` in `storage-mode.json` (other fields kept) and `ask` stays false. A later start clears it. `200 {"declined":true}`. |
| `GET` | `/api/v1/storage/mode` (cleanup) | While a cleanup offer exists (written when a move to the object store is applied at start, withdrawn by a move back) the answer carries `"cleanup":{"offered":true,"files","bytes"}`: the regular attachment files under each notebook's `.notebook/resources/<ab>/<sha>` that are on disk now (`"error"` when a directory cannot be read). |
| `POST` | `/api/v1/storage/cleanup` | Body `{"confirm":true}` (`400 confirm_required` otherwise). Removes the local attachment copies the object store provably holds, nothing else: vault notes, `.git`, trash, databases and every object in the store stay (the cleanup only reads the store). Per file, the bare-sha key (the one the attachment reader uses) must have the same size and the bytes of the local file and of the stored object must hash (sha256) equal; only then is the file unlinked. The hash of the bytes need not equal the file's name: the files of an encrypted notebook are sealed, and the store holds those same sealed bytes. Symlinks and non-regular files are never followed or removed. `200 {"removed","removedBytes","skipped","failed","left","done"}`; `done` and the cleared offer when nothing is left. Skipped files (different, missing, changed) stay and keep the offer. A failing store stops the run: `502 {"code":"cleanup_incomplete","reason",...}` with the same counts; run it again to carry on. Refusals (nothing removed): `409 cleanup_not_offered`, `409 cleanup_unavailable` with `reason` `mode_not_external`, `change_recorded` (a move is recorded or queued), `store_read_only`, `conversion_running` or `conversion_pending`; `5xx` with a `reason` when the store cannot be opened or is not this server's. Reports `offerKept:true` if the offer could not be cleared. |
| `POST` | `/api/v1/storage/cleanup/decline` | The owner keeps the local copies: clears the offer (the mode and the other fields stay). Idempotent. `200 {"declined":true}`. |

- **Refusals** (nothing is recorded): `409 storage_not_configured`, `409 already_external`, `409 migration_exists`, `409 change_pending`, and `409 to_external_unavailable` with a `reason`: `conversion_running` or `conversion_pending` (an encryption or decryption is running or unfinished; `slugs` lists the notebooks), `blob_conflict` (one attachment name with different sizes in two notebooks), `location_<state>` (the location holds another store or unknown data). A store that cannot be reached is `502`, `503` or `504` with the same code and a classified `reason`.
- **What is copied.** Vault notes (plain notes and the opaque objects of encrypted notebooks, never decrypted), trash with its records and attachments. Git history, the platform snapshot and the indexes are regenerated afterwards; folder preferences and collections stay local.
- **Store id.** A location that already holds this server's own store (used for attachments and backups) keeps its id; an empty location gets a new one. The copy runs through the same engine as the storage migration of #253: each object is read back and compared, transient failures are retried, writes are paused (`423`, codes `storage_migrating`, `storage_migration_failed`, `storage_migrated_restart`), a killed server resumes at the next start.
- **The switch.** After the verified copy a change is queued with notes mode `external`; the owner restarts NoteRoot to switch, or cancels with `DELETE /api/v1/storage/change` (the mode stays untouched). Nothing local is modified or deleted.
- **Fresh install.** At start, with object storage configured, no mode chosen, no answer recorded and every notebook empty, the notes go to the object store at once and `storage-mode.json` records `external`.

### Moving the notes back from the object store to this server's disks (#359, ADR 0007)

The reverse of the move above, with the same machinery: session routes under the storage prefix (open while the writes are paused), progress and cancel through `GET` and `DELETE /api/v1/storage/change` (the migration there carries `"kind":"to_local"`). `GET /api/v1/storage/mode` also reports `"reverse":{"available":true}`, or `{"available":false,"reason"}` with `storage_not_configured`, `not_external` (the notes already live on disk) or `change_recorded`; available means the notes are effectively in the object store and no migration or change is recorded.

| Method | Path | Effect |
|---|---|---|
| `POST` | `/api/v1/storage/to-local/plan` | Read-only. `200 {"objects","bytes","estimateSeconds","needObjects","needBytes","newObjects","replacedObjects","freeBytes","requiredBytes","spaceChecked","skippedObjects"}`. `objects` and `bytes` are everything the move would verify; `needObjects` and `needBytes` are the objects missing locally or of another size (the bytes that will be written), split into `newObjects` (no local file yet) and `replacedObjects` (a local file of another size that the store copy overwrites; a same-size file counts as present, so a same-size file with other bytes is replaced without being counted); `freeBytes` and `requiredBytes` are the figures of one filesystem, the one with the least headroom (the need on it plus a safety margin), so they read together; `spaceChecked` is false when nothing is written or the platform cannot measure; `skippedObjects` counts the objects in the store that the move cannot place on this disk and leaves there: keys no notebook directory could hold (including a sealed id of a notebook that is not encrypted), attachments a notebook references that were never uploaded, and attachments no notebook references (orphans). Writes nothing. |
| `POST` | `/api/v1/storage/to-local/start` | Body `{"confirm":true}` (`400 confirm_required` otherwise), plus `"replace":true` when the plan has `replacedObjects` above 0 (`400 replace_confirm_required` with the plan figures otherwise: nothing is recorded or written). Starts the background copy: `202 {"migrating":true,"migration","plan","message"}`. A failed run of this kind is resumed (`"resumed":true`) after the room it still needs is measured again (the replace confirmation was given at its first start). A run that stops records its reason: `local_write` when this server's disk refused a write (permission, I/O), `insufficient_space` when it is full (also at resume), and `unavailable` only for the object store. After a successful run the name index of every notebook that got new sealed notes is emptied, so the next unlock rebuilds it from the sealed headers. |

- **Free space.** Per filesystem touched (the vault, trash and attachment directories of every notebook, grouped by device), `need` is the bytes of source objects that are missing locally or have another size, and `required = need + max(5 % of need, 256 MiB)`. When the free space (`Bavail × Bsize`) is below that, plan and start answer `409 {"code":"insufficient_space","needBytes","freeBytes","requiredBytes"}` for the filesystem that falls short by most, before anything is recorded or written. A resume repeats the check: a start refuses the same way and leaves the failed record as it is; a resume at server start stops the run with the reason `insufficient_space` (writes stay paused until freed space and a start, or a cancel). A platform without statfs skips the check and logs a warning once per check.
- **Other refusals** (nothing is recorded): `409 storage_not_configured`, `409 not_external`, `409 migration_exists`, `409 change_pending`, and `409 to_local_unavailable` with `conversion_running` or `conversion_pending`; a store that is not this server's (marker or id mismatch, no marker) or cannot be reached is `502`, `503` or `504` with `to_local_unavailable` and a classified `reason`.
- **Source and destination.** The source is this server's own object store (its marker must match the remembered store id), read only: a counting test asserts that the run makes no write or delete request. Only `vault/`, `trash/` and the attachments each notebook references (its live attachments, read through the scoped key with the bare-sha fallback) are copied; git bundles, backups, platform snapshots, key fingerprints and `meta/` stay in the store. The destination is the notebooks' own directories, written in place (hidden temp file, fsync, rename, fsync of the directory; no staging copy). A key is accepted only when it is the canonical key of a file the notebook itself would hold; a path that climbs out, a symlink on the way or in the file's place, or a directory where a file belongs is refused. A file that exists locally is replaced only after the new bytes are fully written and verified (writes are paused, so the store is authoritative); identical files are left untouched, files only on disk are never deleted.
- **The switch.** After the verified copy a change is queued with notes mode `local` that keeps this server's store id (the store stays the target of offsite backups); the owner restarts NoteRoot to switch, or cancels with `DELETE /api/v1/storage/change`. At the next start `storage-mode.json` says `local`, the notes and attachments are read from disk and no request for them goes to the store. Offsite backups, the connection test and the capability probe still use object storage. The copy in the store is never modified or deleted by NoteRoot.
- Writes are paused (`423`, the codes of the other move) while it runs and until the restart.

### Moving one notebook at a time (#360, ADR 0007)

Both moves above take an optional scope. The body of `to-external/plan`, `to-external/start`, `to-local/plan` and `to-local/start` may carry `"notebooks":["slug",...]`:

- **No list or an empty list** means every notebook that is not yet where the move goes. When that is every notebook and no notebook has a mode of its own, it is the whole-server move of #358 and #359 (the global mode changes at the switch). Otherwise the record is limited to the notebooks it names.
- **A list** moves exactly those notebooks (duplicates are ignored). `404 no_such_notebook {"slugs"}` names the unknown ones; `409 already_external` (to-external) or `409 not_external` (to-local) with `"slugs"` names those already at the target. Nothing is recorded in either case. One run is one record: a second start while one exists is `409 migration_exists`, except that a failed run is resumed by a start naming the same notebooks (or none).
- **Plans** list the selected notebooks only: `"notebooks":[{"slug","objects","bytes"}]` and `"whole"` (true for the whole-server move). The numbers of the plan are those of the selection, free space included for the move back.
- **The pause.** While a run limited to some notebooks is recorded, a write is refused with `423` (`storage_migrating`, `storage_migration_failed` or `storage_migrated_restart`, the body carries `"notebooks"`) only when it is about one of them: a path under `/n/{slug}/`, `/api/v1/n/{slug}/` or `/hooks/{slug}/`, or `PATCH` and `DELETE /api/v1/notebooks/{slug}` (rename, delete). Every other write, other notebooks and account level routes alike, goes on; reads are never paused. A run without a list pauses all writes as before.
- **The switch.** At the restart the run's notebooks get their own mode in `storage-mode.json` `books` (keyed by notebook id, so a rename of the slug changes nothing); the global `mode` is left as it is. A notebook without an entry follows the global mode, then `NOTEROOT_S3_NOTES`. Removing the local attachment copies (cleanup) only ever looks at notebooks that live in the object store.
- `GET /api/v1/storage/mode` adds `"notebooks":[{"slug","storage"}]` (`local` or `external`, effective, sorted by slug) and reports `"effective":"mixed"` when the notebooks differ; the migration object carries `"notebooks"` for a limited run. `reverse.available` is true when any notebook lives in the object store.

### Storage status and read-only notes (#231)


### S3 capability probe (#236)

Session route `POST /api/v1/integrations/s3/probe` (CSRF protected, not on the bearer table): probes the S3 backend now and answers `{"ok", "probe"}`; `ok` is true when every capability (put, get, head, delete, list-v2, conditional-writes) passed. `probe` holds each capability's result with a classified short `reason` (never transport error text, endpoint, bucket or key) and the probe time. Probes are serialized (a second waits for the running one); a probe whose request was cancelled is not recorded and never replaces an earlier result. Test objects are written under the bucket-root prefix `probe/`, outside the store id prefix. Without S3 it answers 200 `{"ok": false, "error": "S3 not configured"}`. `GET /api/v1/integrations/status` gains `s3Probe` (the last result; omitted without S3 or before the first probe).
Session route `GET /api/v1/storage/status` (not on the bearer table, no store call): `{"notes": {"enabled", "readOnly", "since", "nextProbe"}}`; `since` and `nextProbe` are Unix seconds, `0` when writable. `enabled` is false without `NOTEROOT_S3_NOTES`.

While notes are read-only (`NOTEROOT_S3_FAIL_AFTER` consecutive store failures, until `NOTEROOT_S3_RECOVER_AFTER` successes), every note write is refused without a store call: `423` `{"error": "...", "code": "storage_read_only"}`. Reads still work from the cache. The failing calls before the switch flips answer `503`, `504` or `502`. Not gated: the store cleanup list run (at start and before creating a notebook) and `POST` on the storage reconcile route; they may answer `503`, `504` or `502`, and their failures count like any call.

### Reconcile the object store (#275)

Session route `POST /n/{slug}/storage/reconcile` (bearer: `POST /api/v1/n/{slug}/storage/reconcile`, scope `backup:write`) removes objects the local cache no longer references. It answers `200` with JSON counts `referenced`, `deleted`, `kept`, `recent`, `failed`; `409` when the S3 notes opt-in is off or the local cache is not marked complete yet; `503`, `504` or `502` on a store failure; `404` for an unknown notebook. The pass runs at start after the cache fill and on demand, and needs a complete cache (both completion markers). An object is referenced when the cache holds the file it stands for (note, sealed id file, trash entry or its record) and is never touched. An unreferenced object is removed only when a referenced local file holds exactly its bytes (the renamed note, the trashed copy, the restored note); otherwise it is kept and counted as kept, because a file removed from the cache outside the server must not take the only copy. In an opaque notebook an object keyed by a note name (plaintext left by a conversion) is removed when the name index knows the note and kept otherwise; a locked opaque notebook is not judged. Trash entries: the record is removed before the object. Each vault object is judged again under the write lock of its path right before its delete (still unreferenced, copy read again); a trash entry is rechecked (not back in the local trash, copy read again) before removal. An object younger than the grace period (`vault.DefaultReconcileGrace`, 10 minutes) is never judged and is counted as recent, because a write, rename, trash move or restore puts its object before the local file changes; leftovers of a failed delete are therefore removed by a run at least ten minutes later (next start or on demand). An object with no known age counts as young. Keys that map to no vault path are left alone. The deletes are independent, so a kill part way is finished by the next run; the pass is idempotent. A failed delete is counted and retried next run. A restore that failed locally after the store put leaves the note in the local trash; the pass removes the vault object the restore put (the local trash entry stays) and a retry of the restore puts it again. It logs counts only (referenced, deleted, kept, recent, failed).

### Reads with the object store opt-in (#248)

With `NOTEROOT_S3_NOTES` the vault directory is a cache of the object store.
`GET` note and raw: a warm cache never contacts the store (not even the start
check). A note missing locally is fetched once from its key and cached; a
second read makes no request. A sealed file that cannot be decoded is refetched
once, never served wrong; an equally damaged store copy is answered as the
error. A note the store lacks is `404`; a cold note with an unreachable store
is `503` (unavailable), `504` (timeout) or `502` (access denied). A warm
notebook reads fine while the store is down.

`GET` tree: when the notebook cache is not marked complete (a fresh disk, or the first start after the opt-in), the first tree request lists
the notebook's vault prefix (paginated) and fetches the missing objects into
place, the trash too; the server does the same in the background at start. A
failure is answered `503`, `504` or `502`, never as an empty notebook, and the
next request tries again. Files already present are never refetched. Keys that
do not map to a safe vault path are skipped. The cache is unbounded (no
eviction).

### Offsite backup status

With S3 configured (the existing `NOTEROOT_S3_*` settings) the scheduled backup
sweep (`NOTEROOT_BACKUP_SCHEDULE`) ships each new backup to the bucket (#267).
A manual `POST .../backup` is not shipped. `GET /n/{slug}/backup/offsite`
(signed-in session) and `GET /api/v1/n/{slug}/backup/offsite` (bearer scope
`backup:read`) return the last scheduled shipment of that notebook, held in
memory only:

```json
{
  "at": "2026-03-01T10:00:07Z",
  "status": "ok",
  "backup": "20260301T100000Z-manifest.json",
  "files": 3,
  "kept": 9,
  "pruned": 2
}
```

Fields that are empty or zero (`reason`, `retries`, `kept`, `pruned`,
`prune_failed`) are left out.

- `status`: `ok` (all three files are offsite and read back with the expected
  sha256), `failed`, `skipped` or `not_run`.
- `reason`: empty for `ok`. For `failed` one of `unavailable`, `timeout`,
  `access_denied`, `remote_mismatch`, `bad_key`, `store_mismatch`,
  `marker_missing`, `marker_corrupt`, `marker_unsupported` or
  `manifest_not_saved`. For `skipped`, `not_sealed` (a locked encrypted
  notebook's backup is not sealed, so it is not shipped).
- `backup`: the manifest file name of the backup this result is about.
- `files`: how many files of the backup were stored; `retries`: how many extra
  tries were needed (each file gets up to 3 tries, with waits of 2 and 4
  seconds).
- `kept` and `pruned`: how many remote backups retention kept and removed
  after the upload. `prune_failed` is `true` when listing or deleting failed;
  that never turns an `ok` into a failure, and the next successful upload
  prunes what was left.
- `not_run` is shown until the first scheduled shipment after a start, and
  whenever S3 is off.

The response holds no bucket, endpoint, key, URL or remote error text. See
[architecture.md](architecture.md) §11 for retention and the key layout. Not
done: restoring a backup from S3 (the drill can check the offsite copy, see
above, but nothing is restored into the notebook), a status in `/readyz`, and shipping of manual backups.

## Inbound webhooks

The hook route (`POST` on the `/hooks/` path, slug then hook name) writes the
request body to the hook's note (configured in `.notebook/hooks/<name>.toml`).
It has no session or token; the HMAC-SHA256 signature, made with the hook's
secret, is the authentication.

| Header | Meaning |
|---|---|
| `X-Noteroot-Signature` | `sha256=<hex>` HMAC of the body, or of `<timestamp>.<body>` when `X-Noteroot-Timestamp` is sent |
| `X-Noteroot-Timestamp` | optional, unix seconds (decimal). Enables replay protection |
| `X-Hub-Signature-256` | GitHub-style `sha256=<hex>` HMAC of the body only. Used when `X-Noteroot-Signature` is absent; a timestamp header is ignored with it |
| `X-Noteroot-Depth` | optional hop count of the event chain (default 0) |

With a timestamp, the signed message is the timestamp exactly as sent, a dot,
then the raw body bytes. The timestamp must be within 5 minutes of the server
clock, and the same signature is refused as a replay for as long as it could
still be valid (a bounded in-memory set, cleared on restart). Without a
timestamp the body-only form works as before and a captured request can be
replayed; that is an accepted limit for senders that cannot add a header (see
[threat-model.md](threat-model.md)).

```sh
ts=$(date +%s)
sig=$(printf '%s.' "$ts" | cat - note.txt \
  | openssl dgst -sha256 -hmac "$HOOK_SECRET" -hex | sed 's/^.* //')
curl -X POST --data-binary @note.txt \
  -H "X-Noteroot-Timestamp: $ts" -H "X-Noteroot-Signature: sha256=$sig" \
  "https://notes.example/hooks/work/inbox"
```

Answers: `200` written (`{"ok": true, "path": "..."}`); `401` bad or missing
signature, timestamp outside the window, malformed timestamp or a replay (one
answer for all of them); `404` unknown notebook, unknown hook or a hook with
no secret yet (indistinguishable); `409` event chain depth exceeded; `413` body
over 1 MiB; `429` with `Retry-After` after 10 bad-signature answers within a
minute from the same client address on the same hook. The `429` check runs
before the signature is verified, so a throttled client is refused even with a
correct signature; successful deliveries do not count. Replays and
out-of-window timestamps answer `401` too but do not count toward the
throttle; only signature mismatches and unparseable timestamps do. The budget
is shared by all clients behind one address (NAT, a proxy not configured as
trusted, an IPv6 /64) and resets after a minute. The replay set is capped at
4096 entries per hook: when it is full of live entries, timestamped deliveries
get `401` until old ones expire (5 minutes). That cap is unreachable below
about 13 deliveries per second sustained.

## Credentials at rest

Token secrets and lock passwords are verify-only, so they are stored as
hashes (tokens: SHA-256 of a 256-bit random secret; lock passwords: salted
argon2id), not reversibly encrypted. Integration secrets (S3, Karakeep,
Slink, hook HMAC keys) are never returned by any API. The login-mode password is stored
only as an argon2id hash (see [ADR 0005](adr/0005-login-auth-mode.md)).


## Errors and limits

JSON `{"error": "..."}` bodies. `404` unknown notebook or note, `409`
conflict, `423` locked (content lock, or an encrypted notebook that is
locked or converting — see above; or `code: storage_read_only` while notes are read-only), `503` + `Retry-After` while the notebook's circuit
breaker is open, `507` over quota. Every response has an `X-Request-Id`;
quote it when reporting a problem, it ties the response to the server log.

`415` on an upload (`POST /n/{slug}/resources`, `POST .../uploads/{id}/complete`, `POST .../resources/confirm`):
a blocked type (SVG), and, since #94, audio that is not allowlisted or whose first bytes are not the declared
container. The audio allowlist (canonical type, accepted aliases): `audio/webm`, `audio/ogg`,
`audio/mp4` (`audio/x-m4a`, `audio/aac`), `audio/mpeg` (`audio/mp3`), `audio/wav` (`audio/x-wav`, `audio/wave`),
`audio/flac`. Only these are served inline and embedded as players; any other stored `audio/*` is
`application/octet-stream` with `Content-Disposition: attachment`. Every response carries
`Permissions-Policy: microphone=(self), camera=(), geolocation=()`.

## Example

```sh
curl -H "Authorization: Bearer $NR_TOKEN" \
  "https://notes.example/api/v1/n/work/note?path=inbox/todo.md"
curl -X PUT -H "Authorization: Bearer $NR_TOKEN" --data-binary @todo.md \
  "https://notes.example/api/v1/n/work/note?path=inbox/todo.md"
curl -H "Authorization: Bearer $NR_TOKEN" \
  "https://notes.example/api/v1/n/work/search?q=invoice"
```

Scoped moves (#360): while a run names only some notebooks, `423` applies to writes about those notebooks; writes that name no notebook (creating a notebook, the storage endpoints, Karakeep and Slink handlers) stay open. A run of every notebook with no per-notebook modes pauses every write.
