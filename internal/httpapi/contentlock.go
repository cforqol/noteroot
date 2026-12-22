package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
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
type lockState struct {
	db       *state.DB
	sessions []string
}

func (s *Server) openLockState(r *http.Request, slug string) (*lockState, bool) {
	nb, ok := s.reg.Get(slug)
	if !ok {
		return nil, false
	}
	db, _, err := state.OpenFor(r.Context(), nb.Layout.StateDB(), nb.Layout.Vault())
	if err != nil {
		return nil, false
	}
	tokens := lock.ParseTokens(cookieValue(r, lock.CookieName(slug)))
	paths, err := db.SessionPaths(r.Context(), tokens)
	if err != nil {
		_ = db.Close()
		return nil, false
	}
	return &lockState{db: db, sessions: paths}, true
}

func (ls *lockState) close() {
	if ls != nil && ls.db != nil {
		_ = ls.db.Close()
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
	locks, err := ls.db.LocksFor(r.Context(), target)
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

// revealsLockedTree reports whether the request holds an open session on
// a folder or notebook lock — the case where the tree lists what that
// lock would otherwise hide. A note lock never changes the tree.
func (ls *lockState) revealsLockedTree(r *http.Request) bool {
	configs, err := ls.db.LockConfigs(r.Context())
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
// protected). A failed lock read keeps def, like lockGuard.
func (s *Server) resourceCacheControl(r *http.Request, nb *notebooks.Notebook, def string) string {
	if nb.Manifest.Encrypted() {
		return "no-store"
	}
	ls, ok := s.openLockState(r, nb.Manifest.Slug)
	if !ok {
		return def
	}
	defer ls.close()
	configs, err := ls.db.LockConfigs(r.Context())
	if err == nil && len(configs) > 0 {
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
func (s *Server) lockGuardCanon(w http.ResponseWriter, r *http.Request, slug, target string) bool {
	ls, ok := s.openLockState(r, slug)
	if !ok {
		// Locks are advisory and stored in the same durable database the
		// rest of the app treats as recoverable. If it cannot be read we
		// cannot know whether a lock exists, and wedging every note behind
		// a broken database is worse than briefly failing open — the lock
		// is a UI gate, not secrecy.
		s.log.Warn("lock check skipped: state unavailable", "notebook", slug)
		return true
	}
	defer ls.close()
	protected, allowed, err := ls.checkCanon(r, target)
	if err != nil {
		s.log.Warn("lock check skipped: read failed", "notebook", slug, "err", err)
		return true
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
	if err := ls.db.SetLockConfig(r.Context(), rel, state.PathKind(kind), hash, salt); err != nil {
		s.stateFailed(w, slug, "lock failed")
		return
	}
	// Setting or changing a password revokes the setter's own sessions on
	// that exact path, so a lock takes effect immediately and an old
	// password cannot keep a browser unlocked.
	tokens := lock.ParseTokens(cookieValue(r, lock.CookieName(slug)))
	remaining := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		paths, err := ls.db.SessionPaths(r.Context(), []string{tok})
		if err != nil {
			s.stateFailed(w, slug, "lock failed")
			return
		}
		if len(paths) > 0 && paths[0] == rel {
			_ = ls.db.DeleteSession(r.Context(), tok)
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
	if err := ls.db.DeleteLockConfig(r.Context(), norm); err != nil {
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
	locks, err := ls.db.LocksFor(r.Context(), norm)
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
	expires, err := ls.db.CreateSession(r.Context(), matched.Path, token)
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
		paths, err := ls.db.SessionPaths(r.Context(), []string{tok})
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
			_ = ls.db.DeleteSession(r.Context(), tok)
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

	locks, err := ls.db.LocksFor(r.Context(), rel)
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
	exact, hasExact, _ := ls.db.GetLockConfig(r.Context(), rel)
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
