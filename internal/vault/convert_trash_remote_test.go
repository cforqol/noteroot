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

// plainTrashed is a notebook that was plain: one trashed note, its entry in
// the store. The key is unlocked afterwards, as when encryption is switched on.
func plainTrashed(t *testing.T) (*Trash, *Vault, *spyStore, objstore.Keyspace, string, string) {
	t.Helper()
	root := t.TempDir()
	v, spy, ks := withSpy(t, Open(root))
	if _, err := v.Write("n.md", []byte("trashed body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	es, err := tr.Put("n.md", WriteOpts{})
	if err != nil || len(es) != 1 {
		t.Fatalf("%v %v", es, err)
	}
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{7}, 32))
	crypt.Keys.Unlock(root, k)
	t.Cleanup(func() { crypt.Keys.Disable(root) })
	return tr, v, spy, ks, root, es[0].Name
}

func TestConvertRemote_trashObjectConvertsInPlaceThroughTheStore(t *testing.T) {
	tr, _, spy, ks, _, name := plainTrashed(t)
	obj, _ := ks.TrashObject(name)
	spy.onPut = func(key string) {
		b, _ := os.ReadFile(filepath.Join(tr.dir, name))
		if crypt.IsEncrypted(b) {
			t.Error("the local entry was converted before the store had the new bytes")
		}
	}
	if changed, err := tr.Convert(name, true); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	spy.onPut = nil
	local, _ := os.ReadFile(filepath.Join(tr.dir, name))
	if !crypt.IsEncrypted(local) || !bytes.Equal(remoteBytes(t, spy.Store, obj), local) {
		t.Fatal("the store does not hold the sealed entry")
	}
	spy.err = objstore.ErrUnavailable
	if _, err := tr.Convert(name, false); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	after, _ := os.ReadFile(filepath.Join(tr.dir, name))
	if !bytes.Equal(after, local) {
		t.Fatal("the entry was converted although the store refused it")
	}
}

func TestConvertRemote_entryToTheOpaqueFormMovesTheStoreEntryWithIt(t *testing.T) {
	tr, v, spy, ks, root, name := plainTrashed(t)
	if err := InitOpaque(root); err != nil {
		t.Fatal(err)
	}
	if changed, err := tr.EncryptEntry(name); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	oldObj, _ := ks.TrashObject(name)
	oldRec, _ := ks.TrashRecord(name)
	if has(t, spy.Store, oldObj) || has(t, spy.Store, oldRec) {
		t.Fatal("the plain named entry stayed in the store")
	}
	files := trashFiles(t, tr.dir)
	if len(files) != 2 {
		t.Fatalf("local %v", files)
	}
	var id string
	for _, f := range files {
		if validID(f) {
			id = f
		}
	}
	obj, _ := ks.TrashObject(id)
	rec, _ := ks.TrashRecord(id)
	for key, file := range map[string]string{obj: id, rec: id + ".json"} {
		local, _ := os.ReadFile(filepath.Join(tr.dir, file))
		if !bytes.Equal(remoteBytes(t, spy.Store, key), local) {
			t.Fatalf("%s differs from the local file", file)
		}
	}
	if got := remoteKeysAll(t, spy.Store); len(got) != 2 {
		t.Fatalf("exactly the new entry expected, got %v", got)
	}
	// and back
	if changed, err := tr.DecryptEntry(id); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if has(t, spy.Store, obj) || has(t, spy.Store, rec) {
		t.Fatal("the opaque entry stayed in the store")
	}
	if got := remoteKeysAll(t, spy.Store); len(got) != 2 {
		t.Fatalf("exactly the plain entry expected, got %v", got)
	}
	_ = v
}

func TestConvertRemote_aFailedEntryPutKeepsTheOldEntryAndTheRetryReusesTheNewName(t *testing.T) {
	tr, _, spy, ks, root, name := plainTrashed(t)
	if err := InitOpaque(root); err != nil {
		t.Fatal(err)
	}
	spy.err = objstore.ErrUnavailable
	if _, err := tr.EncryptEntry(name); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	spy.err = nil
	obj, _ := ks.TrashObject(name)
	if !has(t, spy.Store, obj) {
		t.Fatal("the old entry left the store")
	}
	before := trashFiles(t, tr.dir)
	if changed, err := tr.EncryptEntry(name); err != nil || !changed { // the retry works
		t.Fatalf("%v %v", changed, err)
	}
	if files := trashFiles(t, tr.dir); len(files) != 2 || len(before) != 4 {
		t.Fatalf("before %v after %v", before, files)
	}
	if got := remoteKeysAll(t, spy.Store); len(got) != 2 {
		t.Fatalf("exactly the new entry expected: %v", got)
	}
}

func TestConvertRemote_aFailedOldEntryDeleteIsRetriedThroughTheTwin(t *testing.T) {
	root := t.TempDir()
	ks := testKeys(t)
	fk := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: fk, Keys: ks})
	if _, err := v.Write("n.md", []byte("body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	es, _ := tr.Put("n.md", WriteOpts{})
	name := es[0].Name
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{7}, 32))
	crypt.Keys.Unlock(root, k)
	t.Cleanup(func() { crypt.Keys.Disable(root) })
	if err := InitOpaque(root); err != nil {
		t.Fatal(err)
	}
	fk.delOn = "trash"
	if _, err := tr.EncryptEntry(name); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	fk.delOn = ""
	// the old local entry is still there beside the new one: the retry finds the twin
	if changed, err := tr.EncryptEntry(name); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if got := remoteKeysAll(t, fk.Store); len(got) != 2 {
		t.Fatalf("exactly one entry (object and record) expected: %v", got)
	}
	if files := trashFiles(t, tr.dir); len(files) != 2 {
		t.Fatalf("local %v", files)
	}
}
