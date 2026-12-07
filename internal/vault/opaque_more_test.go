package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
)

func TestResealWithPathFailures(t *testing.T) {
	k := nameKey(t)
	dir := t.TempDir()
	if err := resealWithPath(filepath.Join(dir, "missing"), k, "a.md"); err == nil {
		t.Fatal("a missing file was resealed")
	}
	plain := filepath.Join(dir, "plain")
	_ = os.WriteFile(plain, []byte("not sealed"), 0o644)
	if err := resealWithPath(plain, k, "a.md"); err == nil {
		t.Fatal("a plain file was resealed")
	}
	ct, _ := crypt.Seal(nameKey(t), []byte("other key"))
	foreign := filepath.Join(dir, "foreign")
	_ = os.WriteFile(foreign, ct, 0o644)
	if err := resealWithPath(foreign, k, "a.md"); err == nil {
		t.Fatal("a file sealed under another key was resealed")
	}
	good, _ := crypt.SealMeta(k, []byte("body"), crypt.Meta{Path: "old.md"})
	p := filepath.Join(dir, "good")
	_ = os.WriteFile(p, good, 0o640)
	if err := resealWithPath(p, k, "new.md"); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(p)
	defer func() { _ = f.Close() }()
	fi, _ := f.Stat()
	info, err := crypt.Inspect(f, fi.Size(), k)
	if err != nil || info.Meta.Path != "new.md" || info.PlainSize != 4 || fi.Mode().Perm() != 0o640 {
		t.Fatalf("resealed: %+v %v mode %v", info, err, fi.Mode().Perm())
	}
}

// A rename still succeeds when the header refresh cannot run: the manifest
// is authoritative and the failure is only logged.
func TestOpaqueRenameSurvivesAMissingFileForTheHeaderRefresh(t *testing.T) {
	v, root, k := opaqueVault(t)
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	idx, _ := OpenNames(root, k)
	id, _ := idx.Lookup("a.md")
	if err := os.Remove(filepath.Join(root, FileFor(id))); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("a.md", "b.md"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if _, ok := mustIndex(t, v).Lookup("b.md"); !ok {
		t.Fatal("the index did not follow the rename")
	}
}

func mustIndex(t *testing.T, v *Vault) *NameIndex {
	t.Helper()
	idx, err := v.index()
	if err != nil || idx == nil {
		t.Fatalf("index: %v %v", idx, err)
	}
	return idx
}

func TestOpaqueRefusesToShadowAPlainFileOrFolder(t *testing.T) {
	v, root, _ := opaqueVault(t)
	_ = os.MkdirAll(filepath.Join(root, "legacydir"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "legacy.md"), []byte("old"), 0o644)
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	_, _ = v.Write("f/b.md", []byte("y"), WriteOpts{})

	if err := v.Rename("a.md", "legacy.md"); !errors.Is(err, ErrConflict) {
		t.Fatalf("rename onto a plain note: %v", err)
	}
	if err := v.RenameDir("f", "legacydir"); !errors.Is(err, ErrConflict) {
		t.Fatalf("rename onto a plain folder: %v", err)
	}
	if err := v.Mkdir("legacydir"); !errors.Is(err, ErrConflict) {
		t.Fatalf("mkdir over a plain folder: %v", err)
	}
	if _, err := v.Write("f", []byte("z"), WriteOpts{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a note over a folder: %v", err)
	}
	// The failed write left no ghost entry.
	if _, ok := mustIndex(t, v).Lookup("f"); ok {
		t.Fatal("ghost index entry after a refused write")
	}
}

// The plain skeleton a conversion leaves behind is removed with the folder.
func TestOpaqueRemoveDirAlsoClearsPlainSkeleton(t *testing.T) {
	v, root, _ := opaqueVault(t)
	_ = v.Mkdir("both")
	_ = os.MkdirAll(filepath.Join(root, "both", "sub"), 0o755)
	if err := v.RemoveDir("both"); err == nil {
		// Mkdir refused above if the plain folder existed; here it did not.
		if _, err := os.Stat(filepath.Join(root, "both")); err == nil {
			t.Fatal("plain skeleton survived")
		}
	}
	// Plain skeleton with an indexed folder of the same name.
	_ = os.MkdirAll(filepath.Join(root, "x", "y"), 0o755)
	_, _ = v.Write("x/note.md", []byte("n"), WriteOpts{})
	_ = mustIndex(t, v).AddDir("x/y")
	if err := v.RemoveDir("x/y"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "x", "y")); err == nil {
		t.Fatal("plain folder survived")
	}
}

func TestOpaqueStatAndReadOfMissingNotes(t *testing.T) {
	v, _, _ := opaqueVault(t)
	if _, _, err := v.Stat("none.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Stat: %v", err)
	}
	if _, err := v.Read("none.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Read: %v", err)
	}
	if _, err := v.Read("dir"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Read of nothing: %v", err)
	}
	_ = v.Mkdir("dir")
	if _, err := v.Read("dir"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Read of a virtual folder: %v", err)
	}
}

// A vault with encryption off ignores the opaque machinery.
func TestPlainVaultNeverUsesTheIndex(t *testing.T) {
	root := t.TempDir()
	v := Open(root)
	if err := os.WriteFile(filepath.Join(root, ManifestFile), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if idx, err := v.index(); idx != nil || err != nil {
		t.Fatalf("index = %v %v", idx, err)
	}
	if _, err := v.Write("a.md", []byte("x"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "a.md"))
	if !bytes.Equal(raw, []byte("x")) {
		t.Fatal("plain vault did not write plain")
	}
}
