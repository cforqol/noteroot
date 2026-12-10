package vault

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

// #208: on disk an encrypted note shows a normalized mtime and a bucketed
// size; the vault API still reports the real ones.
func TestEncryptedNoteHidesSizeAndMTimeOnDisk(t *testing.T) {
	v, root, _ := encVault(t)
	before := time.Now().Add(-time.Second)
	res, err := v.Write("a.md", bytes.Repeat([]byte("x"), 1234), WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(root, "a.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(crypt.NormalizedTime) {
		t.Errorf("disk mtime = %v, want normalized", fi.ModTime())
	}
	if fi.Size() < 4096 {
		t.Errorf("disk size %d is not a bucket", fi.Size())
	}
	_, mtime, err := v.Stat("a.md")
	if err != nil || mtime.Before(before) {
		t.Errorf("Stat mtime = %v (%v), want about now", mtime, err)
	}
	if res.ModTime.Before(before) {
		t.Errorf("WriteResult.ModTime = %v", res.ModTime)
	}
	tree, err := v.Tree()
	if err != nil || tree.Children[0].ModTime < before.Unix() {
		t.Errorf("tree mtime: %+v %v", tree, err)
	}

	// A second note of a different length lands in the same bucket.
	_, _ = v.Write("b.md", bytes.Repeat([]byte("y"), 3000), WriteOpts{})
	fb, _ := os.Stat(filepath.Join(root, "b.md"))
	if fb.Size() != fi.Size() {
		t.Errorf("sizes differ across the bucket: %d vs %d", fb.Size(), fi.Size())
	}
}

// A locked vault falls back to what the disk shows instead of failing.
func TestLockedVaultStatFallsBack(t *testing.T) {
	v, root, _ := encVault(t)
	_, _ = v.Write("a.md", []byte("hi"), WriteOpts{})
	crypt.Keys.Lock(root)
	if _, _, err := v.Stat("a.md"); err != nil {
		t.Fatalf("locked stat: %v", err)
	}
}
