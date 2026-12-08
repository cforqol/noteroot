# Testing

## Go

```bash
go test ./...          # all packages
go test -race ./...    # with the race detector
golangci-lint run ./...
make check             # fmt, vet, lint, test, vuln
```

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
