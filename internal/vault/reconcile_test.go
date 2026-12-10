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

// reconFixture is a plain notebook with a complete cache (both markers
// written), the way production is after the first listing.
func reconFixture(t *testing.T) (*Trash, *Vault, objstore.Store, objstore.Keyspace, string, string) {
	t.Helper()
	root := t.TempDir()
	ks := testKeys(t)
	st := &spyStore{Store: objstore.NewMem()}
	dir := filepath.Join(t.TempDir(), "trash")
	vm, tm := filepath.Join(t.TempDir(), "v.done"), filepath.Join(t.TempDir(), "t.done")
	v := Open(root).WithRemote(context.Background(), &Remote{Store: st, Keys: ks, VaultMarker: vm, TrashMarker: tm})
	for _, m := range []string{vm, tm} {
		if err := writeMarker(m); err != nil {
			t.Fatal(err)
		}
	}
	return OpenTrash(v, dir), v, st.Store, ks, root, dir
}

func put(t *testing.T, st objstore.Store, key, body string) {
	t.Helper()
	seed(t, st, map[string]string{key: body})
}

func TestReconcile_anOldKeyLeftByARenameIsRemoved(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	if _, err := v.Write("new.md", []byte("same body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "old.md"), "same body") // what a failed delete left
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if has(t, st, keyOf(t, ks, "old.md")) || !has(t, st, keyOf(t, ks, "new.md")) {
		t.Fatal("the wrong object went")
	}
}

func TestReconcile_aVaultObjectLeftByATrashMoveIsRemoved(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	if _, err := v.Write("gone.md", []byte("trashed body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	es, err := tr.Put("gone.md", WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "gone.md"), "trashed body") // the delete after the trash put failed
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	obj, _ := ks.TrashObject(es[0].Name)
	if has(t, st, keyOf(t, ks, "gone.md")) || !has(t, st, obj) {
		t.Fatal("the trash entry must stay and the vault object go")
	}
}

func TestReconcile_aStaleTrashEntryAfterARestoreIsRemovedAndTheNoteStays(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	if _, err := v.Write("n.md", []byte("restored body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	es, err := tr.Put("n.md", WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Restore(es[0].Name); err != nil {
		t.Fatal(err)
	}
	obj, _ := ks.TrashObject(es[0].Name)
	rec, _ := ks.TrashRecord(es[0].Name)
	put(t, st, obj, "restored body") // the removal after the restore failed
	put(t, st, rec, "{}")
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if has(t, st, obj) || has(t, st, rec) || !has(t, st, keyOf(t, ks, "n.md")) {
		t.Fatal("stale entry not cleared or the note went")
	}
}

func TestReconcile_aRestoreThatFailedLocallyLeavesTheTrashEntryAndDropsTheVaultObject(t *testing.T) {
	tr, v, st, ks, _, dir := reconFixture(t)
	if _, err := v.Write("n.md", []byte("body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	es, err := tr.Put("n.md", WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "n.md"), "body") // the restore put it, then failed locally
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	obj, _ := ks.TrashObject(es[0].Name)
	if !has(t, st, obj) || has(t, st, keyOf(t, ks, "n.md")) {
		t.Fatal("the trash entry must stay")
	}
	if _, err := os.Stat(filepath.Join(dir, es[0].Name)); err != nil {
		t.Fatal("the local entry went")
	}
}

func TestReconcile_anObjectWithNoCopyAnywhereIsKept(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	if _, err := v.Write("here.md", []byte("here"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "alone.md"), "the only copy")
	put(t, st, keyOf(t, ks, "short.md"), "x")
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 0 || res.Kept != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if !has(t, st, keyOf(t, ks, "alone.md")) {
		t.Fatal("a unique object was deleted")
	}
}

func TestReconcile_referencedObjectsNeverGoAndASecondRunChangesNothing(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	for _, p := range []string{"a.md", "d/b.md", "c.md"} {
		if _, err := v.Write(p, []byte("body "+p), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tr.Put("c.md", WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "stale.md"), "body a.md")
	first, err := tr.Reconcile(0)
	if err != nil || first.Deleted != 1 || first.Referenced != 3 {
		t.Fatalf("%+v %v", first, err)
	}
	before := len(remoteKeysAll(t, st))
	second, err := tr.Reconcile(0)
	if err != nil || second.Deleted != 0 || second.Kept != 0 || len(remoteKeysAll(t, st)) != before {
		t.Fatalf("%+v %v", second, err)
	}
	for _, p := range []string{"a.md", "d/b.md"} {
		if !has(t, st, keyOf(t, ks, p)) {
			t.Fatalf("%s went", p)
		}
	}
}

func remoteKeysAll(t *testing.T, st objstore.Store) []string {
	t.Helper()
	var out []string
	tok := ""
	for {
		pg, err := st.List(context.Background(), "s/nb/", tok, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range pg.Items {
			out = append(out, it.Key)
		}
		if pg.Next == "" {
			return out
		}
		tok = pg.Next
	}
}

func TestReconcile_anIncompleteCacheOrNoRemoteDoesNothing(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	put(t, st, keyOf(t, ks, "x.md"), "x")
	if err := os.Remove(v.remote.VaultMarker); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Reconcile(0); !errors.Is(err, ErrCacheIncomplete) {
		t.Fatalf("%v", err)
	}
	if !has(t, st, keyOf(t, ks, "x.md")) {
		t.Fatal("a delete happened")
	}
	plain := OpenTrash(Open(t.TempDir()), filepath.Join(t.TempDir(), "trash"))
	if res, err := plain.Reconcile(0); err != nil || res != (ReconcileResult{}) {
		t.Fatalf("%+v %v", res, err)
	}
	noMarker := OpenTrash(Open(t.TempDir()).WithRemote(context.Background(), &Remote{Store: st, Keys: ks}), filepath.Join(t.TempDir(), "trash"))
	if _, err := noMarker.Reconcile(0); !errors.Is(err, ErrCacheIncomplete) {
		t.Fatalf("no marker configured: %v", err)
	}
}

func TestReconcile_aListFailureDeletesNothing(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	if _, err := v.Write("n.md", []byte("same"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "o.md"), "same")
	cs := &countStore{Store: st, err: objstore.ErrUnavailable}
	v.remote.Store = cs
	if _, err := tr.Reconcile(0); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	if !has(t, st, keyOf(t, ks, "o.md")) {
		t.Fatal("deleted on a failed pass")
	}
}

func TestReconcile_aFailedDeleteIsCountedAndTheRestGoOnAndARerunFinishes(t *testing.T) {
	tr, v, _, ks, _, _ := reconFixture(t)
	fk := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	v.remote.Store = fk
	for _, p := range []string{"one.md", "two.md"} {
		if _, err := v.Write(p, []byte("body "+p), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	put(t, fk.Store, keyOf(t, ks, "s1.md"), "body one.md")
	put(t, fk.Store, keyOf(t, ks, "s2.md"), "body two.md")
	fk.delOn = "s1.md"
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 1 || res.Failed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	fk.delOn = ""
	res, err = tr.Reconcile(0)
	if err != nil || res.Deleted != 1 || res.Failed != 0 {
		t.Fatalf("rerun %+v %v", res, err)
	}
	if has(t, fk.Store, keyOf(t, ks, "s1.md")) || has(t, fk.Store, keyOf(t, ks, "s2.md")) {
		t.Fatal("stale objects remain")
	}
}

func TestReconcile_logsCountsOnly(t *testing.T) {
	buf := captureLogLevel(t)
	tr, v, st, ks, _, _ := reconFixture(t)
	if _, err := v.Write("Secret Plan.md", []byte("secret body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "Old Secret.md"), "secret body")
	if _, err := tr.Reconcile(0); err != nil {
		t.Fatal(err)
	}
	wantLog(t, buf, "vault: reconciled with the object store", "deleted")
	out := buf.String()
	for _, bad := range []string{"Secret", "secret body", "s/nb"} {
		if strings.Contains(out, bad) {
			t.Fatalf("the log carries %q:\n%s", bad, out)
		}
	}
}

func TestReconcile_keysThatMapToNoVaultPathAreLeftAlone(t *testing.T) {
	tr, _, st, ks, _, _ := reconFixture(t)
	put(t, st, ks.VaultPrefix()+".hidden", "x")
	put(t, st, ks.VaultPrefix()+"a%2Fb", "x")
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if !has(t, st, ks.VaultPrefix()+".hidden") {
		t.Fatal("an unmappable key was deleted")
	}
}

func TestReconcile_opaqueNameKeyedObjectsGoOnlyWhenTheNoteLivesUnderAnId(t *testing.T) {
	v0, root, _ := opaqueVault(t)
	ks := testKeys(t)
	st := objstore.NewMem()
	vm, tm := filepath.Join(t.TempDir(), "v.done"), filepath.Join(t.TempDir(), "t.done")
	v := v0.WithRemote(context.Background(), &Remote{Store: st, Keys: ks, VaultMarker: vm, TrashMarker: tm})
	for _, m := range []string{vm, tm} {
		_ = writeMarker(m)
	}
	if _, err := v.Write("clients/acme.md", []byte("plan"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("clients/acme.md")
	put(t, st, keyOf(t, ks, "clients/acme.md"), "plain text copy") // left by the conversion
	put(t, st, keyOf(t, ks, "unknown.md"), "no such note")         // not in the index
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 1 || res.Kept != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if has(t, st, keyOf(t, ks, "clients/acme.md")) || !has(t, st, keyOf(t, ks, "unknown.md")) || !has(t, st, ks.Vault(id[:2], id)) {
		t.Fatal("wrong objects removed")
	}
	_ = root
}

func TestReconcile_anOpaqueEntryWithAnIdKeyAndATwinIsCleaned(t *testing.T) {
	v0, _, _ := opaqueVault(t)
	ks := testKeys(t)
	st := objstore.NewMem()
	vm, tm := filepath.Join(t.TempDir(), "v.done"), filepath.Join(t.TempDir(), "t.done")
	v := v0.WithRemote(context.Background(), &Remote{Store: st, Keys: ks, VaultMarker: vm, TrashMarker: tm})
	for _, m := range []string{vm, tm} {
		_ = writeMarker(m)
	}
	if _, err := v.Write("n.md", []byte("x"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("n.md")
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	if _, err := tr.Put("n.md", WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	// the vault object of the trashed note comes back (failed delete)
	local, _ := os.ReadFile(filepath.Join(tr.dir, id))
	put(t, st, ks.Vault(id[:2], id), string(local))
	res, err := tr.Reconcile(0)
	if err != nil || res.Deleted != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if has(t, st, ks.Vault(id[:2], id)) {
		t.Fatal("the stale id object stayed")
	}
	obj, _ := ks.TrashObject(id)
	if !has(t, st, obj) {
		t.Fatal("the trash entry went")
	}
}
