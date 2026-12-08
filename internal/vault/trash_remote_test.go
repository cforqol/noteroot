package vault

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/objstore"
)

// failDelStore fails Delete (and records the attempt).
type failDelStore struct {
	spyStore
	delErr error
}

func (f *failDelStore) Delete(ctx context.Context, key string) error {
	f.dels = append(f.dels, key)
	if f.delErr != nil {
		return f.delErr
	}
	return f.Store.Delete(ctx, key)
}

func has(t *testing.T, st objstore.Store, key string) bool {
	t.Helper()
	_, err := st.Head(context.Background(), key)
	if err != nil && !errors.Is(err, objstore.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func plainTrashFixture(t *testing.T) (*Trash, *Vault, *spyStore, objstore.Keyspace, string, string) {
	t.Helper()
	root := t.TempDir()
	write(t, root, "a/b c.md", "hello")
	v, spy, ks := withSpy(t, Open(root))
	// the note is already durable, as after a write
	if _, err := v.Write("a/b c.md", []byte("hello"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	spy.puts, spy.dels = nil, nil
	dir := filepath.Join(t.TempDir(), "trash")
	return OpenTrash(v, dir), v, spy, ks, root, dir
}

func TestTrashRemote_plainPutStoresEntryAndSidecarBeforeTheVaultObjectGoes(t *testing.T) {
	tr, _, spy, ks, _, dir := plainTrashFixture(t)
	vaultKey, _ := ks.VaultPath("a/b c.md")
	var order []string
	spy.onPut = func(key string) { order = append(order, "put "+key) }
	es, err := tr.Put("a/b c.md", WriteOpts{Actor: "x"})
	if err != nil || len(es) != 1 {
		t.Fatalf("%v %v", es, err)
	}
	obj, _ := ks.TrashObject(es[0].Name)
	rec, _ := ks.TrashRecord(es[0].Name)
	if !strings.HasPrefix(obj, ks.TrashPrefix()) || strings.Contains(obj, " ") {
		t.Fatalf("key %q", obj)
	}
	if got := remoteBytes(t, spy.Store, obj); string(got) != "hello" {
		t.Fatalf("trash object = %q", got)
	}
	side := remoteBytes(t, spy.Store, rec)
	if !bytes.Contains(side, []byte(`"origPath":"a/b c.md"`)) {
		t.Fatalf("sidecar = %s", side)
	}
	if has(t, spy.Store, vaultKey) {
		t.Fatal("the vault object is still in S3 after the note was trashed")
	}
	if len(order) != 2 || order[0] != "put "+obj || order[1] != "put "+rec {
		t.Fatalf("put order %v", order)
	}
	if len(spy.dels) != 1 || spy.dels[0] != vaultKey {
		t.Fatalf("deletes %v", spy.dels)
	}
	// local side moved too
	if _, err := os.Stat(filepath.Join(dir, es[0].Name)); err != nil {
		t.Fatal(err)
	}
}

func TestTrashRemote_aFailedTrashPutChangesNothingAnywhere(t *testing.T) {
	tr, v, spy, ks, _, dir := plainTrashFixture(t)
	spy.err = objstore.ErrUnavailable
	if _, err := tr.Put("a/b c.md", WriteOpts{}); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if got, err := v.Read("a/b c.md"); err != nil || string(got) != "hello" {
		t.Fatalf("the note is gone locally: %q %v", got, err)
	}
	if len(trashFiles(t, dir)) != 0 {
		t.Fatalf("a trash entry exists that S3 lacks: %v", trashFiles(t, dir))
	}
	key, _ := ks.VaultPath("a/b c.md")
	if !has(t, spy.Store, key) {
		t.Fatal("the vault object was removed although the trash copy failed")
	}
}

func TestTrashRemote_theVaultObjectStaysWhenItsDeleteFails(t *testing.T) {
	root := t.TempDir()
	write(t, root, "n.md", "x")
	st := &failDelStore{spyStore: spyStore{Store: objstore.NewMem()}, delErr: objstore.ErrUnavailable}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t)})
	dir := filepath.Join(t.TempDir(), "trash")
	if _, err := OpenTrash(v, dir).Put("n.md", WriteOpts{}); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "n.md")); err != nil {
		t.Fatal("the note moved although S3 could not drop its vault object")
	}
	if len(trashFiles(t, dir)) != 0 {
		t.Fatal("a local trash entry exists")
	}
}

func TestTrashRemote_opaquePutUploadsSealedFilesUnderOpaqueNames(t *testing.T) {
	tr0, v0, root, dir := opaqueTrash(t)
	_ = tr0
	v, spy, ks := withSpy(t, v0)
	const name = "clients/acme/q4-layoffs.md"
	if _, err := v.Write(name, []byte("TOP-SECRET plan"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup(name)
	tr := OpenTrash(v, dir)
	es, err := tr.Put(name, WriteOpts{Actor: "a"})
	if err != nil || len(es) != 1 {
		t.Fatalf("%v %v", es, err)
	}
	obj, _ := ks.TrashObject(id)
	rec, _ := ks.TrashRecord(id)
	local, err := os.ReadFile(filepath.Join(dir, id))
	if err != nil {
		t.Fatal(err)
	}
	up := remoteBytes(t, spy.Store, obj)
	if !bytes.Equal(up, local) {
		t.Fatal("the trash object differs from the sealed local file")
	}
	side := remoteBytes(t, spy.Store, rec)
	localSide, _ := os.ReadFile(filepath.Join(dir, id+".json"))
	if !bytes.Equal(side, localSide) {
		t.Fatal("the sidecar differs from the sealed local record")
	}
	for _, b := range [][]byte{up, side, []byte(obj), []byte(rec)} {
		if bytes.Contains(b, []byte("TOP-SECRET")) || bytes.Contains(b, []byte("acme")) || bytes.Contains(b, []byte("layoffs")) {
			t.Fatalf("a name or plaintext reached S3: %q", b)
		}
	}
	if has(t, spy.Store, ks.Vault(id[:2], id)) {
		t.Fatal("the vault object is still in S3")
	}
	_ = root
}

func TestTrashRemote_aFolderMovesEveryNote(t *testing.T) {
	root := t.TempDir()
	write(t, root, "f/one.md", "1")
	write(t, root, "f/two.md", "2")
	v, spy, ks := withSpy(t, Open(root))
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	es, err := tr.Put("f", WriteOpts{})
	if err != nil || len(es) != 2 {
		t.Fatalf("%v %v", es, err)
	}
	for _, e := range es {
		obj, _ := ks.TrashObject(e.Name)
		if !has(t, spy.Store, obj) {
			t.Fatalf("%s not in S3", obj)
		}
	}
}

func TestTrashRemote_deleteAndPurgeRemoveTheS3ObjectsFirst(t *testing.T) {
	tr, _, spy, ks, _, dir := plainTrashFixture(t)
	es, _ := tr.Put("a/b c.md", WriteOpts{})
	obj, _ := ks.TrashObject(es[0].Name)
	rec, _ := ks.TrashRecord(es[0].Name)
	if err := tr.Delete(es[0].Name); err != nil {
		t.Fatal(err)
	}
	if has(t, spy.Store, obj) || has(t, spy.Store, rec) {
		t.Fatal("trash objects remain in S3 after Delete")
	}
	if len(trashFiles(t, dir)) != 0 {
		t.Fatalf("local entries remain: %v", trashFiles(t, dir))
	}
}

func TestTrashRemote_emptyPurgeAndDeleteUnderUseTheSameRemoval(t *testing.T) {
	root := t.TempDir()
	write(t, root, "d/one.md", "1")
	write(t, root, "d/two.md", "2")
	write(t, root, "keep.md", "3")
	v, spy, ks := withSpy(t, Open(root))
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	var names []string
	for _, p := range []string{"d/one.md", "d/two.md", "keep.md"} {
		es, err := tr.Put(p, WriteOpts{})
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, es[0].Name)
	}
	if n, err := tr.DeleteUnder("d"); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	for _, n := range names[:2] {
		obj, _ := ks.TrashObject(n)
		if has(t, spy.Store, obj) {
			t.Fatalf("%s remains", obj)
		}
	}
	keepObj, _ := ks.TrashObject(names[2])
	if !has(t, spy.Store, keepObj) {
		t.Fatal("DeleteUnder removed an entry outside the folder")
	}
	if n, err := tr.Empty(); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if has(t, spy.Store, keepObj) {
		t.Fatal("Empty left an object")
	}
	if n, err := tr.Purge(time.Time{}); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

func TestTrashRemote_aFailedS3DeleteKeepsTheLocalEntry(t *testing.T) {
	root := t.TempDir()
	write(t, root, "n.md", "x")
	st := &failDelStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t)})
	dir := filepath.Join(t.TempDir(), "trash")
	tr := OpenTrash(v, dir)
	es, err := tr.Put("n.md", WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	st.delErr = objstore.ErrTimeout
	if err := tr.Delete(es[0].Name); !errors.Is(err, objstore.ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, es[0].Name)); err != nil {
		t.Fatal("the local entry is gone although S3 still has it")
	}
	n, err := tr.Empty()
	if n != 0 || !errors.Is(err, objstore.ErrTimeout) {
		t.Fatalf("%d %v", n, err)
	}
	st.delErr = nil
	if err := tr.Delete(es[0].Name); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestTrashRemote_restoreWritesTheVaultObjectBeforeTheTrashObjectsGo(t *testing.T) {
	tr, v, spy, ks, _, dir := plainTrashFixture(t)
	es, _ := tr.Put("a/b c.md", WriteOpts{})
	obj, _ := ks.TrashObject(es[0].Name)
	spy.puts, spy.dels = nil, nil
	rel, err := tr.Restore(es[0].Name)
	if err != nil || rel != "a/b c.md" {
		t.Fatalf("%q %v", rel, err)
	}
	vaultKey, _ := ks.VaultPath("a/b c.md")
	if got := remoteBytes(t, spy.Store, vaultKey); string(got) != "hello" {
		t.Fatalf("restored object = %q", got)
	}
	if has(t, spy.Store, obj) {
		t.Fatal("the trash object remains after a restore")
	}
	if len(spy.puts) != 1 || spy.puts[0] != vaultKey {
		t.Fatalf("puts %v", spy.puts)
	}
	if got, _ := v.Read("a/b c.md"); string(got) != "hello" {
		t.Fatalf("local note = %q", got)
	}
	if len(trashFiles(t, dir)) != 0 {
		t.Fatal("local trash entry remains")
	}
}

func TestTrashRemote_aFailedRestoreLeavesTheEntryInTheTrash(t *testing.T) {
	tr, v, spy, ks, _, dir := plainTrashFixture(t)
	es, _ := tr.Put("a/b c.md", WriteOpts{})
	spy.err = objstore.ErrUnavailable
	if _, err := tr.Restore(es[0].Name); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if _, err := v.Read("a/b c.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the note came back locally: %v", err)
	}
	if len(trashFiles(t, dir)) != 2 {
		t.Fatalf("trash = %v", trashFiles(t, dir))
	}
	obj, _ := ks.TrashObject(es[0].Name)
	if !has(t, spy.Store, obj) {
		t.Fatal("the trash object left S3 although the restore failed")
	}
}

func TestTrashRemote_opaqueRestoreRoundTrips(t *testing.T) {
	_, v0, _, dir := opaqueTrash(t)
	v, spy, ks := withSpy(t, v0)
	if _, err := v.Write("x/y.md", []byte("body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("x/y.md")
	tr := OpenTrash(v, dir)
	if _, err := tr.Put("x/y.md", WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Restore(id); err != nil {
		t.Fatal(err)
	}
	if !has(t, spy.Store, ks.Vault(id[:2], id)) {
		t.Fatal("restored note not in S3")
	}
	obj, _ := ks.TrashObject(id)
	if has(t, spy.Store, obj) {
		t.Fatal("trash object remains")
	}
}

func TestTrashRemote_withoutARemoteNothingChanges(t *testing.T) {
	root := t.TempDir()
	write(t, root, "n.md", "x")
	tr := openTestTrash(t, Open(root))
	es, err := tr.Put("n.md", WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Delete(es[0].Name); err != nil {
		t.Fatal(err)
	}
}

// failKeyStore fails Put or Delete for keys containing the given text.
type failKeyStore struct {
	spyStore
	putOn, delOn string
}

func (f *failKeyStore) Put(ctx context.Context, key string, r io.Reader, n int64) error {
	if f.putOn != "" && strings.Contains(key, f.putOn) {
		return objstore.ErrUnavailable
	}
	return f.spyStore.Put(ctx, key, r, n)
}

func (f *failKeyStore) Delete(ctx context.Context, key string) error {
	if f.delOn != "" && strings.Contains(key, f.delOn) {
		return objstore.ErrUnavailable
	}
	return f.spyStore.Delete(ctx, key)
}

func TestTrashRemote_aFailedRecordPutChangesNothingLocally(t *testing.T) {
	root := t.TempDir()
	write(t, root, "n.md", "x")
	st := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}, putOn: ".json"}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t)})
	dir := filepath.Join(t.TempDir(), "trash")
	if _, err := OpenTrash(v, dir).Put("n.md", WriteOpts{}); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "n.md")); err != nil || len(trashFiles(t, dir)) != 0 {
		t.Fatalf("local state changed: %v", trashFiles(t, dir))
	}
}

func TestTrashRemote_opaqueFailuresLeaveTheNoteWhereItIs(t *testing.T) {
	for _, st := range []*failKeyStore{
		{spyStore: spyStore{Store: objstore.NewMem()}, putOn: "nb/trash"},
		{spyStore: spyStore{Store: objstore.NewMem()}, delOn: "nb/vault"},
	} {
		_, v0, _, dir := opaqueTrash(t)
		v := v0.WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t)})
		if _, err := v.Write("x/y.md", []byte("body"), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenTrash(v, dir).Put("x/y.md", WriteOpts{}); !errors.Is(err, objstore.ErrUnavailable) {
			t.Fatalf("err = %v", err)
		}
		if got, err := v.Read("x/y.md"); err != nil || string(got) != "body" {
			t.Fatalf("the note moved: %q %v", got, err)
		}
		if len(trashFiles(t, dir)) != 0 {
			t.Fatalf("a local trash entry exists: %v", trashFiles(t, dir))
		}
	}
}

func TestTrashRemote_aFailedObjectDeleteAfterTheRecordIsRetried(t *testing.T) {
	root := t.TempDir()
	write(t, root, "n.md", "x")
	st := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t)})
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	es, _ := tr.Put("n.md", WriteOpts{})
	st.delOn = "trash/n.md" // matches the record key too; see below
	obj, _ := testKeys(t).TrashObject(es[0].Name)
	rec, _ := testKeys(t).TrashRecord(es[0].Name)
	st.delOn = obj
	if rec == obj {
		t.Fatal("keys must differ")
	}
	if err := tr.Delete(es[0].Name); err == nil {
		t.Fatal("want the S3 failure")
	}
	st.delOn = ""
	if err := tr.Delete(es[0].Name); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestTrashRemote_aFailedOpaqueRestoreLeavesTheEntryAndTheIndex(t *testing.T) {
	_, v0, _, dir := opaqueTrash(t)
	st := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := v0.WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t)})
	if _, err := v.Write("x/y.md", []byte("body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("x/y.md")
	tr := OpenTrash(v, dir)
	if _, err := tr.Put("x/y.md", WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	st.putOn = "nb/vault"
	if _, err := tr.Restore(id); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	idx, _ = v.index()
	if _, ok := idx.Lookup("x/y.md"); ok {
		t.Fatal("the note is indexed again although the restore failed")
	}
	if len(trashFiles(t, dir)) != 2 {
		t.Fatalf("trash = %v", trashFiles(t, dir))
	}
}

func TestTrashRemote_helpersRefuseWhatCannotBeKeyedOrRead(t *testing.T) {
	v, spy, _ := withSpy(t, Open(t.TempDir()))
	rm := v.remote
	if err := rm.putTrash("a/b", nil, nil); !errors.Is(err, objstore.ErrBadKey) {
		t.Errorf("putTrash: %v", err)
	}
	if err := rm.delTrash("a\nb"); !errors.Is(err, objstore.ErrBadKey) {
		t.Errorf("delTrash: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "gone")
	if err := rm.trashAway(missing, "n.md", "", TrashEntry{Name: "n.md"}); err == nil {
		t.Error("trashAway of a missing file")
	}
	if err := rm.trashAway(missing, "../x", "", TrashEntry{Name: "n.md"}); err == nil {
		t.Error("trashAway")
	}
	if err := rm.trashAwayOpaque(missing, "abcdef", nil); err == nil {
		t.Error("trashAwayOpaque of a missing file")
	}
	if err := rm.restoreBack(missing, "n.md", ""); err == nil {
		t.Error("restoreBack of a missing file")
	}
	real := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(real, []byte("x"), 0o600)
	if err := rm.restoreBack(real, "../x", ""); !errors.Is(err, objstore.ErrBadKey) {
		t.Errorf("restoreBack: %v", err)
	}
	if err := rm.trashAway(real, "../x", "", TrashEntry{Name: "n.md"}); !errors.Is(err, objstore.ErrBadKey) {
		t.Errorf("trashAway key: %v", err)
	}
	if len(spy.puts) != 0 {
		t.Errorf("something was put: %v", spy.puts)
	}
}

func TestTrashRemote_aSameSecondDoubleDeleteGivesTwoEntriesBothManageable(t *testing.T) {
	root := t.TempDir()
	v, spy, ks := withSpy(t, Open(root))
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	var names []string
	for i := 0; i < 2; i++ {
		write(t, root, "a b.md", "v"+string(rune('1'+i)))
		es, err := tr.Put("a b.md", WriteOpts{})
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, es[0].Name)
	}
	if names[0] == names[1] {
		t.Fatalf("names collide: %v", names)
	}
	listed, _ := tr.List()
	if len(listed) != 2 {
		t.Fatalf("listed = %+v", listed)
	}
	for _, n := range names {
		if obj, _ := ks.TrashObject(n); !has(t, spy.Store, obj) {
			t.Fatalf("%s not in S3", obj)
		}
	}
	if err := tr.Delete(names[1]); err != nil {
		t.Fatal(err)
	}
	if n, err := tr.Empty(); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	for _, n := range names {
		if obj, _ := ks.TrashObject(n); has(t, spy.Store, obj) {
			t.Fatalf("%s remains in S3", obj)
		}
	}
}

func TestTrash_entriesNamedByTheOldCollisionSchemeStayManageable(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(t.TempDir(), "trash")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "x.md-1"), []byte("old"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "x.md-1.json"), []byte(`{"name":"x.md-1","origPath":"x.md"}`), 0o644)
	tr := OpenTrash(Open(root), dir)
	if es, _ := tr.List(); len(es) != 1 || es[0].Name != "x.md-1" {
		t.Fatalf("listed = %+v", es)
	}
	if err := tr.Delete("x.md-1"); err != nil {
		t.Fatal(err)
	}
}

func TestTrashRemote_aSlowStoreInOneNotebookDoesNotHoldUpAnother(t *testing.T) {
	rootA, rootB := t.TempDir(), t.TempDir()
	write(t, rootA, "a.md", "a")
	write(t, rootB, "b.md", "b")
	entered := make(chan struct{}, 1)
	st := &spyStore{Store: objstore.NewMem(), block: true, onPut: func(string) {
		select {
		case entered <- struct{}{}:
		default:
		}
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	va := Open(rootA).WithRemote(ctx, &Remote{Store: st, Keys: testKeys(t), Timeout: time.Minute})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = OpenTrash(va, filepath.Join(t.TempDir(), "trash")).Put("a.md", WriteOpts{})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the blocked put never started")
	}
	finished := make(chan error, 1)
	go func() {
		_, err := OpenTrash(Open(rootB), filepath.Join(t.TempDir(), "trash")).Put("b.md", WriteOpts{})
		finished <- err
	}()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a hung store held up a trash move in another notebook")
	}
	cancel()
	<-done
}

func TestTrashRemote_aLocalFailureAfterTheS3PutKeepsTheStoreEntry(t *testing.T) {
	_, v0, _, dir := opaqueTrash(t)
	v, spy, ks := withSpy(t, v0)
	if _, err := v.Write("x/y.md", []byte("body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("x/y.md")
	tr := OpenTrash(v, dir)
	if _, err := tr.Put("x/y.md", WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	// Someone took the note's path while it was in the trash: the local
	// restore fails after the S3 put, and the S3 trash entry must stay.
	if _, err := v.Write("x/y.md", []byte("new"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Restore(id); !errors.Is(err, ErrOccupied) {
		t.Fatalf("err = %v", err)
	}
	obj, _ := ks.TrashObject(id)
	if !has(t, spy.Store, obj) {
		t.Fatal("the S3 trash entry is gone although the local restore did not happen")
	}
}

func TestTrashRemote_aStaleTrashEntryAfterARestoreIsReportedNotReturned(t *testing.T) {
	buf := captureLog(t)
	root := t.TempDir()
	write(t, root, "n.md", "x")
	st := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t)})
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	es, _ := tr.Put("n.md", WriteOpts{})
	st.delOn = "nb/trash"
	if _, err := tr.Restore(es[0].Name); err != nil {
		t.Fatalf("the restore must succeed: %v", err)
	}
	wantLog(t, buf, "stale trash entry")
	if _, err := os.Stat(filepath.Join(root, "n.md")); err != nil {
		t.Fatal(err)
	}
}

func TestTrashRemote_deleteOfAMissingNameIsNotFound(t *testing.T) {
	v, _, _ := withSpy(t, Open(t.TempDir()))
	if err := OpenTrash(v, filepath.Join(t.TempDir(), "trash")).Delete("nope.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestTrashRemote_encryptedNotebookWithVisibleNamesRoundTrips(t *testing.T) {
	v0, root, _ := encVault(t)
	v, spy, ks := withSpy(t, v0)
	if _, err := v.Write("n/a.md", []byte("TOP-SECRET-PLAINTEXT"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "trash")
	tr := OpenTrash(v, dir)
	es, err := tr.Put("n/a.md", WriteOpts{})
	if err != nil || len(es) != 1 {
		t.Fatalf("%v %v", es, err)
	}
	obj, _ := ks.TrashObject(es[0].Name)
	if up := remoteBytes(t, spy.Store, obj); bytes.Contains(up, []byte("TOP-SECRET")) {
		t.Fatal("plaintext reached S3")
	}
	if _, err := tr.Restore(es[0].Name); err != nil {
		t.Fatal(err)
	}
	if got, _ := v.Read("n/a.md"); string(got) != "TOP-SECRET-PLAINTEXT" {
		t.Fatalf("restored = %q", got)
	}
	_ = root
}

func TestTrashRemote_aLegacyPlainNoteInAnOpaqueNotebookIsTrashedThroughTheStore(t *testing.T) {
	_, v0, root, dir := opaqueTrash(t)
	write(t, root, "old/plain.md", "legacy body")
	v, spy, ks := withSpy(t, v0)
	tr := OpenTrash(v, dir)
	es, err := tr.Put("old", WriteOpts{})
	if err != nil || len(es) != 1 {
		t.Fatalf("%v %v", es, err)
	}
	obj, _ := ks.TrashObject(es[0].Name)
	if !has(t, spy.Store, obj) {
		t.Fatalf("legacy note not in the store trash: %v", es)
	}
}

func TestTrashRemote_aFolderMoveThatFailsHalfwayCanBeRetried(t *testing.T) {
	root := t.TempDir()
	write(t, root, "f/a.md", "1")
	write(t, root, "f/b.md", "2")
	st := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t)})
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	st.putOn = "f_b"
	if _, err := tr.Put("f", WriteOpts{}); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	st.putOn = ""
	es, err := tr.Put("f", WriteOpts{})
	if err != nil || len(es) != 1 {
		t.Fatalf("retry: %v %v", es, err)
	}
	if listed, _ := tr.List(); len(listed) != 2 {
		t.Fatalf("listed = %+v", listed)
	}
}
