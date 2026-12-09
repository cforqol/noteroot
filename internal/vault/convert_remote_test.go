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

// plainInStore makes a plain-named note on disk with its object in the
// store, as a notebook was before it was encrypted.
func plainInStore(t *testing.T, root string, st objstore.Store, ks objstore.Keyspace, rel, body string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, rel), body)
}

func opaqueConv(t *testing.T) (*OpaqueConverter, *Vault, *spyStore, objstore.Keyspace, string) {
	t.Helper()
	v0, root, _ := opaqueVault(t)
	v, spy, ks := withSpy(t, v0)
	oc, err := v.NewOpaqueConverter()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(oc.Close)
	return oc, v, spy, ks, root
}

func TestConvertRemote_encryptPutsTheIdObjectBeforeTheLocalFileAndDropsTheNameKeyAfterTheFlush(t *testing.T) {
	oc, v, spy, ks, root := opaqueConv(t)
	plainInStore(t, root, spy.Store, ks, "dir/n.md", "plain body")
	spy.onPut = func(key string) {
		if _, err := os.Stat(filepath.Join(root, "dir", "n.md")); err != nil {
			t.Error("the plain file was gone before the id object was stored")
		}
		if ids := idFilesOnDisk(t, root); len(ids) != 0 {
			t.Errorf("an opaque file exists before its put: %v", ids)
		}
	}
	if changed, err := oc.Encrypt("dir/n.md"); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	spy.onPut = nil
	id, _ := oc.idx.Lookup("dir/n.md")
	idKey := ks.Vault(id[:2], id)
	if !has(t, spy.Store, idKey) || !has(t, spy.Store, keyOf(t, ks, "dir/n.md")) {
		t.Fatal("both forms must exist until the flush")
	}
	if err := oc.Flush(); err != nil {
		t.Fatal(err)
	}
	if has(t, spy.Store, keyOf(t, ks, "dir/n.md")) {
		t.Fatal("the name keyed object stayed")
	}
	local, err := os.ReadFile(filepath.Join(root, FileFor(id)))
	if err != nil {
		t.Fatal(err)
	}
	if got := remoteBytes(t, spy.Store, idKey); !bytes.Equal(got, local) || bytes.Contains(got, []byte("plain body")) {
		t.Fatal("the stored object is not the sealed local file")
	}
	_ = v
}

func TestConvertRemote_aFailedPutLeavesTheNoteAndTheStoreAsTheyWere(t *testing.T) {
	oc, _, spy, ks, root := opaqueConv(t)
	plainInStore(t, root, spy.Store, ks, "n.md", "plain body")
	spy.err = objstore.ErrUnavailable
	if _, err := oc.Encrypt("n.md"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	spy.err = nil
	if ids := idFilesOnDisk(t, root); len(ids) != 0 {
		t.Fatalf("opaque files %v", ids)
	}
	if _, err := os.Stat(filepath.Join(root, "n.md")); err != nil {
		t.Fatal("the plain note went")
	}
	if _, ok := oc.idx.Lookup("n.md"); ok {
		t.Fatal("the index adopted a note that was never stored")
	}
	if got := len(remoteKeysAll(t, spy.Store)); got != 1 {
		t.Fatalf("the store changed: %d objects", got)
	}
	if _, err := oc.Encrypt("n.md"); err != nil { // the retry works
		t.Fatal(err)
	}
}

func TestConvertRemote_aFailedOldKeyDeleteFailsTheFlushAndARetryFinishesWithOneObject(t *testing.T) {
	v0, root, _ := opaqueVault(t)
	ks := testKeys(t)
	fk := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := v0.WithRemote(context.Background(), &Remote{Store: fk, Keys: ks})
	oc, err := v.NewOpaqueConverter()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(oc.Close)
	plainInStore(t, root, fk.Store, ks, "n.md", "plain body")
	if _, err := oc.Encrypt("n.md"); err != nil {
		t.Fatal(err)
	}
	fk.delOn = "n.md"
	if err := oc.Flush(); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("flush %v", err)
	}
	fk.delOn = ""
	if changed, err := oc.Encrypt("n.md"); err != nil || !changed { // the resumed run revisits the note
		t.Fatalf("%v %v", changed, err)
	}
	if err := oc.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := remoteKeysAll(t, fk.Store); len(got) != 1 {
		t.Fatalf("one object per note expected: %v", got)
	}
}

func TestConvertRemote_decryptPutsThePlainObjectFirstAndDropsTheIdKeyAfterTheFlush(t *testing.T) {
	oc, v, spy, ks, root := opaqueConv(t)
	if _, err := v.Write("a/b.md", []byte("secret body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	id, _ := oc.idx.Lookup("a/b.md")
	idKey := ks.Vault(id[:2], id)
	nameKey := keyOf(t, ks, "a/b.md")
	spy.onPut = func(key string) {
		if _, err := os.Stat(filepath.Join(root, "a", "b.md")); err == nil {
			t.Error("the plain file existed before its object was stored")
		}
	}
	if changed, err := oc.Decrypt("a/b.md"); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	spy.onPut = nil
	if got := remoteBytes(t, spy.Store, nameKey); string(got) != "secret body" {
		t.Fatalf("%q", got)
	}
	if !has(t, spy.Store, idKey) {
		t.Fatal("the id object must stay until the manifest is saved")
	}
	if err := oc.Flush(); err != nil {
		t.Fatal(err)
	}
	if has(t, spy.Store, idKey) {
		t.Fatal("the id object stayed")
	}
}

func TestConvertRemote_aFailedPlainPutLeavesTheOpaqueNoteInPlace(t *testing.T) {
	oc, v, spy, _, root := opaqueConv(t)
	if _, err := v.Write("n.md", []byte("secret"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	spy.err = objstore.ErrTimeout
	if _, err := oc.Decrypt("n.md"); !errors.Is(err, objstore.ErrTimeout) {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "n.md")); err == nil {
		t.Fatal("a plain file appeared")
	}
	if _, ok := oc.idx.Lookup("n.md"); !ok {
		t.Fatal("the note left the index")
	}
}

func TestConvertRemote_theSweepOfAnOrphanIdFileDropsItsStoreObjectToo(t *testing.T) {
	oc, v, spy, ks, root := opaqueConv(t)
	plainInStore(t, root, spy.Store, ks, "n.md", "plain")
	if _, err := oc.Encrypt("n.md"); err != nil {
		t.Fatal(err)
	}
	if err := oc.Flush(); err != nil {
		t.Fatal(err)
	}
	// a crashed earlier run left an id file the index never recorded, and its object
	orphan := NewID()
	op := filepath.Join(root, FileFor(orphan))
	if err := os.MkdirAll(filepath.Dir(op), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(op, []byte("sealed"), 0o644); err != nil {
		t.Fatal(err)
	}
	put(t, spy.Store, ks.Vault(orphan[:2], orphan), "sealed")
	if err := oc.Finish(true); err != nil {
		t.Fatal(err)
	}
	if has(t, spy.Store, ks.Vault(orphan[:2], orphan)) {
		t.Fatal("the orphan object stayed in the store")
	}
	if got := remoteKeysAll(t, spy.Store); len(got) != 1 {
		t.Fatalf("one object per note expected: %v", got)
	}
	_ = v
}

func TestConvertRemote_inPlaceConversionPutsTheConvertedBytesBeforeTheLocalRename(t *testing.T) {
	v0, root, _ := encVault(t)
	v, spy, ks := withSpy(t, v0)
	plainInStore(t, root, spy.Store, ks, "n.md", "plain body")
	spy.onPut = func(key string) {
		b, _ := os.ReadFile(filepath.Join(root, "n.md"))
		if crypt.IsEncrypted(b) {
			t.Error("the local file was converted before the store had the new bytes")
		}
	}
	if changed, err := v.Convert("n.md", true); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	spy.onPut = nil
	local, _ := os.ReadFile(filepath.Join(root, "n.md"))
	if !crypt.IsEncrypted(local) || !bytes.Equal(remoteBytes(t, spy.Store, keyOf(t, ks, "n.md")), local) {
		t.Fatal("the store does not hold the converted file")
	}
	// decrypting goes back the same way
	if changed, err := v.Convert("n.md", false); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if got := remoteBytes(t, spy.Store, keyOf(t, ks, "n.md")); string(got) != "plain body" {
		t.Fatalf("%q", got)
	}
	// an already converted file makes no request
	spy.puts = nil
	if changed, err := v.Convert("n.md", false); err != nil || changed || len(spy.puts) != 0 {
		t.Fatalf("%v %v %v", changed, err, spy.puts)
	}
}

func TestConvertRemote_aFailedPutLeavesTheFileUnconverted(t *testing.T) {
	v0, root, _ := encVault(t)
	v, spy, ks := withSpy(t, v0)
	plainInStore(t, root, spy.Store, ks, "n.md", "plain body")
	spy.err = objstore.ErrUnavailable
	if _, err := v.Convert("n.md", true); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "n.md"))
	if crypt.IsEncrypted(b) {
		t.Fatal("converted although the store refused it")
	}
	ents, _ := os.ReadDir(root)
	if len(ents) != 1 {
		t.Fatalf("a temp file stayed: %v", ents)
	}
}

// idFilesOnDisk lists the opaque (id named) files of a vault, not temp files.
func idFilesOnDisk(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	for _, n := range diskNames(t, root) {
		if base := filepath.Base(n); validID(base) {
			out = append(out, n)
		}
	}
	return out
}

func TestConvertRemote_aKilledEncryptLeavesNothingBehindAfterTheNextFinish(t *testing.T) {
	oc, _, spy, ks, root := opaqueConv(t)
	plainInStore(t, root, spy.Store, ks, "n.md", "plain")
	if _, err := oc.Encrypt("n.md"); err != nil {
		t.Fatal(err)
	}
	// the run dies after the manifest and the local removal, before the store delete
	if err := oc.idx.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "n.md")); err != nil {
		t.Fatal(err)
	}
	oc.stale, oc.legacy = nil, nil
	if err := oc.Finish(true); err != nil {
		t.Fatal(err)
	}
	if got := remoteKeysAll(t, spy.Store); len(got) != 1 {
		t.Fatalf("one object per note expected: %v", got)
	}
}

func TestConvertRemote_aKilledDecryptLeavesNothingBehindAfterTheNextFinish(t *testing.T) {
	oc, v, spy, ks, root := opaqueConv(t)
	if _, err := v.Write("n.md", []byte("secret"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	id, _ := oc.idx.Lookup("n.md")
	if _, err := oc.Decrypt("n.md"); err != nil {
		t.Fatal(err)
	}
	if err := oc.idx.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, FileFor(id))); err != nil {
		t.Fatal(err)
	}
	oc.stale, oc.ids = nil, nil
	if err := oc.Finish(false); err != nil {
		t.Fatal(err)
	}
	if has(t, spy.Store, ks.Vault(id[:2], id)) || !has(t, spy.Store, keyOf(t, ks, "n.md")) {
		t.Fatalf("store %v", remoteKeysAll(t, spy.Store))
	}
}

func TestConvertRemote_theStoreSweepFailsWhenTheListingFailsAndLeavesTheNotes(t *testing.T) {
	oc, _, spy, ks, root := opaqueConv(t)
	plainInStore(t, root, spy.Store, ks, "n.md", "plain")
	if _, err := oc.Encrypt("n.md"); err != nil {
		t.Fatal(err)
	}
	spy.Store = &countStore{Store: spy.Store, err: objstore.ErrUnavailable}
	if err := oc.sweepStore(true); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	if err := (&OpaqueConverter{v: Open(root)}).sweepStore(true); err != nil {
		t.Fatal("no remote must be a no-op")
	}
}
