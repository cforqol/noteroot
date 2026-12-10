package vault

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

func nameKey(t *testing.T) crypt.Key {
	t.Helper()
	var k crypt.Key
	if _, err := rand.Read(k[:]); err != nil {
		t.Fatal(err)
	}
	return k
}

func openNames(t *testing.T) (*NameIndex, string, crypt.Key) {
	t.Helper()
	root := t.TempDir()
	k := nameKey(t)
	n, err := OpenNames(root, k)
	if err != nil {
		t.Fatal(err)
	}
	return n, root, k
}

// writeOpaque stores a sealed note the way the vault will: under its id,
// with its path in the header.
func writeOpaque(t *testing.T, root string, k crypt.Key, id, rel string, mtime time.Time, body string) {
	t.Helper()
	ct, err := crypt.SealMeta(k, []byte(body), crypt.Meta{Path: rel, MTime: mtime})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, FileFor(id))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, ct, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFileForIsOpaqueAndSharded(t *testing.T) {
	id := NewID()
	if len(id) != 32 || !validID(id) {
		t.Fatalf("id = %q", id)
	}
	f := FileFor(id)
	if f != id[:2]+"/"+id || strings.Contains(f, ".") {
		t.Fatalf("file = %q", f)
	}
	if NewID() == id {
		t.Fatal("ids repeat")
	}
	for _, bad := range []string{"", "../etc/passwd", strings.Repeat("g", 32), strings.Repeat("a", 31)} {
		if validID(bad) {
			t.Errorf("validID(%q)", bad)
		}
	}
}

func TestNameIndexMapsPathsToIDs(t *testing.T) {
	n, _, _ := openNames(t)
	id, created, err := n.Ensure("clients/acme/q4.md")
	if err != nil || !created || !validID(id) {
		t.Fatalf("Ensure = %q %v %v", id, created, err)
	}
	again, created, _ := n.Ensure("clients/acme/q4.md")
	if again != id || created {
		t.Fatalf("second Ensure = %q %v", again, created)
	}
	if got, ok := n.Lookup("clients/acme/q4.md"); !ok || got != id {
		t.Fatalf("Lookup = %q %v", got, ok)
	}
	if p, ok := n.PathOf(id); !ok || p != "clients/acme/q4.md" {
		t.Fatalf("PathOf = %q %v", p, ok)
	}
	if _, ok := n.Lookup("nope.md"); ok {
		t.Fatal("unknown path found")
	}
	if got := n.Dirs(); len(got) != 2 || got[0] != "clients" || got[1] != "clients/acme" {
		t.Fatalf("Dirs = %v", got)
	}
}

func TestNameIndexRenameMoveAndConflict(t *testing.T) {
	n, _, _ := openNames(t)
	id, _, _ := n.Ensure("a.md")
	other, _, _ := n.Ensure("b.md")
	if err := n.Rename("a.md", "b.md"); !errors.Is(err, ErrConflict) {
		t.Fatalf("rename onto existing: %v", err)
	}
	if err := n.Rename("missing.md", "z.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename missing: %v", err)
	}
	if err := n.Rename("a.md", "deep/er/c.md"); err != nil {
		t.Fatal(err)
	}
	if got, _ := n.Lookup("deep/er/c.md"); got != id {
		t.Fatal("rename changed the id")
	}
	if _, ok := n.Lookup("a.md"); ok {
		t.Fatal("old path still resolves")
	}
	if got, _ := n.Lookup("b.md"); got != other {
		t.Fatal("bystander changed")
	}
}

func TestNameIndexRenameDirMovesDescendantsOnly(t *testing.T) {
	n, _, _ := openNames(t)
	a, _, _ := n.Ensure("proj/a.md")
	b, _, _ := n.Ensure("proj/sub/b.md")
	c, _, _ := n.Ensure("project/c.md")
	if err := n.AddDir("proj/empty"); err != nil {
		t.Fatal(err)
	}
	if err := n.RenameDir("proj", "archive/proj"); err != nil {
		t.Fatal(err)
	}
	for path, id := range map[string]string{"archive/proj/a.md": a, "archive/proj/sub/b.md": b, "project/c.md": c} {
		if got, ok := n.Lookup(path); !ok || got != id {
			t.Errorf("%s -> %q %v", path, got, ok)
		}
	}
	if !n.IsDir("archive/proj/empty") || n.IsDir("proj/empty") {
		t.Fatalf("empty folder not moved: %v", n.Dirs())
	}
	if err := n.RenameDir("archive", "project"); !errors.Is(err, ErrConflict) {
		t.Fatalf("rename onto an existing folder: %v", err)
	}
	if err := n.RenameDir("nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename missing folder: %v", err)
	}
}

func TestNameIndexRemoveAndDirs(t *testing.T) {
	n, _, _ := openNames(t)
	id, _, _ := n.Ensure("d/a.md")
	if removed, ok := n.Remove("d/a.md"); !ok || removed != id {
		t.Fatalf("Remove = %q %v", removed, ok)
	}
	if _, ok := n.Remove("d/a.md"); ok {
		t.Fatal("removed twice")
	}
	if err := n.AddDir("d"); err != nil {
		t.Fatal(err)
	}
	if !n.IsDir("d") {
		t.Fatal("explicit empty folder lost")
	}
	if err := n.RemoveDir("d"); err != nil {
		t.Fatal(err)
	}
	_, _, _ = n.Ensure("e/f.md")
	if err := n.RemoveDir("e"); !errors.Is(err, ErrConflict) {
		t.Fatalf("removing a folder with notes: %v", err)
	}
	if err := n.RemoveDir("gone"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removing a missing folder: %v", err)
	}
}

func TestNameIndexSaveLoadRoundTripAndNoPlaintextOnDisk(t *testing.T) {
	n, root, k := openNames(t)
	id, _, _ := n.Ensure("clients/acme/q4-layoffs.md")
	_ = n.AddDir("secret-empty")
	writeOpaque(t, root, k, id, "clients/acme/q4-layoffs.md", time.Now(), "body")
	if err := n.Save(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("acme")) || bytes.Contains(raw, []byte("secret-empty")) {
		t.Fatal("manifest is not sealed")
	}
	if fi, _ := os.Stat(filepath.Join(root, ManifestFile)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("manifest mode = %v", fi.Mode().Perm())
	}
	back, err := OpenNames(root, k)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := back.Lookup("clients/acme/q4-layoffs.md"); !ok || got != id {
		t.Fatalf("reloaded Lookup = %q %v", got, ok)
	}
	if !back.IsDir("secret-empty") {
		t.Fatal("empty folder lost across reload")
	}
	if back.Rebuilt() {
		t.Fatal("a good manifest was rebuilt")
	}
}

func TestNameIndexRebuildsFromHeadersWhenManifestLostOrCorrupt(t *testing.T) {
	for _, mode := range []string{"lost", "corrupt", "wrong-key-file"} {
		t.Run(mode, func(t *testing.T) {
			n, root, k := openNames(t)
			a, b := NewID(), NewID()
			writeOpaque(t, root, k, a, "x/a.md", time.Now(), "a")
			writeOpaque(t, root, k, b, "b.md", time.Now(), "b")
			// Files that are not notes of this layout are left alone.
			_ = os.WriteFile(filepath.Join(root, "plain.md"), []byte("plain"), 0o644)
			_ = n.Save()
			m := filepath.Join(root, ManifestFile)
			switch mode {
			case "lost":
				_ = os.Remove(m)
			case "corrupt":
				_ = os.WriteFile(m, []byte("garbage"), 0o600)
			case "wrong-key-file":
				ct, _ := crypt.Seal(nameKey(t), []byte(`{"v":1}`))
				_ = os.WriteFile(m, ct, 0o600)
			}
			re, err := OpenNames(root, k)
			if err != nil {
				t.Fatal(err)
			}
			if !re.Rebuilt() {
				t.Fatal("not reported as rebuilt")
			}
			if got, _ := re.Lookup("x/a.md"); got != a {
				t.Fatalf("a = %q", got)
			}
			if got, _ := re.Lookup("b.md"); got != b {
				t.Fatalf("b = %q", got)
			}
			if _, ok := re.Lookup("plain.md"); ok {
				t.Fatal("a plain file was adopted")
			}
			if _, err := os.Stat(m); err != nil {
				t.Fatal("rebuild did not write the manifest back")
			}
		})
	}
}

// A crash between writing a converted copy and removing the old file
// leaves two ids for one path; the newer header wins, the other is reported.
func TestRebuildResolvesDuplicatePathsByNewestHeader(t *testing.T) {
	root := t.TempDir()
	k := nameKey(t)
	old, fresh := NewID(), NewID()
	writeOpaque(t, root, k, old, "dup.md", time.Now().Add(-time.Hour), "old")
	writeOpaque(t, root, k, fresh, "dup.md", time.Now(), "new")
	n, err := OpenNames(root, k)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := n.Lookup("dup.md"); got != fresh {
		t.Fatalf("kept %q, want the newest %q", got, fresh)
	}
	if orph := n.Orphans(); len(orph) != 1 || orph[0] != old {
		t.Fatalf("orphans = %v", orph)
	}
}

func TestOpenNamesRejectsAWrongKeyOnARealManifest(t *testing.T) {
	n, root, _ := openNames(t)
	_, _, _ = n.Ensure("a.md")
	_ = n.Save()
	// Another key cannot read the manifest and finds no notes to rebuild
	// from: that is an empty index, never a panic or a leak.
	other, err := OpenNames(root, nameKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(other.List()) != 0 {
		t.Fatal("a wrong key listed notes")
	}
}

func TestNameIndexListIsSortedAndStable(t *testing.T) {
	n, _, _ := openNames(t)
	for _, p := range []string{"b.md", "a/z.md", "a.md"} {
		_, _, _ = n.Ensure(p)
	}
	got := n.List()
	var paths []string
	for _, e := range got {
		paths = append(paths, e.Path)
	}
	if strings.Join(paths, ",") != "a.md,a/z.md,b.md" {
		t.Fatalf("List = %v", paths)
	}
}

func TestEnsureRejectsAnInvalidPath(t *testing.T) {
	n, _, _ := openNames(t)
	for _, bad := range []string{"", escapingPath, "/abs.md", ".git/config"} {
		if _, _, err := n.Ensure(bad); err == nil {
			t.Errorf("Ensure(%q) accepted", bad)
		}
	}
}
