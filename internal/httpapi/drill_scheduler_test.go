package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/crypt"
)

var drillEpoch = time.Date(2026, 3, 1, 4, 0, 0, 0, time.UTC)

type drillLogSink struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (l *drillLogSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func drillServer(t *testing.T) (*Server, *bytes.Buffer) {
	t.Helper()
	reg := notesFixture(t, map[string]string{"index.md": "# Test SECRET-TITLE"})
	srv := newTestServer(t, config.AuthNone, reg)
	var buf bytes.Buffer
	srv.log = slog.New(slog.NewTextHandler(&drillLogSink{w: &buf}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv.drills.now = func() time.Time { return drillEpoch }
	nb, _ := reg.Get("work")
	initGitVault(t, nb.Layout.Vault())
	return srv, &buf
}

func getDrill(t *testing.T, srv *Server) (int, DrillResult) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/n/work/backup/drill", nil)
	rr := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rr, req)
	var r DrillResult
	_ = json.Unmarshal(rr.Body.Bytes(), &r)
	return rr.Code, r
}

func lastDrill(t *testing.T, srv *Server) DrillResult {
	t.Helper()
	code, r := getDrill(t, srv)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	return r
}

func TestDrillSweep_noBackupYetIsReportedAsNotAPass(t *testing.T) {
	srv, logs := drillServer(t)
	srv.runDrillSweep(context.Background())
	r := lastDrill(t, srv)
	if r.Status != "no_backup" || r.Reason == "" || !r.At.Equal(drillEpoch) {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("no warning logged:\n%s", logs)
	}
}

func TestDrillSweep_passRecordsTimeBackupAndCounts(t *testing.T) {
	srv, logs := drillServer(t)
	srv.runBackupSweep()
	srv.runDrillSweep(context.Background())
	r := lastDrill(t, srv)
	if r.Status != "pass" || r.Reason != "" || r.Checks == 0 || r.Failed != 0 || r.Files == 0 {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Backup, "-manifest.json") {
		t.Errorf("backup = %q", r.Backup)
	}
	out := logs.String()
	if !strings.Contains(out, "restore drill") || !strings.Contains(out, "notebook=work") {
		t.Errorf("no drill log with slug:\n%s", out)
	}
	for _, leak := range []string{"SECRET-TITLE", "index.md"} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q", leak)
		}
	}
}

func TestDrillSweep_failureIsLoggedAtErrorAndReportedWithTheReason(t *testing.T) {
	srv, logs := drillServer(t)
	srv.runBackupSweep()
	nb, _ := srv.reg.Get("work")
	files, _ := filepath.Glob(filepath.Join(nb.Layout.Backups(), "*-vault.bundle"))
	if len(files) != 1 {
		t.Fatalf("bundles: %v", files)
	}
	_ = os.Remove(files[0])
	srv.runDrillSweep(context.Background())
	r := lastDrill(t, srv)
	if r.Status != "fail" || r.Reason != "file_missing" || r.Failed == 0 {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("no error logged:\n%s", logs)
	}
}

func TestDrillSweep_unreadableManifestIsAFailure(t *testing.T) {
	srv, _ := drillServer(t)
	nb, _ := srv.reg.Get("work")
	_ = os.MkdirAll(nb.Layout.Backups(), 0o755)
	_ = os.WriteFile(filepath.Join(nb.Layout.Backups(), "20260101T000000Z-manifest.json"), []byte("{broken"), 0o600)
	srv.runDrillSweep(context.Background())
	if r := lastDrill(t, srv); r.Status != "fail" || r.Reason != "manifest_unreadable" {
		t.Fatalf("%+v", r)
	}
}

func TestDrillSweep_oversizedBackupIsSkippedWithTheReason(t *testing.T) {
	srv, _ := drillServer(t)
	srv.runBackupSweep()
	srv.drills.maxBytes = 1
	srv.runDrillSweep(context.Background())
	if r := lastDrill(t, srv); r.Status != "skipped" || r.Reason != "too_large" {
		t.Fatalf("%+v", r)
	}
}

func TestDrillSweep_aTimeoutIsAFailure(t *testing.T) {
	srv, _ := drillServer(t)
	srv.runBackupSweep()
	srv.drills.timeout = time.Nanosecond
	srv.runDrillSweep(context.Background())
	if r := lastDrill(t, srv); r.Status != "fail" || r.Reason != "timeout" {
		t.Fatalf("%+v", r)
	}
}

func TestDrillSweep_lockedEncryptedNotebookIsSkippedUnlockedIsDrilled(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	vaultWithHistory(t, srv)
	enableEnc(t, srv)
	backupOnce(t, srv)
	srv.drills.now = func() time.Time { return drillEpoch }
	nb, _ := srv.reg.Get("work")

	srv.runDrillSweep(context.Background())
	if r := srv.drills.get("work"); r.Status != "pass" || r.Files == 0 {
		t.Fatalf("unlocked: %+v", r)
	}

	for _, root := range nb.Layout.CryptRoots() {
		crypt.Keys.Disable(root)
	}
	srv.runDrillSweep(context.Background())
	if r := srv.drills.get("work"); r.Status != "skipped" || r.Reason != "notebook_locked" {
		t.Fatalf("locked: %+v", r)
	}
}

func TestDrillSweep_doesNotOverlap(t *testing.T) {
	srv, _ := drillServer(t)
	srv.runBackupSweep()
	if !srv.drills.run.TryLock() {
		t.Fatal("lock should be free")
	}
	defer srv.drills.run.Unlock()
	srv.runDrillSweep(context.Background())
	if got := srv.drills.get("work"); got.Status != "" {
		t.Fatalf("a drill ran while another held the lock: %+v", got)
	}
}

func TestDrillEndpoint_beforeAnyRunIsNotRunYet(t *testing.T) {
	srv, _ := drillServer(t)
	if r := lastDrill(t, srv); r.Status != "not_run" {
		t.Fatalf("%+v", r)
	}
}

func TestReady_reportsTheDrillAggregateOnlyWhenScheduled(t *testing.T) {
	srv, _ := drillServer(t)
	body := func() map[string]any {
		rr := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		var m map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &m)
		return m
	}
	if _, ok := body()["restore_drill"]; ok {
		t.Fatal("drill reported although not scheduled")
	}
	srv.cfg.DrillSchedule = "24h"
	if d, ok := body()["restore_drill"].(map[string]any); !ok || d["status"] != "not_run" {
		t.Fatalf("before any run: %v", body())
	}
	srv.runBackupSweep()
	srv.runDrillSweep(context.Background())
	d, ok := body()["restore_drill"].(map[string]any)
	if !ok || d["status"] != "pass" {
		t.Fatalf("%v", body())
	}
	if _, has := d["notebook"]; has {
		t.Error("the unauthenticated endpoint must not name notebooks")
	}
	srv.drills.set("other", DrillResult{Status: "fail", Reason: "hash_mismatch", At: drillEpoch})
	if d := body()["restore_drill"].(map[string]any); d["status"] != "fail" {
		t.Fatalf("worst status must win: %v", d)
	}
}

func TestDrillScheduler_startsOnlyWithAValidInterval(t *testing.T) {
	srv, logs := drillServer(t)
	for _, v := range []string{"", "0", "bogus", "-5m"} {
		srv.cfg.DrillSchedule = v
		srv.startDrillScheduler()()
	}
	if !strings.Contains(logs.String(), "bad schedule") {
		t.Errorf("bad value not reported:\n%s", logs)
	}
	srv.cfg.DrillSchedule = "1h"
	ticks := make(chan time.Time)
	srv.drills.tick = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	srv.runBackupSweep()
	stop := srv.startDrillScheduler()
	ticks <- drillEpoch
	deadline := time.Now().Add(30 * time.Second)
	for srv.drills.get("work").Status == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if r := srv.drills.get("work"); r.Status != "pass" {
		t.Fatalf("%+v", r)
	}
}

func TestDrillStore_defaultsAndUnknownNotebook(t *testing.T) {
	d := newDrillStore()
	if d.timeout != defaultDrillTimeout || d.maxBytes != defaultDrillMaxBytes {
		t.Fatalf("timeout %v, max bytes %d", d.timeout, d.maxBytes)
	}
	ch, stop := d.tick(time.Hour)
	if ch == nil {
		t.Fatal("no ticker channel")
	}
	stop()
	srv, _ := drillServer(t)
	rr := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/n/nope/backup/drill", nil))
	if rr.Code != http.StatusNotFound {
		t.Errorf("unknown notebook: %d", rr.Code)
	}
}

func TestDrillScheduler_stopCancelsADrillWithoutRecordingAFailure(t *testing.T) {
	srv, _ := drillServer(t)
	srv.runBackupSweep()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv.runDrillSweep(ctx)
	if r := srv.drills.get("work"); r.Status != "" {
		t.Fatalf("a cancelled sweep recorded %+v", r)
	}
}
