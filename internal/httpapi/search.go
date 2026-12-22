package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

const (
	defaultSearchLimit = 50
	maxSearchLimit     = 200
)

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing query"})
		return
	}
	out, ok := s.runSearch(w, r, nb, slug, q, searchLimit(r))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": q, "hits": out})
}

// runSearch answers q for a notebook the way the search endpoint does: it
// refuses a locked encrypted notebook, refreshes and queries the index,
// and drops notes behind a content lock. On failure it has already written
// the response and reports false. Saved-search collections (#259) evaluate
// through it so a collection can never disagree with the search.
func (s *Server) runSearch(w http.ResponseWriter, r *http.Request, nb *notebooks.Notebook, slug, q string, limit int) ([]map[string]any, bool) {
	if nb.Manifest.Encrypted() && !s.reg.Unlocked(slug) {
		// index.db holds plaintext snippets; never answer from it while locked.
		writeEncryptionLocked(w)
		return nil, false
	}
	v := vault.Open(nb.Layout.Vault())

	ctx := r.Context()
	h, err := s.idxc.open(ctx, nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "index unavailable"})
		return nil, false
	}
	defer func() {
		if err := h.Close(); err != nil {
			s.log.Warn("index close failed", "notebook", slug, "err", err)
		}
	}()
	if err := h.Refresh(ctx, v, refreshForce); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "index update failed"})
		return nil, false
	}
	idx := h.Index()
	hits, err := idx.Search(ctx, q, limit)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad query"})
		return nil, false
	}

	// Locked notes are dropped from results rather than failing the whole
	// search: the query is not secret, only the matching content is.
	// When the lock list cannot be read the search answers no hit at all (a
	// title or snippet could belong to a locked note) rather than guess.
	ls, lok := s.openLockState(r, slug)
	if !lok {
		s.log.Warn("search: no hits, cannot check locks", "notebook", slug)
		return []map[string]any{}, true
	}
	defer ls.close()

	out := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		if blocked, err := lockBlocked(ls, r, h.Path); err != nil || blocked {
			continue
		}
		if commentHidden(ctx, ls, r, idx, h.Path) {
			continue
		}
		out = append(out, map[string]any{
			"path":    h.Path,
			"title":   h.Title,
			"snippet": safeSnippet(h.Snippet),
			"rank":    h.Rank,
		})
	}
	return out, true
}

// safeSnippet escapes raw note text, then converts the \x01..\x02 match
// markers into highlight tags. Escaping first keeps note HTML inert.
var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func safeSnippet(raw string) string {
	s := htmlEscaper.Replace(raw)
	s = strings.ReplaceAll(s, "\x01", "<b>")
	s = strings.ReplaceAll(s, "\x02", "</b>")
	return s
}

func searchLimit(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n <= 0 {
		return defaultSearchLimit
	}
	if n > maxSearchLimit {
		return maxSearchLimit
	}
	return n
}
