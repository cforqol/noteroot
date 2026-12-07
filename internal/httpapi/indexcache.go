package httpapi

import (
	"context"
	"log/slog"
	"sync"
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
// Encrypted notebooks are never cached: their index is a process-wide
// in-memory database that Lock frees, and a cached handle would outlive it.
type indexCache struct {
	mu  sync.Mutex
	m   map[string]*cachedIndex
	now func() time.Time
	ttl time.Duration
	log *slog.Logger
}

type cachedIndex struct {
	mu     sync.Mutex // serializes refreshes
	idx    *index.Index
	dbPath string
	last   time.Time // last successful refresh
}

func newIndexCache(log *slog.Logger) *indexCache {
	return &indexCache{m: map[string]*cachedIndex{}, now: time.Now, ttl: indexRefreshTTL, log: log}
}

// indexHandle is one request's view of an index. Close releases it; for a
// cached index that is a no-op.
type indexHandle struct {
	c     *indexCache
	slug  string
	idx   *index.Index
	entry *cachedIndex // nil when uncached
}

func (h *indexHandle) Index() *index.Index { return h.idx }

func (h *indexHandle) Close() error {
	if h.entry != nil {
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
		return &indexHandle{c: c, slug: slug, idx: idx}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[slug]; ok {
		if e.dbPath == nb.Layout.IndexDB() {
			return &indexHandle{c: c, slug: slug, idx: e.idx, entry: e}, nil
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
	return &indexHandle{c: c, slug: slug, idx: idx, entry: e}, nil
}

// Refresh brings the index up to date with v according to mode.
func (h *indexHandle) Refresh(ctx context.Context, v *vault.Vault, mode refreshMode) error {
	e := h.entry
	if e == nil {
		_, err := h.idx.Update(ctx, v)
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if mode == refreshThrottled && !e.last.IsZero() && h.c.now().Sub(e.last) < h.c.ttl {
		h.c.log.DebugContext(ctx, "index cache refresh skipped", "notebook", h.slug, "age_ms", h.c.now().Sub(e.last).Milliseconds())
		return nil
	}
	if _, err := h.idx.Update(ctx, v); err != nil {
		return err
	}
	e.last = h.c.now()
	return nil
}

// drop closes and forgets the cached index for slug (rename, delete,
// encryption change). Unknown slugs are a no-op.
func (c *indexCache) drop(slug string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropLocked(slug)
}

func (c *indexCache) dropLocked(slug string) {
	e, ok := c.m[slug]
	if !ok {
		return
	}
	delete(c.m, slug)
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
}
