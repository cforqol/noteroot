package state

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenLogsQuarantineAndRebuild(t *testing.T) {
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { SetLogger(nil) })

	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(path, []byte("this is not a sqlite database at all, just garbage bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, rebuilt, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if !rebuilt {
		t.Fatal("expected rebuilt=true")
	}
	out := buf.String()
	for _, want := range []string{`"level":"ERROR"`, "quarantined", path + ".corrupt", `"db":"` + path + `"`} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q: %s", want, out)
		}
	}
}

func TestOpenHealthyDBLogsNothing(t *testing.T) {
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { SetLogger(nil) })
	db, rebuilt, err := Open(context.Background(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil || rebuilt {
		t.Fatalf("err=%v rebuilt=%v", err, rebuilt)
	}
	_ = db.Close()
	if buf.Len() != 0 {
		t.Errorf("unexpected log: %s", buf.String())
	}
}

func TestOpenWithoutLoggerStillRebuilds(t *testing.T) {
	SetLogger(nil)
	path := filepath.Join(t.TempDir(), "x.db")
	_ = os.WriteFile(path, []byte("garbage garbage garbage garbage garbage garbage"), 0o644)
	db, rebuilt, err := Open(context.Background(), path)
	if err != nil || !rebuilt {
		t.Fatalf("err=%v rebuilt=%v", err, rebuilt)
	}
	_ = db.Close()
}
