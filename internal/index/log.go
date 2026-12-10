package index

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

var pkgLog atomic.Pointer[slog.Logger]

// SetLogger installs the logger this package traces through at Debug.
// nil disables tracing.
func SetLogger(l *slog.Logger) { pkgLog.Store(l) }

// trace logs one index operation at Debug: what it did, how long it
// took and, when it failed, why.
func trace(ctx context.Context, msg string, start time.Time, err error, attrs ...any) {
	l := pkgLog.Load()
	if l == nil || !l.Enabled(ctx, slog.LevelDebug) {
		return
	}
	attrs = append(attrs, "dur_ms", time.Since(start).Milliseconds())
	if err != nil {
		attrs = append(attrs, "err", err)
	}
	l.DebugContext(ctx, msg, attrs...)
}

func statsAttrs(root string, s Stats) []any {
	return []any{"vault", root, "files", s.Files, "updated", s.Updated, "deleted", s.Deleted, "skipped", s.Skipped, "links_examined", s.linksExamined, "identity_full_pass", s.identityFullPass}
}
