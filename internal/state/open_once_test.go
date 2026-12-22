package state

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// SEC-19.2: the integrity check reads the whole file; it runs once per path
// per process, not per request.
func TestOpen_integrityCheckRunsOncePerPath(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.db"), filepath.Join(dir, "b.db")
	before := integrityRuns.Load()
	for i := 0; i < 10; i++ {
		db, _, err := Open(context.Background(), a)
		if err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
	}
	if n := integrityRuns.Load() - before; n != 1 {
		t.Fatalf("integrity checks for one path = %d, want 1", n)
	}
	db, _, err := Open(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if n := integrityRuns.Load() - before; n != 2 {
		t.Fatalf("integrity checks for two paths = %d, want 2", n)
	}
}

func TestOpen_concurrentOpensCheckOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	before := integrityRuns.Load()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			db, _, err := Open(context.Background(), path)
			if err != nil {
				t.Error(err)
				return
			}
			_ = db.Close()
		}()
	}
	wg.Wait()
	if n := integrityRuns.Load() - before; n != 1 {
		t.Fatalf("integrity checks = %d, want 1", n)
	}
}

// A failed open forgets the path: a file that went bad after it was verified
// is checked again on the next open and quarantined then, only then.
func TestOpen_failedOpenReverifiesAndQuarantinesRealCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, _, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	for _, f := range []string{"-wal", "-shm"} {
		_ = os.Remove(path + f)
	}
	if err := os.WriteFile(path, []byte("garbage garbage garbage garbage garbage garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := integrityRuns.Load()
	db, rebuilt, err := Open(context.Background(), path)
	if err != nil || !rebuilt {
		t.Fatalf("err=%v rebuilt=%v, want quarantine and rebuild in the same open", err, rebuilt)
	}
	_ = db.Close()
	if n := integrityRuns.Load() - before; n != 1 {
		t.Fatalf("checks = %d, want 1 (the re-verification)", n)
	}
	if _, serr := os.Stat(path + ".corrupt"); serr != nil {
		t.Fatalf("quarantine file missing: %v", serr)
	}
	// the rebuilt file is verified again: no further check
	db, _, err = Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if n := integrityRuns.Load() - before; n != 1 {
		t.Fatalf("checks after reopen = %d, want 1", n)
	}
}

// The wait for the per-path lock honours the context (SEC-19.1).
func TestLockOpen_honoursContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	unlock, err := lockOpen(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err = Open(ctx, path)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("waited %v", d)
	}
	unlock()
	if _, serr := os.Stat(path + ".corrupt"); serr == nil {
		t.Fatal("quarantine on a timeout")
	}
	db, _, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("open after release: %v", err)
	}
	_ = db.Close()
	if _, err := lockOpen(cancelled(), path); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled lockOpen = %v", err)
	}
}

func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// Errors that say nothing about the file never quarantine it.
func TestOpenDB_nonCorruptionErrorsKeepTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, _, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetLockConfig(context.Background(), "x.md", KindNote, "h", "s"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	boom := errors.New("boom")
	if _, _, err := OpenDB(context.Background(), path, func(context.Context, *sql.DB) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("migrate error = %v", err)
	}
	if _, serr := os.Stat(path + ".corrupt"); serr == nil {
		t.Fatal("a migration error quarantined the file")
	}
	db, rebuilt, err := Open(context.Background(), path)
	if err != nil || rebuilt {
		t.Fatalf("reopen err=%v rebuilt=%v", err, rebuilt)
	}
	defer func() { _ = db.Close() }()
	if cfgs, err := db.LockConfigs(context.Background()); err != nil || len(cfgs) != 1 {
		t.Fatalf("lock lost: %v %v", cfgs, err)
	}
}

func TestOpenDB_directoryErrors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "plain")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(context.Background(), filepath.Join(file, "state.db")); err == nil {
		t.Fatal("a parent that is a file opened")
	}
	// a directory at the path and at the quarantine target: not corruption
	// that can be moved aside, so the open fails and nothing is renamed
	p := filepath.Join(dir, "state.db")
	if err := os.MkdirAll(filepath.Join(p+".corrupt", "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(context.Background(), p); err == nil {
		t.Fatal("a directory opened as a database")
	}
}

func TestIntegrityOK_classifies(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.db")
	if err := os.WriteFile(bad, []byte("garbage garbage garbage garbage garbage garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	sdb, err := sql.Open("sqlite", dsn(bad))
	if err != nil {
		t.Fatal(err)
	}
	raw := &DB{DB: sdb}
	ok, err := integrityOK(context.Background(), raw)
	if ok || err != nil {
		t.Fatalf("garbage: ok=%v err=%v, want not ok and no error (corruption)", ok, err)
	}
	_ = raw.Close()
	if ok, err := integrityOK(context.Background(), raw); ok || err == nil || isCorruption(err) {
		t.Fatalf("closed db: ok=%v err=%v, want a non-corruption error", ok, err)
	}
}

func TestLocksUnder_errorOnClosedDB(t *testing.T) {
	db, _, err := Open(context.Background(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.LocksUnder(context.Background(), "a/"); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	_ = db.Close()
	if _, err := db.LocksUnder(context.Background(), "a/"); err == nil {
		t.Fatal("no error from a closed database")
	}
}
