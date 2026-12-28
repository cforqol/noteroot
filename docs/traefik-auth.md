# Deploying noteroot behind Traefik: `AUTH_MODE` and `PUBLIC_ORIGIN`

Deployment reference for the two configuration variables that decide whether a
reverse-proxied install works, and the proxy setups each combination assumes.

noteroot ships no proxy of its own. In `forward` and `none` mode it
authenticates nothing by itself: it trusts a header, and it gates mutations on
an origin allowlist. (`login` mode is the built-in alternative when there is no
forward-auth proxy; see the note at the end of this section.) Both are the
proxy's responsibility to get right. See [Configuration](../README.md#configuration)
for the full variable list.

* * *

## The two settings

| Variable | Default | Behaviour |
| --- | --- | --- |
| `NOTEROOT_AUTH_MODE` | `forward` | `forward` — every request except `/healthz`, `/readyz`, the static shell and `GET /api/v1/notebooks` returns `401 {"error":"unauthenticated"}` unless the request carries `X-Auth-User`. `none` — the header is never read. `login` — built-in single-user sign-in; the header is ignored and a valid `nr_session` cookie is required (the open routes are then `/healthz`, `/readyz`, the static shell, `GET /api/v1/auth/session` and `POST /api/v1/auth/login`). |
| `NOTEROOT_PUBLIC_ORIGIN` | empty | The origin(s) browsers use to reach noteroot, comma separated (`https://notes.example.com,https://notes.vpn:8443`). One setting for CSRF and the Host guard (see Semantics). Each entry is `http(s)://host[:port]`; a bad entry fails boot naming it. |

`NOTEROOT_ALLOWED_HOSTS` is a deprecated alias: it still extends the Host guard in `none` mode, and startup warns to use `NOTEROOT_PUBLIC_ORIGIN=https://<name>` instead.

Both settings are read only under the `NOTEROOT_` prefix. `AUTH_MODE=none` is silently
ignored, and an unrecognised value for `NOTEROOT_AUTH_MODE` fails boot with
`unknown NOTEROOT_AUTH_MODE`.

`login` is not a proxy setup: it needs `NOTEROOT_LOGIN_USER` and a hash from
`noteroot hash-password` (see the README, "Authentication"), and TLS is still
the proxy's job. Behind Traefik, either use `forward` with forward-auth, or
`login` with Traefik only terminating TLS (set `NOTEROOT_PUBLIC_ORIGIN` to the
`https://` URL so the cookie is `Secure`, and `NOTEROOT_TRUSTED_PROXIES` to
Traefik so the sign-in throttle sees the real client address). Do not combine
the two: in `login` mode `X-Auth-User` is ignored.

## Semantics

The two are unrelated failure paths and should never be reasoned about together.
`AUTH_MODE` answers *who is this*. `PUBLIC_ORIGIN` answers *where did this come
from*.

`PUBLIC_ORIGIN` replaces the Host-derived check; it does not add to it. The browser's `Origin` header (or,
when it is absent, the origin part of `Referer`) is reduced to scheme, host and
port (letter case, a trailing slash, a path and a default port `:80`/`:443` do
not matter) and then:

```go
if len(publicOrigins) > 0 {
    return got == any(normalised(publicOrigins))   // Host ignored
}
return got.Host == r.Host                          // or the first X-Forwarded-Host
                                                   // from a trusted proxy
```

When to leave it unset: the proxy passes `Host` through (Traefik's default
`passHostHeader: true`) and one name is used. When to set it: the proxy rewrites
`Host`, or in `none` mode you reach noteroot by a name other than localhost. Set
it to exactly what the browser's address bar shows, scheme and non-default port
included. Give a comma list when the same instance is reached by several names
or ports (`https://notes.example.com,https://notes.vpn:8443`); a request is
accepted if its origin equals any entry.

Setting it **replaces** the Host-derived CSRF check rather than hardening it, and
it also feeds the DNS-rebinding Host guard (`none` mode only, answers `421`): the
host of each entry is accepted besides localhost, loopback and the listen host,
and any other `Host` gets `421` (the guard stays on, so reads are protected too).
The guard compares host names only (the port is ignored): another port on a
listed host passes the guard and is then decided by the origin check. If the
proxy rewrites `Host`, the first `X-Forwarded-Host` is accepted only when
`NOTEROOT_TRUSTED_PROXIES` is set, the peer is in it and that host is listed
(unset, the header is ignored, since any page could send it), so a proxy that
rewrites `Host` needs that setting. Do not list a peer the browser itself
connects from (loopback, a co-located gateway): a rebinding page could then send
a listed name in `X-Forwarded-Host`; behind a proxy prefer an auth mode other than
`none` in that case. The message names
the rejected `Host`. A wrong or missing value makes
mutations `403 {"error":"cross-origin forbidden"}`; the body and the server log
name the rejected origin, so the mismatch is visible with `docker logs` (the
origin only, never a Referer path). The `Secure` cookie flag in `login` mode
follows the first entry being `https://`.

### mTLS passthrough

With client certificates the proxy verifies the certificate and forwards the
request unchanged; noteroot sees no certificate and needs none (`none` mode).
Because the proxy passes `Host` through, leave `NOTEROOT_PUBLIC_ORIGIN` unset
when every client uses one name and the proxy is the only way in. Set it (list
all names) when a second name, port or VPN address reaches the same proxy, or
the proxy rewrites `Host`.

## Setups

### 1. Client certificates, `Host` passed through

Recommended when TLS client auth terminates at the proxy. mTLS has already
authenticated the user, so the app needs no identity layer of its own.

```yaml
services:
  noteroot:
    image: ghcr.io/cforqol/noteroot:latest
    # no ports: — reach it over the internal network only
    environment:
      NOTEROOT_DATA_DIR: /data
      NOTEROOT_AUTH_MODE: none
      # NOTEROOT_PUBLIC_ORIGIN unset: Host passes through
```

```yaml
tls:
  options:
    mtls:
      clientAuth:
        clientAuthType: RequireAndVerifyClientCert
        caFiles:
          - /certs/ca-root.crt
```

`RequireAnyClientCert` accepts a self-signed certificate; `RequestClientCert`
does not require one at all. Only `RequireAndVerifyClientCert` gates access. The
options must also be referenced by the router
(`traefik.http.routers.<name>.tls.options=mtls@file`).

### 2. Client certificates, `Host` rewritten

As above, but something rewrites `Host` to an internal value (`noteroot:8080`).
The derived check now compares the browser's `https://notes.example.com` against
`noteroot:8080` and fails.

```yaml
    environment:
      NOTEROOT_AUTH_MODE: none
      NOTEROOT_PUBLIC_ORIGIN: https://notes.example.com
```

Exact value: scheme, host, port when non-default, no trailing slash. For several
names or ports, comma separate them:
`NOTEROOT_PUBLIC_ORIGIN: https://notes.example.com,https://notes.vpn:8443`.

### 2a. Non-default port

The port is part of the origin. If the browser address is
`https://noteroot.example.com:30000`, the browser sends
`Origin: https://noteroot.example.com:30000` and you must set

```yaml
      NOTEROOT_PUBLIC_ORIGIN: https://noteroot.example.com:30000
```

A value without the port (`https://noteroot.example.com`) does **not** match and
every mutation answers `403 cross-origin forbidden`. This holds with `Host`
passed through as well: once the variable is set, only the listed origins pass.
Leaving it unset also works when `Host` is passed through with its port and
only that one name is used. Only `:80` on http and `:443` on https may be
omitted.

### 3. Forward-auth, `Host` passed through

```yaml
    environment:
      NOTEROOT_AUTH_MODE: forward
      # NOTEROOT_PUBLIC_ORIGIN unset: Host passes through
    labels:
      - "traefik.enable=true"
      - "traefik.http.routers.noteroot.rule=Host(`notes.example.com`)"
      - "traefik.http.middlewares.nr-auth.forwardauth.address=http://authelia:9091/api/verify?rd=https://auth.example.com"
      - "traefik.http.middlewares.nr-auth.forwardauth.authResponseHeaders=X-Auth-User"
      - "traefik.http.routers.noteroot.middlewares=nr-auth@docker"
```

`authResponseHeaders` is mandatory. Traefik discards the auth service's response
headers otherwise, and the symptom is a page that loads normally with a 401 on
every mutation.

If the auth service emits a different name (`X-Forwarded-User`, `Remote-User`,
`X-authentik-username`), rename it with a static header rather than rewriting the
app:

```yaml
      - "traefik.http.middlewares.nr-user.headers.customrequestheaders.X-Auth-User=me"
      - "traefik.http.routers.noteroot.middlewares=nr-auth@docker,nr-user@docker"
```

Order matters: the header middleware runs after auth, so it overwrites any
client-supplied value.

### 4. Forward-auth, `Host` rewritten

Combines 2 and 3.

```yaml
    environment:
      NOTEROOT_AUTH_MODE: forward
      NOTEROOT_PUBLIC_ORIGIN: https://notes.example.com
```

### 5. TLS only, no client auth, no forward-auth

`AUTH_MODE=none` with nothing in front leaves the notebook open to anyone who
finds the hostname. Add either client auth or forward-auth.

### 6. Any of the above, port still published

```yaml
    ports:
      - "127.0.0.1:8080:8080"   # bypasses the proxy
```

Client certificates and forward-auth both terminate at the proxy, so a direct
request to 8080 skips them. Under `none` that is full unauthenticated
read/write/delete for anything on the host. Remove the `ports:` block and let the
proxy reach `noteroot:8080` over the internal network.

## Symptoms

| Response | Cause | Fix |
| --- | --- | --- |
| `401 {"error":"unauthenticated"}` | `forward` with no `X-Auth-User` arriving | add forward-auth with `authResponseHeaders`, or use `none` behind mTLS |
| `403 {"error":"cross-origin forbidden"}` | the `Origin` named in the message is not in `PUBLIC_ORIGIN` (or it is unset and `Host` is rewritten) | add that origin, exactly as named (scheme, host and port), to the comma list, or unset it when `Host` passes through (the `421` Host guard stays on in `none` mode either way). Browser at `https://noteroot.example.com:30000` needs `NOTEROOT_PUBLIC_ORIGIN=https://noteroot.example.com:30000`; without the port it does not match |
| `421 {"error":"unexpected Host header ..."}` | `none` mode (with or without `PUBLIC_ORIGIN`), `Host` is not localhost/loopback/listen host or the host of a listed origin (host names only, port ignored) | set or extend `PUBLIC_ORIGIN` with the origin browsers use, scheme, host and port (e.g. `https://noteroot.example.com:30000`). If the proxy rewrites `Host`, also set `NOTEROOT_TRUSTED_PROXIES`, without it `X-Forwarded-Host` is ignored |
| `403 {"error":"forbidden content type"}` | form or multipart body on a route that forbids it | send JSON; multipart is accepted only on upload and import |
| Works in `curl`, fails in a browser | `curl` sent no `Origin`, so CSRF passed unconditionally | retest with an explicit `Origin` header |

A mutation that fails with 401 is not a CSRF problem, and a 403 is not an auth
problem. Read the error string before changing either variable.

## Verification

Determine whether `Host` survives the proxy. A throwaway `whoami` behind
identical labels prints the headers a backend would receive; compare `Host:` to
`X-Forwarded-Host:`. Equal means pass-through and `PUBLIC_ORIGIN` is
unnecessary. Different means it is rewritten and the variable is required.

```bash
docker compose config | grep -i passhost
```

Test a mutation the way a browser does, with a real `Origin`:

```bash
curl -i -X POST https://notes.example.com/api/v1/notebooks \
  --cert client.crt --key client.key \
  -H 'Content-Type: application/json' \
  -H 'Origin: https://notes.example.com' \
  -d '{"slug":"probe"}'
```

Confirm once in a browser and read the `Origin` request header in the developer
tools. That value — not the address bar — is what the variable must match.

## Checking the login throttle and the host guard behind the proxy (#346)

`internal/httpapi/proxy_chain_test.go` runs the server behind a real reverse
proxy over TCP in CI (a proxy that overwrites and one that appends
`X-Forwarded-For`, forged hops, the host guard). It cannot see your Traefik
configuration, so check a live setup once after a change to the proxy, the
entrypoint or `NOTEROOT_TRUSTED_PROXIES`. Login mode, from a machine that is
not Traefik:

1. `NOTEROOT_TRUSTED_PROXIES` lists Traefik's address (or its network).
2. Send six wrong logins from your own address:
   `for i in 1 2 3 4 5 6; do curl -s -o /dev/null -w '%{http_code}\n' -X POST https://notes.example.com/api/v1/auth/login -H 'Content-Type: application/json' -H 'Origin: https://notes.example.com' -d '{"username":"x","password":"wrong wrong wrong"}'; done`
   The last answers should be `429` with a `Retry-After` header.
3. From a second address (a phone on mobile data) one login must still get `401`
   or `204`, not `429`. A `429` there means the throttle sees only Traefik: the
   setting is missing or does not match the address Traefik connects from (look
   at `remote_addr` in the request log).
4. Send the same wrong logins with `-H 'X-Forwarded-For: 1.2.3.4'` changed on each
   call. They must still run into the same `429` (Traefik, with forwarded headers
   untrusted, replaces the header; if you trust them, only a trusted hop may add
   to it).
5. `none` mode: `curl -s -o /dev/null -w '%{http_code}\n' https://notes.example.com/n/x/tree -H 'Host: evil.example.com' --resolve evil.example.com:443:<server ip>`
   is refused with `421` (or by Traefik itself) and your real name is not.

## A page that stays blank or half loaded in one browser

Since 0.8.0 the page repairs a broken service worker or cache by itself (see `lib/boot-guard.js`). If a browser still shows console errors for many `/lib/*.js` files (Firefox: `NS_ERROR_CORRUPTED_CONTENT`), open `https://your-host/?nr-reset=1` once: it unregisters the site's service workers, clears the cached app files and offline copies and returns to the page, keeping drafts and unsynced edits. While the browser is offline it clears only the app files and keeps the sealed offline copies (a link from another site can carry the parameter). Older versions need this link, since a worker serving a stale page has no guard in it.

## Rules of thumb

- Single-user install behind client certificates: `none`.
- Set `PUBLIC_ORIGIN` when `Host` is rewritten, `none` mode is reached by a name, or several names/ports are used (comma list). Otherwise leave it unset.
- One auth mode, never both.
- `none` without the port closed is an open notebook.
