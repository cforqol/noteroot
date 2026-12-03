package vault

import (
	"context"
	"log/slog"
	"os"
	"sync/atomic"
)

var pkgLog atomic.Pointer[slog.Logger]

// SetLogger installs the logger this package reports best-effort steps
// through: a directory sync, a sidecar removal or a rollback that
// failed after the operation itself was already decided. Those have no
// error to return, and used to vanish. It is package-level because a
// Vault is opened per request, by callers that have no logger to hand
// it. nil disables reporting.
func SetLogger(l *slog.Logger) { pkgLog.Store(l) }

func report(level slog.Level, msg string, args ...any) {
	if l := pkgLog.Load(); l != nil {
		l.Log(context.Background(), level, msg, args...)
	}
}

// syncDir fsyncs a directory so that a create or rename inside it
// survives a crash. The change itself has already succeeded, so a
// failure here is reported, not returned.
func syncDir(dir string) {
	err := func() error {
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer func() { _ = d.Close() }()
		return d.Sync()
	}()
	if err != nil {
		report(slog.LevelWarn, "vault: directory sync failed", "dir", dir, "err", err)
	}
}

// rollbackRename moves a file back after the step that followed its
// move failed (why). The caller returns that step's error either way;
// if the move back fails too, the file is stranded at from, and this is
// the only record of where.
func rollbackRename(from, to, why string) {
	if err := os.Rename(from, to); err != nil {
		report(slog.LevelError, "vault: rollback failed", "after", why, "stranded_at", from, "belongs_at", to, "err", err)
	}
}

// removeSidecar deletes a trashed note's record once the note itself is
// gone from the trash. One that was never there is fine; one that will
// not go is left behind as a record of nothing.
func removeSidecar(p string) {
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		report(slog.LevelWarn, "trash: sidecar not removed", "sidecar", p, "err", err)
	}
}
