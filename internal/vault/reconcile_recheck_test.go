package vault

import (
	"context"
	"path/filepath"
	"testing"

	"noteroot/internal/objstore"
)

// The name index forgot the note between the listing and the delete: the
// plaintext object stays.
func TestReconcile_aNameTheIndexForgotBeforeTheDeleteIsKept(t *testing.T) {
	v0, _, _ := opaqueVault(t)
	ks := testKeys(t)
	st := objstore.NewMem()
	v := v0.WithRemote(context.Background(), &Remote{Store: st, Keys: ks})
	idx, err := v.index()
	if err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "gone.md"), "plain")
	it, _ := st.Head(context.Background(), keyOf(t, ks, "gone.md"))
	tr := OpenTrash(v, filepath.Join(t.TempDir(), "trash"))
	r := &recon{t: tr, v: v, rm: v.remote, idx: idx, hashes: map[string][32]byte{}, locals: map[int64][]string{}}
	r.removeVault(vaultDel{it: it, rel: "gone.md", named: true})
	if r.res.Kept != 1 || r.res.Deleted != 0 || !has(t, st, keyOf(t, ks, "gone.md")) {
		t.Fatalf("%+v", r.res)
	}
}

// A trash entry whose copy vanished before the delete is kept.
func TestReconcile_aTrashCopyThatVanishedBeforeTheDeleteIsKept(t *testing.T) {
	tr, _, st, ks, root, _ := reconFixture(t)
	name := "20240101-000000-x.md"
	obj, _ := ks.TrashObject(name)
	put(t, st, obj, "body")
	it, _ := st.Head(context.Background(), obj)
	r := &recon{t: tr, v: tr.vault, rm: tr.vault.remote, hashes: map[string][32]byte{}, locals: map[int64][]string{}}
	r.locals[it.Size] = []string{filepath.Join(root, "vanished.md")}
	r.removeTrash(trashGroup{name: name, obj: true, objInfo: it})
	if r.res.Kept != 1 || !has(t, st, obj) {
		t.Fatalf("%+v", r.res)
	}
}
