package vault

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"noteroot/internal/objstore"
)

// listSignal closes listed at the first List and otherwise behaves like the
// store it wraps.
type listSignal struct {
	spyStore
	once   sync.Once
	listed chan struct{}
}

func (l *listSignal) List(ctx context.Context, prefix, tok string, n int) (objstore.Page, error) {
	l.once.Do(func() { close(l.listed) })
	return l.spyStore.List(ctx, prefix, tok, n)
}

// A pass that lists while a rename sits between its put and its local rename
// must not take the new object for a leftover (QA-1.1 of #275).
func TestReconcile_aPassDuringARenameNeverDeletesTheNewObject(t *testing.T) {
	tr, v, st, ks, root, _ := reconFixture(t)
	if _, err := v.Write("src.md", []byte("same body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	ls := &listSignal{spyStore: spyStore{Store: st}, listed: make(chan struct{})}
	v.remote.Store = ls
	newK := keyOf(t, ks, "dst.md")
	var wg sync.WaitGroup
	ls.afterPut = func(key string) {
		if key != newK {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = tr.Reconcile(0) // blocks on the path lock until the rename is done
		}()
		select {
		case <-ls.listed:
		case <-time.After(5 * time.Second):
			t.Error("the pass never listed")
		}
	}
	if err := v.Rename("src.md", "dst.md"); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if !has(t, st, newK) {
		t.Fatal("the pass deleted the renamed note's only object")
	}
	if _, err := os.Stat(filepath.Join(root, "dst.md")); err != nil {
		t.Fatal(err)
	}
}

func TestReconcile_anObjectYoungerThanTheGraceIsLeftAlone(t *testing.T) {
	tr, v, st, ks, _, _ := reconFixture(t)
	if _, err := v.Write("new.md", []byte("same body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "old.md"), "same body")
	es, _ := ks.TrashObject("20240101-000000-x.md")
	put(t, st, es, "same body")
	res, err := tr.Reconcile(time.Hour)
	if err != nil || res.Deleted != 0 || res.Recent != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if !has(t, st, keyOf(t, ks, "old.md")) || !has(t, st, es) {
		t.Fatal("a young object was removed")
	}
}

func TestReconcile_anObjectOfUnknownAgeCountsAsYoung(t *testing.T) {
	r := &recon{grace: time.Nanosecond}
	if !r.recent(objstore.Info{}) {
		t.Fatal("no timestamp must be treated as young")
	}
	if r.recent(objstore.Info{ModTime: time.Now().Add(-time.Hour)}) {
		t.Fatal("an old object is not young")
	}
}

// The file the object stands for appears between the listing and the delete.
func TestReconcile_aNoteThatAppearsBeforeTheDeleteIsNotJudged(t *testing.T) {
	tr, v, st, ks, root, _ := reconFixture(t)
	if _, err := v.Write("kept.md", []byte("same body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	put(t, st, keyOf(t, ks, "late.md"), "same body")
	r := &recon{t: tr, v: v, rm: v.remote, hashes: map[string][32]byte{}, locals: map[int64][]string{}}
	if err := os.WriteFile(filepath.Join(root, "late.md"), []byte("same body"), 0o644); err != nil {
		t.Fatal(err)
	}
	it, err := st.Head(context.Background(), keyOf(t, ks, "late.md"))
	if err != nil {
		t.Fatal(err)
	}
	r.removeVault(vaultDel{it: it, rel: "late.md"})
	if r.res.Referenced != 1 || r.res.Deleted != 0 || !has(t, st, keyOf(t, ks, "late.md")) {
		t.Fatalf("%+v", r.res)
	}
	// the copy that justified a delete is gone by delete time
	r = &recon{t: tr, v: v, rm: v.remote, hashes: map[string][32]byte{}, locals: map[int64][]string{}}
	put(t, st, keyOf(t, ks, "orphan.md"), "same body")
	it, _ = st.Head(context.Background(), keyOf(t, ks, "orphan.md"))
	r.locals[it.Size] = []string{filepath.Join(root, "vanished.md")}
	r.removeVault(vaultDel{it: it, rel: "orphan.md"})
	if r.res.Kept != 1 || !has(t, st, keyOf(t, ks, "orphan.md")) {
		t.Fatalf("%+v", r.res)
	}
}

func TestReconcile_aTrashEntryThatCameBackBeforeTheDeleteIsNotRemoved(t *testing.T) {
	tr, _, st, ks, _, dir := reconFixture(t)
	name := "20240101-000000-x.md"
	obj, _ := ks.TrashObject(name)
	put(t, st, obj, "body")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("body"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &recon{t: tr, v: tr.vault, rm: tr.vault.remote, hashes: map[string][32]byte{}, locals: map[int64][]string{}}
	r.removeTrash(trashGroup{name: name, obj: true})
	if r.res.Referenced != 1 || !has(t, st, obj) {
		t.Fatalf("%+v", r.res)
	}
}
