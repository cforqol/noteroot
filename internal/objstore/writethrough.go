package objstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"time"
)

// DefaultWriteTimeout bounds one call to the remote store.
const DefaultWriteTimeout = 30 * time.Second

// WriteThroughOptions tunes the layer. The zero value is usable.
type WriteThroughOptions struct {
	// Timeout bounds each remote call; <= 0 means DefaultWriteTimeout.
	Timeout time.Duration
}

// WriteThrough is the durable store of ADR 0007: the remote store (S3) is the
// source of truth and the cache a disposable local copy.
//
//   - Put and Delete reach the remote first. The cache is touched only after
//     the remote accepted, so the cache is never ahead of the remote.
//   - Get and Head are served from the cache; a miss reads through to the
//     remote and fills the cache.
//   - List always asks the remote.
//
// Remote failures surface as typed errors (ErrUnavailable, ErrTimeout,
// ErrAccessDenied, ...) that carry no remote error text. There is no
// spooling or replay: a failed write fails fast and the client retries.
type WriteThrough struct {
	remote  Store
	cache   Store
	timeout time.Duration
}

// NewWriteThrough layers cache over remote.
func NewWriteThrough(remote, cache Store, opts WriteThroughOptions) *WriteThrough {
	t := opts.Timeout
	if t <= 0 {
		t = DefaultWriteTimeout
	}
	return &WriteThrough{remote: remote, cache: cache, timeout: t}
}

// NewDurable returns the store the app should use: the write-through layer
// when a remote is configured, otherwise the local store itself, untouched
// and unprobed, so behaviour with S3 unset is exactly what it was.
func NewDurable(remote, local Store, opts WriteThroughOptions) Store {
	if remote == nil {
		return local
	}
	return NewWriteThrough(remote, local, opts)
}

// reason classifies err for logs and never repeats its text.
func reason(err error) string {
	switch {
	case errors.Is(err, ErrAccessDenied):
		return "access denied"
	case errors.Is(err, ErrTimeout):
		return "timeout"
	case errors.Is(err, ErrNotFound):
		return "not found"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "unavailable"
}

// typed maps a remote error to the typed set. Typed errors and caller
// cancellation pass through; deadlines become ErrTimeout; anything else is
// ErrUnavailable with the original text dropped (it may hold a URL or a
// signature).
func typed(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrAccessDenied),
		errors.Is(err, ErrUnavailable), errors.Is(err, ErrTimeout),
		errors.Is(err, ErrBadKey), errors.Is(err, ErrExists),
		errors.Is(err, ErrUnsupported), errors.Is(err, ErrCapability),
		errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, context.DeadlineExceeded):
		return ErrTimeout
	}
	return ErrUnavailable
}

// Typed is the classification WriteThrough applies to remote errors, for
// callers that talk to a remote Store directly: typed errors and caller
// cancellation pass through, deadlines become ErrTimeout, anything else is
// ErrUnavailable with the original text dropped.
func Typed(err error) error { return typed(err) }

func (w *WriteThrough) call(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, w.timeout)
}

func (w *WriteThrough) fail(ctx context.Context, op string, err error) error {
	err = typed(err)
	slog.WarnContext(ctx, "objstore write-through "+op+" failed", "reason", reason(err))
	return err
}

// Put writes to the remote, then to the cache.
func (w *WriteThrough) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := readExact(r, size)
	if err != nil {
		return err
	}
	rctx, cancel := w.call(ctx)
	defer cancel()
	if err := w.remote.Put(rctx, key, bytes.NewReader(b), size); err != nil {
		return w.fail(ctx, "put", err)
	}
	if err := w.cache.Put(ctx, key, bytes.NewReader(b), size); err != nil {
		// The remote has it, so the write succeeded; just make sure the
		// cache cannot serve the older content.
		_ = w.cache.Delete(ctx, key)
		slog.WarnContext(ctx, "objstore write-through cache update failed", "op", "put", "reason", reason(err))
		return nil
	}
	slog.DebugContext(ctx, "objstore write-through put", "bytes", size)
	return nil
}

// Get serves the cache, reading through to the remote on a miss.
func (w *WriteThrough) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, err
	}
	if rc, err := w.cache.Get(ctx, key); err == nil {
		slog.DebugContext(ctx, "objstore write-through get", "source", "cache")
		return rc, nil
	}
	rctx, cancel := w.call(ctx)
	defer cancel()
	rc, err := w.remote.Get(rctx, key)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, w.fail(ctx, "get", err)
	}
	b, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		return nil, w.fail(ctx, "get", err)
	}
	if err := w.cache.Put(ctx, key, bytes.NewReader(b), int64(len(b))); err != nil {
		slog.WarnContext(ctx, "objstore write-through cache update failed", "op", "get", "reason", reason(err))
	}
	slog.DebugContext(ctx, "objstore write-through get", "source", "remote", "bytes", len(b))
	return io.NopCloser(bytes.NewReader(b)), nil
}

// Head serves the cache, falling back to the remote.
func (w *WriteThrough) Head(ctx context.Context, key string) (Info, error) {
	if err := ValidKey(key); err != nil {
		return Info{}, err
	}
	if info, err := w.cache.Head(ctx, key); err == nil {
		return info, nil
	}
	rctx, cancel := w.call(ctx)
	defer cancel()
	info, err := w.remote.Head(rctx, key)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Info{}, ErrNotFound
		}
		return Info{}, w.fail(ctx, "head", err)
	}
	return info, nil
}

// Delete removes from the remote, then from the cache.
func (w *WriteThrough) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	rctx, cancel := w.call(ctx)
	defer cancel()
	if err := w.remote.Delete(rctx, key); err != nil {
		return w.fail(ctx, "delete", err)
	}
	if err := w.cache.Delete(ctx, key); err != nil {
		slog.WarnContext(ctx, "objstore write-through cache update failed", "op", "delete", "reason", reason(err))
	}
	slog.DebugContext(ctx, "objstore write-through delete")
	return nil
}

// List asks the remote, the source of truth.
func (w *WriteThrough) List(ctx context.Context, prefix, token string, limit int) (Page, error) {
	if err := ValidPrefix(prefix); err != nil {
		return Page{}, err
	}
	rctx, cancel := w.call(ctx)
	defer cancel()
	pg, err := w.remote.List(rctx, prefix, token, limit)
	if err != nil {
		return Page{}, w.fail(ctx, "list", err)
	}
	return pg, nil
}
