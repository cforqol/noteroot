# ADR 0016: AI assistant decisions and open-question defaults

Status: provisional (#238). No maintainer review is recorded yet and the owner
has not decided provider and cost, so nothing here is accepted. Every default
below fails closed and the owner may change it. Nothing in this ADR is built.
It ties the decision log of the [design](../design/ai-assistant.md)
(section 18) to one place; the architecture rationale stays in
[ADR 0008](0008-ai-assistant-sidecar.md).

## Context
The grounded assistant (#237) is designed, not built. Later phases (#239-#244)
need one citable record of the decisions and of the defaults chosen for the
open questions, so they do not each re-decide. A security review of the first
draft (round 1, rejected) found content locks, encrypted notebooks, embedder
egress, output rendering, the proxy hop and unreviewed AI text uncovered; the
decisions below close those.

## Decisions (design section 18, 1-7)
1. **Sidecar over in-process.** A separate optional process owns embeddings,
   vectors, provider credentials and prompts; noteroot never depends on it.
2. **Hybrid retrieval is mandatory.** FTS5 plus embeddings, fused with
   Reciprocal Rank Fusion; neither alone.
3. **Brute-force vectors** over a resident matrix until measured p95 exceeds
   100 ms. No cgo vector extension.
4. **Local embeddings, no default generation provider.** The embedder URL
   defaults to loopback or a unix socket, because indexing sends every indexed
   note to it; a non-loopback embedder needs an explicit opt-in setting and a
   startup warning that the whole vault is sent there. With no `[ai.provider]`
   there is no generation and no outbound call. A cloud provider needs an
   explicit per-notebook opt-in recorded by the owner; then the question plus up
   to 12 retrieved chunks go to that provider only. (Provisional; see "Still
   open".)
5. **Bearer API plus one outbound webhook only.** No inbound hook, no events
   SSE endpoint, no new idempotency or `create` token mechanism (the existing
   `Idempotency-Key`, #159 and ADR 0009, may be used as a second layer).
6. **The browser reaches the sidecar through a noteroot proxy route**, which
   inherits the session and CSRF checks and adds a shared-secret header. The
   hop is specified: fixed route allowlist (`/hook` never reachable), hop and
   auth headers stripped, response `Content-Type` forced to
   `text/event-stream` or `application/json` with `nosniff`, unix socket or
   loopback with 0600 permissions, rate limit, body and time caps.
7. **Paths are confined by token scope on the normalized path**
   (`note:write:ai/*`), never trusted from the model.

## Security decisions (provisional, fail closed)
- **Content locks (SEC-1.1).** The sidecar purges a path from `ai.db` at once on
  any 423, 403 or 404 read (chunks, vectors, cached text, `run` rows citing it).
  Every retrieved chunk's note is revalidated against noteroot (read succeeds,
  not locked) before the prompt is built and before a citation or a save. Locked
  notes never reach the provider. Acceptance tests per lock level (notebook,
  folder, note) are added to #240 and #241: lock after indexing, then assert no
  chunk is returned and no `ai.db` row remains within one request.
- **Encrypted notebooks (SEC-1.2).** noteroot decides, not the sidecar's
  discretion: a token labelled for AI cannot be minted for an encrypted or
  redacted notebook, and the indexer refuses any notebook whose listing is
  flagged encrypted. Only notebooks the owner enables explicitly are indexed
  (allowlist, default none). A missing or unknown `encrypted` flag from
  noteroot (older version, API error) counts as encrypted and the sidecar
  refuses to index. Indexing is gated on the noteroot signal and on an
  AI-labelled token existing; both are noteroot work that must exist before
  any indexing phase (#239/#240 gate). Test in #240: `flag missing = refuse`.
- **Output is untrusted (SEC-1.5).** No remote images or auto-loaded links from
  model output, markdown sanitised, citations only to existing retrieved notes,
  frontmatter built by the sidecar from validated fields with a YAML encoder,
  and validated again by noteroot server-side on `ai/` writes (#239).
- **Unreviewed AI text (SEC-1.8).** A note with `source: ai` or `ai-unreviewed`
  is not indexed, inside or outside `ai/`. Moving it out of `ai/` strips
  neither; only Mark reviewed does.
- **Token expiry (SEC-1.9).** AI-labelled tokens carry a mandatory expiry.
- **Hygiene tests (SEC-2.3).** The #240-#244 acceptance lists name, as
  requirements, tests for token expiry, rate limit, webhook HMAC and the body
  size cap.

## Rejected alternatives
- Lua plugin: no network or streaming in the sandbox, no home for a vector index.
- AnythingLLM or similar: a second source of truth.
- In-process Go AI code: drags provider SDKs and model management into the core.
- cgo vector extension: breaks the pure-Go build, unneeded at this scale.
- Browser straight to the sidecar: CSP `connect-src 'self'`, no CORS, mixed
  content, and an unauthenticated loopback service any web page can drive.
- Inbound hook, events SSE endpoint, a new idempotency mechanism, a `create`
  token action: each duplicates something that exists per notebook.
- Documenting "do not list an encrypted notebook": fails open, an unlocked
  encrypted notebook serves plaintext to a valid token.

## Open questions 2-4: provisional defaults
- **Embedder packaging (Q2):** require an OpenAI-compatible local endpoint
  (Ollama, llama.cpp server, LM Studio), loopback by default; noteroot ships no
  model or runtime. This is the design's recommendation.
- **Panel layout (Q3):** split pane. The design says it suits citations best
  but gives no explicit recommendation; this is the simplest reading of it.
- **`ai/` in the user's search (Q4), decided in #244:** not excluded; the notes are the user's
  and the `ai-unreviewed` tag separates them. Acceptable only together with the
  lock purge and the unreviewed-text rule above.

## Still open
- **Provider and cost (owner decision, open):** cloud or local, which notebooks
  may send chunks, the provider's retention and training terms, and a deletion
  path. A "Data sent to a provider" section is added here once decided; until
  then no provider is configured by default.
- Calibration values (#240-#242).

## Accepted: AI token writes under `ai/`
The `note:write:ai/*` token may overwrite or delete any note under `ai/`,
including one a human has edited. This is an accepted, owner-visible decision;
earlier versions stay in history and trash (threat model, "Accepted: an AI token
can overwrite `ai/`"). For an encrypted notebook an AI token gets only the
root-only tree carrying the `encrypted` flag.

## Consequences
If review changes any default, amend this ADR; ADR 0008 stays the architecture
record. Security boundaries, data inventory and retention are in the
[threat model](../threat-model.md).

### Save-to-note (#243)
Write-back is create-only and derived by the sidecar. Accepted residuals, all
in the threat model: the question is tied to the run only by its length
(SEC-1.2); saves per run are not capped and the per-run lock ignores the
request context (SEC-1.3); a note locked between the revalidation and the
`PUT` can still be quoted in the saved `ai/` note (SEC-1.4). When the preview
or write fails, the panel offers only a download of the answer text.

### Review queue, confidence and cost (#244)
`ai/` is not excluded from the user's own search (Q4 is decided). The panel's
review queue lists `ai-unreviewed` notes; **Mark reviewed** is a guarded
browser-side edit (`If-Match`, `412` keeps the row, refused with unsynced local
changes, never queued offline) that removes the tag and `source: ai` and sets
`reviewed:`, after which the indexer accepts the note. Confidence is computed by
the sidecar from the citations (`internal/ai/save` `Confidence`), never taken
from the model. Cost is shown from `GET /n/{slug}/ai/usage`. Accepted Lows are
in the threat model: a trailing comment on an inline tags list is dropped,
`safeNotePath` rejects names with two dots, and usage has no rate limit.
