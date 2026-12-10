package vault

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// getFailStore fails Get for keys that contain failOn; List and Delete work.
type getFailStore struct {
	failKeyStore
	getOn string
}

func (g *getFailStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if g.getOn != "" && strings.Contains(key, g.getOn) {
		return nil, objstore.ErrUnavailable
	}
	return g.Store.Get(ctx, key)
}

func TestReconcile_aSameSizeObjectWithOtherBytesIsKept(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	if _, err := v.Write("a.md", []byte("aaaa"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "b.md"), "bbbb")
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 0 || res.Kept != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestReconcile_anUnreadableCandidateIsKeptAndCounted(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	if _, err := v.Write("a.md", []byte("aaaa"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "b.md"), "aaaa")
	gs := &getFailStore{failKeyStore: failKeyStore{spyStore: spyStore{Store: st}}, getOn: "b.md"}
	v.remote.Store = gs
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 0 || res.Failed != 1 || res.Kept != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if !has(t, st, keyOf(t, ks, "b.md")) {
		t.Fatal("deleted without being able to compare")
	}
}

func TestReconcile_aTrashListFailureDeletesNothing(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	if _, err := v.Write("a.md", []byte("same"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "old.md"), "same")
	v.remote.Store = &listFailAfter{Store: st, prefix: ks.TrashPrefix()}
	if _, err := tr.Reconcile(0); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	if !has(t, st, keyOf(t, ks, "old.md")) {
		t.Fatal("a vault object went although the trash listing failed")
	}
}

// listFailAfter fails the listing of one prefix.
type listFailAfter struct {
	objstore.Store
	prefix string
}

func (l *listFailAfter) List(ctx context.Context, prefix, tok string, n int) (objstore.Page, error) {
	if prefix == l.prefix {
		return objstore.Page{}, objstore.ErrUnavailable
	}
	return l.Store.List(ctx, prefix, tok, n)
}

func TestReconcile_anOrphanRecordGoesAndAnObjectWithoutACopyKeepsItsRecord(t *testing.T) {
	tr, _, st, ks, _, _ := reconFixture(t)
	orphanRec, _ := ks.TrashRecord("20240101-000000-orphan.md")
	lonelyObj, _ := ks.TrashObject("20240101-000001-lonely.md")
	lonelyRec, _ := ks.TrashRecord("20240101-000001-lonely.md")
	put(t, st, orphanRec, "{}")
	put(t, st, lonelyObj, "only copy")
	put(t, st, lonelyRec, "{}")
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 1 || res.Kept != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if has(t, st, orphanRec) || !has(t, st, lonelyObj) || !has(t, st, lonelyRec) {
		t.Fatal("wrong trash objects removed")
	}
}

func TestReconcile_aFailedTrashDeleteIsCountedAndARerunFinishes(t *testing.T) {
	tr, v, _, ks, _, _ := reconFixture(t)
	fk := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v.remote.Store = fk
	if _, err := v.Write("n.md", []byte("restored"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	name := "20240101-000000-n.md"
	obj, _ := ks.TrashObject(name)
	rec, _ := ks.TrashRecord(name)
	put(t, fk.Store, obj, "restored")
	put(t, fk.Store, rec, "{}")
	fk.delOn = ".json"
	res, err := tr.Reconcile(0)
	if err != nil || res.Failed != 1 || !has(t, fk.Store, obj) {
		t.Fatalf("record failure: %+v %v (the object must wait for its record)", res, err)
	}
	fk.delOn = "20240101-000000-n.md"
	if res, _ = tr.Reconcile(0); res.Failed < 1 {
		t.Fatalf("%+v", res)
	}
	fk.delOn = ""
	if res, err = tr.Reconcile(0); err != nil || res.Failed != 0 || has(t, fk.Store, obj) || has(t, fk.Store, rec) {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestReconcile_aLockedOpaqueNotebookIsNotJudged(t *testing.T) {
	v0, root, k := opaqueVault(t)
	ks := testKeys(t)
	st := objstore.NewMem()
	vm, tm := filepath.Join(t.TempDir(), "v.done"), filepath.Join(t.TempDir(), "t.done")
	v := v0.WithRemote(context.Background(), &Remote{Store: st, Keys: ks, VaultMarker: vm, TrashMarker: tm})
	for _, m := range []string{vm, tm} {
		_ = writeMarker(m)
	}
	put(t, st, keyOf(t, ks, "x.md"), "x")
	crypt.Keys.Lock(root)
	t.Cleanup(func() { k.Zero() })
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	if _, err := tr.Reconcile(0); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("%v", err)
	}
	if !has(t, st, keyOf(t, ks, "x.md")) {
		t.Fatal("deleted while locked")
	}
}

func TestReconcile_aStoreThatCannotBeResolvedFailsBeforeAnyWork(t *testing.T) {
	v := Open(t.TempDir()).WithRemote(context.Background(), &Remote{
		Lazy: func(context.Context) (objstore.Store, objstore.Keyspace, error) {
			return nil, objstore.Keyspace{}, objstore.ErrUnavailable
		},
		VaultMarker: filepath.Join(t.TempDir(), "v.done"), TrashMarker: filepath.Join(t.TempDir(), "t.done"),
	})
	for _, m := range []string{v.remote.VaultMarker, v.remote.TrashMarker} {
		_ = writeMarker(m)
	}
	if _, err := OpenTrash(v, filepath.Join(t.TempDir(), "trash")).Reconcile(0); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
}

func TestReconcile_aMissingVaultRootFailsTheLocalIndexing(t *testing.T) {
	tr, v, _, _, root, _ := reconFixture(t)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	_ = v
	if _, err := tr.Reconcile(0); err == nil {
		t.Fatal("a missing vault must not be judged")
	}
}
