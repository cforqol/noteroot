package httpapi

import (
	"context"
	"errors"
	"sync"
	"time"

	"noteroot/internal/lock"
	"noteroot/internal/notebooks"
	"noteroot/internal/state"
)

// pluginLockTTL is how long the lock paths of a notebook are reused by the
// plugin note store. A plugin run reads and writes many notes; opening the state
// database for each one (integrity check and migration, about 2 ms) made a scan
// of 5000 notes cost seconds. A lock set or removed through the API drops the
// entry at once (invalidate), so the window only matters for a lock written
// behind the server's back.
const pluginLockTTL = 2 * time.Second

// pluginLockCache holds, per notebook, the paths of every content lock (open or
// closed: a plugin has no session). The zero value is ready to use.
//
// A load of one notebook never blocks another notebook (SEC-19.3): mu guards
// only the map and the entries' fields and is never held across a load; each
// entry has a one-slot load semaphore, so concurrent gets of a notebook share
// one load, and a wait for it is bounded by pluginLockLoadWait.
type pluginLockCache struct {
	mu  sync.Mutex
	m   map[string]*pluginLockEntry
	now func() time.Time // injected by tests; nil is time.Now
}

type pluginLockEntry struct {
	load  chan struct{} // one-slot semaphore held while loading
	paths []string
	at    time.Time
	valid bool
	gen   int // bumped by invalidate: a load that began before it is not stored
}

// pluginLockLoadWait bounds a wait for another request's load of the same
// notebook; it is a variable so tests can shorten it.
var pluginLockLoadWait = lockStateTimeout + time.Second

func (c *pluginLockCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// entry returns slug's entry; c.mu must be held.
func (c *pluginLockCache) entry(slug string) *pluginLockEntry {
	e, ok := c.m[slug]
	if !ok {
		if c.m == nil {
			c.m = map[string]*pluginLockEntry{}
		}
		e = &pluginLockEntry{load: make(chan struct{}, 1)}
		c.m[slug] = e
	}
	return e
}

// fresh reports the cached paths of e when still valid; c.mu must be held.
func (c *pluginLockCache) fresh(e *pluginLockEntry) ([]string, bool) {
	if e.valid && c.clock().Sub(e.at) < pluginLockTTL {
		return e.paths, true
	}
	return nil, false
}

// get returns the cached lock paths of slug, loading them when absent or older
// than pluginLockTTL. A failed load is returned and not cached.
func (c *pluginLockCache) get(slug string, load func() ([]string, error)) ([]string, error) {
	c.mu.Lock()
	e := c.entry(slug)
	if p, ok := c.fresh(e); ok {
		c.mu.Unlock()
		return p, nil
	}
	c.mu.Unlock()

	timer := time.NewTimer(pluginLockLoadWait)
	defer timer.Stop()
	select {
	case e.load <- struct{}{}:
		defer func() { <-e.load }()
	case <-timer.C:
		return nil, errPluginLockBusy
	}

	c.mu.Lock()
	if p, ok := c.fresh(e); ok { // another get loaded while this one waited
		c.mu.Unlock()
		return p, nil
	}
	gen := e.gen
	c.mu.Unlock()

	paths, err := load()

	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		e.valid = false
		return nil, err
	}
	if e.gen == gen { // a lock changed during the load: do not keep what it read
		e.paths, e.at, e.valid = paths, c.clock(), true
	}
	return paths, nil
}

var errPluginLockBusy = errors.New("plugin lock list: load of the notebook still running")

// invalidate forgets slug's entry: its locks changed. It never waits for a load.
func (c *pluginLockCache) invalidate(slug string) {
	c.mu.Lock()
	e := c.entry(slug)
	e.gen++
	e.valid = false
	c.mu.Unlock()
}

// pluginLockPaths reads the paths of every content lock of nb on a context of its
// own (a plugin's context may be cancelled with its run, which must not make the
// check fail open).
func (s *Server) pluginLockPaths(nb *notebooks.Notebook) ([]string, error) {
	return s.pluginLocks.get(nb.Manifest.Slug, func() ([]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), lockStateTimeout)
		defer cancel()
		db, _, err := state.OpenFor(ctx, nb.Layout.StateDB(), nb.Layout.Vault())
		if err != nil {
			return nil, err
		}
		defer func() { _ = db.Close() }()
		configs, err := db.LockConfigs(ctx)
		if err != nil {
			return nil, err
		}
		paths := make([]string, 0, len(configs))
		for _, c := range configs {
			paths = append(paths, c.Path)
		}
		return paths, nil
	})
}

// coveredByAny reports whether some lock path covers the canonical target.
func coveredByAny(paths []string, target string) bool {
	for _, p := range paths {
		if lock.CoverPath(p, target) {
			return true
		}
	}
	return false
}
