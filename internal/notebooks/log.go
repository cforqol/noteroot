package notebooks

import (
	"log/slog"
	"os"
	"sync/atomic"
)

var pkgLog atomic.Pointer[slog.Logger]

// SetLogger installs the logger the registry reports a failed rollback
// through. nil disables reporting.
func SetLogger(l *slog.Logger) { pkgLog.Store(l) }

// rollbackRename moves a notebook's directory back to its old name
// after its manifest could not be rewritten. Rename returns the
// manifest error either way; if the move back fails too, the directory
// is named newSlug while its manifest and the registry still say
// oldSlug, and the notebook will not load on the next start. This line
// is the only record of that.
func rollbackRename(from, to, oldSlug, newSlug string) {
	err := os.Rename(from, to)
	if err == nil {
		return
	}
	if l := pkgLog.Load(); l != nil {
		l.Error("notebook rename rollback failed; directory and manifest disagree",
			"notebook", oldSlug, "renamed_to", newSlug, "stranded_at", from, "belongs_at", to, "err", err)
	}
}
