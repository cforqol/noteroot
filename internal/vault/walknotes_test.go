package vault

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

func TestNotePathsAndWalkNotesCoverBothLayouts(t *testing.T) {
	v, root, _ := opaqueVault(t)
	_, _ = v.Write("b/two.md", []byte("2"), WriteOpts{})
	_, _ = v.Write("a.md", []byte("1"), WriteOpts{})
	_, _ = v.Write("data.bin", []byte("not a note"), WriteOpts{})
	writePlain(t, root, "legacy/old.md", "old", time.Now())
	writePlain(t, root, ".hidden.md", "hidden", time.Now())

	got, err := v.NotePaths()
	if err != nil || strings.Join(got, ",") != "a.md,b/two.md,legacy/old.md" {
		t.Fatalf("NotePaths = %v %v", got, err)
	}
	var seen []string
	if err := v.WalkNotes(func(rel string) error { seen = append(seen, rel); return nil }); err != nil || len(seen) != 3 {
		t.Fatalf("WalkNotes = %v %v", seen, err)
	}
	// SkipAll stops quietly, any other error is returned.
	n := 0
	if err := v.WalkNotes(func(string) error { n++; return filepath.SkipAll }); err != nil || n != 1 {
		t.Fatalf("SkipAll: %d %v", n, err)
	}
	boom := errors.New("boom")
	if err := v.WalkNotes(func(string) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("error not returned: %v", err)
	}
}

func TestNotePathsOfAPlainVaultAndAMissingRoot(t *testing.T) {
	root := t.TempDir()
	writePlain(t, root, "x/y.md", "y", time.Now())
	if got, err := Open(root).NotePaths(); err != nil || len(got) != 1 || got[0] != "x/y.md" {
		t.Fatalf("plain NotePaths = %v %v", got, err)
	}
	if _, err := Open(filepath.Join(root, "missing")).NotePaths(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing root: %v", err)
	}
}

func TestNotePathsLockedAndReadNote(t *testing.T) {
	v, root, k := opaqueVault(t)
	big := strings.Repeat("0123456789abcdef", (MaxReadBytes+1024)/16)
	c, _ := v.NewOpaqueConverter()
	writePlain(t, root, "big.md", big, time.Now())
	_, _ = c.Encrypt("big.md")
	_ = c.Finish(true)
	if _, err := v.Read("big.md"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Read of a big note: %v", err)
	}
	if got, err := v.ReadNote("big.md"); err != nil || len(got) != len(big) {
		t.Fatalf("ReadNote = %d %v", len(got), err)
	}
	if _, err := v.ReadNote(escapingPath); err == nil {
		t.Fatal("an invalid path was read")
	}
	if _, err := v.ReadNote("missing.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing note: %v", err)
	}
	crypt.Keys.Lock(root)
	if _, err := v.NotePaths(); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("locked NotePaths: %v", err)
	}
	if _, err := v.ReadNote("big.md"); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("locked ReadNote: %v", err)
	}
	if _, err := v.GitPath("big.md"); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("locked GitPath: %v", err)
	}
	crypt.Keys.Unlock(root, k)
}

// The path git tracks is the id file, and it does not change on rename.
func TestGitPathFollowsTheIDThroughARename(t *testing.T) {
	v, root, k := opaqueVault(t)
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	before, err := v.GitPath("a.md")
	if err != nil || !validID(filepath.Base(before)) {
		t.Fatalf("GitPath = %q %v", before, err)
	}
	if err := v.Rename("a.md", "z/b.md"); err != nil {
		t.Fatal(err)
	}
	after, _ := v.GitPath("z/b.md")
	if after != before {
		t.Fatalf("id path changed on rename: %q -> %q", before, after)
	}
	// An unknown path and a plain vault answer the path itself.
	if p, _ := v.GitPath("unknown.md"); p != "unknown.md" {
		t.Fatalf("unknown = %q", p)
	}
	if _, err := v.GitPath(escapingPath); err == nil {
		t.Fatal("an invalid path was accepted")
	}
	if p, err := Open(t.TempDir()).GitPath("a.md"); err != nil || p != "a.md" {
		t.Fatalf("plain = %q %v", p, err)
	}
	_, _ = root, k
	_ = os.Remove
}
