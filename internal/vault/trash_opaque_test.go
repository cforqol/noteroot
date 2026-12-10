package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

func opaqueTrash(t *testing.T) (*Trash, *Vault, string, string) {
	t.Helper()
	v, root, _ := opaqueVault(t)
	dir := filepath.Join(t.TempDir(), "trash")
	return OpenTrash(v, dir), v, root, dir
}

func trashFiles(t *testing.T, dir string) []string {
	t.Helper()
	ents, _ := os.ReadDir(dir)
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func TestOpaqueTrashPutShowsNoNamesOnDisk(t *testing.T) {
	tr, v, root, dir := opaqueTrash(t)
	body := []byte("TOP-SECRET plan")
	_, _ = v.Write("clients/acme/q4-layoffs.md", body, WriteOpts{})
	idx := mustIndex(t, v)
	id, _ := idx.Lookup("clients/acme/q4-layoffs.md")

	es, err := tr.Put("clients/acme/q4-layoffs.md", WriteOpts{Actor: "alice"})
	if err != nil || len(es) != 1 {
		t.Fatalf("Put = %+v %v", es, err)
	}
	e := es[0]
	if e.Name != id || e.OrigPath != "clients/acme/q4-layoffs.md" || e.Actor != "alice" || e.Size != int64(len(body)) || e.Sha != shaHex(body) {
		t.Fatalf("entry = %+v", e)
	}
	for _, n := range trashFiles(t, dir) {
		if strings.Contains(n, "acme") || strings.Contains(n, "layoffs") || strings.HasSuffix(n, ".md") {
			t.Fatalf("trash shows a name: %q", n)
		}
	}
	side, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil || !crypt.IsEncrypted(side) || bytes.Contains(side, []byte("acme")) {
		t.Fatalf("sidecar is not sealed: %v", err)
	}
	if _, err := v.Read("clients/acme/q4-layoffs.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("trashed note still readable: %v", err)
	}
	if _, ok := idx.Lookup("clients/acme/q4-layoffs.md"); ok {
		t.Fatal("trashed note still indexed")
	}
	if _, err := os.Stat(filepath.Join(root, FileFor(id))); !os.IsNotExist(err) {
		t.Fatal("the vault file did not move")
	}
	list, err := tr.List()
	if err != nil || len(list) != 1 || list[0].OrigPath != "clients/acme/q4-layoffs.md" || list[0].Name != id {
		t.Fatalf("List = %+v %v", list, err)
	}
	got, body2, err := tr.Read(id)
	if err != nil || !bytes.Equal(body2, body) || got.OrigPath != "clients/acme/q4-layoffs.md" {
		t.Fatalf("Read = %+v %q %v", got, body2, err)
	}
}

func TestOpaqueTrashRestoreKeepsTheIDAndRefusesAnOccupiedPath(t *testing.T) {
	tr, v, root, dir := opaqueTrash(t)
	_, _ = v.Write("a/n.md", []byte("one"), WriteOpts{})
	id, _ := mustIndex(t, v).Lookup("a/n.md")
	es, _ := tr.Put("a/n.md", WriteOpts{})
	_, _ = v.Write("a/n.md", []byte("squatter"), WriteOpts{})
	if _, err := tr.Restore(es[0].Name); !errors.Is(err, ErrOccupied) {
		t.Fatalf("restore onto an occupied path: %v", err)
	}
	if err := v.Rename("a/n.md", "a/moved.md"); err != nil {
		t.Fatal(err)
	}
	rel, err := tr.Restore(es[0].Name)
	if err != nil || rel != "a/n.md" {
		t.Fatalf("Restore = %q %v", rel, err)
	}
	if got, _ := v.Read("a/n.md"); string(got) != "one" {
		t.Fatalf("restored content = %q", got)
	}
	if back, _ := mustIndex(t, v).Lookup("a/n.md"); back != id {
		t.Fatal("restore changed the id")
	}
	if _, err := os.Stat(filepath.Join(root, FileFor(id))); err != nil {
		t.Fatal("restored file not back under its id")
	}
	if len(trashFiles(t, dir)) != 0 {
		t.Fatalf("trash not empty: %v", trashFiles(t, dir))
	}
	if _, err := tr.Restore(es[0].Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restore twice: %v", err)
	}
	// A folder sits where the note was.
	es2, _ := tr.Put("a/n.md", WriteOpts{})
	_, _ = v.Write("a/n.md/inner.md", []byte("x"), WriteOpts{})
	if _, err := tr.Restore(es2[0].Name); !errors.Is(err, ErrOccupied) {
		t.Fatalf("restore onto a folder: %v", err)
	}
}

func TestOpaqueTrashPutPreconditionsAndMissing(t *testing.T) {
	tr, v, _, _ := opaqueTrash(t)
	_, _ = v.Write("n.md", []byte("v1"), WriteOpts{})
	if _, err := tr.Put("n.md", WriteOpts{BaseSha: shaHex([]byte("stale"))}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base: %v", err)
	}
	if _, err := tr.Put("n.md", WriteOpts{BaseSha: shaHex([]byte("v1"))}); err != nil {
		t.Fatalf("good base: %v", err)
	}
	if _, err := tr.Put("n.md", WriteOpts{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("trash twice: %v", err)
	}
	if _, err := tr.Put("nothing.md", WriteOpts{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestOpaqueTrashFolderPutRestoreUnderAndDelete(t *testing.T) {
	tr, v, _, dir := opaqueTrash(t)
	_, _ = v.Write("proj/a.md", []byte("a"), WriteOpts{})
	_, _ = v.Write("proj/sub/b.md", []byte("b"), WriteOpts{})
	_, _ = v.Write("keep.md", []byte("k"), WriteOpts{})
	es, err := tr.Put("proj", WriteOpts{Actor: "bob"})
	if err != nil || len(es) != 2 {
		t.Fatalf("Put folder = %+v %v", es, err)
	}
	if _, err := v.Read("keep.md"); err != nil {
		t.Fatal("a bystander was trashed")
	}
	restored, skipped, err := tr.RestoreUnder("proj/sub")
	if err != nil || len(restored) != 1 || restored[0] != "proj/sub/b.md" || len(skipped) != 0 {
		t.Fatalf("RestoreUnder = %v %v %v", restored, skipped, err)
	}
	n, err := tr.DeleteUnder("proj")
	if err != nil || n != 1 {
		t.Fatalf("DeleteUnder = %d %v", n, err)
	}
	if list, _ := tr.List(); len(list) != 0 {
		t.Fatalf("List after = %+v", list)
	}
	if left := trashFiles(t, dir); len(left) != 0 {
		t.Fatalf("files left: %v", left)
	}
}

func TestOpaqueTrashPurgeEmptyDelete(t *testing.T) {
	tr, v, _, dir := opaqueTrash(t)
	for _, p := range []string{"a.md", "b.md", "c.md"} {
		_, _ = v.Write(p, []byte(p), WriteOpts{})
		if _, err := tr.Put(p, WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := tr.List()
	if len(list) != 3 {
		t.Fatalf("List = %d", len(list))
	}
	if err := tr.Delete(list[0].Name); err != nil {
		t.Fatal(err)
	}
	if err := tr.Delete(list[0].Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	if n, err := tr.Purge(time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("Purge of nothing old = %d %v", n, err)
	}
	if n, err := tr.Empty(); err != nil || n != 2 {
		t.Fatalf("Empty = %d %v", n, err)
	}
	if left := trashFiles(t, dir); len(left) != 0 {
		t.Fatalf("files left: %v", left)
	}
	for _, bad := range []string{"", "../x", "a/b", "not-an-id"} {
		if err := tr.Delete(bad); err == nil {
			t.Errorf("Delete(%q) accepted", bad)
		}
		if _, _, err := tr.Read(bad); err == nil {
			t.Errorf("Read(%q) accepted", bad)
		}
	}
}

func TestOpaqueTrashLockedRefusesEverything(t *testing.T) {
	tr, v, root, _ := opaqueTrash(t)
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	es, _ := tr.Put("a.md", WriteOpts{})
	_, _ = v.Write("b.md", []byte("y"), WriteOpts{})
	crypt.Keys.Lock(root)
	checks := map[string]error{}
	_, err := tr.List()
	checks["List"] = err
	_, err = tr.Put("b.md", WriteOpts{})
	checks["Put"] = err
	_, err = tr.Restore(es[0].Name)
	checks["Restore"] = err
	_, _, err = tr.Read(es[0].Name)
	checks["Read"] = err
	for name, err := range checks {
		if !errors.Is(err, crypt.ErrLocked) {
			t.Errorf("%s while locked: %v, want ErrLocked", name, err)
		}
	}
}

// A note a conversion has not reached is trashed the old way and listed
// next to opaque entries.
func TestOpaqueTrashStillHandlesPlainNotes(t *testing.T) {
	tr, v, root, _ := opaqueTrash(t)
	_ = os.WriteFile(filepath.Join(root, "legacy.md"), []byte("old"), 0o644)
	_, _ = v.Write("new.md", []byte("n"), WriteOpts{})
	if _, err := tr.Put("legacy.md", WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Put("new.md", WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	list, err := tr.List()
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %+v %v", list, err)
	}
	for _, e := range list {
		if rel, err := tr.Restore(e.Name); err != nil || (rel != "legacy.md" && rel != "new.md") {
			t.Fatalf("Restore(%s) = %q %v", e.Name, rel, err)
		}
	}
	if got, _ := v.Read("legacy.md"); string(got) != "old" {
		t.Fatalf("legacy restored = %q", got)
	}
}
