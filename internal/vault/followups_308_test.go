package vault

import "testing"

// #308: a note moved into a folder while the folder rename is taking its
// locks is resealed with the rest, not left with the old path in its header.
func TestRenameDirOpaque_aNoteMovedInBeforeTheLocksAreHeldIsResealedToo(t *testing.T) {
	f := newInj(t, true)
	f.write("a/one.md", "keep.md")
	f.restart()
	fired := false
	afterDirRead = func() {
		if fired {
			return
		}
		fired = true
		if _, err := f.v.Write("a/late.md", []byte("late"), WriteOpts{}); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterDirRead = nil })
	if err := f.v.RenameDir("a", "z"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	idx, _ := f.v.index()
	id, ok := idx.Lookup("z/late.md")
	if !ok {
		t.Fatal("the late note did not move with its folder")
	}
	if got := f.localHeaderPath(id); got != "z/late.md" {
		t.Fatalf("header of the late note names %q", got)
	}
}

// #308: the memory of already compared headers drops objects the store no
// longer lists, and keeps the ones it does.
func TestAlignHeaders_theMemoryOfSeenHeadersDropsObjectsThatAreGone(t *testing.T) {
	f := newInj(t, true)
	f.twoNotes()
	if _, err := f.tr.Reconcile(0); err != nil {
		t.Fatal(err)
	}
	rm := f.v.remote
	rm.headersSeen.Store("gone-id", seenObject{size: 1})
	idx, _ := f.v.index()
	keep, _ := idx.Lookup("keep.md")
	if _, ok := rm.headersSeen.Load(keep); !ok {
		t.Fatal("a listed note was not remembered after a pass")
	}
	if _, err := f.tr.Reconcile(0); err != nil {
		t.Fatal(err)
	}
	if _, ok := rm.headersSeen.Load("gone-id"); ok {
		t.Fatal("an object the store no longer lists is still remembered")
	}
	if _, ok := rm.headersSeen.Load(keep); !ok {
		t.Fatal("a listed note was forgotten")
	}
}
