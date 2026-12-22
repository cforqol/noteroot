package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"noteroot/internal/lock"
	"noteroot/internal/notebooks"
	"noteroot/internal/state"
	"noteroot/internal/vault"
)

// Content locks gate reading through the app. They are advisory: the
// note stays plaintext on disk, in git, in the search index and in
// backups, so a lock hides content from a user of the UI — it does not
// keep anyone with filesystem access out. This is deliberately separate
// from the edit locks in lock.go, which only coordinate concurrent
// editors.
//
// A lock is stored against a path: "" locks the whole notebook, "dir/"
// locks a folder, "a/b.md" locks one note. A lock covers its path and
// every descendant. To read an item, the request must hold a session for
// every lock on an ancestor of that item; sessions ride a per-notebook
// cookie.

// lockState bundles the two state-DB reads a request needs so a handler
// never opens the database twice.
//
// Every read and write of a lock decision runs on ls.ctx, never on the request
// context: a client that aborts or half-closes cancels the request context,
// and a guard whose read fails on it would let the request through (SEC-18.2).
// ls.ctx is detached from the request and bounded by lockStateTimeout.
type lockState struct {
	db       *state.DB
	sessions []string
	ctx      context.Context
	cancel   context.CancelFunc
}

// lockStateTimeout bounds one request's lock-state work.
const lockStateTimeout = 10 * time.Second

// lockOpenTimeout bounds the wait for the state database and its open, before
// lockStateTimeout starts.
var lockOpenTimeout = 30 * time.Second

// lockStateReason names why a lock state could not be read, for the log line
// the owner searches for (reason=...).
func lockStateReason(err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "timeout"
	case strings.Contains(msg, "locked"), strings.Contains(msg, "busy"):
		return "busy"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	}
	return "io"
}

// lockStateContext is the context for lock decisions of request r.
func lockStateContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), lockStateTimeout)
}

func (s *Server) openLockState(r *http.Request, slug string) (*lockState, bool) {
	nb, ok := s.reg.Get(slug)
	if !ok {
		return nil, false
	}
	// The wait for the per-path open lock and the open itself have a budget of
	// their own; the 10 s of the reads starts after them (SEC-19.1).
	openCtx, openCancel := context.WithTimeout(context.WithoutCancel(r.Context()), lockOpenTimeout)
	db, _, err := state.OpenFor(openCtx, nb.Layout.StateDB(), nb.Layout.Vault())
	openCancel()
	if err != nil {
		s.log.Warn("lock state unavailable", "notebook", slug, "reason", lockStateReason(err), "err", err)
		return nil, false
	}
	ctx, cancel := lockStateContext(r)
	tokens := lock.ParseTokens(cookieValue(r, lock.CookieName(slug)))
	paths, err := db.SessionPaths(ctx, tokens)
	if err != nil {
		s.log.Warn("lock state unavailable", "notebook", slug, "reason", lockStateReason(err), "err", err)
		_ = db.Close()
		cancel()
		return nil, false
	}
	return &lockState{db: db, sessions: paths, ctx: ctx, cancel: cancel}, true
}

func (ls *lockState) close() {
	if ls == nil {
		return
	}
	if ls.db != nil {
		_ = ls.db.Close()
	}
	if ls.cancel != nil {
		ls.cancel()
	}
}

// allows reports whether the current sessions unlock target, considering
// every lock on an ancestor path.
func (ls *lockState) allows(r *http.Request, target string) (bool, error) {
	_, allowed, err := ls.check(r, target)
	return allowed, err
}

// check is allows plus whether any lock covers target at all: a read
// that is allowed *because a lock was opened* is still lock-protected
// content, which matters to whoever might keep a copy of the response.
func (ls *lockState) check(r *http.Request, target string) (protected, allowed bool, err error) {
	// the lock is looked up on the path the vault will resolve (SEC-11); a
	// path it refuses is an error, which every caller treats as blocked
	target, err = canonPath(target)
	if err != nil {
		return false, false, err
	}
	return ls.checkCanon(r, target)
}

// allowsDir is allows for a folder operand: "dir/" is looked up, so a lock on
// dir itself counts, not only the locks of what lies inside it.
func (ls *lockState) allowsDir(r *http.Request, dir string) (bool, error) {
	dir, err := canonDir(dir)
	if err != nil {
		return false, err
	}
	_, allowed, err := ls.checkCanon(r, dir)
	return allowed, err
}

// checkCanon is check on a target that is already canonical (canonPath or
// canonDir).
func (ls *lockState) checkCanon(r *http.Request, target string) (protected, allowed bool, err error) {
	locks, err := ls.db.LocksFor(ls.ctx, target)
	if err != nil {
		return false, false, err
	}
	for _, c := range locks {
		if !lock.Covers(ls.sessions, c.Path) {
			return true, false, nil
		}
	}
	return len(locks) > 0, true, nil
}

// lockGate is a request's view of every lock in one notebook: the paths of the
// locks it has not opened. Bulk routes (import, export, the lists that name
// notes by path) read it once and decide every note in memory, so a notebook
// of thousands of notes costs one lock read, and one without locks costs
// nothing more than that.
type lockGate struct {
	closed []string // lock paths no session of the request opens
	locks  int      // locks stored, open or closed
}

// gate reads the stored locks once.
func (ls *lockState) gate() (*lockGate, error) {
	configs, err := ls.db.LockConfigs(ls.ctx)
	if err != nil {
		return nil, err
	}
	g := &lockGate{locks: len(configs)}
	for _, c := range configs {
		if !lock.Covers(ls.sessions, c.Path) {
			g.closed = append(g.closed, c.Path)
		}
	}
	return g, nil
}

// lockGateFor reads the gate of slug for r. ok is false when the lock state
// cannot be read: each caller then decides, and the bulk routes refuse.
func (s *Server) lockGateFor(r *http.Request, slug string) (g *lockGate, ok bool) {
	ls, lok := s.openLockState(r, slug)
	if !lok {
		return nil, false
	}
	defer ls.close()
	g, err := ls.gate()
	if err != nil {
		return nil, false
	}
	return g, true
}

// anyClosed reports whether some lock stays shut for the request.
func (g *lockGate) anyClosed() bool { return len(g.closed) > 0 }

// blocks reports whether the note at target is behind a closed lock. The path
// is looked up the way the vault resolves it (canonPath); one the vault
// refuses is blocked.
func (g *lockGate) blocks(target string) bool {
	c, err := canonPath(target)
	return err != nil || g.blocksCanon(c)
}

// blocksCanon is blocks on a canonical path (canonPath or canonDir).
func (g *lockGate) blocksCanon(target string) bool {
	for _, p := range g.closed {
		if lock.CoverPath(p, target) {
			return true
		}
	}
	return false
}

// revealsLockedTree reports whether the request holds an open session on
// a folder or notebook lock — the case where the tree lists what that
// lock would otherwise hide. A note lock never changes the tree.
func (ls *lockState) revealsLockedTree(r *http.Request) bool {
	configs, err := ls.db.LockConfigs(ls.ctx)
	if err != nil {
		return false
	}
	for _, c := range configs {
		if c.Kind != state.KindNote && lock.Covers(ls.sessions, c.Path) {
			return true
		}
	}
	return false
}

// The browser's service worker keeps opened notes for offline reading
// (web/sw.js, #118). A response carrying this header is content from
// behind a content lock: the worker must not keep it, or the copy would
// still be served after the lock is re-engaged.
const (
	offlineCacheHeader = "X-Noteroot-Offline-Cache"
	offlineCacheDeny   = "deny"
)

// denyOfflineEncrypted marks every read from an encrypted notebook as not
// to be kept by the browser's offline cache (#324): once the notebook is
// unlocked its plaintext would otherwise sit in Cache Storage. Notes, trees,
// pictures and the rest of the notebook's read routes are all covered.
func (s *Server) denyOfflineEncrypted(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if nb, ok := s.reg.Get(r.PathValue("slug")); ok && nb.Manifest.Encrypted() {
			w.Header().Set(offlineCacheHeader, offlineCacheDeny)
		}
		next.ServeHTTP(w, r)
	})
}

// notebookLocked reports whether this request's session cannot read
// slug's notebook root — the same check every note read already makes
// (lockGuard/allows), reused here so the notebook list can show a 🔒
// for an already-locked notebook without the client needing a status
// request per notebook just to populate the dropdown.
func (s *Server) notebookLocked(r *http.Request, slug string) bool {
	ls, ok := s.openLockState(r, slug)
	if !ok {
		return false
	}
	defer ls.close()
	allowed, err := ls.allows(r, "")
	return err == nil && !allowed
}

// resourceCacheControl returns def, or "no-store" when the bytes must not
// outlive the session in a browser or proxy cache: an encrypted notebook,
// or one that holds any content lock (an attachment cannot be tied to the
// note that embeds it, so every blob in a locked notebook is treated as
// protected). A failed lock read gives no-store: the notebook may hold locks.
func (s *Server) resourceCacheControl(r *http.Request, nb *notebooks.Notebook, def string) string {
	if nb.Manifest.Encrypted() {
		return "no-store"
	}
	ls, ok := s.openLockState(r, nb.Manifest.Slug)
	if !ok {
		return "no-store"
	}
	defer ls.close()
	configs, err := ls.db.LockConfigs(ls.ctx)
	if err != nil || len(configs) > 0 {
		return "no-store"
	}
	return def
}

// lockGuard is the one enforcement point for request handlers. It opens
// and closes the state database itself and reports whether the request
// may proceed; when it may not, the response has already been written
// (404, 423 or 500). It is a no-op when the notebook holds no locks.
func (s *Server) lockGuard(w http.ResponseWriter, r *http.Request, slug, target string) bool {
	if _, ok := s.reg.Get(slug); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return false
	}
	// The decision is made on the canonical path, the one the vault reads
	// or writes (never in folder form, SEC-13); a path it would refuse is a
	// bad request, never a guess.
	target, err := canonPath(target)
	if err != nil {
		s.log.Warn("lock check: invalid path", "notebook", slug)
		writeInvalidPath(w)
		return false
	}
	return s.lockGuardCanon(w, r, slug, target)
}

// lockGuardCanon is lockGuard on a canonical target (canonPath or canonDir).
//
// It fails closed (SEC-19.1): when the lock state cannot be read (a timeout, a
// busy or unreadable state.db, an I/O or permission error) the request is
// refused with 503 lock_state_unavailable, whatever the route, because nothing
// says whether the target is locked and a client can bring on a timeout by load
// alone. A notebook without a state.db, or one whose damaged state.db was
// quarantined and recreated empty (state.OpenDB), has no locks and opens fine.
// The owner recovers by fixing the file named in the WARN log (reason code).
func (s *Server) lockGuardCanon(w http.ResponseWriter, r *http.Request, slug, target string) bool {
	ls, ok := s.openLockState(r, slug)
	if !ok {
		s.lockStateUnavailable(w, slug, "state unavailable")
		return false
	}
	defer ls.close()
	protected, allowed, err := ls.checkCanon(r, target)
	if err != nil {
		s.lockStateUnavailable(w, slug, "read failed", "err", err)
		return false
	}
	if !allowed {
		writeLocked(w, target)
		return false
	}
	if protected {
		w.Header().Set(offlineCacheHeader, offlineCacheDeny)
	}
	return true
}

// lockStateUnavailable answers a request whose lock decision could not be made:
// 503 lock_state_unavailable, or the encryption answer for a notebook that is
// locked (its state lives behind the key).
func (s *Server) lockStateUnavailable(w http.ResponseWriter, slug, reason string, attrs ...any) {
	s.log.Warn("lock check refused: "+reason, append([]any{"notebook", slug}, attrs...)...)
	if nb, ok := s.reg.Get(slug); ok && nb.Manifest.Encrypted() && !s.reg.Unlocked(slug) {
		writeEncryptionLocked(w)
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errLockStateUnavailable})
}

// errLockStateUnavailable is the machine-readable error of that answer.
const errLockStateUnavailable = "lock_state_unavailable"

// lockGuardDir is lockGuard for a folder operand (create, move, delete a
// folder): the target gets the folder form "dir/", so a folder lock on dir
// itself covers the operation, not only what lies inside it.
func (s *Server) lockGuardDir(w http.ResponseWriter, r *http.Request, slug, dir string) bool {
	if _, ok := s.reg.Get(slug); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return false
	}
	c, err := canonDir(dir)
	if err != nil {
		writeInvalidPath(w)
		return false
	}
	return s.lockGuardCanon(w, r, slug, c)
}

// lockGuardTree is lockGuardDir for an operation on everything inside dir ("" is
// the whole notebook): a folder move, delete, trash or restore. It refuses with
// 423 when the folder or an ancestor is locked and not open, and also when any
// lock inside the folder is not open (SEC-15): the lock is keyed by path and
// does not travel with its content, so a move would leave it behind and a
// delete would trash what it protects. Re-keying locks with the folder is not
// done; a request that holds every lock inside the folder may move it, and the
// locks stay at the old paths.
func (s *Server) lockGuardTree(w http.ResponseWriter, r *http.Request, slug, dir string) bool {
	c, err := canonDir(dir)
	if err != nil {
		writeInvalidPath(w)
		return false
	}
	if !s.lockGuardCanon(w, r, slug, c) {
		return false
	}
	ls, ok := s.openLockState(r, slug)
	if !ok {
		s.lockStateUnavailable(w, slug, "state unavailable")
		return false
	}
	defer ls.close()
	under, err := ls.db.LocksUnder(ls.ctx, c)
	if err != nil {
		s.lockStateUnavailable(w, slug, "read failed", "err", err)
		return false
	}
	for _, l := range under {
		if !lock.Covers(ls.sessions, l.Path) {
			writeLocked(w, l.Path)
			return false
		}
	}
	return true
}

// writeLocked answers 423 Locked so the client can prompt for the path
// that must be unlocked.
func writeLocked(w http.ResponseWriter, target string) {
	writeJSON(w, http.StatusLocked, map[string]any{
		"error": "locked",
		"path":  target,
	})
}

// setContentLock handles PUT /n/{slug}/contentlock.
//
// Body: {"path": "", "kind": "notebook|folder|note", "password": "..."}
//
// Setting a lock while the target is already locked requires the current
// password, so a locked item cannot be re-keyed by someone who is not
// allowed to see it. Changing a password is just setting a new one.
func (s *Server) setContentLock(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	var req struct {
		Path     string `json:"path"`
		Kind     string `json:"kind"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad JSON: " + err.Error()})
		return
	}
	kind, ok := normalizeKind(req.Kind, req.Path)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad kind"})
		return
	}
	rel, err := lockPath(kind, req.Path)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	if len(req.Password) < lock.MinPasswordLen {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password too short"})
		return
	}
	// The target must exist so a typo cannot silently lock nothing.
	if !lockTargetExists(nb, kind, rel) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such path"})
		return
	}

	ls, ok := s.openLockState(r, slug)
	if !ok {
		s.stateFailed(w, slug, "state unavailable")
		return
	}
	defer ls.close()
	allows := ls.allows
	if kind == "folder" {
		allows = ls.allowsDir // rel is "dir/": a lock on the folder itself counts
	}
	if allowed, err := allows(r, rel); err != nil {
		s.stateFailed(w, slug, "lock check failed")
		return
	} else if !allowed {
		writeJSON(w, http.StatusLocked, map[string]any{"error": "locked", "path": rel})
		return
	}

	hash, salt, err := lock.Hash(req.Password)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password too short"})
		return
	}
	s.pluginLocks.invalidate(slug)
	defer s.pluginLocks.invalidate(slug)
	if err := ls.db.SetLockConfig(ls.ctx, rel, state.PathKind(kind), hash, salt); err != nil {
		s.stateFailed(w, slug, "lock failed")
		return
	}
	// Setting or changing a password revokes the setter's own sessions on
	// that exact path, so a lock takes effect immediately and an old
	// password cannot keep a browser unlocked.
	tokens := lock.ParseTokens(cookieValue(r, lock.CookieName(slug)))
	remaining := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		paths, err := ls.db.SessionPaths(ls.ctx, []string{tok})
		if err != nil {
			s.stateFailed(w, slug, "lock failed")
			return
		}
		if len(paths) > 0 && paths[0] == rel {
			_ = ls.db.DeleteSession(ls.ctx, tok)
			continue
		}
		remaining = append(remaining, tok)
	}
	s.setLockCookie(w, slug, lock.JoinTokens(remaining), time.Now().Add(-time.Hour))
	writeJSON(w, http.StatusOK, map[string]any{"path": rel, "kind": kind, "locked": true})
}

// deleteContentLock handles DELETE /n/{slug}/contentlock?path= — removing
// a lock requires that it is currently unlocked.
func (s *Server) deleteContentLock(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	rel := r.URL.Query().Get("path")
	kind := r.URL.Query().Get("kind")
	if _, ok := normalizeKind(kind, rel); !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad kind"})
		return
	}
	k, _ := normalizeKind(kind, rel)
	norm, err := lockPath(k, rel)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	guard := s.lockGuard
	if k == "folder" {
		guard = s.lockGuardDir
	}
	if !guard(w, r, slug, norm) {
		return
	}
	ls, ok := s.openLockState(r, slug)
	if !ok {
		s.stateFailed(w, slug, "state unavailable")
		return
	}
	defer ls.close()
	s.pluginLocks.invalidate(slug)
	defer s.pluginLocks.invalidate(slug)
	if err := ls.db.DeleteLockConfig(ls.ctx, norm); err != nil {
		if errors.Is(err, state.ErrNoLockConfig) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no lock on that path"})
			return
		}
		s.stateFailed(w, slug, "unlock failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": norm, "locked": false})
}

// unlockContentLock handles POST /n/{slug}/contentlock/unlock.
//
// Body: {"path": "", "password": "..."}
//
// On success it appends a session cookie covering that path and returns
// the locks now open.
func (s *Server) unlockContentLock(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if _, ok := s.reg.Get(slug); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	var req struct {
		Path     string `json:"path"`
		Kind     string `json:"kind"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad JSON: " + err.Error()})
		return
	}
	kind, _ := normalizeKind(req.Kind, req.Path)
	norm, err := lockPath(kind, req.Path)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}

	ls, ok := s.openLockState(r, slug)
	if !ok {
		s.stateFailed(w, slug, "state unavailable")
		return
	}
	defer ls.close()

	// Verify against the locks that cover the requested path — any of
	// them may be the one the user meant. The most specific lock is the
	// natural target, but matching any lock on the path keeps the flow
	// forgiving when a folder and its parent both have passwords.
	locks, err := ls.db.LocksFor(ls.ctx, norm)
	if err != nil {
		s.stateFailed(w, slug, "lock check failed")
		return
	}
	if len(locks) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"path": norm, "unlocked": true})
		return
	}
	sort.SliceStable(locks, func(i, j int) bool { return len(locks[i].Path) > len(locks[j].Path) })
	var matched *state.LockConfig
	for i := range locks {
		if lock.Verify(req.Password, locks[i].Hash, locks[i].Salt) {
			matched = &locks[i]
			break
		}
	}
	if matched == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "wrong password"})
		return
	}
	if lock.Covers(ls.sessions, matched.Path) {
		writeJSON(w, http.StatusOK, map[string]any{"path": matched.Path, "unlocked": true})
		return
	}
	token, err := lock.NewToken()
	if err != nil {
		s.stateFailed(w, slug, "unlock failed")
		return
	}
	expires, err := ls.db.CreateSession(ls.ctx, matched.Path, token)
	if err != nil {
		s.stateFailed(w, slug, "unlock failed")
		return
	}
	tokens := lock.AddToken(lock.ParseTokens(cookieValue(r, lock.CookieName(slug))), token)
	s.setLockCookie(w, slug, lock.JoinTokens(tokens), expires)
	writeJSON(w, http.StatusOK, map[string]any{"path": matched.Path, "unlocked": true})
}

// relockContentLock handles POST /n/{slug}/contentlock/lock. Body:
// {"path": "..."} — revokes sessions that cover the path, dropping the
// user back to a locked view.
func (s *Server) relockContentLock(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if _, ok := s.reg.Get(slug); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	var req struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad JSON: " + err.Error()})
		return
	}
	kind, _ := normalizeKind(req.Kind, req.Path)
	norm, err := lockPath(kind, req.Path)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	ls, ok := s.openLockState(r, slug)
	if !ok {
		s.stateFailed(w, slug, "state unavailable")
		return
	}
	defer ls.close()

	tokens := lock.ParseTokens(cookieValue(r, lock.CookieName(slug)))
	remaining := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		paths, err := ls.db.SessionPaths(ls.ctx, []string{tok})
		if err != nil {
			s.stateFailed(w, slug, "lock check failed")
			return
		}
		drop := false
		for _, p := range paths {
			// A session on the target or above it is dropped: relocking a
			// folder relocks everything under it.
			if p == norm || lock.CoverPath(p, norm) {
				drop = true
				break
			}
		}
		if drop {
			_ = ls.db.DeleteSession(ls.ctx, tok)
			continue
		}
		remaining = append(remaining, tok)
	}
	s.setLockCookie(w, slug, lock.JoinTokens(remaining), time.Now().Add(-time.Hour))
	writeJSON(w, http.StatusOK, map[string]any{"path": norm, "locked": true})
}

// contentLockStatus handles GET /n/{slug}/contentlock?path=&kind= — the
// client asks what is locked and whether the current sessions cover it.
func (s *Server) contentLockStatus(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if _, ok := s.reg.Get(slug); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	kind, _ := normalizeKind(r.URL.Query().Get("kind"), r.URL.Query().Get("path"))
	rel, err := lockPath(kind, r.URL.Query().Get("path"))
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	ls, ok := s.openLockState(r, slug)
	if !ok {
		s.stateFailed(w, slug, "state unavailable")
		return
	}
	defer ls.close()

	locks, err := ls.db.LocksFor(ls.ctx, rel)
	if err != nil {
		s.stateFailed(w, slug, "lock check failed")
		return
	}
	locked := make([]string, 0, len(locks))
	allOpen := true
	for _, c := range locks {
		locked = append(locked, c.Path)
		if !lock.Covers(ls.sessions, c.Path) {
			allOpen = false
		}
	}
	// Exact lock on this path, for the UI to show "locked/locked by parent".
	exact, hasExact, _ := ls.db.GetLockConfig(ls.ctx, rel)
	resp := map[string]any{
		"path":     rel,
		"locked":   len(locks) > 0,
		"unlocked": allOpen,
		"locks":    locked,
		"params":   lock.FormatParams(),
	}
	if hasExact {
		resp["exact"] = true
		resp["kind"] = string(exact.Kind)
	}
	writeJSON(w, http.StatusOK, resp)
}

// normalizeKind resolves a kind string to one of notebook/folder/note,
// inferring "note" vs "folder" from the path when kind is empty.
func normalizeKind(kind, rel string) (string, bool) {
	switch kind {
	case "notebook", "folder", "note":
		return kind, true
	case "":
		return inferKind(rel), true
	default:
		return "", false
	}
}

func inferKind(rel string) string {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "notebook"
	}
	if strings.HasSuffix(rel, "/") || !strings.Contains(pathBase(rel), ".") {
		return "folder"
	}
	return "note"
}

func pathBase(p string) string {
	p = strings.TrimSuffix(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// lockPath normalizes a lock path the way it is stored.
func lockPath(kind, rel string) (string, error) {
	if kind == "notebook" {
		return "", nil
	}
	clean, err := vault.Rel(strings.TrimSuffix(rel, "/"))
	if err != nil {
		return "", err
	}
	return lock.NormalizeRel(kind, clean), nil
}

func lockTargetExists(nb *notebooks.Notebook, kind, rel string) bool {
	v := vault.Open(nb.Layout.Vault())
	switch kind {
	case "notebook":
		return true
	case "folder":
		isDir, err := v.IsDir(strings.TrimSuffix(rel, "/"))
		return err == nil && isDir
	default:
		_, err := v.Read(rel)
		return err == nil
	}
}

// cookieValue reads a cookie, tolerating its absence.
func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

// setLockCookie writes the per-notebook lock cookie. It is HttpOnly (the
// UI never needs to read it), SameSite=Strict (lock state is not a
// cross-site concern) and Secure when the public origin is https. An
// empty value or a past expiry clears it.
func (s *Server) setLockCookie(w http.ResponseWriter, slug, value string, expires time.Time) {
	secure := strings.HasPrefix(s.cfg.PublicOrigin, "https://")
	http.SetCookie(w, &http.Cookie{
		Name:     lock.CookieName(slug),
		Value:    value,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(time.Until(expires).Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure,
	})
}

// stateFailed answers a state.db failure: 423 while the notebook is
// encrypted and locked (its paths cannot be read without the key, which is
// not an error), 500 with msg otherwise.
func (s *Server) stateFailed(w http.ResponseWriter, slug, msg string) {
	if nb, ok := s.reg.Get(slug); ok && nb.Manifest.Encrypted() && !s.reg.Unlocked(slug) {
		writeEncryptionLocked(w)
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": msg})
}
