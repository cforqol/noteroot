package crypt

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStateInspectFile(t *testing.T) {
	k := testKey(t)
	dir := t.TempDir()
	enc := filepath.Join(dir, "enc")
	plain := filepath.Join(dir, "plain")
	ct, _ := SealMeta(k, []byte("hello"), Meta{Path: "a.md"})
	_ = os.WriteFile(enc, ct, 0o644)
	_ = os.WriteFile(plain, []byte("hello"), 0o644)
	unlocked := State{Enabled: true, Key: &k}

	if info, ok := unlocked.InspectFile(enc, int64(len(ct))); !ok || info.PlainSize != 5 || info.Meta.Path != "a.md" {
		t.Fatalf("encrypted: %+v %v", info, ok)
	}
	if _, ok := unlocked.InspectFile(plain, 5); ok {
		t.Fatal("plain file reported as encrypted")
	}
	if _, ok := unlocked.InspectFile(filepath.Join(dir, "missing"), 5); ok {
		t.Fatal("missing file inspected")
	}
	if _, ok := (State{Enabled: true}).InspectFile(enc, int64(len(ct))); ok {
		t.Fatal("locked state inspected a file")
	}
	if _, ok := (State{}).InspectFile(enc, int64(len(ct))); ok {
		t.Fatal("plain state inspected a file")
	}
	other := testKey(t)
	if _, ok := (State{Enabled: true, Key: &other}).InspectFile(enc, int64(len(ct))); ok {
		t.Fatal("wrong key inspected a file")
	}
}
