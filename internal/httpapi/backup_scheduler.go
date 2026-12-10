package httpapi

import (
	"context"
	"time"

	"noteroot/internal/backup"
)

// startBackupScheduler launches a background goroutine that runs a backup
// of every notebook at the configured interval. Returns a no-op if
// BackupSchedule is empty or "0". Mirrors startGC in structure.
func (s *Server) startBackupScheduler() (stop func()) {
	if s.cfg.BackupSchedule == "" || s.cfg.BackupSchedule == "0" {
		return func() {}
	}
	d, err := time.ParseDuration(s.cfg.BackupSchedule)
	if err != nil || d <= 0 {
		s.log.Warn("backup scheduler: bad schedule, disabled", "schedule", s.cfg.BackupSchedule)
		return func() {}
	}

	done := make(chan struct{})
	go func() {
		t := time.NewTicker(d)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				s.runBackupSweep()
			case <-done:
				return
			}
		}
	}()
	s.log.Info("backup scheduler started", "interval", d)
	return func() { close(done) }
}

// runBackupSweep runs backup.Create for every notebook and, when S3 is
// configured, ships each saved backup offsite (see shipOffsite), verified
// and pruned to the retention. A failed shipment is logged and reported on
// the offsite status; it never fails the local backup.
func (s *Server) runBackupSweep() {
	ctx := context.Background()

	signer := s.backupSigner()
	defer signer.Zero()
	s.warnUnsigned(signer)

	var remote *offsiteBackend // opened for the first backup that is shipped
	for _, nb := range s.reg.List() {
		slug := nb.Manifest.Slug
		m, err := backup.Create(ctx, nb.Layout.Vault(), nb.Layout.StateDB(), nb.Layout.Backups())
		if err != nil {
			s.log.Error("backup sweep: create failed", "notebook", slug, "err", err)
			continue
		}
		manifestPath := s.finishBackup(nb, &m, signer)
		if len(m.Errors) > 0 {
			for _, e := range m.Errors {
				s.log.Error("backup sweep: partial error", "notebook", slug, "warn", e)
			}
		}
		s.log.Info("backup sweep: created", "notebook", slug, "bundle", m.BundlePath)
		if s.cfg.S3Enabled() {
			if remote == nil {
				remote = s.openOffsite(ctx)
			}
			s.shipOffsite(ctx, remote, nb, m, manifestPath)
		}
	}
}
