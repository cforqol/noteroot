package vault

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
)

// breakManifestSave makes every later NameIndex.Save fail: the rename onto
// the manifest path cannot replace a non-empty directory.
func breakManifestSave(t *testing.T, root string) {
	t.Helper()
	m := filepath.Join(root, ManifestFile)
	if err := os.Remove(m); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(m, "block"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestOpaqueTrashPutRollsBackWhenTheManifestCannotBeSaved(t *testing.T) {
	tr, v, root, dir := opaqueTrash(t)
	_, _ = v.Write("a.md", []byte("keep me"), WriteOpts{})
	idx := mustIndex(t, v)
	id, _ := idx.Lookup("a.md")
	breakManifestSave(t, root)
	if _, err := tr.Put("a.md", WriteOpts{}); err == nil {
		t.Fatal("Put succeeded although the manifest could not be saved")
	}
	if _, err := os.Stat(filepath.Join(root, FileFor(id))); err != nil {
		t.Fatal("the note file was not put back")
	}
	if got, _ := idx.Lookup("a.md"); got != id {
		t.Fatal("the index forgot the note")
	}
	if left := trashFiles(t, dir); len(left) != 0 {
		t.Fatalf("trash not rolled back: %v", left)
	}
}

func TestOpaqueTrashRestoreRollsBackWhenTheManifestCannotBeSaved(t *testing.T) {
	tr, v, root, dir := opaqueTrash(t)
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	es, _ := tr.Put("a.md", WriteOpts{})
	breakManifestSave(t, root)
	if _, err := tr.Restore(es[0].Name); err == nil {
		t.Fatal("Restore succeeded although the manifest could not be saved")
	}
	if _, ok := mustIndex(t, v).Lookup("a.md"); ok {
		t.Fatal("the index kept a note that was put back in the trash")
	}
	if _, err := os.Stat(filepath.Join(dir, es[0].Name)); err != nil {
		t.Fatal("the trashed file was lost")
	}
}

func TestOpaqueTrashRestoreRejectsBadRecords(t *testing.T) {
	tr, v, _, dir := opaqueTrash(t)
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	es, _ := tr.Put("a.md", WriteOpts{})
	id := es[0].Name

	// A record that does not open.
	good, _ := os.ReadFile(filepath.Join(dir, id+".json"))
	_ = os.WriteFile(filepath.Join(dir, id+".json"), []byte("garbage"), 0o600)
	if _, err := tr.Restore(id); err == nil {
		t.Fatal("restored from a corrupt record")
	}
	// A record with no usable origin.
	k, _ := tr.vault.state().Require()
	bad := TrashEntry{Name: id, OrigPath: ".." + "/escape.md"}
	_ = writeSidecarSealed(filepath.Join(dir, id+".json"), bad, k)
	if _, err := tr.Restore(id); err == nil {
		t.Fatal("restored to an invalid origin")
	}
	_ = os.WriteFile(filepath.Join(dir, id+".json"), good, 0o600)
	// A file already sits under that id.
	idx := mustIndex(t, v)
	_, _ = v.Write("other.md", []byte("o"), WriteOpts{})
	otherID, _ := idx.Lookup("other.md")
	_ = os.Rename(filepath.Join(dir, id), filepath.Join(dir, otherID))
	_ = os.Rename(filepath.Join(dir, id+".json"), filepath.Join(dir, otherID+".json"))
	if _, err := tr.Restore(otherID); err == nil {
		t.Fatal("restored over a live file")
	}
}

func TestOpaqueEntryInAPlainVaultIsRefused(t *testing.T) {
	v, root, k := encVault(t) // no manifest: the plain-named layout
	dir := filepath.Join(t.TempDir(), "trash")
	_ = os.MkdirAll(dir, 0o755)
	id := NewID()
	ct, _ := crypt.Seal(k, []byte("x"))
	_ = os.WriteFile(filepath.Join(dir, id), ct, 0o644)
	_ = writeSidecarSealed(filepath.Join(dir, id+".json"), TrashEntry{Name: id, OrigPath: "a.md"}, k)
	tr := OpenTrash(v, dir)
	if _, err := tr.Restore(id); err == nil {
		t.Fatal("an opaque entry was restored into a plain-layout vault")
	}
	_ = root
}

func TestOpaqueTrashFolderWithPlainNotesInside(t *testing.T) {
	tr, v, root, _ := opaqueTrash(t)
	_, _ = v.Write("proj/new.md", []byte("n"), WriteOpts{})
	_ = os.MkdirAll(filepath.Join(root, "proj"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "proj", "old.md"), []byte("o"), 0o644)
	es, err := tr.Put("proj", WriteOpts{})
	if err != nil || len(es) != 2 {
		t.Fatalf("Put = %+v %v", es, err)
	}
	if _, err := tr.Put("empty-dir-that-is-not-there", WriteOpts{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := v.Mkdir("only-a-folder"); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Put("only-a-folder", WriteOpts{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a folder with no notes: %v", err)
	}
}

func TestOpaqueTrashPutWithBaseShaOnALockedKey(t *testing.T) {
	tr, v, root, _ := opaqueTrash(t)
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	// A file that vanished from disk but is still indexed.
	id, _ := mustIndex(t, v).Lookup("a.md")
	_ = os.Remove(filepath.Join(root, FileFor(id)))
	if _, err := tr.Put("a.md", WriteOpts{BaseSha: "abc"}); err == nil {
		t.Fatal("trashed a note whose file is gone")
	}
}
