package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// SEC-18.1: a cancelled or expired context is a transient failure, never
// corruption: the file must stay in place with every lock and session.
func TestOpenCancelledContextNeverQuarantines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, _, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetLockConfig(context.Background(), "a/secret.md", KindNote, "h", "s"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	for name, mk := range map[string]func() (context.Context, context.CancelFunc){
		"cancelled": func() (context.Context, context.CancelFunc) {
			c, cancel := context.WithCancel(context.Background())
			cancel()
			return c, cancel
		},
		"deadline": func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 0)
		},
	} {
		ctx, cancel := mk()
		got, rebuilt, err := Open(ctx, path)
		cancel()
		if err == nil {
			_ = got.Close()
		}
		if rebuilt {
			t.Fatalf("%s: reported rebuilt", name)
		}
		if err == nil || !(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			t.Fatalf("%s: want a context error, got %v", name, err)
		}
		if _, statErr := os.Stat(path + ".corrupt"); statErr == nil {
			t.Fatalf("%s: state.db was quarantined", name)
		}
	}

	db, rebuilt, err := Open(context.Background(), path)
	if err != nil || rebuilt {
		t.Fatalf("reopen err=%v rebuilt=%v", err, rebuilt)
	}
	defer func() { _ = db.Close() }()
	cfgs, err := db.LockConfigs(context.Background())
	if err != nil || len(cfgs) != 1 {
		t.Fatalf("lock lost: %v err=%v", cfgs, err)
	}
}

func TestOpenTrulyCorruptStillQuarantined(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(path, []byte("not a database, definitely garbage garbage garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, rebuilt, err := Open(context.Background(), path)
	if err != nil || !rebuilt {
		t.Fatalf("err=%v rebuilt=%v", err, rebuilt)
	}
	_ = db.Close()
	if _, err := os.Stat(path + ".corrupt"); err != nil {
		t.Fatalf("quarantine file missing: %v", err)
	}
}

func TestIsCorruption(t *testing.T) {
	if isCorruption(context.Canceled) || isCorruption(errors.New("database is locked")) {
		t.Fatal("transient errors are not corruption")
	}
}
