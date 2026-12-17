# Testing

## Go

```bash
go test ./...          # all packages
go test -race ./...    # with the race detector
golangci-lint run ./...
make check             # fmt, vet, lint, test, vuln
```

Storage read-only switch (#231): `internal/objstore/health_test.go`, `internal/httpapi/storage_health_test.go`, web `__tests__/unit/storage-status.test.js` and `__tests__/integration/storage-banner.test.js`. No Playwright check of the banner yet (follow-up ticket).

Startup capability probe (#236): `internal/httpapi/storage_probe_test.go` (fake S3 that honours or ignores If-None-Match), web `__tests__/unit/storage-capabilities.test.js` and `__tests__/integration/s3-capabilities.test.js`.

## Object store (MinIO)

```bash
make test-minio        # needs docker; runs scripts/minio-test.sh
```

`scripts/minio-test.sh` starts a pinned MinIO container on `127.0.0.1:19000`
(`MINIO_TEST_PORT`; images `MINIO_IMAGE` and `MC_IMAGE`, defaults in
[storage-compatibility.md](storage-compatibility.md)), creates a bucket, passes
random per-run credentials by environment only, then runs `TestMinIOContract`
(the `objstoretest.Contract` suite against MinIO under a unique prefix) and
`TestMinIOProbe` from `internal/objstore`.

Without `NOTEROOT_S3_TEST_ENDPOINT`, `NOTEROOT_S3_TEST_BUCKET`,
`NOTEROOT_S3_TEST_ACCESS_KEY` and `NOTEROOT_S3_TEST_SECRET_KEY` those tests
skip, so `go test ./...` stays offline. `TestIntegrationHarnessAgainstFakeS3`
runs the same bodies against the in-process fake S3, which covers the harness in
plain `go test`. The probe's own unit tests are `internal/objstore/probe_test.go`.

**Status:** the MinIO run has not been executed yet (the build machine's user
cannot reach the docker socket) and the pinned image tags were not verified to
exist. The first run must confirm them and record which conditional-write answer
that MinIO release gives. See [storage-compatibility.md](storage-compatibility.md).

## Web

```bash
cd web
npm run test:unit                      # jest unit tests
npm run test:unit -- --maxWorkers=2    # reliable; with many workers some suites time out
npm run test:integration               # jest integration tests
```

## Browser end-to-end (Playwright)

```bash
make build                             # required first
cd web
npx playwright test --config playwright.config.js     # or: npm run test:e2e
npx playwright test --config playwright.config.js e2e/encryption.spec.js   # one spec
```

The suite runs against the **real binary** (`bin/noteroot`), not the source
tree. A stale binary silently tests old code, so rebuild after every Go
change. Each encryption and login spec starts its own server on its own port,
so specs do not share state.

The read-only storage banner (#282, `web/e2e/storage-readonly-banner.spec.js`)
starts the server with `NOTEROOT_S3_NOTES` and `NOTEROOT_S3_PROBE_SECONDS=1`
(app on port 18900, in-process fake S3 on 18910, which the spec takes down and
brings back). It checks that the banner (`role="status"`, `aria-live="polite"`)
is hidden while healthy, appears after failed saves with the store down, that
the editor keeps the text and keyboard focus, and that the banner clears by
itself when the store returns and the typed text reaches the store.

The offline sync spec (#161, `web/e2e/offline-sync.spec.js`) runs 19 tests at
a 1280 px desktop and a 400 px phone viewport (38 in all) against its own
servers on ports 18870 and 18871 (the second in login mode, for a real expired
session). Server output goes to a log file in the temp directory, deleted when
the run passes; set `KEEP_SERVER_LOGS=1` to keep it or `DEBUG=1` to print it.
It needs `make build` because the binary embeds the web files.

Known failures at a clean HEAD, unrelated to offline sync: five tests in
`resource-upload.spec.js` and `resource-s3-upload.spec.js` (tracked in #342).

## README screenshots

From `web/`, `node screenshots/capture.mjs` regenerates `docs/screenshots/*.png` (needs `make build` and Playwright chromium; seeds a demo notebook).

## Name-leak sweep

An encrypted notebook must expose only ids, the sealed manifest and hashes on
disk (ADR [0006](adr/0006-opaque-names-on-disk.md)). These tests plant tokens
in note names, folders, titles, content, folder preferences and so on, then
scan every path, every file's bytes, git objects, log and tree, and the
databases for them:

- Go, `internal/httpapi`: `TestEncryptedNotebookLeaksNothingAtAnyStage` and
  `TestOpaqueLayoutWorksWithEveryConsumerAndLeaksNoNames`.
- Playwright, `web/e2e/encryption.spec.js`: E3 and E16.
- Playwright, `web/e2e/encryption-conversion.spec.js`: E10 and E11 (writes paused during a conversion, resume after a crash).

Adding a new file or store to an encrypted notebook means adding it to the
allow-list in `assertOnlyAllowedOnDisk` (`internal/httpapi/opaque_sweep_test.go`)
**on purpose**, after deciding it cannot name anything (or sealing it). The
sweep found `.notebook/folder-prefs.json`, which names folders and is now
sealed.

Out of scope for the sweep: plugin KV values and integration config (they can
hold whatever a plugin or integration stores, including paths) and the
offline cache of an unlocked browser.
