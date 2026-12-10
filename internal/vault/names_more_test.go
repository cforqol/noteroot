package vault

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

const escapingPath = ".." + "/x.md"

func TestAdoptRecordsAConvertedFile(t *testing.T) {
	n, _, _ := openNames(t)
	id := NewID()
	if err := n.Adopt(id, "a/b.md"); err != nil {
		t.Fatal(err)
	}
	if got, _ := n.Lookup("a/b.md"); got != id {
		t.Fatal("adopted id not found")
	}
	if err := n.Adopt(id, "a/b.md"); err != nil {
		t.Fatalf("adopting twice must be idempotent: %v", err)
	}
	if err := n.Adopt(id, "other.md"); !errors.Is(err, ErrConflict) {
		t.Fatalf("one id, two paths: %v", err)
	}
	if err := n.Adopt(NewID(), "a/b.md"); !errors.Is(err, ErrConflict) {
		t.Fatalf("one path, two ids: %v", err)
	}
	for _, bad := range []struct{ id, p string }{{"short", "a.md"}, {NewID(), escapingPath}} {
		if err := n.Adopt(bad.id, bad.p); err == nil {
			t.Errorf("Adopt(%q, %q) accepted", bad.id, bad.p)
		}
	}
}

func TestAddDirAndEnsureConflicts(t *testing.T) {
	n, _, _ := openNames(t)
	_, _, _ = n.Ensure("note.md")
	if err := n.AddDir("note.md"); !errors.Is(err, ErrConflict) {
		t.Fatalf("folder over a note: %v", err)
	}
	if err := n.AddDir(escapingPath); err == nil {
		t.Fatal("invalid folder accepted")
	}
	_ = n.AddDir("folder")
	if _, _, err := n.Ensure("folder"); !errors.Is(err, ErrConflict) {
		t.Fatalf("note over a folder: %v", err)
	}
	if err := n.Rename("note.md", "folder"); !errors.Is(err, ErrConflict) {
		t.Fatalf("rename onto a folder: %v", err)
	}
	if err := n.Rename("note.md", escapingPath); err == nil {
		t.Fatal("rename to an invalid path accepted")
	}
	if err := n.RenameDir("folder", "folder/inside"); !errors.Is(err, ErrConflict) {
		t.Fatalf("folder into itself: %v", err)
	}
	if err := n.RenameDir("folder", "note.md"); !errors.Is(err, ErrConflict) {
		t.Fatalf("folder onto a note: %v", err)
	}
	if err := n.RenameDir("folder", escapingPath); err == nil {
		t.Fatal("rename to an invalid folder accepted")
	}
}

// A manifest that parses but holds an invalid id or path is not trusted.
func TestLoadRejectsAMalformedManifest(t *testing.T) {
	for name, m := range map[string]manifest{
		"bad id":      {V: manifestVersion, Files: map[string]string{"nope": "a.md"}},
		"bad path":    {V: manifestVersion, Files: map[string]string{NewID(): escapingPath}},
		"unclean":     {V: manifestVersion, Files: map[string]string{NewID(): "a//b.md"}},
		"old version": {V: 99, Files: map[string]string{}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			k := nameKey(t)
			pt, _ := json.Marshal(m)
			ct, _ := crypt.Seal(k, pt)
			_ = os.WriteFile(filepath.Join(root, ManifestFile), ct, 0o600)
			writeOpaque(t, root, k, NewID(), "real.md", time.Now(), "x")
			n, err := OpenNames(root, k)
			if err != nil {
				t.Fatal(err)
			}
			if !n.Rebuilt() {
				t.Fatal("a malformed manifest was trusted")
			}
			if _, ok := n.Lookup("real.md"); !ok {
				t.Fatal("rebuild missed the real note")
			}
		})
	}
}

// Rebuild skips hidden directories (.git), misplaced files and headers
// whose path is not a valid vault path.
func TestRebuildSkipsWhatIsNotANote(t *testing.T) {
	root := t.TempDir()
	k := nameKey(t)
	writeOpaque(t, root, k, NewID(), "ok.md", time.Now(), "x")

	// In the wrong fan-out directory.
	wrong := NewID()
	ct, _ := crypt.SealMeta(k, []byte("x"), crypt.Meta{Path: "wrong.md"})
	_ = os.MkdirAll(filepath.Join(root, "zz"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "zz", wrong), ct, 0o644)

	// Inside .git.
	hidden := NewID()
	_ = os.MkdirAll(filepath.Join(root, ".git", hidden[:2]), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".git", hidden[:2], hidden), ct, 0o644)

	// A header path that escapes the vault.
	evil := NewID()
	bad, _ := crypt.SealMeta(k, []byte("x"), crypt.Meta{Path: escapingPath})
	_ = os.MkdirAll(filepath.Join(root, evil[:2]), 0o755)
	_ = os.WriteFile(filepath.Join(root, evil[:2], evil), bad, 0o644)

	// A sealed file with no path (a version 1 style note).
	nop := NewID()
	np, _ := crypt.Seal(k, []byte("x"))
	_ = os.MkdirAll(filepath.Join(root, nop[:2]), 0o755)
	_ = os.WriteFile(filepath.Join(root, nop[:2], nop), np, 0o644)

	n, err := OpenNames(root, k)
	if err != nil {
		t.Fatal(err)
	}
	if l := n.List(); len(l) != 1 || l[0].Path != "ok.md" {
		t.Fatalf("List = %+v", l)
	}
}

func TestSaveReportsAnUnwritableRoot(t *testing.T) {
	n, root, _ := openNames(t)
	_, _, _ = n.Ensure("a.md")
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := n.Save(); err == nil {
		t.Fatal("Save into a missing directory succeeded")
	}
}

func TestOpenNamesFailsWhenTheRootCannotBeRead(t *testing.T) {
	if _, err := OpenNames(filepath.Join(t.TempDir(), "missing"), nameKey(t)); err == nil {
		t.Fatal("a missing root opened")
	}
}
