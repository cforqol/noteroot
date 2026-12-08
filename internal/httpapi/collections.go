package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"noteroot/internal/collections"
	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
)

const maxCollectionBody = 8 << 10

// collectionsNB resolves the notebook of a collections request. A locked
// encrypted notebook answers 423 for every route: the names and queries
// are sealed, and evaluating would read note content.
func (s *Server) collectionsNB(w http.ResponseWriter, r *http.Request) (*notebooks.Notebook, string, bool) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return nil, "", false
	}
	if nb.Manifest.Encrypted() && !s.reg.Unlocked(slug) {
		writeEncryptionLocked(w)
		return nil, "", false
	}
	return nb, slug, true
}

// collectionError maps a collections error to a response. Nothing the user
// typed is echoed or logged.
func (s *Server) collectionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, collections.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a collection needs a name of up to 80 characters and a query of up to 500, without control characters"})
	case errors.Is(err, collections.ErrNameTaken):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a collection with that name already exists"})
	case errors.Is(err, collections.ErrTooMany):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "too many collections in this notebook"})
	case errors.Is(err, collections.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such collection"})
	case errors.Is(err, crypt.ErrLocked):
		writeEncryptionLocked(w)
	default:
		// A corrupt or newer file, or a disk error: never an empty list,
		// and the user's text is not part of the logged error.
		s.log.Error("collections unavailable", "err", err, "notebook", r.PathValue("slug"),
			"request_id", requestIDFrom(r.Context()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "collections unavailable"})
	}
}

func decodeCollectionBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxCollectionBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad JSON"})
		return false
	}
	return true
}

// listCollections handles GET /n/{slug}/collections.
//
// Response (200): {"collections": [{"id": "…", "name": "…", "query": "…"}]}
func (s *Server) listCollections(w http.ResponseWriter, r *http.Request) {
	nb, slug, ok := s.collectionsNB(w, r)
	if !ok {
		return
	}
	list, err := collections.List(nb.Layout.Collections(), nb.Layout.Vault())
	if err != nil {
		s.collectionError(w, r, err)
		return
	}
	s.log.Debug("collections listed", "notebook", slug, "count", len(list),
		"request_id", requestIDFrom(r.Context()))
	writeJSON(w, http.StatusOK, map[string]any{"collections": list})
}

// createCollection handles POST /n/{slug}/collections.
//
// Request: {"name": "Reading", "query": "tag:read"}. Response (201): the
// collection with its new id; 409 for a name already used.
func (s *Server) createCollection(w http.ResponseWriter, r *http.Request) {
	nb, slug, ok := s.collectionsNB(w, r)
	if !ok {
		return
	}
	var req struct {
		Name  string `json:"name"`
		Query string `json:"query"`
	}
	if !decodeCollectionBody(w, r, &req) {
		return
	}
	c, err := collections.Create(nb.Layout.Collections(), nb.Layout.Vault(), req.Name, req.Query)
	if err != nil {
		s.collectionError(w, r, err)
		return
	}
	s.log.Info("collection created", "notebook", slug, "id", c.ID,
		"request_id", requestIDFrom(r.Context()))
	writeJSON(w, http.StatusCreated, c)
}

// updateCollection handles PATCH /n/{slug}/collections/{id}: rename and/or
// replace the query; a field left out stays as it is.
func (s *Server) updateCollection(w http.ResponseWriter, r *http.Request) {
	nb, slug, ok := s.collectionsNB(w, r)
	if !ok {
		return
	}
	var req struct {
		Name  *string `json:"name"`
		Query *string `json:"query"`
	}
	if !decodeCollectionBody(w, r, &req) {
		return
	}
	c, err := collections.Update(nb.Layout.Collections(), nb.Layout.Vault(), r.PathValue("id"), req.Name, req.Query)
	if err != nil {
		s.collectionError(w, r, err)
		return
	}
	s.log.Info("collection updated", "notebook", slug, "id", c.ID,
		"renamed", req.Name != nil, "query_changed", req.Query != nil,
		"request_id", requestIDFrom(r.Context()))
	writeJSON(w, http.StatusOK, c)
}

// deleteCollection handles DELETE /n/{slug}/collections/{id}. The notes the
// collection matched are untouched.
func (s *Server) deleteCollection(w http.ResponseWriter, r *http.Request) {
	nb, slug, ok := s.collectionsNB(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := collections.Delete(nb.Layout.Collections(), nb.Layout.Vault(), id); err != nil {
		s.collectionError(w, r, err)
		return
	}
	s.log.Info("collection deleted", "notebook", slug, "id", id,
		"request_id", requestIDFrom(r.Context()))
	w.WriteHeader(http.StatusNoContent)
}

// collectionNotes handles GET /n/{slug}/collections/{id}/notes[?limit=N]:
// the notes matching the collection's query, exactly as the search
// endpoint answers that query with the same limit.
//
// Response (200): {"collection": {…}, "query": "…", "hits": [{path, title, snippet, rank}]}
func (s *Server) collectionNotes(w http.ResponseWriter, r *http.Request) {
	nb, slug, ok := s.collectionsNB(w, r)
	if !ok {
		return
	}
	c, err := collections.Get(nb.Layout.Collections(), nb.Layout.Vault(), r.PathValue("id"))
	if err != nil {
		s.collectionError(w, r, err)
		return
	}
	hits, ok := s.runSearch(w, r, nb, slug, c.Query, searchLimit(r))
	if !ok {
		return
	}
	s.log.Info("collection evaluated", "notebook", slug, "id", c.ID, "hits", len(hits),
		"request_id", requestIDFrom(r.Context()))
	writeJSON(w, http.StatusOK, map[string]any{"collection": c, "query": c.Query, "hits": hits})
}
