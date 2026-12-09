package vault

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// keyFixture is a plain trashed note in a store, the key unlocked, the
// opaque layout switched on: the state of a notebook about to be encrypted.
func keyFixture(t *testing.T) (*Trash, *failKeyStore, objstore.Keyspace, string) {
	t.Helper()
	root := t.TempDir()
	ks := testKeys(t)
	fk := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: fk, Keys: ks})
	if _, err := v.Write("n.md", []byte("body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	es, err := tr.Put("n.md", WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{7}, 32))
	crypt.Keys.Unlock(root, k)
	t.Cleanup(func() { crypt.Keys.Disable(root) })
	if err := InitOpaque(root); err != nil {
		t.Fatal(err)
	}
	return tr, fk, ks, es[0].Name
}

func TestConvertRemote_theTwinPathOfAnEntryNeedsTheStoreBothWays(t *testing.T) {
	tr, fk, _, name := keyFixture(t)
	fk.delOn = "trash"
	if _, err := tr.EncryptEntry(name); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("first: %v", err)
	}
	// both forms are local now; the retry meets the twin
	fk.putOn = "trash"
	if _, err := tr.EncryptEntry(name); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("twin put: %v", err)
	}
	fk.putOn = ""
	if _, err := tr.EncryptEntry(name); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("twin drop: %v", err)
	}
	fk.delOn = ""
	if changed, err := tr.EncryptEntry(name); err != nil || !changed {
		t.Fatalf("finish: %v %v", changed, err)
	}
	if got := remoteKeysAll(t, fk.Store); len(got) != 2 {
		t.Fatalf("one entry expected: %v", got)
	}
}

func TestConvertRemote_decryptingAnEntryAlsoMovesTheStoreCopyAndSurvivesFailures(t *testing.T) {
	tr, fk, _, name := keyFixture(t)
	if _, err := tr.EncryptEntry(name); err != nil {
		t.Fatal(err)
	}
	var id string
	for _, f := range trashFiles(t, tr.dir) {
		if validID(f) {
			id = f
		}
	}
	fk.putOn = "trash"
	if _, err := tr.DecryptEntry(id); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("put: %v", err)
	}
	fk.putOn = ""
	fk.delOn = "trash"
	if _, err := tr.DecryptEntry(id); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("drop: %v", err)
	}
	// the twin path of a decrypt
	fk.putOn = "trash"
	if _, err := tr.DecryptEntry(id); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("twin put: %v", err)
	}
	fk.putOn = ""
	if _, err := tr.DecryptEntry(id); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("twin drop: %v", err)
	}
	fk.delOn = ""
	if changed, err := tr.DecryptEntry(id); err != nil || !changed {
		t.Fatalf("finish: %v %v", changed, err)
	}
	if got := remoteKeysAll(t, fk.Store); len(got) != 2 {
		t.Fatalf("one entry expected: %v", got)
	}
}

func TestConvertRemote_aTrashObjectThatCannotBeKeyedOrReachedFailsBeforeAnyChange(t *testing.T) {
	tr, fk, _, name := keyFixture(t)
	if _, err := tr.Convert("bad/name", true); err == nil {
		t.Fatal("an invalid name must fail")
	}
	fk.putOn = "trash"
	before, _ := os.ReadFile(filepath.Join(tr.dir, name))
	if _, err := tr.Convert(name, true); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	after, _ := os.ReadFile(filepath.Join(tr.dir, name))
	if !bytes.Equal(before, after) {
		t.Fatal("the entry changed although the store refused")
	}
	tr.vault.remote.Lazy = func(context.Context) (objstore.Store, objstore.Keyspace, error) {
		return nil, objstore.Keyspace{}, objstore.ErrUnavailable
	}
	tr.vault.remote.Store = nil
	if _, err := tr.Convert(name, true); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("lazy: %v", err)
	}
}

func TestConvertFileHook_anErrorFromTheHookLeavesTheFileAndNoTempFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "n.md")
	if err := os.WriteFile(p, []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{7}, 32))
	boom := errors.New("boom")
	if _, err := crypt.ConvertFileHook(p, k, true, func(string) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "plain" {
		t.Fatalf("the file changed: %q", b)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("a temp file stayed: %v", ents)
	}
}

func TestConvertRemote_ownsAndStoreHelpersRefuseWhatTheyCannotRead(t *testing.T) {
	oc, v, spy, ks, root := opaqueConv(t)
	if _, err := v.Write("n.md", []byte("x"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	if !oc.Owns("n.md") || oc.Owns("nope.md") || oc.Owns("../x") {
		t.Fatal("Owns")
	}
	if err := v.remote.putFile(keyOf(t, ks, "x.md"), filepath.Join(root, "missing")); err == nil {
		t.Fatal("a missing file must fail")
	}
	if keys := (*boundRemote)(nil).staleKey(nil, "a.md", ""); keys != nil {
		t.Fatal("no remote, no stale key")
	}
	long := bytes.Repeat([]byte("é"), 400)
	if keys := v.remote.staleKey(nil, string(long)+".md", ""); len(keys) != 0 {
		t.Fatalf("an unkeyable name adds nothing: %v", keys)
	}
	_ = spy
}

func TestConvertRemote_aStoreThatCannotBeResolvedFailsEncryptAndDecryptBeforeAnyChange(t *testing.T) {
	v0, root, _ := opaqueVault(t)
	good, spy, ks := withSpy(t, v0)
	if _, err := good.Write("o.md", []byte("x"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	plainInStore(t, root, spy.Store, ks, "n.md", "plain")
	bad := v0.WithRemote(context.Background(), &Remote{Lazy: func(context.Context) (objstore.Store, objstore.Keyspace, error) {
		return nil, objstore.Keyspace{}, objstore.ErrUnavailable
	}})
	oc, err := bad.NewOpaqueConverter()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(oc.Close)
	if _, err := oc.Encrypt("n.md"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("encrypt: %v", err)
	}
	if _, err := oc.Decrypt("o.md"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("decrypt: %v", err)
	}
	if _, ok := oc.idx.Lookup("n.md"); ok {
		t.Fatal("a note was adopted without its object")
	}
	if _, err := os.Stat(filepath.Join(root, "n.md")); err != nil {
		t.Fatal("the plain file went")
	}
}
