package crypt

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConvertFileEncryptDecrypt(t *testing.T) {
	k := testKey(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "a.md")
	pt := randBytes(t, 3*ChunkSize+11)
	if err := os.WriteFile(p, pt, 0o640); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	_ = os.Chtimes(p, old, old)

	changed, err := ConvertFile(p, k, true)
	if err != nil || !changed {
		t.Fatalf("encrypt: %v %v", changed, err)
	}
	raw, _ := os.ReadFile(p)
	if !IsEncrypted(raw) || bytes.Contains(raw, pt[:64]) {
		t.Fatal("not encrypted")
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o640 || !fi.ModTime().Equal(NormalizedTime) {
		t.Fatalf("mode kept and mtime normalized expected: %v %v", fi.Mode().Perm(), fi.ModTime())
	}
	// #208: the real mtime is sealed in the header, and padding hides the size.
	f, _ := os.Open(p)
	info, err := Inspect(f, fi.Size(), k)
	_ = f.Close()
	if err != nil || !info.Meta.MTime.Equal(old) || info.PlainSize != int64(len(pt)) {
		t.Fatalf("inspect: %+v %v", info, err)
	}
	// idempotent
	if changed, err := ConvertFile(p, k, true); err != nil || changed {
		t.Fatalf("second encrypt: %v %v", changed, err)
	}
	if changed, err := ConvertFile(p, k, false); err != nil || !changed {
		t.Fatalf("decrypt: %v %v", changed, err)
	}
	back, _ := os.ReadFile(p)
	if !bytes.Equal(back, pt) {
		t.Fatal("round trip mismatch")
	}
	if fi, _ := os.Stat(p); !fi.ModTime().Equal(old) {
		t.Fatalf("decrypt did not restore the mtime: %v", fi.ModTime())
	}
	if changed, err := ConvertFile(p, k, false); err != nil || changed {
		t.Fatalf("second decrypt: %v %v", changed, err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("temp files left behind: %v", ents)
	}
}

func TestConvertFileWrongKeyLeavesFileIntact(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.md")
	ct, _ := Seal(testKey(t), []byte("secret"))
	_ = os.WriteFile(p, ct, 0o644)
	if _, err := ConvertFile(p, testKey(t), false); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
	after, _ := os.ReadFile(p)
	if !bytes.Equal(after, ct) {
		t.Fatal("file modified despite failure")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("temp file left: %v", ents)
	}
}

func TestConvertFileMissingAndDir(t *testing.T) {
	if _, err := ConvertFile(filepath.Join(t.TempDir(), "nope"), testKey(t), true); err == nil {
		t.Fatal("missing file must error")
	}
	if _, err := ConvertFile(t.TempDir(), testKey(t), true); err == nil {
		t.Fatal("directory must error")
	}
}

func TestConvertFileEmpty(t *testing.T) {
	p := filepath.Join(t.TempDir(), "e.md")
	_ = os.WriteFile(p, nil, 0o644)
	k := testKey(t)
	if ch, err := ConvertFile(p, k, true); err != nil || !ch {
		t.Fatalf("%v %v", ch, err)
	}
	if ch, err := ConvertFile(p, k, false); err != nil || !ch {
		t.Fatalf("%v %v", ch, err)
	}
	if b, _ := os.ReadFile(p); len(b) != 0 {
		t.Fatal("empty file changed")
	}
}
