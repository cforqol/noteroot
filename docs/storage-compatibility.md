# Storage compatibility

Which S3-compatible object stores noteroot is built for, what it asks of
them, and how a deployment learns what a given backend really supports.
Background: [ADR 0007](adr/0007-s3-durable-store-local-cache.md) and the
object-store section of [architecture.md](architecture.md#12b-planned-s3-as-durable-store)
(§12b). Tracked in ticket #232.

## Status at a glance

| Backend | Status |
|---|---|
| MinIO | **Tested backend.** Harness ready; **first run pending** (see below). |
| AWS S3 | Best effort. Expected to work with the portable subset; untested. |
| Cloudflare R2 | Best effort. Expected to work with the portable subset; untested. |
| Backblaze B2 (S3 API) | Best effort. Expected to work with the portable subset; untested. |
| Ceph RGW | Best effort. Expected to work with the portable subset; untested. |
| Wasabi | Best effort. Expected to work with the portable subset; untested. |
| garage | Best effort. Expected to work with the portable subset; untested. |

Nothing in the best-effort rows has been run against noteroot. "Expected to
work" means the backend documents the operations below, not that anyone has
verified it. Conditional writes in particular differ per backend and must be
learned from the probe, never assumed.

### MinIO: what is and is not verified

The MinIO fixture and tests exist, but **the MinIO run has not been executed
yet.** The build machine's user cannot reach the docker socket. The pinned
image tags (below) were also **not verified to exist**. The first run must:

1. confirm both pinned tags pull (or replace them with working ones),
2. confirm `TestMinIOContract` and `TestMinIOProbe` pass, and
3. record which conditional-write answer that MinIO release gives (second
   `PutIfAbsent` refused with 412, ignored and overwritten, or 501), then
   write it into this document.

Until then "MinIO: tested" means only that the harness is ready.

## The portable subset

noteroot uses only these operations (`objstore.Store`):

- PUT object (atomic, exact size), GET, HEAD, DELETE (a missing key is not
  an error)
- ListObjectsV2 with continuation tokens
- AWS Signature Version 4 request signing (stdlib, no SDK)
- Path-style or virtual-host addressing, chosen by configuration
- Optional server-side-encryption request headers, as already supported by
  the S3 client

Cold-cache reads and rebuild (#248) use GET and ListObjectsV2 (with
continuation tokens) only. Rename (#274) adds PUT and DELETE of the same subset (new key put, old key deleted) and GET for a note present only in the store. Reconcile (#275) uses ListObjectsV2 to list the notebook prefix, GET to compare an unreferenced object with the local file, and DELETE to remove it. Encryption conversion (#276) uses PUT, DELETE and ListObjectsV2 of the same subset (put the converted object, remove the old key, one listing at the end of a run to remove leftovers).

Offsite backup shipping (#267, [architecture.md](architecture.md) §11) uses
PUT, GET, HEAD, DELETE and ListObjectsV2 of this portable subset only: PUT to
store each backup file, GET to read it back for the sha256 check, HEAD and
ListObjectsV2 to find a backup's objects, DELETE for retention. It adds no
capability; the marker is created with `PutIfAbsent` only when the probe showed
conditional writes, else with Get, HEAD, PUT and a read-back.

Additionally, one optional capability: **conditional writes**
(`PutIfAbsent`, `If-None-Match: *`). It is used only if the probe says it
works (see below).

## Git history objects (#229)

With `NOTEROOT_S3_NOTES`, each notebook keeps its git history under its prefix (PUT, GET, DELETE and ListObjectsV2 only):

- `STORE/NOTEBOOK/git/<seq 6 digits>-<head>.bundle`: incremental git bundle.
- `STORE/NOTEBOOK/git/manifest`: JSON chain of the bundles, written last.

## Git history stuck in the store

When a notebook logs `git history ship failed` with reason `diverged`, `bad_manifest` or `corrupt`, shipping of that notebook stops until restart (one error, no repeat). Examples: the repository was rebuilt outside noteroot (`diverged`); the manifest or a bundle was damaged or deleted in the bucket (`bad_manifest`, `corrupt`). Local history and notes are untouched and remain the source of truth.

Recovery, bucket side bad: stop the server, delete every object under `STORE/NOTEBOOK/git/` in the bucket, start the server. The next ship uploads the local history as a new full bundle.

Recovery, local history bad and bucket good: stop the server, remove the notebook's `vault/.git`, start the server. The history is restored from the bucket. Commits made since the last ship are not in the bucket and are lost with the removed `.git`; the notes themselves are unaffected.

A notebook rename or delete holds the ship's run lock, so a ship in flight finishes first and the last commit ships under the new slug (#283). Known limit: while the store is unreachable at start, a fresh notebook's first commit stays held, and a shutdown in that time drops the held marks (the next start commits the tree).

## Deliberately not used

- **Versioning.** No feature reads or relies on object versions.
- **Object lock / retention / legal hold.**
- **Multipart upload** is not required; objects are written with a single PUT.
- **ACLs.** Access is by credentials and bucket policy only.

Versioning and object lock are never used at all, so a bucket with them
enabled or disabled behaves the same. No feature may depend on versioning,
conditional writes or object lock unless the capability probe passed.

## Capability probe

`objstore.Probe(ctx, store, ProbeOptions{Addressing, Prefix, Timeout})`
(`internal/objstore/probe.go`) checks a configured store and returns a
`Result{Addressing, ProbedAt, Caps map[Capability]CapResult{OK, Reason}}`.

| Capability | Meaning | Required |
|---|---|---|
| `put` | write a tiny object | portable subset: all must pass |
| `get` | read it back | portable subset |
| `head` | stat it | portable subset |
| `delete` | remove it | portable subset |
| `list-v2` | ListObjectsV2 finds it | portable subset |
| `conditional-writes` | create-if-absent works | optional |

How it behaves:

- It writes tiny objects under `<prefix>/<random>/` and **always deletes
  them**; cleanup runs on a context that survives cancellation of the
  caller's context.
- `Reason` is a classification (`access denied`, `unavailable`, `timeout`,
  `unexpected response`), never transport error text. No URL, signature or
  credential appears in a result or a log line.
- **Conditional writes** pass only if the first `PutIfAbsent` succeeds and the
  second is refused (HTTP 412). A backend that ignores `If-None-Match` and
  overwrites, or answers 501, **fails** the capability.
- `Result.Require(cap, feature)` returns an error wrapping
  `objstore.ErrCapability` that names the feature and the capability. This is
  how a feature stays off with a clear message.
- Optional interface `objstore.ConditionalPutter` (`PutIfAbsent`) is
  implemented by `s3.Store` (`internal/objstore/s3`; signed `If-None-Match: *` header through
  `resources.S3Store.PutObjectIfAbsent`) and `Mem`. New errors: `ErrExists`,
  `ErrUnsupported`, `ErrCapability`.
- Logging: INFO `objstore probe finished` (summary), WARN per missing
  capability, DEBUG per capability that is ok.

### Addressing style

The result records the configured addressing style (`path` or
`virtual-host`). The probe's own requests use that style, so a wrong style
shows up as failed capabilities (typically `unavailable` or `unexpected
response`). **The probe does not auto-detect the style**; fix the
configuration and probe again.

### Startup probe and gating (#236)

When S3 is configured the server starts the probe first, in the background
(`internal/httpapi/storage_probe.go`; it never delays start, is bounded to 20
seconds and removes the objects it wrote) and records the result in memory.
The first use of the store (the marker check on the first note write or the
cold start fill) waits for the probe to end, at most its 20 second bound.
Probes are serialized: a second one waits for the running one. A probe whose
request was cancelled (client left, server stopping) is not recorded and never
replaces an earlier result; an outage at start records all capabilities as
failing (reason `unavailable`) and the next successful probe replaces it.
The test objects live under the bucket-root prefix `probe/<random id>/<object
name>`, outside the store id prefix; they never collide with a store id (32 hex
characters) or a notebook. A bucket policy that allows only other prefixes makes
the probe report capabilities as missing although the app works. A user without
delete permission leaves up to two small objects per probe, logged at WARN
(`test objects could not be removed`, with the prefix); remove them by hand.
INFO `storage capability probe passed` when all capabilities pass; WARN when
one is missing or the store cannot be opened, with a one line summary
(`put=ok ... conditional-writes=FAIL(reason)`). The S3 settings are
environment variables, so there is no settings save: `POST
/api/v1/integrations/s3/probe` probes again and `GET
/api/v1/integrations/status` shows the last result as `s3Probe`.

The store marker (store id) is created with a conditional write
(`If-None-Match: *`) only when the recorded probe saw conditional-writes pass;
with no probe or a failed one the HEAD, PUT and read back path is used, for the
notes store and the offsite backup store. `requireCapability` returns
`objstore.ErrCapability` naming the feature that stays off. Without S3 nothing
is probed.

## Known differences between backends

- **Conditional writes.** Support for `If-None-Match: *` on PUT varies by
  vendor and by release: some honour it (412 on the second write), some
  ignore it and overwrite silently, some answer 501. Do not infer support from
  the vendor name; read the probe result.
- **Addressing style.** Some backends accept only path-style (common for
  self-hosted ones such as MinIO and garage), some only virtual-host, many
  both. Set it explicitly; it is not auto-detected.
- **Listing and consistency details** (page size limits, key ordering of
  continuation tokens) can differ; the contract suite pins only what the
  portable subset needs.

## Test fixture: MinIO

`make test-minio` runs `scripts/minio-test.sh`. It needs docker, and:

- starts a pinned MinIO container on `127.0.0.1`, port `19000`
  (override with `MINIO_TEST_PORT`);
- creates the bucket with the pinned `mc` image;
- generates random per-run credentials and passes them by environment only;
- runs, from `internal/objstore`, `TestMinIOContract` (the
  `objstoretest.Contract` suite against MinIO under a unique prefix) and
  `TestMinIOProbe`.

Defaults (override with `MINIO_IMAGE` and `MC_IMAGE`):

| Variable | Default |
|---|---|
| `MINIO_IMAGE` | `quay.io/minio/minio:RELEASE.2025-04-22T22-12-26Z` |
| `MC_IMAGE` | `quay.io/minio/mc:RELEASE.2025-04-16T18-13-26Z` |

**Not yet run, tags not yet verified**: see "MinIO: what is and is not
verified" above.

Without `NOTEROOT_S3_TEST_ENDPOINT`, `NOTEROOT_S3_TEST_BUCKET`,
`NOTEROOT_S3_TEST_ACCESS_KEY` and `NOTEROOT_S3_TEST_SECRET_KEY` the MinIO tests
skip, so plain `go test ./...` is unaffected. `TestIntegrationHarnessAgainstFakeS3`
runs the same test bodies against the in-process fake S3, so the harness itself
is covered by plain `go test`. See [testing.md](testing.md).

## Pointing the tests at another backend

The four `NOTEROOT_S3_TEST_*` variables are generic: setting them against any
S3-compatible bucket runs the contract suite and the probe test there. The
test client is fixed to path-style addressing and region `us-east-1`, so a
virtual-host-only backend needs a test change first. Use a
dedicated throwaway bucket; the tests write under a unique prefix and delete
what they create. A pass on another vendor is the way to move it out of
"untested", and should be recorded in this document with the release tested.
