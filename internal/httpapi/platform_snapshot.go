package httpapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/platsnap"
)

// platSnapshotStopBudget bounds the snapshot taken on shutdown; the whole
// shutdown has 15 s (cmd/noteroot).
const platSnapshotStopBudget = 8 * time.Second

// platRestoreBudget bounds the restore of missing platform.db files at boot.
const platRestoreBudget = 30 * time.Second

// platSnapState is the bookkeeping of the platform.db snapshots (#230).
type platSnapState struct {
	mu    sync.Mutex
	last  map[string]platFP // notebook slug -> state of its database at its last good snapshot
	sleep func(context.Context, time.Duration) error
	now   func() time.Time
}

// platFP is the state of a platform.db as far as the file system shows it:
// compared by equality, so a coarse clock cannot hide a later write.
type platFP struct {
	dbMod, walMod   time.Time
	dbSize, walSize int64
}

func fingerprint(db string) platFP {
	var f platFP
	if fi, err := os.Stat(db); err == nil {
		f.dbMod, f.dbSize = fi.ModTime(), fi.Size()
	}
	if fi, err := os.Stat(db + "-wal"); err == nil {
		f.walMod, f.walSize = fi.ModTime(), fi.Size()
	}
	return f
}

func (p *platSnapState) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

// platSnapUsable reports whether platform.db can be shipped and restored:
// the object store is configured and a backup signing key exists to derive
// the sealing key from. platform.db holds secrets in plain text, so nothing
// is shipped unsealed.
func (s *Server) platSnapUsable() bool {
	return s.cfg.S3Enabled() && s.cfg.BackupSigningKey != ""
}

// platSnapScheduled reports whether the schedule (and the snapshot on
// shutdown) is on.
func (s *Server) platSnapScheduled() bool {
	d := s.cfg.PlatformSnapshotSchedule
	return d != "" && d != "0"
}

// platSnapEnabled is platSnapUsable and platSnapScheduled.
func (s *Server) platSnapEnabled() bool { return s.platSnapUsable() && s.platSnapScheduled() }

func (s *Server) platSnapOptions(ob *offsiteBackend, slug string) (platsnap.Options, error) {
	ks, err := objstore.NewKeyspace(ob.id, slug)
	if err != nil {
		return platsnap.Options{}, err
	}
	key, err := platsnap.DeriveKey([]byte(s.cfg.BackupSigningKey))
	if err != nil {
		return platsnap.Options{}, err
	}
	return platsnap.Options{
		Store: ob.store,
		Keys:  ks,
		Key:   key,
		Keep:  s.cfg.PlatformSnapshotKeep,
		Now:   s.platSnap.clock,
		Sleep: s.platSnap.sleep,
		Log:   s.log.With("notebook", slug),
	}, nil
}

// warnPlatSnapNoKey says once, at boot, why the snapshots are not running.
func (s *Server) warnPlatSnapNoKey() {
	if s.cfg.S3Enabled() && s.platSnapScheduled() && s.cfg.BackupSigningKey == "" {
		s.log.Warn("platform snapshots off: no backup signing key to seal them (NOTEROOT_BACKUP_SIGNING_KEY); platform.db is not in the object store")
	}
}

// runPlatformSnapshots ships a sealed snapshot of every notebook's
// platform.db that changed since its last one. A failure is logged per
// notebook and never stops the others.
func (s *Server) runPlatformSnapshots(ctx context.Context) {
	if !s.platSnapEnabled() {
		return
	}
	s.platSnap.mu.Lock()
	defer s.platSnap.mu.Unlock()
	if s.platSnap.last == nil {
		s.platSnap.last = map[string]platFP{}
	}
	var ob *offsiteBackend // opened for the first notebook that has changes
	for _, nb := range s.reg.List() {
		if ctx.Err() != nil {
			return
		}
		slug := nb.Manifest.Slug
		db := nb.Layout.PlatformDB()
		if _, err := os.Stat(db); err != nil {
			continue
		}
		fp := fingerprint(db)
		if last, ok := s.platSnap.last[slug]; ok && last == fp {
			s.log.Debug("platform snapshot skipped, unchanged", "notebook", slug)
			continue
		}
		if ob == nil {
			ob = s.openOffsite(ctx)
		}
		if ob.err != nil {
			return // openOffsite logged the reason
		}
		opt, err := s.platSnapOptions(ob, slug)
		if err != nil {
			s.log.Error("platform snapshot failed", "notebook", slug, "reason", platsnap.Reason(err))
			continue
		}
		// The fingerprint is taken before the copy: a write during it differs
		// from it and is shipped by the next sweep.
		// Not while a rename or delete of the notebook moves its objects, and
		// not for a notebook that is gone by now.
		if err := s.offsite.acquire(ctx); err != nil {
			return
		}
		if _, live := s.reg.Get(slug); !live {
			s.offsite.release()
			continue
		}
		_, err = platsnap.Snapshot(ctx, opt, db)
		s.offsite.release()
		if err == nil {
			s.platSnap.last[slug] = fp
		}
	}
}

// restorePlatformDBs fills in every notebook's missing platform.db from the
// store, once at boot and before the extensions open it. An existing file is
// never touched: a local database is newer than any snapshot.
func (s *Server) restorePlatformDBs(ctx context.Context) {
	if !s.platSnapUsable() {
		return
	}
	var ob *offsiteBackend
	for _, nb := range s.reg.List() {
		if ctx.Err() != nil {
			return
		}
		db := nb.Layout.PlatformDB()
		if n := platsnap.CleanStale(filepath.Dir(db)); n > 0 {
			s.log.Info("platform snapshot: removed leftover temporary copies", "notebook", nb.Manifest.Slug, "count", n)
		}
		if _, err := os.Lstat(db); err == nil {
			continue
		}
		slug := nb.Manifest.Slug
		if ob == nil {
			ob = s.openPlatRestoreStore(ctx)
		}
		if ob.err != nil {
			return // logged by openPlatRestoreStore
		}
		opt, err := s.platSnapOptions(ob, slug)
		if err != nil {
			continue
		}
		if _, err := platsnap.Restore(ctx, opt, db); err == nil {
			// The restored file is the state of that snapshot.
			s.platSnap.mu.Lock()
			if s.platSnap.last == nil {
				s.platSnap.last = map[string]platFP{}
			}
			s.platSnap.last[slug] = fingerprint(db)
			s.platSnap.mu.Unlock()
		}
	}
}

// startPlatformSnapshotScheduler runs the sweep on the configured interval.
// The returned stop ends the loop, waits for a sweep in progress and takes
// the final snapshot within the shutdown context; call it after everything that writes platform.db is
// closed.
func (s *Server) startPlatformSnapshotScheduler() (stop func(ctx context.Context)) {
	if !s.platSnapEnabled() {
		return func(context.Context) {}
	}
	iv, err := time.ParseDuration(s.cfg.PlatformSnapshotSchedule)
	if err != nil || iv <= 0 {
		s.log.Warn("platform snapshot scheduler: bad schedule, disabled", "schedule", s.cfg.PlatformSnapshotSchedule)
		return func(context.Context) {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(iv)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				s.runPlatformSnapshots(ctx)
			case <-ctx.Done():
				return
			}
		}
	}()
	s.log.Info("platform snapshot scheduler started", "interval", iv)
	return func(shutdown context.Context) {
		cancel()
		wg.Wait()
		final, done := context.WithTimeout(shutdown, platSnapshotStopBudget)
		defer done()
		s.runPlatformSnapshots(final)
	}
}

// openPlatRestoreStore opens the store for a restore without creating
// anything. A store without a marker has no snapshots: that is the normal
// state of a first start and is not an error.
func (s *Server) openPlatRestoreStore(ctx context.Context) *offsiteBackend {
	store, err := s.openOffsiteStore()
	if err != nil {
		s.log.Error("platform restore: the object store could not be opened", "reason", offsiteReason(err))
		return &offsiteBackend{err: err}
	}
	id := objstore.FileIdentity(filepath.Join(s.cfg.DataDir, storeIDFile))
	m, err := objstore.Resolve(ctx, store, id, objstore.ResolveOptions{ReadOnly: true})
	switch {
	case err == nil:
		return &offsiteBackend{store: store, id: m.StoreID}
	case errors.Is(err, objstore.ErrMarkerMissing):
		s.log.Info("platform restore: the store has no snapshots yet")
	case errors.Is(err, objstore.ErrStoreMismatch):
		s.log.Error("platform restore: this server does not remember the object store, so platform.db was not restored; attach the store first", "reason", offsiteReason(err))
	default:
		s.log.Error("platform restore: the object store was refused", "reason", offsiteReason(err))
	}
	return &offsiteBackend{err: err}
}
