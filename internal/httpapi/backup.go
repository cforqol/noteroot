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

	signer := s.backupSigner()
	defer signer.Zero()
	s.warnUnsigned(signer)
	s.finishBackup(nb, &m, signer)
	if len(m.Errors) > 0 {
		s.log.Warn("backup completed with errors",
			"notebook", nb.Manifest.Slug,
			"errors", m.Errors,
		)
	}

	writeJSON(w, http.StatusOK, m)
}

// backupSigner returns a signer for the dedicated backup signing key, or nil
// when none is configured (backups then run unsigned). The caller zeroes it
// when done. A key that cannot be used is logged without its value and
// treated as not configured: a backup is never refused for want of a
// signature.
func (s *Server) backupSigner() *backup.Signer {
	if s.cfg.BackupSigningKey == "" {
		return nil
	}
	signer, err := backup.NewSigner([]byte(s.cfg.BackupSigningKey))
	if err != nil {
		s.log.Error("backup signing key unusable, manifests are not signed", "err", err)
		return nil
	}
	return signer
}

// warnUnsigned logs, once per backup run, that manifests are written without
// a signature because no backup signing key is available.
func (s *Server) warnUnsigned(signer *backup.Signer) {
	if signer == nil {
		s.log.Warn("backup manifest not signed: no backup signing key configured (NOTEROOT_BACKUP_SIGNING_KEY)")
	}
}

// finishBackup seals a fresh backup of an encrypted notebook, signs its
// manifest when signer is set and then saves it, so the recorded hashes (and
// the signature over them) describe the files as they stay on disk. A
// manifest that cannot be written is recorded like the other partial
// failures: the backup itself is still good, only a restore drill cannot
// check it.
func (s *Server) finishBackup(nb *notebooks.Notebook, m *backup.Manifest, signer *backup.Signer) (manifestPath string) {
	s.sealBackup(nb, m)
	signer.Sign(m)
	p, err := backup.SaveManifest(nb.Layout.Backups(), *m)
	if err != nil {
		m.Errors = append(m.Errors, "save manifest: "+err.Error())
		s.log.Error("backup manifest not saved", "notebook", nb.Manifest.Slug, "err", err)
		return ""
	}
	s.log.Debug("backup manifest saved", "notebook", nb.Manifest.Slug, "signed", m.HMAC != "", "key_id", m.KeyID)
	return p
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
