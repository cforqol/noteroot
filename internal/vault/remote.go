package vault

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"time"

	"noteroot/internal/objstore"
)

// Remote is the durable copy of a notebook's notes (ADR 0007): the object
// store holds the truth, the vault directory is its cache. Store must be
// the remote store itself (not a cache layer over it); the vault's own
// files are the cache.
type Remote struct {
	Store objstore.Store
	Keys  objstore.Keyspace
	// Timeout bounds each call to Store; <= 0 means objstore.DefaultWriteTimeout.
	Timeout time.Duration
}

// boundRemote is a Remote tied to one request's context, so a canceled
// request stops the call and logs carry the request id.
type boundRemote struct {
	*Remote
	ctx     context.Context
	timeout time.Duration
}

// WithRemote returns a vault whose note writes reach r before the local
// file changes. A nil r returns v itself: with no object store configured
// nothing is probed and behaviour is unchanged. ctx scopes every remote
// call of the returned vault.
func (v *Vault) WithRemote(ctx context.Context, r *Remote) *Vault {
	if r == nil {
		return v
	}
	t := r.Timeout
	if t <= 0 {
		t = objstore.DefaultWriteTimeout
	}
	cp := *v
	cp.remote = &boundRemote{Remote: r, ctx: ctx, timeout: t}
	return &cp
}

// noteKey is the object key of a note: the id key in the opaque layout
// (reveals no name), the encoded vault path in a plain notebook.
func (r *boundRemote) noteKey(clean, id string) (string, error) {
	if id != "" {
		return r.Keys.Vault(id[:2], id), nil
	}
	return r.Keys.VaultPath(clean)
}

// put stores b under key. Failures come back typed (unavailable, timeout,
// access denied, or the caller's cancellation) and carry no remote text.
// Logs name neither the note nor the key: in a plain notebook both are the
// note's path.
func (r *boundRemote) put(key string, b []byte) error {
	ctx, cancel := context.WithTimeout(r.ctx, r.timeout)
	defer cancel()
	if err := r.Store.Put(ctx, key, bytes.NewReader(b), int64(len(b))); err != nil {
		err = objstore.Typed(err)
		report(slog.LevelWarn, "vault: durable put failed", "reason", reasonOf(err))
		return err
	}
	report(slog.LevelDebug, "vault: durable put", "bytes", len(b))
	return nil
}

// drop removes an object the vault wrote but could not use, best effort: a
// failure leaves an orphan the reconcile of #249 removes.
func (r *boundRemote) drop(key string) {
	ctx, cancel := context.WithTimeout(r.ctx, r.timeout)
	defer cancel()
	if err := r.Store.Delete(ctx, key); err != nil {
		report(slog.LevelWarn, "vault: durable cleanup failed", "reason", reasonOf(objstore.Typed(err)))
		return
	}
	report(slog.LevelDebug, "vault: durable cleanup")
}

func reasonOf(err error) string {
	switch {
	case errors.Is(err, objstore.ErrAccessDenied):
		return "access denied"
	case errors.Is(err, objstore.ErrTimeout):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "unavailable"
}
