package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"noteroot/internal/git"
	"noteroot/internal/notebooks"
	"noteroot/internal/objstore"
)

// Notebook CRUD. Create/Rename/Delete are session-surface only (no
// bearer scope exists for them) and go through mutating(), so they
// carry CSRF protection. Delete archives rather than erases: the
// directory moves under notebooks/.archive/, which Registry.Open skips.

func (s *Server) createNotebook(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	// A slug that was renamed or deleted may still have objects in the store
	// that could not be removed then; they go before the slug is used again.
	if _, exists := s.reg.Get(body.Slug); !exists && notebooks.ValidSlug(body.Slug) {
		if err := s.runStoreCleanup(r.Context()); err != nil {
			s.notebookStoreError(w, r, "create", body.Slug, err)
			return
		}
	}
	if err := s.storePrefixFree(r.Context(), body.Slug); err != nil {
		s.notebookStoreError(w, r, "create", body.Slug, err)
		return
	}
	nb, err := s.reg.Create(body.Slug, body.Name)
	if err != nil {
		s.notebookError(w, "create", body.Slug, err)
		return
	}
	slug := nb.Manifest.Slug
	// Best-effort: a vault without a repo only loses autocommit history,
	// never writes. The Flusher degrades quietly either way.
	if err := git.Init(r.Context(), nb.Layout.Vault()); err != nil {
		s.log.Warn("git init failed", "notebook", slug, "err", err)
	}
	if err := s.plug.Ensure(slug, nb.Layout, s.plat.Bus(slug)); err != nil {
		s.log.Error("plugin load failed", "notebook", slug, "err", err)
	}
	if err := s.integ.Ensure(slug, nb.Layout, s.plat.Bus(slug)); err != nil {
		s.log.Error("integration load failed", "notebook", slug, "err", err)
	}
	writeJSON(w, http.StatusCreated, notebookJSON(nb))
}

func (s *Server) renameNotebook(w http.ResponseWriter, r *http.Request) {
	oldSlug := r.PathValue("slug")
	var body struct {
		Slug string `json:"slug"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if _, ok := s.reg.Get(oldSlug); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	// The history ship must not run while the notebook changes slug (#283):
	// a ship in flight finishes before the objects are copied, and the last
	// commit made by the flush below is shipped under the new slug.
	release, ok := s.holdGitShip(w, r)
	if !ok {
		return
	}
	defer release()
	// With the object store opt-in the notebook's objects follow its slug
	// (#279): copied first, so a store failure changes nothing.
	var mv *objstore.Move
	if body.Slug != oldSlug && notebooks.ValidSlug(body.Slug) {
		if _, taken := s.reg.Get(body.Slug); !taken {
			var err error
			if mv, err = s.startNotebookMove(r.Context(), oldSlug, renamedPrefix(body.Slug), false); err != nil {
				s.notebookStoreError(w, r, "rename", oldSlug, err)
				return
			}
		}
	}
	// Flush and drop the old runtime while its directory still exists,
	// so pending autocommits land in the right place.
	s.dropNotebookRuntime(oldSlug)
	nb, err := s.reg.Rename(oldSlug, body.Slug)
	if err != nil {
		s.abortNotebookMove(r.Context(), mv, "rename", oldSlug)
		// The notebook is still on disk under the old slug (rename
		// rolled back or never happened); restore the runtime.
		if old, ok := s.reg.Get(oldSlug); ok {
			s.ensureRuntime(old)
		}
		s.notebookError(w, "rename", oldSlug, err)
		return
	}
	if nb.Manifest.Slug != oldSlug {
		s.ensureRuntime(nb)
		if s.gitShipFor(nb.Manifest.Slug) {
			s.forgetGitShip(oldSlug)
			s.kickGitShip(nb.Manifest.Slug)
		}
	}
	s.finishNotebookMove(r.Context(), mv, "rename", oldSlug)
	writeJSON(w, http.StatusOK, notebookJSON(nb))
}

func (s *Server) deleteNotebook(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	doomed, found := s.reg.Get(slug)
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	doomedID := doomed.Manifest.ID
	release, ok := s.holdGitShip(w, r)
	if !ok {
		return
	}
	defer release()
	// With the object store opt-in the notebook's objects move under the
	// archive prefix first (#280): a store failure keeps the notebook.
	stamp := time.Now().Unix()
	mv, err := s.startNotebookMove(r.Context(), slug, archivedPrefix(slug, stamp), true)
	if err != nil {
		s.notebookStoreError(w, r, "delete", slug, err)
		return
	}
	s.dropNotebookRuntime(slug)
	archived, err := s.reg.DeleteAt(slug, stamp)
	if err != nil {
		s.abortNotebookMove(r.Context(), mv, "delete", slug)
		if nb0, ok0 := s.reg.Get(slug); ok0 {
			s.ensureRuntime(nb0)
		}
		s.notebookError(w, "delete", slug, err)
		return
	}
	s.finishNotebookMove(r.Context(), mv, "delete", slug)
	s.pruneBooks(doomedID)
	writeJSON(w, http.StatusOK, map[string]string{
		"deleted":  slug,
		"archived": archived,
	})
}

// holdGitShip takes the history ship's run lock for a notebook rename or
// delete (#283), so that no ship is in flight while its objects move. It
// answers 503 and returns false when the request ends before the lock is free.
//
// With the offsite backup on it also waits for a backup shipment (and an
// offsite drill) to finish and keeps the next one out until the move is done:
// a shipment must not write objects under a prefix that is being moved.
func (s *Server) holdGitShip(w http.ResponseWriter, r *http.Request) (func(), bool) {
	busy := func() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the notebook is busy, try again"})
	}
	var releases []func()
	if s.gitShipEnabled() {
		if err := s.gitShip.acquire(r.Context()); err != nil {
			busy()
			return nil, false
		}
		releases = append(releases, s.gitShip.release)
	}
	if s.cfg.S3Enabled() {
		if err := s.offsite.acquire(r.Context()); err != nil {
			for _, rel := range releases {
				rel()
			}
			busy()
			return nil, false
		}
		releases = append(releases, s.offsite.release)
	}
	return func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}, true
}

// dropNotebookRuntime closes everything the server holds for a
// notebook that is about to be renamed or deleted: the git flusher
// (after flushing) and the plugin/integration runtimes and bus.
func (s *Server) dropNotebookRuntime(slug string) {
	s.gitMu.Lock()
	if f := s.git[slug]; f != nil {
		if err := f.Close(); err != nil {
			s.log.Warn("git flush failed", "notebook", slug, "err", err)
		}
		delete(s.git, slug)
	}
	s.gitMu.Unlock()
	s.plug.Remove(slug)
	s.integ.Remove(slug)
	s.plat.Drop(slug)
	s.idxc.drop(slug)
}

// ensureRuntime loads extensions for a freshly created or renamed
// notebook. Failures degrade; they never fail the HTTP call.
func (s *Server) ensureRuntime(nb *notebooks.Notebook) {
	slug := nb.Manifest.Slug
	if err := s.plug.Ensure(slug, nb.Layout, s.plat.Bus(slug)); err != nil {
		s.log.Error("plugin load failed", "notebook", slug, "err", err)
	}
	if err := s.integ.Ensure(slug, nb.Layout, s.plat.Bus(slug)); err != nil {
		s.log.Error("integration load failed", "notebook", slug, "err", err)
	}
}

func (s *Server) notebookError(w http.ResponseWriter, op, slug string, err error) {
	switch {
	case errors.Is(err, notebooks.ErrBadSlug):
		writeJSON(w, http.StatusBadRequest,
			map[string]string{"error": "slug must be lowercase letters, digits and dashes"})
	case errors.Is(err, notebooks.ErrSlugExists):
		writeJSON(w, http.StatusConflict,
			map[string]string{"error": "a notebook with that slug already exists"})
	case errors.Is(err, notebooks.ErrNoNotebook):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
	default:
		s.log.Error("notebook "+op+" failed", "notebook", slug, "err", err)
		writeJSON(w, http.StatusInternalServerError,
			map[string]string{"error": "could not " + op + " the notebook"})
	}
}

// notebookStoreError answers a failed object store step of a notebook
// operation: a name taken in the store is a conflict, anything else is the
// usual typed storage answer (503, 504, 502 or the refusal).
func (s *Server) notebookStoreError(w http.ResponseWriter, r *http.Request, op, slug string, err error) {
	if errors.Is(err, objstore.ErrTargetNotEmpty) {
		writeJSON(w, http.StatusConflict,
			map[string]string{"error": "the object store already holds data under that name"})
		return
	}
	s.log.Warn("notebook "+op+" refused by the object store", "notebook", slug,
		"reason", offsiteReason(err), "request_id", requestIDFrom(r.Context()))
	s.vaultError(w, r, err)
}

func notebookJSON(nb *notebooks.Notebook) map[string]string {
	return map[string]string{
		"slug":    nb.Manifest.Slug,
		"name":    nb.Manifest.Name,
		"profile": nb.Manifest.Profile,
	}
}
