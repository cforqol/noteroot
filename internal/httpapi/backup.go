package httpapi

import (
	"net/http"

	"noteroot/internal/backup"
	"noteroot/internal/notebooks"
)

// createBackup handles POST /n/{slug}/backup — creates a git bundle of the
// vault and a VACUUM INTO snapshot of state.db in .notebook/backups/.
func (s *Server) createBackup(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}

	m, err := backup.Create(
		r.Context(),
		nb.Layout.Vault(),
		nb.Layout.StateDB(),
		nb.Layout.Backups(),
	)
	if err != nil {
		s.serverError(w, r, http.StatusInternalServerError, "backup failed", err, "notebook", nb.Manifest.Slug)
		return
	}

	s.sealBackup(nb, &m)
	if len(m.Errors) > 0 {
		s.log.Warn("backup completed with errors",
			"notebook", nb.Manifest.Slug,
			"errors", m.Errors,
		)
	}

	writeJSON(w, http.StatusOK, m)
}

// sealBackup encrypts a fresh backup of an encrypted notebook so it never
// sits (or uploads) as plaintext. A locked notebook has no key: its
// bundle then only holds ciphertext commits and is left as is. Failure
// is recorded on the manifest, like the other partial failures.
func (s *Server) sealBackup(nb *notebooks.Notebook, m *backup.Manifest) {
	key, err := encryptionKeyFor(nb)
	if key == nil {
		if err != nil {
			s.log.Debug("backup left unsealed: notebook is locked", "notebook", nb.Manifest.Slug)
		}
		return
	}
	defer key.Zero()
	if err := backup.Seal(m, nb.Layout.Backups(), *key); err != nil {
		m.Errors = append(m.Errors, "encrypt backup: "+err.Error())
		s.log.Error("backup encryption failed", "notebook", nb.Manifest.Slug, "err", err)
		return
	}
	s.log.Debug("backup sealed", "notebook", nb.Manifest.Slug)
}
