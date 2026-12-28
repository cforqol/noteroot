# AI sidecar: manual evaluation with a real embedder

The automated tests use a fake embedder. Two exit criteria need a real one and
a real vault, so they are measured by hand and recorded in
`docs/design/ai-assistant.md` section 19.

## Setup

1. Run a local OpenAI-compatible embeddings endpoint on loopback (Ollama,
   llama.cpp server or LM Studio) and set `[ai.embedder]` in `ai.toml`.
2. Build and start the sidecar as described in the README, with the notebook
   allowlisted and an AI token with an expiry.
3. Use a copy of a real vault. Never point the sidecar at notes you would not
   send to the embedder.

## Gold-set harness (`cmd/noteroot-ai-eval`, #242)

A separate command, not a subcommand of `noteroot-ai`, so the sidecar binary
stays free of evaluation code. It talks to a running sidecar over its chat
routes, exactly as the noteroot proxy does (`POST /chat`, then the SSE stream).
Package `internal/ai/eval` holds the logic; its tests use a synthetic 10-note
notebook and no real content.

**Gold set** (outside the repo, e.g. `~/private/gold-set.jsonl`): one JSON object
per line, 50 questions you wrote against your own vault:

```json
{"question": "How does leader election pick a timeout?", "expected_paths": ["distsys/raft.md"], "answer_must_cite": ["distsys/raft.md"]}
```

`expected_paths` (at least one, clean relative paths) are the notes that should
answer it; `answer_must_cite` is optional and counted as a "must-cite miss" in
the report. Unknown fields, duplicate questions and escaping paths are refused.
`.gitignore` covers `gold-set*.json`, `gold-set*.jsonl` and `eval-baseline*.json`;
the command warns when the gold set is inside a git work tree.

**Run:**

```sh
go build -o noteroot-ai-eval ./cmd/noteroot-ai-eval
AI_PROXY_SECRET=... ./noteroot-ai-eval -gold ~/private/gold-set.jsonl -slug work \
  -baseline ~/private/eval-baseline.json -review-sheet ~/private/review.md
```

It prints recall@5 and MRR (mean over questions; a failed question scores 0) and
citation coverage (share of answer paragraphs with at least one `(path.md:a-b)`
citation of a note in the retrieval event). Flags: `-url` (default
`http://127.0.0.1:8787`), `-secret-env`, `-write-baseline FILE`, `-note TEXT`
(embedder, model, prompt version, stored in the baseline), `-seed`,
`-retrieval-only` (no provider configured: coverage is not gated),
`-allow-insecure`. Exit codes: 0 pass; 1 a gate failed (a regression, low
coverage, more than 20 percent of the questions failed, every question failed
which is an outage, a wrong secret or a wrong URL, or the run was interrupted);
2 bad usage or an input that could not be read or written (including a baseline
taken on a different gold set). The first five failed questions are listed with
a short reason (status or error code). Use at least 50 questions: with fewer the
20 percent failure limit and the recall numbers are too coarse to mean much.

**Connection rules:** the secret goes only to the `-url` host. Redirects are
never followed (a 3xx is an error). `-url` must be https, or http to a loopback
host; plain http to another host is refused unless `-allow-insecure`.

**Gates and calibration:**

| Gate | Value |
|---|---|
| recall@5 regression | fails when recall@5 is more than 5 points below the baseline |
| recall@5 absolute | none until a baseline exists; set from the first real run (record the number and the embedder here) |
| citation coverage | below 0.90 fails; not measured (no answers) fails unless `-retrieval-only` |

Workflow: the first run with `-write-baseline` (no `-baseline`) is the
calibration run. Record its recall@5, MRR, coverage, embedder model and prompt
version in design section 19, then derive the phase 3 recall gate from it.
`-write-baseline` writes only when the run PASSES (never after a failure,
outage or interrupt), so a bad run cannot lower the bar. The baseline records the
question count and a hash of the question list; a baseline taken on another gold
set is refused with exit 2 (write a new one). Rerun with `-baseline` on every
prompt or model change; after an accepted improvement, rewrite the baseline.

**Faithfulness spot check:** `-review-sheet FILE` writes up to 20 randomly
chosen answered questions (reproducible with `-seed`) as a markdown sheet with a
"supported by the cited note" box for each. Read each answer against the cited
note and tick it; the target is all 20 supported. The sheet holds question and
answer text: it must stay outside the repo (the command refuses a path inside a
work tree, also through a symlink, and writes it 0600, refusing to write over a
symlink). Control characters (ESC, bidi and C0/C1) are stripped from the
question, paths and answers, each answer sits in a code fence, and only the tool
writes the checkboxes; delete the sheet after the review.

## Recall@5 on 10 questions (Phase 0 exit)

1. Write 10 questions and, for each, the note that should answer it, in a file
   outside the repo (the questions may be private).
2. Wait until the index is idle (`GET health` through the proxy shows the
   notebook as ready).
3. Ask each question through the chat route with a stopped provider (or with
   no provider configured the retrieval event is still returned) and read the
   `retrieval` event: the expected note must be among the first 5 sources.
4. Record `hits/10`, the embedder model and the relevance floor in
   design section 19. The gate is 8 of 10.

## 10k-chunk build time (Phase 1 exit)

1. Use a vault of about 10,000 chunks (check the chunk count in the health
   output).
2. Start from an empty `ai-<slug>.db`, start the sidecar and time the first
   reconcile from the start line to the "reconcile done" log line.
3. Record the time and the embedder in design section 19. The gate is under
   10 minutes. The fake embedder result (3.8 to 4.7 s) only measures noteroot's
   own overhead.

## Open owner items

- **Provider-backed run of 20 answers (Phase 4 exit):** with a generation
  provider configured, run the harness over at least 20 answered questions and
  confirm citation coverage >= 0.9. Record the result in design section 19.
  Open: it needs the owner's provider and consent decision.

## After the run

Delete the copy of the vault and the `ai-<slug>.db` you used; both hold note text.
