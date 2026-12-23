# ADR 0014 - Voice recordings: MediaRecorder, plain-link embed, audio allowlist with magic numbers

**Status:** provisional (limits, formats and offline scope are defaults)
**Date:** 2026-12
**Scope:** #94 (voice notes and voice attachments, no transcription). Related: ADR 0013, 0009, 0004.

## Context

Users want to record a voice note or attach a recording to a note, without transcription.
Attachments are content-addressed, and a link to an audio resource already renders as a
player on the server (`embedMedia`, after the sanitizer). The server trusted any client
`audio/*` MIME and sniffed no content, and no `Permissions-Policy` header was sent.

## Decision

1. **Record in the browser** with MediaRecorder, in the first supported of webm opus, ogg
   opus, mp4 (Safari). 32 kbps, no transcode, no ffmpeg. Caps: 30 minutes and 25 MiB (below
   the 50 MiB server cap); at a cap the recorder stops itself and keeps the take, never
   cutting silently.
2. **Microphone only on a click** on Record. Never on load, never to probe. Nothing is sent
   before Stop and then Save or Insert: no streaming, no draft persistence (memory only).
   Tracks are stopped on stop, discard, error, close and `pagehide`, and when a track ends
   by itself (device unplugged): the take so far is kept for preview. Pause keeps the
   microphone open (the browser indicator stays on); only Stop and Discard release it.
   One exception to "nothing persisted": a take larger than one upload chunk keeps
   `noteroot_upload_<slug>_<sha>` in `localStorage` while Save runs, to resume the upload.
   It holds an opaque upload id and the content hash, no audio bytes; it is removed once
   the upload is stored. `pagehide` discards the take without a prompt (also on a bfcache
   navigation), as designed.
   `Permissions-Policy: microphone=(self), camera=(), geolocation=()` on every response.
3. **Embed as an ordinary markdown link** `[Voice recording 14:03](/n/<slug>/resources/<sha>)`.
   The existing post-sanitizer `embedMedia` makes the player; the sanitizer is unchanged.
4. **Server:** an exact audio allowlist (webm, ogg, mp4 with `x-m4a` and `aac`, mpeg with
   `mp3`, wav with `x-wav` and `wave`, flac), a magic-number check on all three upload paths
   (direct and multipart POST, chunked `complete`, presign `confirm`), 415 on a mismatch
   before the journal commit (URL fetch and archive import apply the same check); the
   presign `confirm` fails safe: a failed ownership lookup counts as owned (nothing is
   deleted), a store or journal read error is a 503 that keeps the object and the entry, and
   only a real magic-number mismatch of an uncommitted object deletes it;
   allowlist-only inline serving and embedding; `nosniff` and
   `sandbox` kept. Other `audio/*` types are refused on upload and are downloads when
   already stored. Video and other types are unchanged.
5. **New voice note** = upload, then create a note with an H1 and the link. If the create
   fails the dialog stays open with the take and offers Retry (dedup makes the re-upload free).
6. **Offline:** not in v1. A recording stays in memory; offline, Save says so, offers
   Download and retries on `online`. Queueing recordings is a follow-up that amends ADR 0013.
7. **Slink never receives audio.**

## Alternatives

Raw `<audio>` or new syntax (needs a sanitizer allowance, breaks portability); client
transcode to WAV or MP3 (bundle size, slow); server ffmpeg (new processing of user bytes);
drafts in IndexedDB (raw voice kept on the device, needs #157-style sealing); trusting the
declared MIME (status quo, type confusion).

## Consequences

Previously stored odd `audio/*` types (outside the allowlist) become downloads; no data
migration.

**Release note:** uploads of `audio/*` types outside the allowlist (`.aiff`, `.mid`, `.wma`,
`.amr`, raw ADTS `.aac`) now get 415; they were accepted before. Raw ADTS `.aac` sniffs as
MPEG, while `audio/aac` expects an MP4 container. Chrome and Safari produce different containers. Speech quality only. A closed
tab loses an unsaved take (the confirm on close mitigates). A reverse proxy must not
override `Permissions-Policy` with `microphone=()`.
