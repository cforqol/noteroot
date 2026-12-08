package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"noteroot/internal/index"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

// indexRefreshTTL bounds how stale a throttled refresh may leave the
// index. Every mutation made through the API forces a refresh, so the
// window only matters for edits made behind the server's back.
const indexRefreshTTL = 2 * time.Second

type refreshMode int

const (
	// refreshForce always rescans the vault (search, every mutation).
	refreshForce refreshMode = iota
	// refreshThrottled rescans only when the last successful refresh is
	// older than the TTL (the hot note-open path).
	refreshThrottled
)

// indexCache keeps one open index handle per plain notebook for the life
// of the process, so a request no longer pays for opening index.db and
// state.db and, when throttled, for walking the vault (#137).
//
// Encrypted notebooks never cache a handle: their index is a process-wide
// in-memory database that Lock frees, and a cached handle would outlive it.
// They do get a session entry in enc, which carries only the build state
// (serialization and the background run, #258) and is dropped on lock.
type indexCache struct {
	mu  sync.Mutex
	m   map[string]*cachedIndex
	enc map[string]*cachedIndex
	now func() time.Time
	ttl time.Duration
	log *slog.Logger

	// wait is how long RefreshWithin lets a refresh run before it reports
	// the build as still in progress (#222).
	wait time.Duration
	// update runs one index update; tests replace it to inject failures.
	update func(ctx context.Context, idx *index.Index, v *vault.Vault) error
	// progressHook, when set, sees every progress report of a background
	// build; tests use it to hold a build at a known note.
	progressHook func(done, total int)
}

type cachedIndex struct {
	mu     sync.Mutex // serializes refreshes
	idx    *index.Index
	dbPath string
	last   time.Time // last successful refresh
	// stamps is the directory mtime snapshot taken just before that
	// refresh scanned the vault; a throttled refresh compares against it
	// to notice edits made outside the server (#221). Guarded by mu.
	stamps map[string]int64

	rm  sync.Mutex // guards run
	run *buildRun  // the background refresh in flight or just failed

	// warmed is set once a notebook open has started its first build; a
	// failed build clears it so the next open retries (#257).
	warmed atomic.Bool
}

// buildRun is one background refresh. err is written before done closes.
type buildRun struct {
	done    chan struct{}
	err     error
	cancel  context.CancelFunc
	indexed atomic.Int64
	total   atomic.Int64
	quarter atomic.Int64
}

// buildStatus is what a caller learns from RefreshWithin: the refresh
// finished (Building false), or it is still running with its progress.
type buildStatus struct {
	Building bool
	Indexed  int
	Total    int
}

// defaultBuildWait keeps a request under one second even when the first
// build of a large vault takes many (#222).
const defaultBuildWait = 500 * time.Millisecond

func newIndexCache(log *slog.Logger) *indexCache {
	return &indexCache{
		m: map[string]*cachedIndex{}, enc: map[string]*cachedIndex{}, now: time.Now, ttl: indexRefreshTTL, log: log,
		wait: defaultBuildWait,
		update: func(ctx context.Context, idx *index.Index, v *vault.Vault) error {
			_, err := idx.Update(ctx, v)
			return err
		},
	}
}

// indexHandle is one request's view of an index. Close releases it; for a
// cached index that is a no-op.
type indexHandle struct {
	c     *indexCache
	slug  string
	idx   *index.Index
	entry *cachedIndex // build state; for an encrypted notebook it has no idx
	nb    *notebooks.Notebook
	owned bool // idx belongs to this request (encrypted notebook)
}

func (h *indexHandle) Index() *index.Index { return h.idx }

func (h *indexHandle) Close() error {
	if !h.owned {
		return nil
	}
	return h.idx.Close()
}

// open returns a handle on nb's index, opening and caching it on first use.
func (c *indexCache) open(ctx context.Context, nb *notebooks.Notebook) (*indexHandle, error) {
	slug := nb.Manifest.Slug
	if nb.Manifest.Encrypted() {
		idx, _, err := index.OpenFor(ctx, nb.Layout.IndexDB(), nb.Layout.StateDB(), nb.Layout.Vault())
		if err != nil {
			return nil, err
		}
		c.log.DebugContext(ctx, "index cache bypass", "notebook", slug, "reason", "encrypted")
		c.mu.Lock()
		e, ok := c.enc[slug]
		if !ok {
			e = &cachedIndex{dbPath: nb.Layout.IndexDB()}
			c.enc[slug] = e
		}
		c.mu.Unlock()
		return &indexHandle{c: c, slug: slug, idx: idx, entry: e, nb: nb, owned: true}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[slug]; ok {
		if e.dbPath == nb.Layout.IndexDB() {
			return &indexHandle{c: c, slug: slug, idx: e.idx, entry: e, nb: nb}, nil
		}
		c.dropLocked(slug)
	}
	idx, rebuilt, err := index.OpenFor(ctx, nb.Layout.IndexDB(), nb.Layout.StateDB(), nb.Layout.Vault())
	if err != nil {
		return nil, err
	}
	e := &cachedIndex{idx: idx, dbPath: nb.Layout.IndexDB()}
	c.m[slug] = e
	c.log.DebugContext(ctx, "index cache open", "notebook", slug, "rebuilt", rebuilt)
	return &indexHandle{c: c, slug: slug, idx: idx, entry: e, nb: nb}, nil
}

// Refresh brings the index up to date with v according to mode.
func (h *indexHandle) Refresh(ctx context.Context, v *vault.Vault, mode refreshMode) error {
	e := h.entry
	e.mu.Lock()
	defer e.mu.Unlock()
	if h.owned {
		// Always a full incremental update; the index is in memory and
		// cheap to bring up to date.
		return h.runUpdate(ctx, v)
	}
	if mode == refreshThrottled && !e.last.IsZero() && h.c.now().Sub(e.last) < h.c.ttl {
		if !dirsChanged(v.Root(), e.stamps) {
			h.c.log.DebugContext(ctx, "index cache refresh skipped", "notebook", h.slug, "age_ms", h.c.now().Sub(e.last).Milliseconds())
			return nil
		}
		h.c.log.DebugContext(ctx, "index cache refresh forced", "notebook", h.slug, "reason", "files_changed",
			"age_ms", h.c.now().Sub(e.last).Milliseconds())
	}
	// Snapshot before the scan: a change that lands while it runs then
	// differs from the snapshot and is caught by the next probe.
	stamps, serr := dirStamps(v.Root())
	if err := h.c.update(ctx, h.idx, v); err != nil {
		return err // keep the old snapshot: what it missed is still pending
	}
	e.last = h.c.now()
	if serr != nil {
		stamps = nil // unreadable: the next throttled refresh scans
	}
	e.stamps = stamps
	return nil
}

// RefreshNote is the throttled refresh of a note open: it also compares the
// opened note with its index row, so an edit made in place behind the
// server's back is served fresh instead of waiting out the TTL (#221). A
// note that did not change costs one stat and one row read.
func (h *indexHandle) RefreshNote(ctx context.Context, v *vault.Vault, rel string) error {
	if !h.owned {
		changed, err := h.idx.NoteChanged(ctx, v, rel)
		switch {
		case err != nil:
			h.c.log.DebugContext(ctx, "index note check failed", "notebook", h.slug, "err", err)
		case changed:
			h.c.log.DebugContext(ctx, "index cache refresh forced", "notebook", h.slug, "reason", "note_changed")
			return h.Refresh(ctx, v, refreshForce)
		}
	}
	return h.Refresh(ctx, v, refreshThrottled)
}

// runUpdate updates the index. An encrypted notebook's handle belongs to
// the request that opened it and is closed with it, while a background run
// outlives that request, so the run opens its own handle on the same
// in-memory database.
func (h *indexHandle) runUpdate(ctx context.Context, v *vault.Vault) error {
	idx, _, err := index.OpenFor(ctx, h.nb.Layout.IndexDB(), h.nb.Layout.StateDB(), h.nb.Layout.Vault())
	if err != nil {
		return err
	}
	defer func() {
		if cerr := idx.Close(); cerr != nil {
			h.c.log.WarnContext(ctx, "index close failed", "notebook", h.slug, "err", cerr)
		}
	}()
	return h.c.update(ctx, idx, v)
}

// RefreshWithin is Refresh that gives up waiting: the refresh runs in the
// background, detached from ctx so a dropped request does not abort a long
// build, and the call returns once it finishes or after the cache's wait,
// whichever comes first. A call that finds a run in flight joins it.
// A run that failed reports its error to the next caller once and is then
// forgotten, so the call after that retries. Encrypted notebooks work the
// same way; locking one cancels its run (#258).
func (h *indexHandle) RefreshWithin(ctx context.Context, v *vault.Vault, mode refreshMode) (buildStatus, error) {
	run, err := h.joinOrStart(ctx, v, mode)
	if err != nil {
		return buildStatus{}, err
	}
	timer := time.NewTimer(h.c.wait)
	defer timer.Stop()
	select {
	case <-run.done:
		return buildStatus{}, h.consume(run)
	case <-timer.C:
	case <-ctx.Done():
	}
	select {
	case <-run.done: // finished while the timer fired
		return buildStatus{}, h.consume(run)
	default:
	}
	h.c.log.InfoContext(ctx, "index build continuing in background", "notebook", h.slug,
		"indexed", run.indexed.Load(), "total", run.total.Load())
	return buildStatus{Building: true, Indexed: int(run.indexed.Load()), Total: int(run.total.Load())}, nil
}

// warm starts the first index build of a plain notebook when it is opened,
// without waiting for it, so search, tags and note open find a warm index
// instead of paying the build on their first use (#257). It runs once per
// cached index; a notebook nobody opens is never indexed. Encrypted
// notebooks are left alone (#258). Failures are logged, never returned: the
// next open or the first real use retries.
func (c *indexCache) warm(ctx context.Context, nb *notebooks.Notebook, v *vault.Vault) {
	if nb.Manifest.Encrypted() {
		return
	}
	slug := nb.Manifest.Slug
	h, err := c.open(ctx, nb)
	if err != nil {
		c.log.WarnContext(ctx, "index warm: open failed", "notebook", slug, "err", err)
		return
	}
	e := h.entry
	if !e.warmed.CompareAndSwap(false, true) {
		return
	}
	if _, err := h.joinOrStart(ctx, v, refreshThrottled); err != nil {
		e.warmed.Store(false)
		c.log.WarnContext(ctx, "index warm: previous build had failed", "notebook", slug, "err", err)
		return
	}
	c.log.DebugContext(ctx, "index warm requested", "notebook", slug)
}

// consume forgets a finished run and returns its error.
func (h *indexHandle) consume(run *buildRun) error {
	e := h.entry
	e.rm.Lock()
	if e.run == run {
		e.run = nil
	}
	e.rm.Unlock()
	return run.err
}

// joinOrStart returns the run in flight, or starts one. A finished failed
// run is reported as its error and cleared.
func (h *indexHandle) joinOrStart(ctx context.Context, v *vault.Vault, mode refreshMode) (*buildRun, error) {
	e := h.entry
	e.rm.Lock()
	defer e.rm.Unlock()
	if run := e.run; run != nil {
		select {
		case <-run.done:
			e.run = nil
			if run.err != nil {
				return nil, run.err
			}
		default:
			return run, nil
		}
	}
	rctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	run := &buildRun{done: make(chan struct{}), cancel: cancel}
	rctx = index.WithProgress(rctx, h.progressFunc(rctx, run))
	e.run = run
	h.c.log.DebugContext(ctx, "index build started", "notebook", h.slug)
	go h.runBuild(rctx, v, mode, run)
	return run, nil
}

func (h *indexHandle) runBuild(ctx context.Context, v *vault.Vault, mode refreshMode, run *buildRun) {
	defer run.cancel()
	start := h.c.now()
	run.err = h.Refresh(ctx, v, mode)
	e := h.entry
	if run.err != nil {
		e.warmed.Store(false)
	}
	e.rm.Lock()
	if run.err == nil && e.run == run {
		e.run = nil
	}
	e.rm.Unlock()
	dur := h.c.now().Sub(start)
	attrs := []any{"notebook", h.slug, "indexed", run.indexed.Load(), "total", run.total.Load(), "dur_ms", dur.Milliseconds()}
	switch {
	case errors.Is(run.err, context.Canceled):
		h.c.log.DebugContext(ctx, "index build cancelled", attrs...)
	case run.err != nil:
		h.c.log.ErrorContext(ctx, "index build failed", append(attrs, "err", run.err)...)
	case dur > h.c.wait:
		h.c.log.InfoContext(ctx, "index build finished", attrs...)
	default:
		h.c.log.DebugContext(ctx, "index build finished", attrs...)
	}
	close(run.done)
}

// progressFunc records a build's progress and logs a milestone at each
// quarter; it carries counts only, never note names.
func (h *indexHandle) progressFunc(ctx context.Context, run *buildRun) index.ProgressFunc {
	return func(done, total int) {
		run.indexed.Store(int64(done))
		run.total.Store(int64(total))
		if total > 0 {
			q := int64(done * 4 / total)
			if q > run.quarter.Load() && q < 4 {
				run.quarter.Store(q)
				h.c.log.DebugContext(ctx, "index build progress", "notebook", h.slug, "indexed", done, "total", total)
			}
		}
		if hook := h.c.progressHook; hook != nil {
			hook(done, total)
		}
	}
}

// drop closes and forgets the cached index for slug (rename, delete,
// encryption change). Unknown slugs are a no-op.
func (c *indexCache) drop(slug string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropLocked(slug)
	c.dropEncLocked(slug)
}

// dropEncLocked ends the build session of an encrypted notebook: a run in
// flight is cancelled and awaited, so nothing is still reading the notes
// when the caller wipes the key and the in-memory index (#258).
func (c *indexCache) dropEncLocked(slug string) {
	e, ok := c.enc[slug]
	if !ok {
		return
	}
	delete(c.enc, slug)
	e.rm.Lock()
	run := e.run
	e.rm.Unlock()
	if run != nil {
		run.cancel()
		<-run.done
	}
	c.log.Debug("index session drop", "notebook", slug)
}

func (c *indexCache) dropLocked(slug string) {
	e, ok := c.m[slug]
	if !ok {
		return
	}
	delete(c.m, slug)
	// A build in flight must end before its database closes under it.
	e.rm.Lock()
	run := e.run
	e.rm.Unlock()
	if run != nil {
		run.cancel()
		<-run.done
	}
	if err := e.idx.Close(); err != nil {
		c.log.Warn("index close failed", "notebook", slug, "err", err)
	}
	c.log.Debug("index cache drop", "notebook", slug)
}

// closeAll releases every cached index (shutdown).
func (c *indexCache) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for slug := range c.m {
		c.dropLocked(slug)
	}
	for slug := range c.enc {
		c.dropEncLocked(slug)
	}
}
