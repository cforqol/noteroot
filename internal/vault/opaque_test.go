package vault

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"noteroot/internal/crypt"
)

// opaqueVault is an encrypted vault in the opaque layout.
func opaqueVault(t *testing.T) (*Vault, string, crypt.Key) {
	t.Helper()
	v, root, k := encVault(t)
	if err := InitOpaque(root); err != nil {
		t.Fatal(err)
	}
	return v, root, k
}

// diskNames lists every path under root relative to it.
func diskNames(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && p != root {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func TestOpaqueWriteStoresOnlyIDsOnDisk(t *testing.T) {
	v, root, k := opaqueVault(t)
	body := []byte("# plan\nTOP-SECRET")
	res, err := v.Write("clients/acme/q4-layoffs.md", body, WriteOpts{})
	if err != nil || !res.Created || res.Sha != shaHex(body) {
		t.Fatalf("Write = %+v %v", res, err)
	}
	for _, n := range diskNames(t, root) {
		if strings.Contains(n, "acme") || strings.Contains(n, "layoffs") || strings.Contains(n, "clients") || strings.HasSuffix(n, ".md") {
			t.Fatalf("disk shows a name: %q (all: %v)", n, diskNames(t, root))
		}
	}
	idx, _ := OpenNames(root, k)
	id, ok := idx.Lookup("clients/acme/q4-layoffs.md")
	if !ok {
		t.Fatal("note not in the index")
	}
	raw, err := os.ReadFile(filepath.Join(root, FileFor(id)))
	if err != nil || bytes.Contains(raw, []byte("TOP-SECRET")) {
		t.Fatalf("stored file: %v", err)
	}
	got, err := v.Read("clients/acme/q4-layoffs.md")
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("Read = %q %v", got, err)
	}
	size, mtime, err := v.Stat("clients/acme/q4-layoffs.md")
	if err != nil || size != int64(len(body)) || mtime.IsZero() {
		t.Fatalf("Stat = %d %v %v", size, mtime, err)
	}
}

func TestOpaqueRewriteKeepsTheIDAndHonoursBaseSha(t *testing.T) {
	v, root, k := opaqueVault(t)
	_, _ = v.Write("a.md", []byte("one"), WriteOpts{})
	idx, _ := OpenNames(root, k)
	id1, _ := idx.Lookup("a.md")
	if res, err := v.Write("a.md", []byte("two"), WriteOpts{BaseSha: shaHex([]byte("one"))}); err != nil || res.Created {
		t.Fatalf("update = %+v %v", res, err)
	}
	if _, err := v.Write("a.md", []byte("three"), WriteOpts{BaseSha: shaHex([]byte("one"))}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base: %v", err)
	}
	if _, err := v.Write("fresh.md", []byte("x"), WriteOpts{BaseSha: "abc"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("base sha for a missing note: %v", err)
	}
	idx2, _ := OpenNames(root, k)
	if id2, _ := idx2.Lookup("a.md"); id2 != id1 {
		t.Fatal("an update changed the id")
	}
	if got, _ := v.Read("a.md"); string(got) != "two" {
		t.Fatalf("content = %q", got)
	}
}

func TestOpaqueTreeShowsRealNamesAndEmptyFolders(t *testing.T) {
	v, root, _ := opaqueVault(t)
	_, _ = v.Write("clients/acme/q4.md", []byte("x"), WriteOpts{})
	_, _ = v.Write("top.md", []byte("yy"), WriteOpts{})
	if err := v.Mkdir("ideas/later"); err != nil {
		t.Fatal(err)
	}
	// A note a conversion has not reached yet is still listed.
	if err := os.WriteFile(filepath.Join(root, "legacy.md"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	tree, err := v.Tree()
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	var walk func(*Node)
	walk = func(n *Node) {
		for _, c := range n.Children {
			paths = append(paths, c.Path)
			walk(c)
		}
	}
	walk(tree)
	want := "clients,clients/acme,clients/acme/q4.md,ideas,ideas/later,legacy.md,top.md"
	if got := strings.Join(paths, ","); got != want {
		t.Fatalf("tree = %s\nwant   %s", got, want)
	}
	for _, c := range tree.Children {
		if c.Path == "top.md" && (c.Size != 2 || c.ModTime == 0) {
			t.Fatalf("node = %+v", c)
		}
	}
}

func TestOpaqueRenameKeepsTheFileAndRefreshesTheHeader(t *testing.T) {
	v, root, k := opaqueVault(t)
	_, _ = v.Write("a.md", []byte("body"), WriteOpts{})
	before := diskNames(t, root)
	if err := v.Rename("a.md", "deep/er/b.md"); err != nil {
		t.Fatal(err)
	}
	for _, n := range diskNames(t, root) {
		if strings.Contains(n, "deep") || strings.HasSuffix(n, ".md") {
			t.Fatalf("rename leaked a name to disk: %q", n)
		}
	}
	if len(diskNames(t, root)) != len(before) {
		t.Fatalf("rename changed the file set: %v -> %v", before, diskNames(t, root))
	}
	if _, err := v.Read("a.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old path: %v", err)
	}
	if got, _ := v.Read("deep/er/b.md"); string(got) != "body" {
		t.Fatalf("new path content = %q", got)
	}
	// The sealed header carries the new path: the index survives losing
	// its manifest.
	if err := os.Remove(filepath.Join(root, ManifestFile)); err != nil {
		t.Fatal(err)
	}
	forgetNamesForTest(root)
	idx, err := OpenNames(root, k)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := idx.Lookup("deep/er/b.md"); !ok || len(idx.List()) != 1 {
		t.Fatalf("rebuild after rename: %+v", idx.List())
	}
	if err := v.Rename("missing.md", "z.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename missing: %v", err)
	}
	_, _ = v.Write("c.md", []byte("c"), WriteOpts{})
	if err := v.Rename("c.md", "deep/er/b.md"); !errors.Is(err, ErrConflict) {
		t.Fatalf("rename onto a note: %v", err)
	}
	if err := v.Rename("c.md", "c.md"); err != nil {
		t.Fatalf("rename to itself: %v", err)
	}
}

func TestOpaqueFolderOperations(t *testing.T) {
	v, _, _ := opaqueVault(t)
	_, _ = v.Write("proj/a.md", []byte("a"), WriteOpts{})
	_, _ = v.Write("proj/sub/b.md", []byte("b"), WriteOpts{})
	if ok, err := v.IsDir("proj"); err != nil || !ok {
		t.Fatalf("IsDir(proj) = %v %v", ok, err)
	}
	if ok, err := v.IsDir("proj/a.md"); err != nil || ok {
		t.Fatalf("IsDir(note) = %v %v", ok, err)
	}
	if _, err := v.IsDir("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("IsDir(missing): %v", err)
	}
	if err := v.Mkdir("proj"); !errors.Is(err, ErrConflict) {
		t.Fatalf("Mkdir existing: %v", err)
	}
	if err := v.Mkdir("proj/a.md"); err == nil {
		t.Fatal("a folder named like a note was created")
	}
	if err := v.Mkdir("proj/sub/b"); err != nil {
		t.Fatalf("Mkdir beside a note: %v", err)
	}
	if err := v.RenameDir("proj", "archive/proj"); err != nil {
		t.Fatal(err)
	}
	if got, _ := v.Read("archive/proj/sub/b.md"); string(got) != "b" {
		t.Fatalf("moved note = %q", got)
	}
	if err := v.RenameDir("archive", "archive/inner"); !errors.Is(err, ErrConflict) {
		t.Fatalf("into itself: %v", err)
	}
	if err := v.RenameDir("missing", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename missing folder: %v", err)
	}
	if err := v.RenameDir("archive/proj/a.md", "x"); !errors.Is(err, ErrNotFile) {
		t.Fatalf("rename a note as a folder: %v", err)
	}
	if err := v.RemoveDir("archive"); !errors.Is(err, ErrConflict) {
		t.Fatalf("remove a folder with notes: %v", err)
	}
	if err := v.Mkdir("empty/deeper"); err != nil {
		t.Fatal(err)
	}
	if err := v.RemoveDir("empty"); err != nil {
		t.Fatalf("remove empty tree: %v", err)
	}
	if ok, _ := v.IsDir("empty"); ok {
		t.Fatal("removed folder still exists")
	}
	if err := v.RemoveDir("empty"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove twice: %v", err)
	}
}

func TestOpaqueLockedVaultRefusesEverything(t *testing.T) {
	v, root, _ := opaqueVault(t)
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	crypt.Keys.Lock(root)
	checks := map[string]error{}
	_, err := v.Read("a.md")
	checks["Read"] = err
	_, _, err = v.Stat("a.md")
	checks["Stat"] = err
	_, err = v.Tree()
	checks["Tree"] = err
	_, err = v.Write("b.md", []byte("y"), WriteOpts{})
	checks["Write"] = err
	checks["Rename"] = v.Rename("a.md", "c.md")
	checks["Mkdir"] = v.Mkdir("d")
	checks["RenameDir"] = v.RenameDir("d", "e")
	_, err = v.IsDir("d")
	checks["IsDir"] = err
	checks["RemoveDir"] = v.RemoveDir("d")
	for name, err := range checks {
		if !errors.Is(err, crypt.ErrLocked) {
			t.Errorf("%s while locked: %v, want ErrLocked", name, err)
		}
	}
	// Unlocking brings everything back.
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{7}, 32))
	crypt.Keys.Unlock(root, k)
	if got, err := v.Read("a.md"); err != nil || string(got) != "x" {
		t.Fatalf("after unlock: %q %v", got, err)
	}
}

// A note not yet converted is read from its plain path, and writing it
// replaces it with the opaque file.
func TestOpaqueFallsBackToLegacyFiles(t *testing.T) {
	v, root, _ := opaqueVault(t)
	if err := os.MkdirAll(filepath.Join(root, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(root, "old", "n.md")
	if err := os.WriteFile(legacy, []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Read("old/n.md"); err != nil || string(got) != "legacy" {
		t.Fatalf("legacy Read = %q %v", got, err)
	}
	if size, _, err := v.Stat("old/n.md"); err != nil || size != 6 {
		t.Fatalf("legacy Stat = %d %v", size, err)
	}
	if _, err := v.Write("old/n.md", []byte("new"), WriteOpts{BaseSha: shaHex([]byte("legacy"))}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("the plain file survived the write")
	}
	if got, _ := v.Read("old/n.md"); string(got) != "new" {
		t.Fatalf("after write = %q", got)
	}
}

func TestOpaqueConcurrentWritesKeepTheManifestConsistent(t *testing.T) {
	v, root, k := opaqueVault(t)
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := v.Write(fmt.Sprintf("d%d/n%d.md", i%4, i), []byte("x"), WriteOpts{}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	forgetNamesForTest(root)
	idx, err := OpenNames(root, k)
	if err != nil || idx.Rebuilt() || len(idx.List()) != 24 {
		t.Fatalf("manifest after concurrent writes: %d notes, rebuilt=%v, %v", len(idx.List()), idx.Rebuilt(), err)
	}
}

func TestInitOpaqueNeedsAnUnlockedKeyAndIsIdempotent(t *testing.T) {
	root := t.TempDir()
	if err := InitOpaque(root); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("no key: %v", err)
	}
	v, root2, _ := encVault(t)
	if err := InitOpaque(root2); err != nil {
		t.Fatal(err)
	}
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	if err := InitOpaque(root2); err != nil {
		t.Fatalf("second init: %v", err)
	}
	if got, err := v.Read("a.md"); err != nil || string(got) != "x" {
		t.Fatalf("init over a live index lost data: %q %v", got, err)
	}
	if !IsOpaque(root2) || IsOpaque(root) {
		t.Fatal("IsOpaque")
	}
}

// Dropping the key from the ring drops the cached index with its key copy.
func TestKeyringReleaseDropsTheCachedIndex(t *testing.T) {
	v, root, _ := opaqueVault(t)
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	if !namesCached(root) {
		t.Fatal("index not cached after use")
	}
	crypt.Keys.Lock(root)
	if namesCached(root) {
		t.Fatal("index survived the lock")
	}
}

// Two writes that both create the same new folder must both succeed: the
// loser of the mkdir race sees "file exists" and carries on (it used to fail
// the write with a 500).
func TestConcurrentFirstWritesIntoANewFolderBothSucceed(t *testing.T) {
	v, _, _ := opaqueVault(t)
	for round := 0; round < 30; round++ {
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				if _, err := v.Write(fmt.Sprintf("r%d/n%d.md", round, i), []byte("x"), WriteOpts{}); err != nil {
					t.Errorf("round %d note %d: %v", round, i, err)
				}
			}(i)
		}
		wg.Wait()
		if t.Failed() {
			return
		}
	}
}
