package resources

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"
)

var pkgLog atomic.Pointer[slog.Logger]

// SetLogger installs the logger this package traces through at Debug.
// nil disables tracing.
func SetLogger(l *slog.Logger) { pkgLog.Store(l) }

// traceRequest logs one S3 round trip at Debug. It names the host and
// the object path only: the query of a presigned request is the
// signature and the access key id.
//
// ctx supplies the request id for the line: the request's own context
// when it carries one, otherwise the context the store was bound to.
func traceRequest(ctx context.Context, req *http.Request, resp *http.Response, err error, took time.Duration) {
	l := pkgLog.Load()
	if l == nil || !l.Enabled(ctx, slog.LevelDebug) {
		return
	}
	attrs := []any{"method", req.Method, "host", req.URL.Host, "key", req.URL.Path, "dur_ms", took.Milliseconds()}
	if err != nil {
		attrs = append(attrs, "err", err)
	} else {
		attrs = append(attrs, "status", resp.StatusCode)
	}
	l.DebugContext(ctx, "s3 request", attrs...)
}
