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

## After the run

Delete the copy of the vault and the `ai-<slug>.db` you used; both hold note text.
