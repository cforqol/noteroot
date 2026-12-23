package httpapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"noteroot/internal/git"
	"noteroot/internal/gitship"
	"noteroot/internal/notebooks"
	"noteroot/internal/objstore"
)

const (
	// gitShipDebounce is how long after a commit the history is shipped; the
	// commits made meanwhile ride along in the same bundle.
	gitShipDebounce = 30 * time.Second
	// gitShipMaxBackoff caps the wait between tries after a failure.
	gitShipMaxBackoff = 5 * time.Minute
	// gitShipRunBudget bounds one background ship.
	gitShipRunBudget = 5 * time.Minute
	// gitShipStopBudget bounds the final ship on shutdown, inside the whole
	// shutdown context (15 s in cmd/noteroot), which the platform snapshot
	// still needs a share of.
	gitShipStopBudget = 5 * time.Second

	// gitRebaseMarker is the file in a notebook's app directory that says its
	// history was rewritten on purpose; it survives a restart.
	gitRebaseMarker = "git-ship-rebase"
)

// gitShipState is the bookkeeping of the git history shipping (#229).
type gitShipState struct {
	// run serializes the work on the store and the repositories (a ship, a
	// restore, the final ship). It is a channel so that waiting for it can
	// give up when the context ends.
	runOnce sync.Once
	run     chan struct{}

	mu      sync.Mutex
	closed  bool
	ready   map[string]bool        // notebook -> checked against the store, may ship
	rebase  map[string]bool        // notebook -> its history was rewritten on purpose
	stuck   map[string]string      // notebook -> why shipping stopped until restart (reason code)
	timers  map[string]*time.Timer // notebook -> armed debounce or retry
	fails   map[string]int         // notebook -> consecutive failed runs
	shipped map[string]string      // notebook -> head of its last successful ship
	wg      sync.WaitGroup         // armed timers
	delay   time.Duration          // debounce; 0 means gitShipDebounce
	sleep   func(context.Context, time.Duration) error
	// afterRun, when set, is told how each background run ended (tests).
	afterRun func(slug string, err error)
	// beforeLock, when set, runs after a ship resolved its notebook and
	// before it asks for the run lock (tests).
	beforeLock func()
}

func (g *gitShipState) debounce() time.Duration {
	if g.delay > 0 {
		return g.delay
	}
	return gitShipDebounce
}

// acquire takes the run lock, or gives up when ctx ends first.
func (g *gitShipState) acquire(ctx context.Context) error {
	g.runOnce.Do(func() { g.run = make(chan struct{}, 1) })
	select {
	case g.run <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *gitShipState) release() { <-g.run }

// gitShipEnabled reports whether any notebook's history is shipped: its notes
// are in the object store (the opt-in of #251), so their history belongs
// there too. What concerns one notebook asks gitShipFor.
func (s *Server) gitShipEnabled() bool { return s.noteRemoteEnabled() }

// gitShipFor is gitShipEnabled for one notebook (#360).
func (s *Server) gitShipFor(slug string) bool { return s.noteRemoteSlug(slug) }

// gitShipWanted is gitShipFor, except that a notebook that is gone still
// counts when some notebook ships: the ship path then forgets its state.
func (s *Server) gitShipWanted(slug string) bool {
	if !s.gitShipEnabled() {
		return false
	}
	nb, ok := s.reg.Get(slug)
	return !ok || s.noteRemoteFor(nb)
}

// gitHasHistory reports whether the repository at dir has a commit.
func gitHasHistory(dir string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _, err := git.Head(ctx, dir)
	return err == nil
}

// gitCommitAllowed is the gate of a notebook's autocommit. A repository
// without a commit waits until the notebook was checked against the store: a
// local root commit made before the shipped history is restored would make
// the restore refuse and the two histories never meet.
func (s *Server) gitCommitAllowed(nb *notebooks.Notebook) bool {
	g := &s.gitShip
	g.mu.Lock()
	ok := g.ready[nb.Manifest.Slug]
	g.mu.Unlock()
	return ok || gitHasHistory(nb.Layout.Vault())
}

// kickGitShip arms the debounce for a notebook that has a new commit. A
// timer already armed covers it: the ship takes whatever HEAD is by then.
func (s *Server) kickGitShip(slug string) {
	if !s.gitShipWanted(slug) {
		return
	}
	g := &s.gitShip
	g.mu.Lock()
	d := g.debounce()
	g.mu.Unlock()
	s.armGitShip(slug, d)
}

func (s *Server) armGitShip(slug string, d time.Duration) {
	g := &s.gitShip
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || g.timers[slug] != nil {
		return
	}
	if why := g.stuck[slug]; why != "" {
		s.log.Debug("git history ship skipped, stopped until restart", "notebook", slug, "reason", why)
		return
	}
	if g.timers == nil {
		g.timers = map[string]*time.Timer{}
	}
	g.wg.Add(1)
	g.timers[slug] = time.AfterFunc(d, func() {
		defer g.wg.Done()
		s.runGitShip(slug)
	})
	s.log.Debug("git history ship scheduled", "notebook", slug, "in", d)
}

// runGitShip is the background ship a timer starts. A failure that waiting
// can fix arms a retry with growing waits. One that it cannot (a history that
// does not continue the shipped one, a damaged manifest or bundle) stops the
// shipping of that notebook until the next start, with one error in the log
// instead of one per commit; the recovery is in docs/storage-compatibility.md.
func (s *Server) runGitShip(slug string) {
	g := &s.gitShip
	g.mu.Lock()
	delete(g.timers, slug)
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return
	}
	ctx, cancel := context.WithTimeout(s.encCtx, gitShipRunBudget)
	err := s.shipGit(ctx, slug)
	cancel()

	g.mu.Lock()
	if g.fails == nil {
		g.fails = map[string]int{}
	}
	retry := time.Duration(0)
	switch {
	case err == nil:
		delete(g.fails, slug)
	case gitShipTerminal(err):
		if g.stuck == nil {
			g.stuck = map[string]string{}
		}
		g.stuck[slug] = gitship.Reason(err)
	case gitShipRetryable(err):
		g.fails[slug]++
		retry = g.debounce() << min(g.fails[slug], 4)
		retry = min(retry, gitShipMaxBackoff)
	}
	after := g.afterRun
	g.mu.Unlock()
	if retry > 0 {
		s.armGitShip(slug, retry)
	}
	if after != nil {
		after(slug, err)
	}
}

// gitShipTerminal reports a failure that waiting cannot fix.
func gitShipTerminal(err error) bool {
	return errors.Is(err, gitship.ErrDiverged) || errors.Is(err, gitship.ErrManifest) || errors.Is(err, gitship.ErrCorrupt)
}

// gitShipRetryable reports whether trying again later can succeed.
func gitShipRetryable(err error) bool {
	return err != nil && !gitShipTerminal(err) &&
		!errors.Is(err, gitship.ErrNoHistory) && !errors.Is(err, context.Canceled)
}

func (s *Server) gitShipOptions(st objstore.Store, ks objstore.Keyspace, nb *notebooks.Notebook) gitship.Options {
	return gitship.Options{
		Store:   st,
		Keys:    ks,
		TempDir: nb.Layout.App(),
		Sleep:   s.gitShip.sleep,
		Log:     s.log.With("notebook", nb.Manifest.Slug),
	}
}

// gitStore opens the notebook's keyspace in the notes store.
func (s *Server) gitStore(ctx context.Context, nb *notebooks.Notebook) (objstore.Store, objstore.Keyspace, error) {
	st, id, err := s.remoteStore(ctx)
	if err != nil {
		return nil, objstore.Keyspace{}, err
	}
	ks, err := objstore.NewKeyspace(id, nb.Manifest.Slug)
	if err != nil {
		return nil, objstore.Keyspace{}, err
	}
	return st, ks, nil
}

// forgetGitShip drops what is remembered of a notebook that is gone (deleted
// or renamed); a notebook of that slug starts from scratch.
func (s *Server) forgetGitShip(slug string) {
	g := &s.gitShip
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.ready, slug)
	delete(g.rebase, slug)
	delete(g.stuck, slug)
	delete(g.fails, slug)
	delete(g.shipped, slug)
	if t := g.timers[slug]; t != nil && t.Stop() {
		g.wg.Done()
	}
	delete(g.timers, slug)
}

// shipGit ships one notebook's new commits. While the store is read-only
// (#231) nothing is sent; the local history keeps growing and a retry follows.
func (s *Server) shipGit(ctx context.Context, slug string) error {
	if !s.gitShipWanted(slug) {
		return nil
	}
	nb, ok := s.reg.Get(slug)
	if !ok {
		s.forgetGitShip(slug)
		return nil
	}
	if ro, _ := s.storeHealth.ReadOnly(); ro {
		s.log.Debug("git history ship deferred, the object store is read-only", "notebook", slug)
		return errStorageReadOnly
	}
	g := &s.gitShip
	if h := g.beforeLock; h != nil {
		h()
	}
	if err := g.acquire(ctx); err != nil {
		return err
	}
	defer g.release()
	// The wait may have been for a rename or move of this notebook (#283):
	// ship what the registry holds now, never under the slug it had before.
	nb, ok = s.reg.Get(slug)
	if !ok {
		s.forgetGitShip(slug)
		return nil
	}
	st, ks, err := s.gitStore(ctx, nb)
	if err != nil {
		return err
	}
	opt := s.gitShipOptions(st, ks, nb)
	if err := s.ensureGitReady(ctx, nb, opt); err != nil {
		return err
	}
	head, _, herr := git.Head(ctx, nb.Layout.Vault())
	rebase := s.gitRebasePending(nb)
	g.mu.Lock()
	same := herr == nil && g.shipped[slug] == head && !rebase
	g.mu.Unlock()
	if same {
		return nil
	}
	res, err := gitship.Ship(ctx, opt, nb.Layout.Vault(), rebase)
	if err != nil {
		return err
	}
	if rebase {
		s.clearGitRebase(nb)
	}
	g.mu.Lock()
	if g.shipped == nil {
		g.shipped = map[string]string{}
	}
	g.shipped[slug] = res.Head
	g.mu.Unlock()
	return nil
}

// ensureGitReady makes sure the notebook was checked against the store.
// A repository that has history is ready at once. An empty one first gets
// its notes cache completed (a commit over a partial cache would record the
// missing notes as deleted) and then the shipped history back, so new history
// is only ever shipped on top of it. A store that cannot be read leaves the
// notebook not ready.
func (s *Server) ensureGitReady(ctx context.Context, nb *notebooks.Notebook, opt gitship.Options) error {
	slug := nb.Manifest.Slug
	g := &s.gitShip
	g.mu.Lock()
	ok := g.ready[slug]
	g.mu.Unlock()
	if ok {
		return nil
	}
	if !gitHasHistory(nb.Layout.Vault()) {
		if err := s.vaultForRead(ctx, nb).WarmFromRemote(); err != nil {
			return err
		}
		_, err := gitship.Restore(ctx, opt, nb.Layout.Vault())
		switch {
		case err == nil:
			// What the notes hold now may be newer than the history.
			s.markGitDirty(nb, git.Op{Action: "restore", Actor: "system"})
		case errors.Is(err, gitship.ErrNoManifest), errors.Is(err, gitship.ErrLocalExists),
			errors.Is(err, gitship.ErrManifest), errors.Is(err, gitship.ErrCorrupt):
			// Nothing to bring back, or nothing usable: a new history starts;
			// shipping refuses to overwrite what it does not continue.
		default:
			return err
		}
	}
	g.mu.Lock()
	if g.ready == nil {
		g.ready = map[string]bool{}
	}
	g.ready[slug] = true
	g.mu.Unlock()
	return nil
}

// restoreGitHistories brings back the history of every notebook whose
// repository has no commit, once at boot after the notes were filled in.
// Afterwards every notebook that is ready gets a ship, so a store enabled on
// an existing install receives the history without waiting for a new commit.
func (s *Server) restoreGitHistories(ctx context.Context) {
	if !s.gitShipEnabled() {
		return
	}
	g := &s.gitShip
	if err := g.acquire(ctx); err != nil {
		return
	}
	var ready []string
	for _, nb := range s.reg.List() {
		if ctx.Err() != nil {
			break
		}
		slug := nb.Manifest.Slug
		if !s.noteRemoteFor(nb) {
			continue
		}
		if n := gitship.CleanStale(nb.Layout.App()); n > 0 {
			s.log.Info("git history: removed leftover temporary files", "notebook", slug, "count", n)
		}
		st, ks, err := s.gitStore(ctx, nb)
		if err == nil {
			err = s.ensureGitReady(ctx, nb, s.gitShipOptions(st, ks, nb))
		}
		if err != nil {
			s.log.Warn("git history restore deferred, the object store or the notes could not be used", "notebook", slug, "reason", gitship.Reason(err))
			s.kickGitShip(slug) // retried by the ship path, which asks again
			continue
		}
		ready = append(ready, slug)
	}
	g.release()
	for _, slug := range ready {
		s.kickGitShip(slug)
	}
}

func gitRebasePath(nb *notebooks.Notebook) string {
	return filepath.Join(nb.Layout.App(), gitRebaseMarker)
}

// markGitRewritten records, before a notebook's history is replaced on
// purpose (an encryption or decryption starts a new repository), that the
// next ship may replace the shipped history instead of refusing a history
// that does not continue it. That also removes the old plaintext history from
// the store. The mark is a file, so it outlives a crash between the rewrite
// and the ship.
func (s *Server) markGitRewritten(nb *notebooks.Notebook) {
	if !s.gitShipFor(nb.Manifest.Slug) {
		return
	}
	slug := nb.Manifest.Slug
	if err := os.WriteFile(gitRebasePath(nb), nil, 0o600); err != nil {
		s.log.Error("git history: could not record that the history was rewritten", "notebook", slug, "reason", gitship.Reason(err))
	}
	g := &s.gitShip
	g.mu.Lock()
	if g.rebase == nil {
		g.rebase = map[string]bool{}
	}
	g.rebase[slug] = true
	delete(g.stuck, slug)
	g.mu.Unlock()
}

func (s *Server) gitRebasePending(nb *notebooks.Notebook) bool {
	g := &s.gitShip
	g.mu.Lock()
	mem := g.rebase[nb.Manifest.Slug]
	g.mu.Unlock()
	if mem {
		return true
	}
	_, err := os.Stat(gitRebasePath(nb))
	return err == nil
}

func (s *Server) clearGitRebase(nb *notebooks.Notebook) {
	_ = os.Remove(gitRebasePath(nb))
	g := &s.gitShip
	g.mu.Lock()
	delete(g.rebase, nb.Manifest.Slug)
	g.mu.Unlock()
}

// stopGitShip ends the debounce timers and ships what is still pending, once,
// within the shutdown context. Call it after the autocommit flushers closed,
// so the last commits are in. Every notebook with something new gets an equal
// share of what is left of the budget.
func (s *Server) stopGitShip(ctx context.Context) {
	g := &s.gitShip
	g.mu.Lock()
	g.closed = true
	for slug, t := range g.timers {
		if t.Stop() {
			g.wg.Done()
		}
		delete(g.timers, slug)
	}
	g.mu.Unlock()
	idle := make(chan struct{})
	go func() { g.wg.Wait(); close(idle) }() // timers already running finish quickly: closed makes them return
	select {
	case <-idle:
	case <-ctx.Done():
		return
	}
	if !s.gitShipEnabled() {
		return
	}
	fctx, cancel := context.WithTimeout(ctx, gitShipStopBudget)
	defer cancel()
	var todo []string
	for _, nb := range s.reg.List() {
		slug := nb.Manifest.Slug
		if !s.noteRemoteFor(nb) {
			continue
		}
		g.mu.Lock()
		ok, shipped := g.ready[slug], g.shipped[slug]
		g.mu.Unlock()
		if !ok {
			s.log.Debug("git history not shipped at shutdown, not checked against the store yet", "notebook", slug)
			continue
		}
		if head, _, err := git.Head(fctx, nb.Layout.Vault()); err == nil && head == shipped && !s.gitRebasePending(nb) {
			continue
		}
		todo = append(todo, slug)
	}
	deadline, _ := fctx.Deadline()
	for i, slug := range todo {
		if fctx.Err() != nil {
			s.log.Warn("git history not shipped at shutdown, out of time; the next start ships it", "notebooks", len(todo)-i)
			return
		}
		nctx, ncancel := context.WithTimeout(fctx, time.Until(deadline)/time.Duration(len(todo)-i))
		_ = s.shipGit(nctx, slug) // logged by gitship; the next start ships it
		ncancel()
	}
}
