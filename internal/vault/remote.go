package vault

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// Remote is the durable copy of a notebook's notes (ADR 0007): the object
// store holds the truth, the vault directory is its cache. Store must be
// the remote store itself (not a cache layer over it); the vault's own
// files are the cache.
type Remote struct {
	Store objstore.Store
	Keys  objstore.Keyspace
	// Lazy, when set instead of Store and Keys, resolves them the first time
	// the vault needs the store (a fetch, a listing or a write). A warm
	// cache that never needs it makes no store request at all, not even the
	// start check. An error from it is returned as is.
	Lazy func(ctx context.Context) (objstore.Store, objstore.Keyspace, error)
	// VaultMarker and TrashMarker are files, outside the vault, that record
	// that the cache was filled from the store completely (vault notes, trash
	// entries). Without the marker a listing fills the cache first and the
	// marker is written only after a run that finished; a run that failed
	// leaves none, so the next call tries again. A fresh disk has neither.
	// Empty means the cache is never filled by listing (single notes are
	// still fetched when missing).
	VaultMarker, TrashMarker string
	// Timeout bounds each call to Store; <= 0 means objstore.DefaultWriteTimeout.
	Timeout time.Duration
}

// boundRemote is a Remote tied to one request's context, so a canceled
// request stops the call and logs carry the request id.
type boundRemote struct {
	*Remote
	ctx     context.Context
	timeout time.Duration
	// headersSeen remembers, per note id, the store object whose sealed
	// header a reconcile pass already compared with the name index, so an
	// unchanged object is not fetched again (#300).
	headersSeen sync.Map // id -> seenObject
}

// seenObject identifies a store object version by what the listing reports.
type seenObject struct {
	size int64
	mod  time.Time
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
	own := *r // resolving a lazy store fills this copy, never the caller's
	cp := *v
	cp.remote = &boundRemote{Remote: &own, ctx: ctx, timeout: t}
	return &cp
}

// use resolves a lazy store once. Without Lazy the store was given.
func (r *boundRemote) use() error {
	if r.Store != nil || r.Lazy == nil {
		return nil
	}
	st, ks, err := r.Lazy(r.ctx)
	if err != nil {
		return err
	}
	r.Store, r.Keys = st, ks
	return nil
}

// noteKey is the object key of a note: the id key in the opaque layout
// (reveals no name), the encoded vault path in a plain notebook.
func (r *boundRemote) noteKey(clean, id string) (string, error) {
	if err := r.use(); err != nil {
		return "", err
	}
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
	if err := r.use(); err != nil {
		return err
	}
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

// putFile stores the file at abs under key.
func (r *boundRemote) putFile(key, abs string) error {
	b, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	return r.put(key, b)
}

// staleKey appends the store key of a replaced form of a note (by name, or by
// id) to keys. A nil remote or a key that cannot be built adds nothing: no
// object was ever written under it.
func (r *boundRemote) staleKey(keys []string, clean, id string) []string {
	if r == nil {
		return keys
	}
	k, err := r.noteKey(clean, id)
	if err != nil {
		return keys
	}
	return append(keys, k)
}

// drop removes an object the vault wrote but could not use, best effort: a
// failure leaves an orphan the reconcile of #249 removes.
func (r *boundRemote) drop(key string) {
	if r.use() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, r.timeout)
	defer cancel()
	if err := r.Store.Delete(ctx, key); err != nil {
		report(slog.LevelWarn, "vault: durable cleanup failed", "reason", reasonOf(objstore.Typed(err)))
		return
	}
	report(slog.LevelDebug, "vault: durable cleanup")
}

// del removes an object, treating an absent one as done: a retry after a
// partial failure must be able to finish. Failures come back typed.
func (r *boundRemote) del(key string) error {
	if err := r.use(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.ctx, r.timeout)
	defer cancel()
	if err := r.Store.Delete(ctx, key); err != nil && !errors.Is(err, objstore.ErrNotFound) {
		err = objstore.Typed(err)
		report(slog.LevelWarn, "vault: durable delete failed", "reason", reasonOf(err))
		return err
	}
	report(slog.LevelDebug, "vault: durable delete")
	return nil
}

// putTrash stores a trash entry and its record. The entry goes first, so a
// record never points at a missing object.
func (r *boundRemote) putTrash(name string, obj, rec []byte) error {
	if err := r.use(); err != nil {
		return err
	}
	ok, err := r.Keys.TrashObject(name)
	if err != nil {
		return err
	}
	rk, err := r.Keys.TrashRecord(name)
	if err != nil {
		return err
	}
	if err := r.put(ok, obj); err != nil {
		return err
	}
	return r.put(rk, rec)
}

// delTrash removes a trash entry's record first and its object second, so
// an interrupted removal never leaves a record without its object.
func (r *boundRemote) delTrash(name string) error {
	if err := r.use(); err != nil {
		return err
	}
	rk, err := r.Keys.TrashRecord(name)
	if err != nil {
		return err
	}
	ok, err := r.Keys.TrashObject(name)
	if err != nil {
		return err
	}
	if err := r.del(rk); err != nil {
		return err
	}
	return r.del(ok)
}

// trashAway makes a trashed note durable and then drops its vault object:
// the entry and its record first, the vault object only once both are in
// the store, so there is never a moment with neither. abs is the note's
// file as it sits on disk (sealed when the notebook is encrypted), rel its
// vault path or, with an id, the opaque key.
func (r *boundRemote) trashAway(abs, rel, id string, e TrashEntry) error {
	raw, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	rec, err := sidecarBytes(e)
	if err != nil {
		return err
	}
	key, err := r.noteKey(rel, id)
	if err != nil {
		return err
	}
	if err := r.putTrash(e.Name, raw, rec); err != nil {
		return err
	}
	return r.del(key)
}

// trashAwayOpaque is trashAway for the opaque layout: the record is already
// sealed, and the vault object is the note's id key.
func (r *boundRemote) trashAwayOpaque(src, id string, sealedRec []byte) error {
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := r.putTrash(id, raw, sealedRec); err != nil {
		return err
	}
	return r.del(r.Keys.Vault(id[:2], id))
}

// restoreBack puts a restored note back under its vault key, before any
// local step. src is the trashed file on disk, id the note id in the opaque
// layout ("" in a plain one).
func (r *boundRemote) restoreBack(src, rel, id string) error {
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	key, err := r.noteKey(rel, id)
	if err != nil {
		return err
	}
	return r.put(key, raw)
}

// restoreDone removes a restored note's trash entry from the store, after
// the local restore succeeded. A failure leaves a harmless stale entry that
// the next purge or the reconcile of #249 removes, so it is reported, not
// returned: the note is restored.
func (r *boundRemote) restoreDone(name string) {
	if err := r.delTrash(name); err != nil {
		report(slog.LevelWarn, "vault: restored note left a stale trash entry in the store", "reason", reasonOf(err))
	}
}

// get reads an object whole. A missing one is objstore.ErrNotFound; other
// failures come back typed, without remote text.
func (r *boundRemote) get(key string) ([]byte, error) {
	if err := r.use(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.ctx, r.timeout)
	defer cancel()
	rc, err := r.Store.Get(ctx, key)
	if err != nil {
		return r.getFailed(err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, maxObject+1))
	if err != nil {
		return r.getFailed(err)
	}
	if int64(len(b)) > maxObject {
		return nil, objstore.ErrUnavailable
	}
	report(slog.LevelDebug, "vault: durable get", "bytes", len(b))
	return b, nil
}

// header reads the sealed header of an object and stops: the body is not
// read and the connection is closed, so a pass over many notes costs a few
// hundred bytes per note instead of the notes themselves. A missing object is
// objstore.ErrNotFound; an object that is not a sealed file of this key is
// the crypt error.
func (r *boundRemote) header(key string, k crypt.Key) (crypt.Meta, error) {
	if err := r.use(); err != nil {
		return crypt.Meta{}, err
	}
	ctx, cancel := context.WithTimeout(r.ctx, r.timeout)
	defer cancel()
	rc, err := r.Store.Get(ctx, key)
	if err != nil {
		_, err = r.getFailed(err)
		return crypt.Meta{}, err
	}
	defer func() { _ = rc.Close() }()
	fr := &failReader{r: rc}
	m, err := crypt.ReadMeta(fr, k)
	if fr.err != nil {
		_, err = r.getFailed(fr.err)
	}
	return m, err
}

// failReader remembers a read error that is not the end of the data, so a
// transfer failure is told from an object that is not a sealed file.
type failReader struct {
	r   io.Reader
	err error
}

func (f *failReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && err != io.EOF {
		f.err = err
	}
	return n, err
}

// maxObject bounds one fetched object: a note, a sealed note or a trash
// record. Anything larger is not something the vault wrote.
const maxObject = MaxReadBytes * 2

func (r *boundRemote) getFailed(err error) ([]byte, error) {
	if errors.Is(err, objstore.ErrNotFound) {
		return nil, objstore.ErrNotFound
	}
	err = objstore.Typed(err)
	report(slog.LevelWarn, "vault: durable get failed", "reason", reasonOf(err))
	return nil, err
}

// list walks every object under prefix, page by page, in key order.
func (r *boundRemote) list(prefix string, fn func(objstore.Info) error) error {
	if err := r.use(); err != nil {
		return err
	}
	token := ""
	for {
		ctx, cancel := context.WithTimeout(r.ctx, r.timeout)
		pg, err := r.Store.List(ctx, prefix, token, 0)
		cancel()
		if err != nil {
			err = objstore.Typed(err)
			report(slog.LevelWarn, "vault: durable list failed", "reason", reasonOf(err))
			return err
		}
		for _, it := range pg.Items {
			if err := fn(it); err != nil {
				return err
			}
		}
		if pg.Next == "" {
			return nil
		}
		token = pg.Next
	}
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
