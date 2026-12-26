# ADR 0015: One setting for public origins

Status: accepted (0.8.0, #377)

## Context
Reaching one instance by several names or ports (a public name and a VPN
address with a port) needed `NOTEROOT_PUBLIC_ORIGIN` for CSRF and
`NOTEROOT_ALLOWED_HOSTS` for the `none`-mode Host guard, with different syntax
(origin vs bare host) and 403/421 messages that did not say what to change.

## Decision
- `NOTEROOT_PUBLIC_ORIGIN` takes a comma separated list of `http(s)://host[:port]`
  origins (`Config.PublicOrigins`; `PublicOrigin` stays as the first entry).
  A bad entry fails boot naming it.
- CSRF accepts an Origin/Referer equal (scheme, host, port) to any entry. The
  port is part of the origin: a browser at `https://n.example.com:30000` needs
  that exact entry; `https://n.example.com` does not match it (only default
  ports `:80`/`:443` are implied). The 403 hint says so and names the origin
  the browser sent.
- The Host guard stays on in `none` mode whether or not a public origin is set
  (forward and login modes: off, as before). Allowed Host values: localhost,
  loopback, the listen host, the host of every listed origin (port ignored, as
  for `NOTEROOT_ALLOWED_HOSTS`) and deprecated `NOTEROOT_ALLOWED_HOSTS` entries.
  Reads are thus still protected against DNS rebinding (a Host such as
  `evil.example` gets 421), not only mutations. The guard compares host names
  only (port ignored); another port on a listed host passes it and the origin
  check decides. When a proxy rewrites `Host`, its first `X-Forwarded-Host`
  value is accepted if it is a listed host, but only when
  `NOTEROOT_TRUSTED_PROXIES` is set and the peer is in it. With it unset the
  header is ignored by the guard: every peer counts as trusted then, and a
  DNS-rebinding page can send the header itself (SEC-2.1). A proxy that rewrites
  `Host` therefore needs `NOTEROOT_TRUSTED_PROXIES`. The CSRF same-host fallback
  (no public origin) still honours the header from any trusted peer: a page can
  only match its own Origin there, so a forged value gains nothing.
  Health probes stay exempt. The 421 hint names the Host seen and says to add
  its origin to `NOTEROOT_PUBLIC_ORIGIN`.
- A bad `NOTEROOT_PUBLIC_ORIGIN` entry is echoed in the boot error without user
  info (only what follows the last `@`, clipped), even when it does not parse.
- The `Secure` cookie flag follows the first entry, identical for one origin.
- `NOTEROOT_ALLOWED_HOSTS` stays as a deprecated alias with a startup warning
  suggesting `NOTEROOT_PUBLIC_ORIGIN=https://<name>`.
- 421 and 403 responses and logs name the clipped rejected Host/Origin and the
  one setting to change.

## Consequences
One story in the docs. Removing `NOTEROOT_ALLOWED_HOSTS` is a later breaking change.
