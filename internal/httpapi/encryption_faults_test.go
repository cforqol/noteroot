package httpapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/backup"
)

func TestCachedTransformKeyedSurvivesCacheWriteFailures(t *testing.T) {
	k := testCryptKey(1)
	// The cache "directory" is a file: nothing can be stored, the result
	// is still returned.
	file := filepath.Join(t.TempDir(), "notadir")
	_ = os.WriteFile(file, []byte("x"), 0o644)
	out, hit, err := cachedTransformKeyed(context.Background(), file, "k.jpg", &k, func() ([]byte, error) { return []byte("px"), nil })
	if err != nil || hit || string(out) != "px" {
		t.Fatalf("%q %v %v", out, hit, err)
	}
	// A failing generator is reported and nothing is cached.
	dir := t.TempDir()
	boom := errors.New("ffmpeg exploded")
	if _, _, err := cachedTransformKeyed(context.Background(), dir, "k.jpg", &k, func() ([]byte, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("failed generation left files: %v", ents)
	}
}

func TestSealBackupBranches(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	nb, _ := srv.reg.Get("work")
	_ = os.MkdirAll(nb.Layout.Backups(), 0o755)

	// Plain notebook: untouched.
	m := backup.Manifest{BundlePath: "gone.bundle"}
	srv.sealBackup(nb, &m)
	if len(m.Errors) != 0 {
		t.Fatalf("plain notebook backup was touched: %v", m.Errors)
	}

	enableEnc(t, srv)
	nb, _ = srv.reg.Get("work")

	// Unlocked but the listed file is missing: recorded, not fatal.
	srv.sealBackup(nb, &m)
	if len(m.Errors) != 1 || !strings.Contains(m.Errors[0], "encrypt backup") {
		t.Fatalf("errors = %v", m.Errors)
	}

	// Locked: left alone.
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	m2 := backup.Manifest{BundlePath: "gone.bundle"}
	srv.sealBackup(nb, &m2)
	if len(m2.Errors) != 0 {
		t.Fatalf("locked notebook backup was modified: %v", m2.Errors)
	}
}
