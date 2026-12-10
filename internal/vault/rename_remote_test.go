package vault

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

func plainRenameFixture(t *testing.T) (*Vault, *spyStore, objstore.Keyspace, string) {
	t.Helper()
	root := t.TempDir()
	v, spy, ks := withSpy(t, Open(root))
	for _, p := range []string{"a/one.md", "a/sub/two.md", "keep.md"} {
		if _, err := v.Write(p, []byte("body of "+p), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	spy.puts, spy.dels = nil, nil
	return v, spy, ks, root
}

func keyOf(t *testing.T, ks objstore.Keyspace, p string) string {
	t.Helper()
	k, err := ks.VaultPath(p)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestRenameRemote_theNewObjectIsInTheStoreBeforeTheLocalRenameAndTheOldOneGoesAfter(t *testing.T) {
	v, spy, ks, root := plainRenameFixture(t)
	oldK, newK := keyOf(t, ks, "keep.md"), keyOf(t, ks, "moved/keep.md")
	spy.onPut = func(key string) {
		if key != newK {
			return
		}
		if _, err := os.Stat(filepath.Join(root, "keep.md")); err != nil {
			t.Error("the local source was gone before the store had the new object")
		}
		if !has(t, spy.Store, oldK) {
			t.Error("the old object was removed before the new one was stored")
		}
	}
	if err := v.Rename("keep.md", "moved/keep.md"); err != nil {
		t.Fatal(err)
	}
	if got := remoteBytes(t, spy.Store, newK); string(got) != "body of keep.md" {
		t.Fatalf("%q", got)
	}
	if has(t, spy.Store, oldK) {
		t.Fatal("the old object is still in the store")
	}
	if _, err := os.Stat(filepath.Join(root, "moved", "keep.md")); err != nil {
		t.Fatal(err)
	}
}

func TestRenameRemote_aFailedPutChangesNothingAnywhere(t *testing.T) {
	v, spy, ks, root := plainRenameFixture(t)
	spy.err = objstore.ErrUnavailable
	err := v.Rename("keep.md", "moved.md")
	if !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("want the typed error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "keep.md")); err != nil {
		t.Fatal("the note moved locally")
	}
	if _, err := os.Stat(filepath.Join(root, "moved.md")); err == nil {
		t.Fatal("the target exists locally")
	}
	spy.err = nil
	if !has(t, spy.Store, keyOf(t, ks, "keep.md")) || has(t, spy.Store, keyOf(t, ks, "moved.md")) {
		t.Fatal("the store changed")
	}
}

func TestRenameRemote_aLocalFailureAfterThePutTakesTheNewObjectBack(t *testing.T) {
	v, spy, ks, root := plainRenameFixture(t)
	newK := keyOf(t, ks, "x.md")
	spy.afterPut = func(key string) {
		if key == newK { // a non-empty folder where the file must land: the local rename fails
			_ = os.MkdirAll(filepath.Join(root, "x.md", "in"), 0o755)
			_ = os.WriteFile(filepath.Join(root, "x.md", "in", "f"), []byte("x"), 0o644)
		}
	}
	if err := v.Rename("keep.md", "x.md"); err == nil {
		t.Fatal("the local rename was expected to fail")
	}
	if has(t, spy.Store, newK) {
		t.Fatal("the new object stayed in the store")
	}
	if !has(t, spy.Store, keyOf(t, ks, "keep.md")) {
		t.Fatal("the old object went")
	}
}

func TestRenameRemote_aFailedDeleteOfTheOldObjectIsReportedNotReturned(t *testing.T) {
	root := t.TempDir()
	ks := testKeys(t)
	fk := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}, delOn: "keep.md"}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: fk, Keys: ks})
	if _, err := v.Write("keep.md", []byte("b"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	buf := captureLog(t)
	if err := v.Rename("keep.md", "kept.md"); err != nil {
		t.Fatal(err)
	}
	wantLog(t, buf, "vault: stale object after rename")
	if !has(t, fk.Store, keyOf(t, ks, "kept.md")) {
		t.Fatal("the new object is missing")
	}
}

func TestRenameRemote_aColdSourceIsFetchedFirst(t *testing.T) {
	v, spy, ks, root := plainRenameFixture(t)
	if err := os.Remove(filepath.Join(root, "keep.md")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("keep.md", "back.md"); err != nil {
		t.Fatal(err)
	}
	if got := remoteBytes(t, spy.Store, keyOf(t, ks, "back.md")); string(got) != "body of keep.md" {
		t.Fatalf("%q", got)
	}
}

func TestRenameDirRemote_everyNoteMovesAndTheOldObjectsGo(t *testing.T) {
	v, spy, ks, root := plainRenameFixture(t)
	if err := v.RenameDir("a", "z/b"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"z/b/one.md", "z/b/sub/two.md"} {
		if got := remoteBytes(t, spy.Store, keyOf(t, ks, p)); !strings.HasPrefix(string(got), "body of a/") {
			t.Fatalf("%s: %q", p, got)
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"a/one.md", "a/sub/two.md"} {
		if has(t, spy.Store, keyOf(t, ks, p)) {
			t.Fatalf("%s is still in the store", p)
		}
	}
	if !has(t, spy.Store, keyOf(t, ks, "keep.md")) {
		t.Fatal("an unrelated note went")
	}
}

func TestRenameDirRemote_aFailureHalfwayLeavesTheOldStateAndNoNewObjects(t *testing.T) {
	root := t.TempDir()
	ks := testKeys(t)
	fk := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: fk, Keys: ks})
	for _, p := range []string{"a/one.md", "a/sub/two.md"} {
		if _, err := v.Write(p, []byte("x"), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	fk.putOn = "sub"
	if err := v.RenameDir("a", "b"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("want the typed error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "a", "one.md")); err != nil {
		t.Fatal("the folder moved locally")
	}
	for _, p := range []string{"b/one.md", "b/sub/two.md"} {
		if has(t, fk.Store, keyOf(t, ks, p)) {
			t.Fatalf("%s was left in the store", p)
		}
	}
	fk.putOn = ""
	if err := v.RenameDir("a", "b"); err != nil { // a retry finishes
		t.Fatal(err)
	}
	if has(t, fk.Store, keyOf(t, ks, "a/one.md")) || !has(t, fk.Store, keyOf(t, ks, "b/one.md")) {
		t.Fatal("the retry did not finish")
	}
}

func TestRenameDirRemote_aLocalFailureTakesTheNewObjectsBack(t *testing.T) {
	v, spy, ks, root := plainRenameFixture(t)
	spy.afterPut = func(key string) {
		if key == keyOf(t, ks, "b/sub/two.md") || key == keyOf(t, ks, "b/one.md") {
			_ = os.MkdirAll(filepath.Join(root, "b", "blocker"), 0o755)
			_ = os.WriteFile(filepath.Join(root, "b", "blocker", "f"), []byte("x"), 0o644)
		}
	}
	// make the directory rename itself fail: the target exists as a non-empty folder
	if err := v.RenameDir("a", "b"); err == nil {
		t.Fatal("expected a conflict")
	}
	for _, p := range []string{"b/one.md", "b/sub/two.md"} {
		if has(t, spy.Store, keyOf(t, ks, p)) {
			t.Fatalf("%s was left in the store", p)
		}
	}
}

func TestRenameDirRemote_aFailedDeleteOfAnOldObjectIsReportedAndTheRestGo(t *testing.T) {
	root := t.TempDir()
	ks := testKeys(t)
	fk := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: fk, Keys: ks})
	for _, p := range []string{"a/one.md", "a/two.md"} {
		if _, err := v.Write(p, []byte("x"), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	fk.delOn = "one"
	buf := captureLog(t)
	if err := v.RenameDir("a", "b"); err != nil {
		t.Fatal(err)
	}
	wantLog(t, buf, "vault: stale object after rename")
	if has(t, fk.Store, keyOf(t, ks, "a/two.md")) {
		t.Fatal("the other old object stayed")
	}
}

func TestRenameRemote_withoutARemoteNothingChanges(t *testing.T) {
	root := t.TempDir()
	v := Open(root)
	_, _ = v.Write("a.md", []byte("x"), WriteOpts{})
	if err := v.Rename("a.md", "b.md"); err != nil {
		t.Fatal(err)
	}
	if err := v.RenameDir("none", "other"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// pathInStore opens the sealed object under key and returns the path sealed in
// its header.
func pathInStore(t *testing.T, v *Vault, st objstore.Store, key string) string {
	t.Helper()
	b := remoteBytes(t, st, key)
	k := v.state().Key
	r, err := crypt.NewReader(bytes.NewReader(b), *k)
	if err != nil {
		t.Fatal(err)
	}
	return r.Meta().Path
}

func TestRenameRemote_opaqueRenamePutsTheReSealedObjectBeforeTheIndexSaves(t *testing.T) {
	v0, _, _ := opaqueVault(t)
	v, spy, ks := withSpy(t, v0)
	if _, err := v.Write("old/name.md", []byte("secret"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("old/name.md")
	key := ks.Vault(id[:2], id)
	spy.puts = nil
	if err := v.Rename("old/name.md", "new/name.md"); err != nil {
		t.Fatal(err)
	}
	if len(spy.puts) != 1 || spy.puts[0] != key {
		t.Fatalf("puts %v", spy.puts)
	}
	if got := pathInStore(t, v, spy.Store, key); got != "new/name.md" {
		t.Fatalf("the store header says %q", got)
	}
	if len(spy.dels) != 0 {
		t.Fatalf("an id keyed object was deleted: %v", spy.dels)
	}
}

func TestRenameRemote_opaqueFailedPutLeavesTheNameAndTheStoreAlone(t *testing.T) {
	v0, _, _ := opaqueVault(t)
	v, spy, ks := withSpy(t, v0)
	if _, err := v.Write("old/name.md", []byte("secret"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("old/name.md")
	spy.err = objstore.ErrUnavailable
	if err := v.Rename("old/name.md", "new/name.md"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	spy.err = nil
	if _, ok := idx.Lookup("old/name.md"); !ok {
		t.Fatal("the name moved")
	}
	if got := pathInStore(t, v, spy.Store, ks.Vault(id[:2], id)); got != "old/name.md" {
		t.Fatalf("the store header says %q", got)
	}
}

func TestRenameDirRemote_opaqueFolderPutsEveryNoteAndRollsBackOnAFailure(t *testing.T) {
	v0, _, _ := opaqueVault(t)
	ks := testKeys(t)
	fk := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := v0.WithRemote(context.Background(), &Remote{Store: fk, Keys: ks})
	ids := map[string]string{}
	for _, p := range []string{"f/a.md", "f/b.md"} {
		if _, err := v.Write(p, []byte("x"), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	idx, _ := v.index()
	for _, p := range []string{"f/a.md", "f/b.md"} {
		ids[p], _ = idx.Lookup(p)
	}
	fk.putOn = ids["f/b.md"]
	if err := v.RenameDir("f", "g"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	if got := pathInStore(t, v, fk.Store, ks.Vault(ids["f/a.md"][:2], ids["f/a.md"])); got != "f/a.md" {
		t.Fatalf("the first note kept the new header in the store: %q", got)
	}
	if _, ok := idx.Lookup("f/a.md"); !ok {
		t.Fatal("the index changed")
	}
	fk.putOn = ""
	if err := v.RenameDir("f", "g"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"f/a.md", "f/b.md"} {
		if got := pathInStore(t, v, fk.Store, ks.Vault(ids[p][:2], ids[p])); got != "g/"+p[2:] {
			t.Fatalf("%q", got)
		}
	}
}
