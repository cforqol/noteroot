package vault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/objstore"
)

func TestRenameRemote_aNoteInNeitherPlaceIsNotFound(t *testing.T) {
	v, spy, _, _ := plainRenameFixture(t)
	if err := v.Rename("ghost.md", "other.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if len(spy.puts) != 0 {
		t.Fatalf("puts %v", spy.puts)
	}
}

func TestRenameRemote_aKeyThatCannotBeBuiltFailsBeforeAnyChange(t *testing.T) {
	v, spy, _, root := plainRenameFixture(t)
	seg := strings.Repeat("é", 60)
	long := strings.Join([]string{seg, seg, seg, seg, "a.md"}, "/")
	if err := v.Rename("keep.md", long); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("new key: %v", err)
	}
	longDir := strings.Join([]string{seg, seg, seg, seg, "d"}, "/")
	if err := v.RenameDir("a", longDir); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("dir new key: %v", err)
	}
	// an old name that cannot be keyed (a file made outside the server)
	abs := filepath.Join(root, filepath.FromSlash(long))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename(long, "short.md"); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("old key: %v", err)
	}
	if len(spy.puts) != 0 {
		t.Fatalf("puts %v", spy.puts)
	}
}

func TestRenameRemote_anUnreadableFileFailsTheRenameAndTakesBackTheCopies(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	v, spy, ks, root := plainRenameFixture(t)
	if err := os.Chmod(filepath.Join(root, "a", "sub", "two.md"), 0); err != nil {
		t.Fatal(err)
	}
	if err := v.RenameDir("a", "b"); err == nil {
		t.Fatal("want an error")
	}
	if has(t, spy.Store, keyOf(t, ks, "b/one.md")) {
		t.Fatal("a copy stayed in the store")
	}
}

func TestRenameDirRemote_aStoreThatCannotFillTheCacheFailsTheMove(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	st := &countStore{Store: objstore.NewMem(), err: objstore.ErrUnavailable}
	marker := filepath.Join(t.TempDir(), "vault.done")
	v := Open(root).WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t), VaultMarker: marker})
	if err := v.RenameDir("a", "b"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "a")); err != nil {
		t.Fatal("the folder moved")
	}
}

func TestRenameRemote_opaqueDamagedLocalFileFailsBeforeAnyPut(t *testing.T) {
	v0, root, _ := opaqueVault(t)
	v, spy, _ := withSpy(t, v0)
	if _, err := v.Write("n/a.md", []byte("x"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("n/a.md")
	spy.puts = nil
	abs := filepath.Join(root, FileFor(id))
	if err := os.WriteFile(abs, []byte("not sealed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("n/a.md", "n/b.md"); err == nil {
		t.Fatal("a damaged file must fail the rename")
	}
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}

	if err := spy.Store.Delete(context.Background(), keyForID(t, v, id)); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("n/a.md", "n/b.md"); err == nil {
		t.Fatal("a file missing in the cache and in the store must fail the rename")
	}
	if len(spy.puts) != 0 {
		t.Fatalf("puts %v", spy.puts)
	}
	if _, ok := idx.Lookup("n/a.md"); !ok {
		t.Fatal("the name moved")
	}
}

func keyForID(t *testing.T, v *Vault, id string) string {
	t.Helper()
	k, err := v.remote.noteKey("", id)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestRenameRemote_aNameTakenOnlyInTheStoreIsAConflict(t *testing.T) {
	root := t.TempDir()
	ks := testKeys(t)
	st := objstore.NewMem()
	seed(t, st, map[string]string{"s/nb/vault/taken.md": "in the store only", "s/nb/vault/src.md": "src"})
	marker := filepath.Join(t.TempDir(), "vault.done")
	v := Open(root).WithRemote(context.Background(), &Remote{Store: st, Keys: ks, VaultMarker: marker})
	if err := v.Rename("src.md", "taken.md"); !errors.Is(err, ErrConflict) {
		t.Fatalf("%v", err)
	}
	if got := remoteBytes(t, st, keyOf(t, ks, "taken.md")); string(got) != "in the store only" {
		t.Fatalf("the store copy was overwritten: %q", got)
	}
	if err := v.RenameDir("none", "taken.md"); err == nil {
		t.Fatal("a missing folder must fail")
	}
}

func TestRenameRemote_opaqueColdNoteIsFetchedBeforeItsHeaderIsResealed(t *testing.T) {
	v0, root, _ := opaqueVault(t)
	v, spy, ks := withSpy(t, v0)
	if _, err := v.Write("n/a.md", []byte("x"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("n/a.md")
	if err := os.Remove(filepath.Join(root, FileFor(id))); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("n/a.md", "n/b.md"); err != nil {
		t.Fatal(err)
	}
	if got := pathInStore(t, v, spy.Store, ks.Vault(id[:2], id)); got != "n/b.md" {
		t.Fatalf("%q", got)
	}
}

func TestRenameRemote_aSourceThatVanishesAfterTheChecksIsNotFound(t *testing.T) {
	root := t.TempDir()
	v, _, _ := withSpy(t, Open(root))
	m := &movedObjects{r: v.remote}
	if err := m.copy(filepath.Join(root, "gone.md"), "gone.md", "new.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
}
