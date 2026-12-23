package httpapi

import (
	"net/http"
	"strconv"

	"noteroot/internal/index"
)

const (
	defaultDupGroups = 50
	maxDupGroups     = 200
	maxDupDistance   = 16
	// dupMembers caps the notes listed per group; "size" carries the real count.
	dupMembers = 20
)

type dupNote struct {
	Path     string `json:"path"`
	Title    string `json:"title"`
	Distance int    `json:"distance"`
}

type dupGroup struct {
	Size  int       `json:"size"`
	Notes []dupNote `json:"notes"`
}

// listDuplicates serves GET /n/{slug}/duplicates: groups of near-duplicate
// notes from the SimHash fingerprints in the index (#262, docs/architecture.md
// section 7). It only reports; nothing is merged or written. Query:
// distance (0..16, default index.NearDistance) and limit (1..200 groups,
// default 50). While the first index build runs it answers 202 with the
// build's progress, like the tags endpoint.
func (s *Server) listDuplicates(w http.ResponseWriter, r *http.Request) {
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
	distance, ok1 := intParam(r, "distance", index.NearDistance, 0, maxDupDistance)
	limit, ok2 := intParam(r, "limit", defaultDupGroups, 1, maxDupGroups)
	if !ok1 || !ok2 {
		s.log.WarnContext(ctx, "duplicates: bad parameter", "notebook", slug)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad distance or limit"})
		return
	}
	v, _ := s.vaultFor(ctx, slug)
	h, err := s.idxc.open(ctx, nb)
	if err != nil {
		s.log.ErrorContext(ctx, "duplicates: index open failed", "notebook", slug, "err", err)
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
		s.log.ErrorContext(ctx, "duplicates: index refresh failed", "notebook", slug, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "index update failed"})
		return
	}
	if st.Building {
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusAccepted, map[string]any{"building": true, "indexed": st.Indexed, "total": st.Total})
		return
	}
	groups, err := h.Index().NearDuplicates(ctx, distance, limit, dupMembers)
	if err != nil {
		s.log.ErrorContext(ctx, "duplicates: index query failed", "notebook", slug, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "index unavailable"})
		return
	}
	hider := s.lazyReadHider(r, nb, v)
	defer hider.close()
	out := make([]dupGroup, 0, len(groups))
	for _, g := range groups {
		dg := dupGroup{Size: g.Size, Notes: make([]dupNote, 0, len(g.Members))}
		for _, m := range g.Members {
			if hider.hide(m.Path) { // behind a closed lock, or a comment of a locked note (#363, SEC-17)
				continue
			}
			dg.Notes = append(dg.Notes, dupNote{Path: m.Path, Title: m.Title, Distance: m.Distance})
		}
		if len(dg.Notes) < 2 {
			continue // a group needs two notes to be one
		}
		out = append(out, dg)
	}
	s.log.DebugContext(ctx, "duplicates served from index", "notebook", slug, "distance", distance, "groups", len(out))
	writeJSON(w, http.StatusOK, map[string]any{"distance": distance, "groups": out})
}

// intParam reads an optional integer query parameter within [lo, hi].
func intParam(r *http.Request, name string, def, lo, hi int) (int, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return 0, false
	}
	return n, true
}
