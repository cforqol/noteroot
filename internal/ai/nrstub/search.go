package nrstub

import (
	"net/http"
	"sort"
	"strings"
)

// Queries lists, in order, the q values GET search received.
func (s *Stub) Queries() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.queries...)
}

// search imitates noteroot's lexical search closely enough for the sidecar: q is
// an FTS5 expression of quoted terms joined by OR (an unbalanced quote answers
// 400 like the real MATCH), a note matches when it contains any term, more
// distinct terms rank higher, and notes behind a content lock are dropped.
func (s *Stub) search(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate(w, r, "search") {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	s.queries = append(s.queries, q)
	if q == "" || strings.Count(q, `"`)%2 != 0 {
		write(w, http.StatusBadRequest, map[string]string{"error": "bad query"})
		return
	}
	var terms []string
	for i, part := range strings.Split(q, `"`) {
		if i%2 == 1 && part != "" {
			terms = append(terms, strings.ToLower(part))
		}
	}
	if len(terms) == 0 {
		terms = strings.Fields(strings.ToLower(q))
	}
	type hit struct {
		path string
		n    int
	}
	var hits []hit
	for p, f := range s.files {
		if _, locked := s.covered(p); locked {
			continue
		}
		body := strings.ToLower(f.body)
		n := 0
		for _, t := range terms {
			if strings.Contains(body, t) {
				n++
			}
		}
		if n > 0 {
			hits = append(hits, hit{p, n})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].n != hits[j].n {
			return hits[i].n > hits[j].n
		}
		return hits[i].path < hits[j].path
	})
	out := make([]map[string]any, 0, len(hits))
	for i, h := range hits {
		out = append(out, map[string]any{"path": h.path, "title": h.path, "snippet": "", "rank": -float64(h.n) + float64(i)/1000})
	}
	write(w, http.StatusOK, map[string]any{"query": q, "hits": out})
}
