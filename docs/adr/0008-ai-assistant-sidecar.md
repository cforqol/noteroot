# ADR 0008 — Grounded AI assistant as an out-of-process sidecar

**Status:** proposed (design; implementation in #238-#244; awaiting maintainer review)
**Date:** 2026-12
**Issue:** #237. Full design: [docs/design/ai-assistant.md](../design/ai-assistant.md).
Builds on ADR 0002 (rebuildable state), ADR 0004 and ADR 0006 (encryption),
ADR 0007 (S3 as the durable store).

## Context

The README defers AI features. The goal is questions about a notebook with
clickable citations, and one-click write-back of answers as notes, without a
cgo dependency, without a second copy of the vault as the source of truth, and
without noteroot depending on any AI component.

Facts from the code that shape the decision: the machine API is per notebook
(`/api/v1/n/{slug}/...`), tokens carry `resource:action[:qualifier]` grants
bound to one notebook, outbound webhooks are signed but lossy (no retries), the
inbound hook writes one fixed path, autocommit is a 60 s coalesced flusher, the
CSP is `connect-src 'self'` with no CORS, encrypted notebooks answer 423 while
locked, and the S3 design makes the local `vault/` a cache.

## Decision

**A separate sidecar process owns embeddings, vectors, provider credentials,
prompts and streaming. It talks to noteroot only through the existing bearer
API and one outbound webhook. The browser reaches it through a noteroot
reverse-proxy route.**

- Reads: `GET tree`, `GET raw` (the ETag is the hash of the stored bytes),
  `GET search`.
- Writes: `PUT note?path=ai/...` with `If-None-Match: *`, under a token granted
  `note:write:ai/*`. The path is derived from the run id, which makes a double
  save safe without a new idempotency mechanism.
- Freshness: webhooks (`note.write`, `note.delete`, `note.rename`,
  `note.restore`) are hints; a reconcile sweep every 5 minutes is the
  correctness mechanism.
- Retrieval is always hybrid (FTS5 plus local embeddings, Reciprocal Rank
  Fusion); brute-force cosine over a resident matrix until measured p95 exceeds
  100 ms.
- noteroot gains: token-qualifier canonicalization (shipped with this ADR), the
  proxy route, the panel, and optionally a notes-list endpoint.
- Encrypted notebooks are not supported in v1: `ai.db` would hold plaintext.

### Rejected alternatives

- **Lua plugin:** no network or streaming in the sandbox; no home for a vector
  index.
- **AnythingLLM or similar:** a second source of truth that writes into its own
  store.
- **In-process Go AI code:** drags provider SDKs and model management into a
  core that has none.
- **cgo vector extension:** breaks the pure-Go build; not needed at this scale.
- **Browser connects straight to the sidecar:** blocked by the CSP and absent
  CORS, mixed content behind https, and an unauthenticated loopback service can
  be driven by any web page.
- **Inbound hook for write-back, a new events SSE endpoint, a new
  `Idempotency-Key` mechanism, a new `create` token action:** each duplicates
  something that exists in a per-notebook form, or does not fit the hook's
  fixed-path model.

## Consequences

- Two processes; the sidecar is optional and its absence is a normal state.
- The shared-secret header on the proxy hop is part of the contract: the
  sidecar must reject requests without it.
- Per-notebook configuration: one token, one webhook secret and one
  `ai-<slug>.db` per notebook.
- AI writes appear in `git log` under the token's actor name within a 60 s
  window; a distinct commit prefix or scratch branch is deferred.
- The review queue is a tag (`ai-unreviewed`), because only tags are indexed.
- **Security fix found while writing this ADR:** a grant qualifier was matched
  against the raw query path, so `?path=ai/../x.md` satisfied `note:write:ai/*`
  and wrote `x.md`. Qualifiers are now matched against the normalized path.
  This affects every qualified token, not only AI ones.
- Revisit the brute-force vector choice when p95 retrieval exceeds 100 ms, and
  the encrypted-notebook decision when a safe design for `ai.db` exists.

## Implementation notes (#240, indexing phase)
Deviations from the design text, none of them changing a decision:
- The sidecar is a second `main` in the same module (`cmd/noteroot-ai`); it adds
  no dependency beyond those already in `go.mod`.
- The webhook has no timestamp skew check, as design 6.4 already says; dedupe is
  by delivery id in a bounded FIFO, recorded only after the signature verifies.
- `max_note_bytes` defaults to 1 MiB, `chunk_ceiling` to 1200 tokens, and the
  token count is a deterministic 4-bytes-per-token estimate, not a tokenizer.
- Packaging (#378): the sidecar ships as a second binary,
  `/usr/local/bin/noteroot-ai`, in the same image and is never started by
  default; operators run it as a second container with the entrypoint override
  and the absolute path (see the README AI section).
- Moved to #241 (needs the gold set and a real embedder): the Phase 0 exit
  "top-5 contains the answer for 10 ad-hoc questions" and the real-embedder
  build time of a 10k-chunk index. #240 keeps the fake-embedder number (3.8 to
  4.7 s, `BenchmarkReconcile10kChunks`).
- A lock, 403 or 404 on any read purges the row and re-lists the tree in the same
  request; `secure_delete` and a WAL truncate follow every purge. Revalidation
  compares the `ETag` header of `GET raw` (noteroot ignores `If-None-Match`).
