# ADR 0005 — Single-user login auth mode

**Status:** accepted
**Date:** 2026-12
**Issue:** #88 (design: #199)

<!-- TODO: #149 (offline editing) also calls its ADR 0005; renumber one of the two. -->

## Context

`NOTEROOT_AUTH_MODE` is `forward` (a reverse proxy authenticates and sets
`X-Auth-User`; the default) or `none` (no authentication, LAN only). A
self-hoster without a forward-auth proxy has to choose `none`, which
leaves every note readable by anyone who can reach the port. The ask is a
built-in single-user login with a securely stored password.

Reusable pieces already exist: argon2id hashing and opaque tokens
(`internal/lock`), the `Auth` and `CSRF` middleware, `clientIP` with the
trusted-proxy policy, per-IP rate limiting patterns, and scoped API
tokens that authenticate `/api/v1` routes on their own.

## Decision

**A third mode, `NOTEROOT_AUTH_MODE=login`, separate from `forward`.**
No hybrid: in `login` mode `X-Auth-User` is ignored (never believed), so
a mis-set proxy header can never sign anyone in. `forward` and `none`
behave exactly as before.

**One credential, from the environment, stored hashed.**
- `NOTEROOT_LOGIN_USER` (1-64 printable characters, no control chars).
- `NOTEROOT_LOGIN_PASSWORD_HASH`, or `NOTEROOT_LOGIN_PASSWORD_HASH_FILE`
  for Docker/Kubernetes secrets. The value is an argon2id hash produced
  by `noteroot hash-password` (reads the password from stdin, never from
  argv, so it stays out of shell history and process lists). A plain
  password variable is deliberately not supported: the server never holds
  the clear password, and the env, compose file or secret holds only a
  hash.
- Format `argon2id$<salt>$<hash>` over the parameters in
  `internal/lock` (`lock.FormatParams`). The CLI enforces a 12-character
  minimum. Boot **fails** (exit 1, a `fatal` log line) when login mode has
  a missing user, a missing or malformed hash, or both hash sources set.
- Lost password: set a new hash and restart. No email, no reset page, no
  first-run setup page (a setup page is an unauthenticated write route
  and a race for whoever reaches the port first).

**Sessions: server-side, opaque, in memory.**
- 256-bit random token (`lock.NewToken`) in cookie `nr_session`; the
  server keeps only `sha256(token)` in a map, so a memory dump or log does
  not yield usable cookies.
- Idle timeout 8h sliding, absolute lifetime 7d
  (`NOTEROOT_SESSION_IDLE`, `NOTEROOT_SESSION_MAX`). No remember-me.
- Restart drops every session (the single logout-everywhere switch). Any
  number of concurrent sessions; logout ends the current one.
- Cookie flags: `HttpOnly`, `SameSite=Strict`, `Path=/`, and `Secure`
  whenever the request is HTTPS: TLS terminated here, `NOTEROOT_PUBLIC_ORIGIN`
  is `https://`, or `X-Forwarded-Proto: https` from a trusted proxy.

**CSRF.** `SameSite=Strict` plus the existing content-type and
Origin/Referer checks, tightened for session-authenticated mutations: a
cookie-authenticated mutating request that carries neither `Origin` nor
`Referer` is rejected (browsers always send one; legitimate non-browser
clients use API tokens, not cookies).

**Brute force.** Argon2id verification always runs (against a dummy hash
for a wrong username) so response time does not reveal the username.
Failures are throttled: 5 per minute per client IP and 30 per minute
globally (limits a distributed guess; the owner can be locked out for at
most a minute). Over the limit: `429` with `Retry-After`, and the
password is not even checked. Same message for wrong user and wrong
password.

**Surface.**
- `POST /api/v1/auth/login` `{username, password}` → `204` + cookie.
- `POST /api/v1/auth/logout` → `204`, cookie cleared, session removed.
- `GET /api/v1/auth/session` → `{mode, authenticated, user}`; open to
  everyone so the UI can decide whether to show the login form.
- Unauthenticated: those three, `/healthz`, `/readyz`, static assets. Every
  other route answers `401 {"error":"unauthenticated"}` without a valid
  session.
- API tokens (`Authorization: Bearer nrk_...`) are unchanged: they keep
  authenticating the `/api/v1` token routes on their own, work with no
  session, and are not accepted as a session for the UI.
- The actor for audit and events is the configured username.

**Logging.** One line per login outcome (`auth login ok` / `failed` /
`throttled`, logout, expiry) with client IP and request id. Never the
password, the hash, the token, or the typed username (people paste
passwords into the wrong field).

**Expiry while editing.** The server answers `401`; the UI keeps the
editor contents in the page, shows the login form over them, and retries
the failed save after a successful login. Durable offline editing is
#148's job, not this one's.

## Consequences

- Operators get real access control without a proxy; TLS remains their
  responsibility (the `Secure` flag and a warning in the docs).
- In-memory sessions mean a restart logs the owner out; acceptable for a
  single-user server and simpler and safer than persisting session
  secrets.
- Single user only; multi-user accounts and roles are out of scope.
- `forward` mode remains the recommended setup behind SSO.

## Rejected

- Plain-text password env var (the server would hold the clear secret).
- Persisted sessions in the state DB (secrets at rest, little benefit).
- Hybrid `forward`+`login` (two ways in, confusing trust model).
- First-run setup page (unauthenticated write route).
- Per-account lockout with long backoff (lets anyone lock the owner out).
