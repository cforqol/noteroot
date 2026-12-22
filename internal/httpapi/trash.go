package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"

	"noteroot/internal/frontmatter"
	"noteroot/internal/git"
	"noteroot/internal/index"
	"noteroot/internal/lock"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

func (s *Server) deleteNote(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	rel := r.URL.Query().Get("path")
	if rel == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path"})
		return
	}
	if !s.lockGuard(w, r, slug, rel) || !s.commentGuard(w, r, slug, s.vaultForRead(r.Context(), nb), rel) {
		return
	}
	if r.Header.Get("If-Match") == "" {
		writeJSON(w, http.StatusPreconditionRequired, map[string]string{"error": "If-Match required"})
		return
	}
	v, err := s.vaultForWrite(r.Context(), nb)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	base, currentSha, ok := s.preconditions(w, v, r, rel)
	if !ok {
		return
	}

	actor, _ := r.Context().Value(keyUser).(string)
	tr := vault.OpenTrash(v, nb.Layout.Trash())
	entries, err := tr.Put(rel, vault.WriteOpts{BaseSha: base, Actor: actor})
	if err != nil {
		if errors.Is(err, vault.ErrConflict) {
			writeJSON(w, http.StatusPreconditionFailed, map[string]string{
				"error": "precondition failed", "currentSha": currentSha,
			})
			return
		}
		s.vaultError(w, r, err)
		return
	}

	s.reindex(r.Context(), nb, v)
	s.markGitDirty(nb, git.Op{Action: "delete", Path: rel, Actor: actor})
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	s.emit(r, nb, "note.delete", rel, map[string]any{"trashed": names})
	writeJSON(w, http.StatusOK, map[string]any{"trashed": names})
}

func (s *Server) listTrash(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	// Trash is notebook-wide, so a notebook lock hides it. Per-folder or
	// per-note locks do not: trash lists original paths, not contents.
	if !s.lockGuard(w, r, slug, "") {
		return
	}
	tr, err := s.trashForRead(r.Context(), nb)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	entries, err := tr.List()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "trash unreadable"})
		return
	}
	days := nb.Manifest.RetentionDays()
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		m := map[string]any{
			"name": e.Name, "origPath": e.OrigPath, "actor": e.Actor,
			"sha": e.Sha, "size": e.Size, "deletedAt": e.DeletedAt.Unix(),
		}
		// Only dated when the notebook actually sweeps; "never" leaves
		// the field out rather than inventing a deadline.
		if days != notebooks.RetentionNever {
			m["expiresAt"] = e.DeletedAt.AddDate(0, 0, days).Unix()
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries":       out,
		"retentionDays": days,
	})
}

// putTrashSettings sets the notebook's trash retention in days, or 0 to
// keep trashed notes until somebody removes them. Shortening retention
// sweeps straight away, so the setting and what the trash holds never
// disagree while the server stays up.
func (s *Server) putTrashSettings(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if _, ok := s.reg.Get(slug); !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	var body struct {
		RetentionDays *int `json:"retentionDays"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.RetentionDays == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing retentionDays"})
		return
	}
	nb, err := s.reg.SetTrashRetention(slug, *body.RetentionDays)
	if err != nil {
		switch {
		case errors.Is(err, notebooks.ErrBadRetention):
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("retentionDays must be between 0 and %d", notebooks.MaxTrashRetentionDays),
			})
		case errors.Is(err, notebooks.ErrNoNotebook):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		default:
			s.log.Error("trash retention save failed", "notebook", slug, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save the setting"})
		}
		return
	}
	days := nb.Manifest.RetentionDays()
	purged := s.purgeNotebookTrash(r.Context(), nb)
	s.emit(r, nb, "trash.settings", "", map[string]any{"retentionDays": days, "purged": purged})
	writeJSON(w, http.StatusOK, map[string]any{"retentionDays": days, "purged": purged})
}

// purgeTrashNow runs the retention sweep on demand; ?all=1 empties the
// trash outright.
func (s *Server) purgeTrashNow(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	all := r.URL.Query().Get("all") == "1"
	var (
		n   int
		err error
	)
	if all {
		// emptying the trash destroys notes of every place: no lock may be shut
		if !s.lockGuardTree(w, r, r.PathValue("slug"), "") {
			return
		}
		v, verr := s.vaultForWrite(r.Context(), nb)
		if verr != nil {
			s.vaultError(w, r, verr)
			return
		}
		n, err = vault.OpenTrash(v, nb.Layout.Trash()).Empty()
		if err != nil {
			if isStorageError(err) {
				s.vaultError(w, r, err)
				return
			}
			s.log.Error("trash empty failed", "notebook", nb.Manifest.Slug, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not empty the trash"})
			return
		}
	} else {
		n = s.purgeNotebookTrash(r.Context(), nb)
	}
	s.emit(r, nb, "trash.purge", "", map[string]any{"purged": n, "all": all})
	writeJSON(w, http.StatusOK, map[string]any{"purged": n})
}

// deleteTrashEntry removes one trashed note for good.
func (s *Server) deleteTrashEntry(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing name"})
		return
	}
	slug := r.PathValue("slug")
	if !s.lockGuard(w, r, slug, "") {
		return
	}
	dv, err := s.vaultForWrite(r.Context(), nb)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	tr := vault.OpenTrash(dv, nb.Layout.Trash())
	// the entry is destroyed from the place it came from: the locks of that
	// place stay in force, as for a restore
	if e, _, rerr := tr.Read(name); rerr == nil && !s.lockGuard(w, r, slug, e.OrigPath) {
		return
	}
	if err := tr.Delete(name); err != nil {
		if errors.Is(err, vault.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such trash entry"})
			return
		}
		if isStorageError(err) {
			s.vaultError(w, r, err)
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.emit(r, nb, "trash.delete", "", map[string]any{"name": name})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": name})
}

func (s *Server) restoreTrash(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing name"})
		return
	}
	if !s.lockGuard(w, r, slug, "") {
		return
	}
	// the note goes back to where it came from: a write into that place
	if tr, terr := s.trashForRead(r.Context(), nb); terr == nil {
		if e, _, rerr := tr.Read(name); rerr == nil && !s.lockGuard(w, r, slug, e.OrigPath) {
			return
		}
	}
	v, err := s.vaultForWrite(r.Context(), nb)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	rel, err := vault.OpenTrash(v, nb.Layout.Trash()).Restore(name)
	if err != nil {
		switch {
		case isStorageError(err):
			s.vaultError(w, r, err)
		case errors.Is(err, vault.ErrNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such trash entry"})
		case errors.Is(err, vault.ErrOccupied):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "target occupied"})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		}
		return
	}
	s.reindex(r.Context(), nb, v)
	actor, _ := r.Context().Value(keyUser).(string)
	s.markGitDirty(nb, git.Op{Action: "restore", Path: rel, Actor: actor})
	s.emit(r, nb, "note.restore", rel, nil)
	writeJSON(w, http.StatusOK, map[string]string{"path": rel})
}

// trashedNote renders one trashed note for preview, without restoring
// it. A trashed note is outside the notebook, so its wikilinks are not
// resolved: they render as dead spans.
func (s *Server) trashedNote(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing name"})
		return
	}
	if !s.lockGuard(w, r, r.PathValue("slug"), "") {
		return
	}
	tr, err := s.trashForRead(r.Context(), nb)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	e, src, err := tr.Read(name)
	if err != nil {
		if errors.Is(err, vault.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such trash entry"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid trash name"})
		return
	}
	// The entry is read to learn where the note came from; its content stays
	// behind the lock of that place, and a trashed comment (#363) behind any
	// lock this request has not opened, as no link into the trash is left to
	// tell which note it belonged to.
	if !s.lockGuard(w, r, r.PathValue("slug"), e.OrigPath) {
		return
	}
	if s.trashedCommentHidden(r, nb, e.OrigPath) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such trash entry"})
		return
	}
	doc := frontmatter.Parse(src)
	resp := map[string]any{
		"name": e.Name, "origPath": e.OrigPath, "actor": e.Actor, "title": doc.Title,
		"size": len(src), "deletedAt": e.DeletedAt.Unix(),
	}
	if days := nb.Manifest.RetentionDays(); days != notebooks.RetentionNever {
		resp["expiresAt"] = e.DeletedAt.AddDate(0, 0, days).Unix()
	}
	if out, rerr := renderNote(doc.Body, nil); rerr == nil {
		resp["html"] = string(out)
	} else {
		resp["html"] = "<pre>" + html.EscapeString(string(doc.Body)) + "</pre>"
		resp["renderError"] = rerr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

// trashedCommentHidden reports whether the trashed note that came from
// origPath is a comment note and the request has not opened every content lock
// of the notebook. The index drops a trashed note's links, so the notes that
// linked to it cannot be asked; any unopened lock hides it. An unreadable lock
// state hides it too.
func (s *Server) trashedCommentHidden(r *http.Request, nb *notebooks.Notebook, origPath string) bool {
	if !index.IsCommentPath(origPath) {
		return false
	}
	ls, ok := s.openLockState(r, nb.Manifest.Slug)
	if !ok {
		return true
	}
	defer ls.close()
	configs, err := ls.db.LockConfigs(ls.ctx)
	if err != nil {
		return true
	}
	for _, c := range configs {
		if !lock.Covers(ls.sessions, c.Path) {
			return true
		}
	}
	return false
}

// restoreTrashFolder restores every trashed note that came from one
// folder (?path=), or the whole trash (?all=1), recreating folders as
// needed. Notes whose place is taken stay in the trash and come back in
// "skipped". Session surface only, like the folder routes: a bulk
// operation over a subtree has no path-scoped token equivalent.
func (s *Server) restoreTrashFolder(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	folder, ok := trashFolderParam(w, r)
	if !ok {
		return
	}
	// notes come back to their old places, inside any lock below the folder
	// (the whole notebook for all=1)
	if !s.lockGuardTree(w, r, r.PathValue("slug"), folder) {
		return
	}
	v, err := s.vaultForWrite(r.Context(), nb)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	restored, skipped, err := vault.OpenTrash(v, nb.Layout.Trash()).RestoreUnder(folder)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	if len(restored) > 0 {
		s.reindex(r.Context(), nb, v)
		actor, _ := r.Context().Value(keyUser).(string)
		s.markGitDirty(nb, git.Op{Action: "restore", Path: folderLabel(folder), Actor: actor})
		for _, p := range restored {
			s.emit(r, nb, "note.restore", p, nil)
		}
	}
	type skip struct {
		Name     string `json:"name"`
		OrigPath string `json:"origPath"`
		Error    string `json:"error"`
	}
	out := make([]skip, 0, len(skipped))
	for _, sk := range skipped {
		out = append(out, skip{sk.Name, sk.OrigPath, publicError(sk.Err)})
	}
	if restored == nil {
		restored = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"restored": restored, "skipped": out})
}

// deleteTrashFolder deletes, for good, every trashed note that came
// from one folder (?path=). Emptying the whole trash is POST
// /trash/purge?all=1.
func (s *Server) deleteTrashFolder(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	folder := r.URL.Query().Get("path")
	if folder == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path"})
		return
	}
	if !s.lockGuardTree(w, r, r.PathValue("slug"), folder) {
		return
	}
	dv, err := s.vaultForWrite(r.Context(), nb)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	n, err := vault.OpenTrash(dv, nb.Layout.Trash()).DeleteUnder(folder)
	if err != nil && (n == 0 || isStorageError(err)) {
		// Entries remain in the store: the client must not read a 200.
		s.vaultError(w, r, err)
		return
	}
	if err != nil {
		s.log.Warn("trash folder delete incomplete", "notebook", nb.Manifest.Slug, "err", err)
	}
	s.emit(r, nb, "trash.delete", folder, map[string]any{"purged": n})
	writeJSON(w, http.StatusOK, map[string]any{"purged": n})
}

// trashFolderParam reads ?path= (one folder) or ?all=1 (everything,
// returned as ""). Refusing an absent path keeps a dropped parameter
// from turning into "restore the whole trash".
func trashFolderParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	q := r.URL.Query()
	if folder := q.Get("path"); folder != "" {
		return folder, true
	}
	if q.Get("all") == "1" {
		return "", true
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path (or all=1)"})
	return "", false
}

func folderLabel(folder string) string {
	if folder == "" {
		return "(trash)"
	}
	return folder + "/"
}

// reindex refreshes search after a mutation. Index failure only degrades
// search freshness — the mutation already succeeded.
func (s *Server) reindex(ctx context.Context, nb *notebooks.Notebook, v *vault.Vault) {
	h, err := s.idxc.open(ctx, nb)
	if err != nil {
		s.log.Warn("index open failed", "notebook", nb.Manifest.Slug, "err", err)
		return
	}
	defer func() {
		if err := h.Close(); err != nil {
			s.log.Warn("index close failed", "notebook", nb.Manifest.Slug, "err", err)
		}
	}()
	if err := h.Refresh(ctx, v, refreshForce); err != nil {
		s.log.Error("index update failed", "notebook", nb.Manifest.Slug, "err", err)
	}
}
