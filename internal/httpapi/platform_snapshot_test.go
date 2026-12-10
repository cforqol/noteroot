package httpapi

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
	"noteroot/internal/platform"
)

const (
	platSecret     = "whsec-platform-secret-value"
	platSigningKey = "0123456789abcdef0123456789abcdef0123456789abcdef"
)

// platServer is a drill server with S3, a signing key and a platform.db that
// holds one secret.
func platServer(t *testing.T) (*Server, *objstoretest.FakeS3, *bytes.Buffer) {
	t.Helper()
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.BackupSigningKey = platSigningKey
	srv.cfg.PlatformSnapshotSchedule = "1h"
	srv.cfg.PlatformSnapshotKeep = 3
	srv.platSnap.sleep = func(context.Context, time.Duration) error { return nil }
	setPlatSecret(t, srv, platSecret)
	return srv, f, logs
}

func setPlatSecret(t *testing.T, srv *Server, value string) {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	db, _, err := platform.Open(context.Background(), nb.Layout.PlatformDB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SecretSet(context.Background(), "ns", "hook", value); err != nil {
		t.Fatal(err)
	}
}

func platKeys(f *objstoretest.FakeS3) []string {
	var out []string
	for _, k := range f.Keys() {
		if strings.Contains(k, "/work/platform/") {
			out = append(out, k)
		}
	}
	return out
}

func TestPlatformSnapshotSweepUploadsSealedCopy(t *testing.T) {
	srv, f, logs := platServer(t)
	srv.runPlatformSnapshots(context.Background())
	keys := platKeys(f)
	if len(keys) != 1 {
		t.Fatalf("snapshot objects = %v", keys)
	}
	raw, _ := f.Object(keys[0])
	if bytes.Contains(raw, []byte(platSecret)) || bytes.Contains(raw, []byte("SQLite format")) {
		t.Fatal("the snapshot in the store is not sealed")
	}
	for _, s := range []string{platSecret, platSigningKey, offsiteSecret} {
		if strings.Contains(logs.String(), s) {
			t.Fatalf("a secret reached the log: %s", s)
		}
	}
	if !strings.Contains(logs.String(), "platform snapshot uploaded") {
		t.Errorf("no success event: %s", logs.String())
	}
}

func TestPlatformSnapshotSweepSkipsUnchangedDatabase(t *testing.T) {
	srv, f, _ := platServer(t)
	srv.runPlatformSnapshots(context.Background())
	srv.runPlatformSnapshots(context.Background())
	if n := len(platKeys(f)); n != 1 {
		t.Fatalf("an unchanged database was shipped again: %d objects", n)
	}
	nb, _ := srv.reg.Get("work")
	later := time.Now().Add(time.Hour) // the database was written since
	if err := os.Chtimes(nb.Layout.PlatformDB(), later, later); err != nil {
		t.Fatal(err)
	}
	srv.runPlatformSnapshots(context.Background())
	if n := len(platKeys(f)); n != 2 {
		t.Fatalf("a changed database was not shipped: %d objects", n)
	}
}

func TestPlatformSnapshotNeedsSigningKey(t *testing.T) {
	srv, f, logs := platServer(t)
	srv.cfg.BackupSigningKey = ""
	srv.runPlatformSnapshots(context.Background())
	srv.warnPlatSnapNoKey()
	if len(platKeys(f)) != 0 {
		t.Fatal("a snapshot was shipped without a key to seal it")
	}
	if srv.platSnapEnabled() {
		t.Error("enabled without a key")
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("the missing key is not reported: %s", logs.String())
	}
}

func TestPlatformSnapshotDisabledBySchedule(t *testing.T) {
	srv, f, _ := platServer(t)
	srv.cfg.PlatformSnapshotSchedule = "0"
	srv.runPlatformSnapshots(context.Background())
	if len(platKeys(f)) != 0 || srv.platSnapEnabled() {
		t.Fatal("snapshots ran although disabled")
	}
}

func TestPlatformSnapshotDisabledWithoutS3(t *testing.T) {
	srv, logs := drillServer(t)
	srv.cfg.BackupSigningKey = platSigningKey
	srv.cfg.PlatformSnapshotSchedule = "1h"
	srv.runPlatformSnapshots(context.Background())
	if srv.platSnapEnabled() || strings.Contains(logs.String(), "platform snapshot") {
		t.Fatalf("ran without S3: %s", logs.String())
	}
}

func TestPlatformSnapshotRetentionFromConfig(t *testing.T) {
	srv, f, _ := platServer(t)
	for i := 0; i < 5; i++ {
		srv.platSnap.last = map[string]platFP{} // force a copy each time
		srv.platSnap.now = func() time.Time { return time.Date(2026, 3, 1, 10, 0, i, 0, time.UTC) }
		srv.runPlatformSnapshots(context.Background())
	}
	if n := len(platKeys(f)); n != 3 {
		t.Fatalf("kept %d, want 3", n)
	}
}

func TestPlatformSnapshotStoreFailureIsLoggedAndNotFatal(t *testing.T) {
	srv, f, logs := platServer(t)
	f.Close()
	srv.runPlatformSnapshots(context.Background())
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("a failure is not logged as an error: %s", logs.String())
	}
	if strings.Contains(logs.String(), platSecret) {
		t.Fatal("secret in log")
	}
}

func TestPlatformRestoreOnFreshDisk(t *testing.T) {
	srv, f, logs := platServer(t)
	srv.runPlatformSnapshots(context.Background())
	nb, _ := srv.reg.Get("work")
	if err := os.Remove(nb.Layout.PlatformDB()); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(nb.Layout.PlatformDB() + "-wal")
	_ = os.Remove(nb.Layout.PlatformDB() + "-shm")

	srv.restorePlatformDBs(context.Background())

	db, _, err := platform.Open(context.Background(), nb.Layout.PlatformDB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	v, ok, err := db.SecretGet(context.Background(), "ns", "hook")
	if err != nil || !ok || v != platSecret {
		t.Fatalf("restored secret = %q, %v, %v", v, ok, err)
	}
	if !strings.Contains(logs.String(), "platform snapshot restored") {
		t.Errorf("no restore event: %s", logs.String())
	}
	_ = f
}

func TestPlatformRestoreLeavesExistingDatabaseAlone(t *testing.T) {
	srv, f, _ := platServer(t)
	srv.runPlatformSnapshots(context.Background())
	setPlatSecret(t, srv, "newer-local")
	srv.restorePlatformDBs(context.Background())
	nb, _ := srv.reg.Get("work")
	db, _, err := platform.Open(context.Background(), nb.Layout.PlatformDB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	v, _, _ := db.SecretGet(context.Background(), "ns", "hook")
	if v != "newer-local" {
		t.Fatalf("local data overwritten: %q", v)
	}
	_ = f
}

func TestPlatformRestoreEmptyStoreIsQuiet(t *testing.T) {
	srv, _, logs := platServer(t)
	nb, _ := srv.reg.Get("work")
	_ = os.Remove(nb.Layout.PlatformDB())
	srv.restorePlatformDBs(context.Background())
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("an empty store is not an error: %s", logs.String())
	}
	if _, err := os.Stat(nb.Layout.PlatformDB()); err == nil {
		t.Error("a database appeared from nothing")
	}
}

func TestPlatformSnapshotOnShutdown(t *testing.T) {
	srv, f, _ := platServer(t)
	srv.stopPlatSnap = srv.startPlatformSnapshotScheduler()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if len(platKeys(f)) != 1 {
		t.Fatalf("no snapshot on shutdown: %v", f.Keys())
	}
}

func TestPlatformSnapshotKeysAreInTheNotebookKeyspace(t *testing.T) {
	srv, f, _ := platServer(t)
	srv.runPlatformSnapshots(context.Background())
	ob := srv.openOffsiteReadOnly(context.Background())
	if ob.err != nil {
		t.Fatal(ob.err)
	}
	ks, _ := objstore.NewKeyspace(ob.id, "work")
	for _, k := range platKeys(f) {
		if !strings.HasPrefix(k, ks.PlatformPrefix()) {
			t.Errorf("key %q outside %q", k, ks.PlatformPrefix())
		}
	}
}

func TestPlatformRestoreStoreDownIsLoggedAndBootContinues(t *testing.T) {
	srv, f, logs := platServer(t)
	nb, _ := srv.reg.Get("work")
	_ = os.Remove(nb.Layout.PlatformDB())
	f.Close()
	srv.restorePlatformDBs(context.Background())
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("an unreadable store is not logged as an error: %s", logs.String())
	}
}

func TestPlatformRestoreRefusesAnotherStore(t *testing.T) {
	srv, _, logs := platServer(t)
	srv.runPlatformSnapshots(context.Background())
	nb, _ := srv.reg.Get("work")
	_ = os.Remove(nb.Layout.PlatformDB())
	if err := os.WriteFile(filepath.Join(srv.cfg.DataDir, storeIDFile), []byte(strings.Repeat("ab", 16)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.restorePlatformDBs(context.Background())
	if _, err := os.Stat(nb.Layout.PlatformDB()); err == nil {
		t.Fatal("restored from a store that is not this server's")
	}
	if !strings.Contains(logs.String(), "store_mismatch") || !strings.Contains(logs.String(), "attach") {
		t.Errorf("mismatch not reported with the way out: %s", logs.String())
	}
}

func TestPlatformSnapshotBadScheduleDisablesLoop(t *testing.T) {
	srv, _, logs := platServer(t)
	srv.cfg.PlatformSnapshotSchedule = "soon"
	srv.startPlatformSnapshotScheduler()(context.Background())
	if !strings.Contains(logs.String(), "bad schedule") {
		t.Errorf("bad schedule not reported: %s", logs.String())
	}
}

func TestPlatformSnapshotSchedulerStartsAndStops(t *testing.T) {
	srv, f, logs := platServer(t)
	stop := srv.startPlatformSnapshotScheduler()
	stop(context.Background())
	if !strings.Contains(logs.String(), "platform snapshot scheduler started") || len(platKeys(f)) != 1 {
		t.Fatalf("logs: %s, keys %v", logs.String(), platKeys(f))
	}
}

// A server that starts on a fresh disk (no platform.db) gets the secrets back
// before its extensions open the file.
func TestPlatformRestoreAtBoot(t *testing.T) {
	srv, _, _ := platServer(t)
	srv.runPlatformSnapshots(context.Background())
	nb, _ := srv.reg.Get("work")
	db := nb.Layout.PlatformDB()
	for _, p := range []string{db, db + "-wal", db + "-shm"} {
		_ = os.Remove(p)
	}
	srv2 := New(srv.cfg, newTestLogger(), srv.reg)
	stopBackgroundOnCleanup(t, srv2)
	t.Cleanup(func() { _ = srv2.Shutdown(context.Background()) })

	pdb, _, err := platform.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pdb.Close() }()
	if v, ok, _ := pdb.SecretGet(context.Background(), "ns", "hook"); !ok || v != platSecret {
		t.Fatalf("secret after boot = %q, %v", v, ok)
	}
}

// The shutdown snapshot is bounded by the shutdown context, not a budget of
// its own on top of it.
func TestPlatformSnapshotOnShutdownHonorsTheShutdownContext(t *testing.T) {
	srv, f, _ := platServer(t)
	srv.stopPlatSnap = srv.startPlatformSnapshotScheduler()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = srv.Shutdown(ctx)
	if n := len(platKeys(f)); n != 0 {
		t.Fatalf("a snapshot was taken after the shutdown deadline: %d", n)
	}
}

func TestPlatformRestoreSweepsLeftoverTempCopies(t *testing.T) {
	srv, _, _ := platServer(t)
	nb, _ := srv.reg.Get("work")
	stale := filepath.Join(filepath.Dir(nb.Layout.PlatformDB()), ".platsnap-crashed")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	srv.restorePlatformDBs(context.Background())
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("the leftover unsealed copy was not removed")
	}
}

func TestBootWarnsWhenSnapshotsHaveNoSigningKey(t *testing.T) {
	srv, _, _ := platServer(t)
	cfg := srv.cfg
	cfg.BackupSigningKey = ""
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(lockedWriter{&buf}, nil))
	srv2 := New(cfg, log, srv.reg)
	stopBackgroundOnCleanup(t, srv2)
	t.Cleanup(func() { _ = srv2.Shutdown(context.Background()) })
	if out := string(lockedBytes(&buf)); !strings.Contains(out, "platform snapshots off: no backup signing key") {
		t.Fatalf("no boot warning: %s", out)
	}
}
