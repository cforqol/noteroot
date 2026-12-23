package httpapi

import (
	"context"
	"net/http"

	"noteroot/internal/index"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

const maxCommentsLimit = index.DefaultCommentsLimit

// listComments serves GET /n/{slug}/comments: the comment notes of the
// notebook (notes directly under a _comments folder, #363) as
// {"comments": [{path, id, title, linkedFrom, orphan}]}, in path order.
// It reads the index only (refreshed like the tags endpoint) and never the
// note bodies. A comment behind an unopened content lock is left out, and so
// is a comment that any locked note links to (see commentHidden), so no name
// of a locked note is ever listed; with no readable lock state no comment is
// listed. Query: limit (1..500,
// default 500). While the first index build runs it answers 202 with the
// build's progress, like the tags endpoint.
func (s *Server) listComments(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	if nb.Manifest.Encrypted() && !s.reg.Unlocked(slug) {
		writeEncryptionLocked(w)
		return
	}
	ctx := r.Context()
	limit, ok := intParam(r, "limit", maxCommentsLimit, 1, maxCommentsLimit)
	if !ok {
		s.log.WarnContext(ctx, "comments: bad limit", "notebook", slug)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad limit"})
		return
	}
	v, _ := s.vaultFor(ctx, slug)
	h, err := s.idxc.open(ctx, nb)
	if err != nil {
		s.log.ErrorContext(ctx, "comments: index open failed", "notebook", slug, "reason", "index_open")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "index unavailable"})
		return
	}
	defer func() {
		if err := h.Close(); err != nil {
			s.log.Warn("index close failed", "notebook", slug, "err", err)
		}
	}()
	st, err := h.RefreshWithin(ctx, v, refreshThrottled)
	if err != nil {
		s.log.ErrorContext(ctx, "comments: index refresh failed", "notebook", slug, "reason", "index_refresh")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "index update failed"})
		return
	}
	if st.Building {
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusAccepted, map[string]any{"building": true, "indexed": st.Indexed, "total": st.Total})
		return
	}
	all, err := h.Index().Comments(ctx, limit)
	if err != nil {
		s.log.ErrorContext(ctx, "comments: index query failed", "notebook", slug, "reason", "index_query")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "index unavailable"})
		return
	}

	ls, lok := s.openLockState(r, slug)
	if lok {
		defer ls.close()
	}
	blocked := func(path string) bool {
		if !lok {
			return true // no lock state: list no comment (fail closed)
		}
		b, err := lockBlocked(ls, r, path)
		// an unreadable lock state hides the path: this list must never
		// show more than the lock allows
		return err != nil || b
	}
	out := make([]index.Comment, 0, len(all))
	for _, c := range all {
		if blocked(c.Path) || commentHidden(ctx, ls, r, h.Index(), c.Path) {
			continue
		}
		out = append(out, c)
	}
	s.log.DebugContext(ctx, "comments served from index", "notebook", slug, "comments", len(out))
	writeJSON(w, http.StatusOK, map[string]any{"comments": out})
}

// commentHidden reports whether the comment note at path stays hidden from
// this request: it is a comment and some note that links to it is behind a
// content lock the request has not opened (#363). A comment sits in
// DIR/_comments, outside a note-level lock, so the lock of the commented note
// is carried over to it through the index's backlinks. An unreadable lock
// state or index hides the comment. A comment nothing links to is not hidden.
func commentHidden(ctx context.Context, ls *lockState, r *http.Request, x *index.Index, path string) bool {
	path, err := canonPath(path)
	if err != nil {
		return true // a path the vault refuses is never shown (SEC-10)
	}
	if !index.IsCommentPath(path) {
		return false
	}
	back, err := x.Backlinks(ctx, path)
	if err != nil {
		return true
	}
	for _, l := range back {
		if b, err := lockBlocked(ls, r, l.Path); err != nil || b {
			return true
		}
	}
	return false
}

// hideAllComments is the fail-closed hidden func: every path that is a comment
// or that the vault refuses stays hidden.
func hideAllComments(rel string) bool {
	c, err := canonPath(rel)
	return err != nil || index.IsCommentPath(c)
}

// commentHider returns hidden(rel), true for a comment note that stays hidden
// from this request (see commentHidden), and the release func the caller defers.
// It opens the lock state and, only when the notebook holds a lock this request
// has not opened, the index once for any number of paths, so a walker pays for
// it once. Everything it cannot read hides every comment path (fail closed): the
// lock state, the lock list, the index and its refresh. A notebook without
// closed locks hides nothing. The index refresh is throttled (refreshThrottled),
// so an edit made behind the server's back may show for up to indexRefreshTTL
// before a link from a locked note is seen; every write through the API
// refreshes at once.
func (s *Server) commentHider(r *http.Request, nb *notebooks.Notebook, v *vault.Vault) (hidden func(string) bool, release func()) {
	h := s.hiderFor(r, nb, v, false)
	return h.hidden, h.release
}

// readHider is commentHider for the routes that name notes by path or title
// (SEC-17, SEC-16): hidden(rel) is also true for a note behind a note, folder or
// notebook lock this request has not opened. idle reports that nothing can be
// hidden, because no lock stays closed: the caller may skip its per-note work.
// An unreadable lock state hides every path.
func (s *Server) readHider(r *http.Request, nb *notebooks.Notebook, v *vault.Vault) (hidden func(string) bool, idle bool, release func()) {
	h := s.hiderFor(r, nb, v, true)
	return h.hidden, h.idle, h.release
}

// pathHider is what hiderFor builds.
type pathHider struct {
	hidden  func(string) bool
	release func()
	idle    bool // no lock is closed: hidden is false for every path
}

// hiderFor opens the lock state once and answers which paths are hidden. With
// locks set, a path behind a closed lock is hidden as well as a comment of one;
// the lock decision is made in memory on the lock list read once (lockGate), so
// the cost does not grow with the number of notes.
func (s *Server) hiderFor(r *http.Request, nb *notebooks.Notebook, v *vault.Vault, locks bool) pathHider {
	slug := nb.Manifest.Slug
	ctx := r.Context()
	closed := func(reason string) pathHider {
		s.log.WarnContext(ctx, "comment read: hidden, cannot check locks", "notebook", slug, "reason", reason)
		hide := hideAllComments
		if locks {
			hide = func(string) bool { return true }
		}
		return pathHider{hidden: hide, release: func() {}}
	}
	ls, lok := s.openLockState(r, slug)
	if !lok {
		return closed("lock_state")
	}
	g, err := ls.gate()
	if err != nil {
		ls.close()
		return closed("lock_configs")
	}
	if !g.anyClosed() {
		ls.close()
		return pathHider{hidden: func(string) bool { return false }, release: func() {}, idle: true} // nothing to carry over
	}
	h, err := s.idxc.open(ctx, nb)
	if err != nil {
		ls.close()
		return closed("index_open")
	}
	release := func() {
		_ = h.Close()
		ls.close()
	}
	if err := h.Refresh(ctx, v, refreshThrottled); err != nil {
		release()
		return closed("index_refresh")
	}
	return pathHider{release: release, hidden: func(rel string) bool {
		if locks && g.blocks(rel) {
			return true
		}
		return commentHidden(ctx, ls, r, h.Index(), rel)
	}}
}

// lazyHider is a hider opened on the first path it is asked about, for the
// routes that list many paths of which few are comments: a notebook without
// comments pays nothing. With locks set it hides notes behind closed locks too.
type lazyHider struct {
	s       *Server
	r       *http.Request
	nb      *notebooks.Notebook
	v       *vault.Vault
	locks   bool
	hidden  func(string) bool
	release func()
}

func (s *Server) lazyCommentHider(r *http.Request, nb *notebooks.Notebook, v *vault.Vault) *lazyHider {
	return &lazyHider{s: s, r: r, nb: nb, v: v}
}

// lazyReadHider is lazyCommentHider that also hides a note behind a note,
// folder or notebook lock this request has not opened (SEC-17).
func (s *Server) lazyReadHider(r *http.Request, nb *notebooks.Notebook, v *vault.Vault) *lazyHider {
	return &lazyHider{s: s, r: r, nb: nb, v: v, locks: true}
}

// hide reports whether rel is hidden from this request.
func (l *lazyHider) hide(rel string) bool {
	if !l.locks {
		c, err := canonPath(rel)
		if err == nil && !index.IsCommentPath(c) {
			return false
		}
	}
	if l.hidden == nil {
		h := l.s.hiderFor(l.r, l.nb, l.v, l.locks)
		l.hidden, l.release = h.hidden, h.release
	}
	return l.hidden(rel)
}

func (l *lazyHider) close() {
	if l.release != nil {
		l.release()
	}
}

// commentGuard is the read-side check of a comment note: it answers 404, like
// a note that does not exist, when commentHidden says so, and reports whether
// the request may go on. Other paths and notebooks without locks pass at no
// cost; a comment whose lock state cannot be read is hidden. Every route that
// answers with the content or title of one requested path calls it right after
// lockGuard (the route table test in comments_routes_test.go keeps that so).
func (s *Server) commentGuard(w http.ResponseWriter, r *http.Request, slug string, v *vault.Vault, rel string) bool {
	rel, err := canonPath(rel)
	if err != nil {
		writeInvalidPath(w)
		return false
	}
	if !index.IsCommentPath(rel) {
		return true
	}
	nb, ok := s.reg.Get(slug)
	if !ok {
		return true
	}
	hidden, release := s.commentHider(r, nb, v)
	defer release()
	if hidden(rel) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": publicError(vault.ErrNotFound)})
		return false
	}
	return true
}

// unreadableNoteSet lists the notes of the notebook the request may not read,
// for an export that outlives it (the export job) or that has to say how many it
// left out: a note behind a closed note, folder or notebook lock, and a comment
// of one (#363). lockClosed reports that some lock stays shut, which is also
// when the git history, that holds every note, cannot go with the export. A
// notebook without closed locks answers an empty set without walking its notes.
func (s *Server) unreadableNoteSet(r *http.Request, nb *notebooks.Notebook, v *vault.Vault) (set map[string]bool, lockClosed bool) {
	hidden, idle, release := s.readHider(r, nb, v)
	defer release()
	set = map[string]bool{}
	if idle {
		return set, false
	}
	_ = v.WalkNotes(func(rel string) error {
		if hidden(rel) {
			set[rel] = true
		}
		return nil
	})
	return set, true
}
