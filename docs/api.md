# HTTP API for other services

How another program reads and writes a notebook's notes. This is the
bearer-token machine API (#70, #91); the browser UI uses the forward-auth
routes, which are not a stable interface.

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

## Scopes

`resource:action[:qualifier]`, space or comma separated. `*` may replace the
resource or action. A qualifier narrows the grant: `note:read:projects/*`
reads only notes under `projects/`, and the request must then name a path
the qualifier matches. A malformed scope rejects the whole list (a typo can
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
| `DELETE` | `/api/v1/n/{slug}/resources/{sha}` | `resources:write` | `{sha}` |
| `GET` | `/api/v1/n/{slug}/export` | `export:read` | — |
| `GET` | `/api/v1/n/{slug}/note/export/archive` | `export:read` | `path` |
| `POST` | `/api/v1/n/{slug}/export/jobs` | `export:read` | — |
| `GET` | `/api/v1/n/{slug}/export/jobs/{id}` | `export:read` | — |
| `GET` | `/api/v1/n/{slug}/export/jobs/{id}/download` | `export:read` | — |
| `DELETE` | `/api/v1/n/{slug}/export/jobs/{id}` | `export:read` | — |
| `POST` | `/api/v1/n/{slug}/backup` | `backup:write` | — |

Not on this surface, by design: folder create/move/delete (a path-qualified
scope cannot describe a whole subtree), notebook create/rename/delete,
token management, plugins and integrations. Those need a signed-in person.

## Locked notebooks

A content lock (notebook, folder or note password) is a person's gate and
has **no token equivalent**: a service cannot unlock, and the lock password
is never a service credential. Every route above answers `423 Locked`
(`{"error":"locked","path":...}`) for locked content, or leaves it out of
the response. `internal/httpapi/api_lock_audit_test.go` asserts this for
every route in the table with a token holding every scope.

## Credentials at rest

Token secrets and lock passwords are verify-only, so they are stored as
hashes (tokens: SHA-256 of a 256-bit random secret; lock passwords: salted
argon2id), not reversibly encrypted. Integration secrets (S3, Karakeep,
Slink, hook HMAC keys) are never returned by any API. Account credentials
for the whole application belong to #88.

## Errors and limits

JSON `{"error": "..."}` bodies. `404` unknown notebook or note, `409`
conflict, `423` locked, `503` + `Retry-After` while the notebook's circuit
breaker is open, `507` over quota. Every response has an `X-Request-Id`;
quote it when reporting a problem, it ties the response to the server log.

## Example

```sh
curl -H "Authorization: Bearer $NR_TOKEN" \
  "https://notes.example/api/v1/n/work/note?path=inbox/todo.md"
curl -X PUT -H "Authorization: Bearer $NR_TOKEN" --data-binary @todo.md \
  "https://notes.example/api/v1/n/work/note?path=inbox/todo.md"
curl -H "Authorization: Bearer $NR_TOKEN" \
  "https://notes.example/api/v1/n/work/search?q=invoice"
```
