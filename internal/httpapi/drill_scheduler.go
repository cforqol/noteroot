package httpapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"noteroot/internal/backup"
	"noteroot/internal/notebooks"
	"noteroot/internal/objstore"
)

// Restore drill statuses. "pass" and "fail" come from backup.Drill; the
// rest say why no drill ran, so a missing backup or a locked notebook is
// never mistaken for a pass.
const (
	drillPass     = "pass"
	drillFail     = "fail"
	drillSkipped  = "skipped"
	drillNoBackup = "no_backup"
	drillNotRun   = "not_run"
)

const (
	// defaultDrillTimeout bounds one notebook's drill.
	defaultDrillTimeout = 15 * time.Minute
	// defaultDrillMaxBytes is the largest backup (bundle plus state
	// snapshot) a scheduled drill restores: the temporary copy, the clone
	// and a decrypted copy can need a few times that in free space.
	defaultDrillMaxBytes int64 = 2 << 30
)

// DrillResult is the last scheduled restore drill of one notebook. It holds
// counts, timings and reason codes only, never note names or paths.
type DrillResult struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"`
	Reason string    `json:"reason,omitempty"`
	Backup string    `json:"backup,omitempty"` // the manifest file drilled
	// Source says which copy was checked: local (the backups directory) or
	// offsite (the object store, #272).
	Source string `json:"source,omitempty"`
	// Auth is the manifest's signature state: signed, unauthenticated (no
	// signature), unverified (signed, no key configured) or mismatch.
	Auth   string `json:"auth,omitempty"`
	Checks int    `json:"checks,omitempty"`
	Failed int    `json:"failed,omitempty"`
	Files  int    `json:"files,omitempty"`
	Millis int64  `json:"millis,omitempty"`
}

// drillStore keeps the last result per notebook, in memory: the drill
// repeats on its schedule, and a restart simply starts as "not_run".
type drillStore struct {
	mu   sync.Mutex
	last map[string]DrillResult
	run  sync.Mutex // one sweep at a time

	now      func() time.Time
	timeout  time.Duration
	maxBytes int64
	tick     func(time.Duration) (<-chan time.Time, func())
}

func newDrillStore() drillStore {
	return drillStore{
		last:     map[string]DrillResult{},
		now:      time.Now,
		timeout:  defaultDrillTimeout,
		maxBytes: defaultDrillMaxBytes,
		tick: func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(d)
			return t.C, t.Stop
		},
	}
}

func (d *drillStore) set(slug string, r DrillResult) {
	d.mu.Lock()
	d.last[slug] = r
	d.mu.Unlock()
}

// get returns the last result; its Status is empty when none ran yet.
func (d *drillStore) get(slug string) DrillResult {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.last[slug]
}

// worst folds every notebook's last result into one without naming any:
// fail outranks no_backup, which outranks skipped, which outranks pass.
func (d *drillStore) worst() DrillResult {
	rank := map[string]int{drillPass: 1, drillSkipped: 2, drillNoBackup: 3, drillFail: 4}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := DrillResult{Status: drillNotRun}
	for _, r := range d.last {
		if rank[r.Status] > rank[out.Status] {
			out.Status, out.Reason = r.Status, r.Reason
		}
		if r.At.After(out.At) {
			out.At = r.At
		}
	}
	return out
}

// startDrillScheduler launches a goroutine that drills the latest backup of
// every notebook at the configured interval. A bad value is reported and the
// scheduler stays off (config.Load already rejects it at start). The
// returned stop cancels a drill in flight and waits for it.
func (s *Server) startDrillScheduler() (stop func()) {
	if s.cfg.DrillSchedule == "" || s.cfg.DrillSchedule == "0" {
		return func() {}
	}
	iv, err := time.ParseDuration(s.cfg.DrillSchedule)
	if err != nil || iv <= 0 {
		s.log.Warn("restore drill scheduler: bad schedule, disabled", "schedule", s.cfg.DrillSchedule)
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	ticks, stopTicks := s.drills.tick(iv)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ticks:
				s.runDrillSweep(ctx)
			case <-ctx.Done():
				return
			}
		}
	}()
	s.log.Info("restore drill scheduler started", "interval", iv)
	return func() {
		cancel()
		stopTicks()
		wg.Wait()
	}
}

// runDrillSweep drills every notebook's latest saved backup. A sweep that
// would overlap another is dropped.
func (s *Server) runDrillSweep(ctx context.Context) {
	if !s.drills.run.TryLock() {
		s.log.Warn("restore drill sweep skipped: the previous one is still running")
		return
	}
	defer s.drills.run.Unlock()
	var remote *offsiteBackend // opened once, only when an offsite drill is due
	for _, nb := range s.reg.List() {
		if ctx.Err() != nil {
			return
		}
		var res DrillResult
		if s.nextDrillSource(nb.Manifest.Slug) == backup.SourceOffsite {
			if remote == nil {
				remote = s.openOffsiteReadOnly(ctx)
			}
			res = s.drillNotebookOffsite(ctx, nb, remote)
		} else {
			res = s.drillNotebook(ctx, nb)
		}
		if ctx.Err() != nil {
			return // shutting down: a cancelled drill is not a failed one
		}
		s.drills.set(nb.Manifest.Slug, res)
		s.logDrill(nb.Manifest.Slug, res)
	}
}

// nextDrillSource alternates the copies when object storage is configured,
// so both are exercised over time: local first, then offsite, and so on. Without
// S3 every drill is local.
func (s *Server) nextDrillSource(slug string) string {
	if !s.cfg.S3Enabled() || s.drills.get(slug).Source != backup.SourceLocal {
		return backup.SourceLocal
	}
	return backup.SourceOffsite
}

func (s *Server) logDrill(slug string, r DrillResult) {
	attrs := []any{"notebook", slug, "source", r.Source, "status", r.Status, "reason", r.Reason, "backup", r.Backup,
		"checks", r.Checks, "failed", r.Failed, "files", r.Files, "millis", r.Millis}
	switch r.Status {
	case drillPass:
		s.log.Info("restore drill", attrs...)
	case drillFail:
		s.log.Error("restore drill", attrs...)
	default:
		s.log.Warn("restore drill", attrs...)
	}
}

// drillNotebook runs one bounded drill and classifies the outcome.
func (s *Server) drillNotebook(ctx context.Context, nb *notebooks.Notebook) DrillResult {
	res := DrillResult{At: s.drills.now(), Source: backup.SourceLocal}
	dir := nb.Layout.Backups()
	mp, err := backup.LatestManifest(dir)
	if err != nil {
		res.Status, res.Reason = drillNoBackup, "no_saved_backup"
		return res
	}
	res.Backup = filepath.Base(mp)
	m, err := backup.LoadManifest(mp)
	if err != nil {
		res.Status, res.Reason = drillFail, "manifest_unreadable"
		return res
	}
	if backupBytes(dir, m) > s.drills.maxBytes {
		res.Status, res.Reason = drillSkipped, "too_large"
		return res
	}
	key, err := encryptionKeyFor(nb)
	if err != nil {
		// No password is stored for this: wait until the notebook is unlocked.
		res.Status, res.Reason = drillSkipped, "notebook_locked"
		return res
	}
	if key != nil {
		defer key.Zero()
	}

	dctx, cancel := context.WithTimeout(ctx, s.drills.timeout)
	defer cancel()
	start := time.Now()
	signer := s.backupSigner()
	defer signer.Zero()
	rep, derr := backup.Drill(dctx, backup.DrillOptions{Dir: dir, Manifest: m, Key: key, Signer: signer, Log: s.log})
	s.classifyDrill(&res, rep, dctx, derr, time.Since(start))
	return res
}

// classifyDrill folds a report into the result: counts, the first failed
// reason and the status. A timeout and a drill that could not run are
// failures, never passes.
func (s *Server) classifyDrill(res *DrillResult, rep backup.Report, dctx context.Context, derr error, took time.Duration) {
	res.Millis = took.Milliseconds()
	res.Checks, res.Files, res.Auth = len(rep.Checks), rep.Files, rep.Auth
	for _, c := range rep.Checks {
		if !c.Pass {
			res.Failed++
			if res.Reason == "" {
				res.Reason = c.Reason
			}
		}
	}
	switch {
	case errors.Is(dctx.Err(), context.DeadlineExceeded):
		res.Status, res.Reason = drillFail, "timeout"
	case derr != nil:
		res.Status, res.Reason = drillFail, "drill_error"
	case !rep.OK():
		res.Status = drillFail
		if res.Reason == backup.ReasonOffsiteNone {
			res.Status = drillNoBackup // nothing was shipped yet: not a pass, not a damaged backup
		}
	default:
		res.Status, res.Reason = drillPass, ""
	}
}

// drillNotebookOffsite drills the newest offsite backup of one notebook: it
// is fetched into a temporary directory and checked like a local one. The
// store is only read.
func (s *Server) drillNotebookOffsite(ctx context.Context, nb *notebooks.Notebook, remote *offsiteBackend) DrillResult {
	res := DrillResult{At: s.drills.now(), Source: backup.SourceOffsite}
	if remote != nil && errors.Is(remote.err, objstore.ErrMarkerMissing) && s.neverShipped() {
		// no store was ever set up from this server: nothing was shipped
		res.Status, res.Reason = drillNoBackup, backup.ReasonOffsiteNone
		return res
	}
	if remote == nil || remote.err != nil {
		res.Status = drillFail
		res.Reason = "remote_error"
		if remote != nil {
			res.Reason = offsiteReason(remote.err)
		}
		return res
	}
	ks, err := objstore.NewKeyspace(remote.id, nb.Manifest.Slug)
	if err != nil {
		res.Status, res.Reason = drillFail, "bad_key"
		return res
	}
	key, err := encryptionKeyFor(nb)
	if err != nil {
		res.Status, res.Reason = drillSkipped, "notebook_locked"
		return res
	}
	if key != nil {
		defer key.Zero()
	}
	dctx, cancel := context.WithTimeout(ctx, s.drills.timeout)
	defer cancel()
	// not while a shipment is writing the backup (its manifest comes last)
	if err := s.offsite.acquire(dctx); err != nil {
		res.Status, res.Reason = drillFail, "drill_error"
		if errors.Is(err, context.DeadlineExceeded) {
			res.Reason = "timeout"
		}
		return res
	}
	defer s.offsite.release()
	start := time.Now()
	signer := s.backupSigner()
	defer signer.Zero()
	rep, derr := backup.OffsiteDrill(dctx, backup.OffsiteDrillOptions{
		Store: remote.store, Keys: ks, Key: key, Signer: signer, Log: s.log, MaxBytes: s.drills.maxBytes,
	})
	if errors.Is(derr, backup.ErrDrillTooLarge) {
		res.Status, res.Reason = drillSkipped, "too_large"
		return res
	}
	res.Backup = rep.Backup
	s.classifyDrill(&res, rep, dctx, derr, time.Since(start))
	return res
}

// neverShipped reports that this server has no remembered store id: no
// offsite backup was ever written from here. A remembered id with a missing
// marker is a different thing (a lost or replaced store) and stays a failure.
func (s *Server) neverShipped() bool {
	id, err := objstore.FileIdentity(filepath.Join(s.cfg.DataDir, storeIDFile)).Load()
	return err == nil && id == ""
}

// runDrillNow drills one notebook on demand: source=local (default) or
// source=offsite. The result is kept as the notebook's last drill. A drill
// that would overlap another answers 409.
func (s *Server) runDrillNow(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	source := r.URL.Query().Get("source")
	switch source {
	case "":
		source = backup.SourceLocal
	case backup.SourceLocal, backup.SourceOffsite:
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "source must be local or offsite"})
		return
	}
	if source == backup.SourceOffsite && !s.cfg.S3Enabled() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "offsite storage is not configured"})
		return
	}
	if !s.drills.run.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a restore drill is already running"})
		return
	}
	defer s.drills.run.Unlock()
	// The drill can run for minutes: the answer must outlive the server's
	// write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.drills.timeout + time.Minute))
	var res DrillResult
	if source == backup.SourceOffsite {
		res = s.drillNotebookOffsite(r.Context(), nb, s.openOffsiteReadOnly(r.Context()))
	} else {
		res = s.drillNotebook(r.Context(), nb)
	}
	if r.Context().Err() != nil {
		return // the caller went away: a cancelled drill is not a failed one
	}
	s.drills.set(nb.Manifest.Slug, res)
	s.logDrill(nb.Manifest.Slug, res)
	writeJSON(w, http.StatusOK, res)
}

// backupBytes sums the sizes of the files a manifest names; a missing file
// counts as zero, and the drill itself then reports it.
func backupBytes(dir string, m backup.Manifest) int64 {
	var n int64
	for _, name := range []string{m.BundlePath, m.StatePath} {
		if name == "" || filepath.Base(name) != name {
			continue
		}
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil {
			n += fi.Size()
		}
	}
	return n
}

// drillStatus serves the last scheduled restore drill of a notebook.
func (s *Server) drillStatus(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	res := s.drills.get(nb.Manifest.Slug)
	if res.Status == "" {
		res = DrillResult{Status: drillNotRun}
	}
	writeJSON(w, http.StatusOK, res)
}
