package httpapi

import (
	"net/http"
	"slices"
)

// listTags serves GET /n/{slug}/tags: every frontmatter tag in the
// notebook with the notes carrying it, as {"tags": {"tag": ["a.md"]}}.
// The answer comes from the search index (doc_tags), refreshed with the
// same throttle as note open, instead of re-reading and re-parsing every
// note per request (#138). While the first build of a large vault is
// still running it answers 202 with the build's progress (#222).
func (s *Server) listTags(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	if nb.Manifest.Encrypted() && !s.reg.Unlocked(slug) {
		// Same as the old scan, which stopped at the first locked read:
		// a locked notebook has no readable tags.
		writeJSON(w, http.StatusOK, map[string]any{"tags": map[string][]string{}})
		return
	}
	ctx := r.Context()
	v, _ := s.vaultFor(ctx, slug)
	h, err := s.idxc.open(ctx, nb)
	if err != nil {
		s.log.ErrorContext(ctx, "tags: index open failed", "notebook", slug, "err", err)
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
		s.log.ErrorContext(ctx, "tags: index refresh failed", "notebook", slug, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "index update failed"})
		return
	}
	if st.Building {
		// Never a partial list presented as complete (#222): the client
		// polls until this answers 200.
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusAccepted, map[string]any{"building": true, "indexed": st.Indexed, "total": st.Total})
		return
	}
	tags, err := h.Index().Tags(ctx)
	if err != nil {
		s.log.ErrorContext(ctx, "tags: index query failed", "notebook", slug, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "index unavailable"})
		return
	}
	hider := s.lazyReadHider(r, nb, v)
	defer hider.close()
	for tag, paths := range tags {
		paths = slices.DeleteFunc(paths, hider.hide) // behind a closed lock, or a comment of a locked note (#363, SEC-17)
		if len(paths) == 0 {
			delete(tags, tag)
			continue
		}
		tags[tag] = paths
	}
	s.log.DebugContext(ctx, "tags served from index", "notebook", slug, "tags", len(tags))
	writeJSON(w, http.StatusOK, map[string]any{"tags": tags})
}
