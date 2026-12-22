package httpapi

import (
	"context"
	"errors"
	"net/http"

	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

// Reconcile of the object store with the cache (#275): the pass in the vault
// package removes objects no note or trash entry refers to. It runs at start,
// after the cache is filled, and on demand.

// reconcileNotebook runs the pass for one notebook.
func (s *Server) reconcileNotebook(ctx context.Context, nb *notebooks.Notebook) (vault.ReconcileResult, error) {
	v := s.vaultForRead(ctx, nb)
	return vault.OpenTrash(v, nb.Layout.Trash()).Reconcile(s.reconcileGrace)
}

// reconcileStore runs the pass for every notebook. A notebook whose cache is
// not complete yet, or whose store cannot be reached, is skipped: it is tried
// again at the next start or on demand.
func (s *Server) reconcileStore(ctx context.Context) {
	if !s.noteRemoteEnabled() {
		return
	}
	for _, nb := range s.reg.List() {
		if ctx.Err() != nil {
			return
		}
		if !s.noteRemoteFor(nb) {
			continue
		}
		if _, err := s.reconcileNotebook(ctx, nb); err != nil {
			s.log.Warn("note storage: the reconcile did not run", "notebook", nb.Manifest.Slug, "reason", reconcileReason(err))
		}
	}
}

func reconcileReason(err error) string {
	if errors.Is(err, vault.ErrCacheIncomplete) {
		return "cache not complete"
	}
	return offsiteReason(err)
}

// reconcile handles POST /n/{slug}/storage/reconcile: it runs the pass for
// the notebook and answers with the counts, never with a key or a name.
func (s *Server) reconcile(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	if !s.noteRemoteFor(nb) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "notes are not stored in the object store"})
		return
	}
	res, err := s.reconcileNotebook(r.Context(), nb)
	if errors.Is(err, vault.ErrCacheIncomplete) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the local cache is not complete yet; try again after the start fill"})
		return
	}
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	s.log.Info("note storage: reconcile", "notebook", nb.Manifest.Slug, "referenced", res.Referenced,
		"deleted", res.Deleted, "kept", res.Kept, "recent", res.Recent, "failed", res.Failed, "request_id", requestIDFrom(r.Context()))
	writeJSON(w, http.StatusOK, map[string]int{
		"referenced": res.Referenced, "deleted": res.Deleted, "kept": res.Kept, "recent": res.Recent, "failed": res.Failed,
	})
}
