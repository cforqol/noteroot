package vault

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

// died runs op and reports whether the process "died" in it (#300).
func died(op func() error) (dead bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(processDied); !ok {
				panic(r)
			}
			dead = true
		}
	}()
	_ = op()
	return false
}

func TestFailureInjection_aProcessDyingAfterTheResealedHeaderPutIsRepairedByReconcile(t *testing.T) {
	// The header is put to the store with its new name, then the process dies
	// before the name index is saved: the header is ahead of the manifest.
	// The sealed header is the source of truth, so the pass aligns the index
	// with it, loses no note and leaves no orphan.
	for _, op := range injOps(t)[:2] {
		t.Run(op.name, func(t *testing.T) {
			t.Parallel()
			for k := 1; ; k++ {
				f, before := op.prepare(t, true)
				f.st.dieAfterPut = k
				if !died(func() error { return op.run(f) }) {
					if k == 1 {
						t.Fatal("the operation never put an object")
					}
					return
				}
				when := "died after put " + itoa(k)
				f.restart()
				res, err := f.tr.Reconcile(0)
				if err != nil || res.Failed != 0 {
					t.Fatalf("%s: reconcile %+v %v", when, res, err)
				}
				f.checkReferencedExist(when)
				f.checkManifestObjects(when, true)
				if gone := lost(before, f.snapshot()); len(gone) > 0 {
					t.Fatalf("%s: notes lost: %q", when, gone)
				}
				if extra := f.unreferenced(); len(extra) > 0 {
					t.Fatalf("%s: orphans left: %v", when, extra)
				}
				if res, err := f.tr.Reconcile(0); err != nil || res.Deleted != 0 || res.Aligned != 0 {
					t.Fatalf("%s: second pass %+v %v", when, res, err)
				}
			}
		})
	}
}

func TestFailureInjection_aYoungHeaderIsNotAlignedAndATakenNameIsCountedFailed(t *testing.T) {
	op := injOps(t)[0]
	f, _ := op.prepare(t, true)
	f.st.dieAfterPut = 1
	if !died(func() error { return op.run(f) }) {
		t.Fatal("expected the process to die")
	}
	f.restart()
	// inside the grace period a rename may be in flight: nothing is aligned
	if res, err := f.tr.Reconcile(DefaultReconcileGrace); err != nil || res.Aligned != 0 {
		t.Fatalf("young header aligned: %+v %v", res, err)
	}
	// a name taken meanwhile by another note is not overwritten
	f.write("b/c/two.md")
	res, err := f.tr.Reconcile(0)
	if err != nil || res.Aligned != 0 || res.Failed == 0 {
		t.Fatalf("taken name: %+v %v", res, err)
	}
	if _, err := f.v.ReadNote("a/one.md"); err != nil {
		t.Fatal(err)
	}
}

// forgeHeader re-seals the stored object of the note at notePath with another
// header path, the state a rename that died after its header put leaves.
func (f *inj) forgeHeader(notePath, headerPath string) string {
	f.t.Helper()
	idx, err := f.v.index()
	if err != nil {
		f.t.Fatal(err)
	}
	id, ok := idx.Lookup(notePath)
	if !ok {
		f.t.Fatalf("no note %q", notePath)
	}
	key := f.ks.Vault(id[:2], id)
	rc, err := f.mem.Get(context.Background(), key)
	if err != nil {
		f.t.Fatal(err)
	}
	raw, _ := io.ReadAll(rc)
	_ = rc.Close()
	body, err := crypt.Open(f.key, raw)
	if err != nil {
		f.t.Fatal(err)
	}
	ct, err := crypt.SealMeta(f.key, body, crypt.Meta{Path: headerPath})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.mem.Put(context.Background(), key, bytes.NewReader(ct), int64(len(ct))); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// localHeaderPath is the path sealed into the cache file of a note id.
func (f *inj) localHeaderPath(id string) string {
	f.t.Helper()
	fh, err := os.Open(filepath.Join(f.root, FileFor(id)))
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = fh.Close() }()
	m, err := crypt.ReadMeta(fh, f.key)
	if err != nil {
		f.t.Fatal(err)
	}
	return m.Path
}

// notePathOf is the name the manifest saved on disk gives id.
func (f *inj) notePathOf(id string) string { return f.savedManifest()[id] }

func (f *inj) twoNotes() {
	f.write("a/one.md", "a/sub/two.md", "keep.md")
	f.restart()
}

func TestAlignHeaders_aRenameInFlightIsNotUndoneByAConcurrentPass(t *testing.T) {
	// QA-1.1: the pass lists the object the rename just put, and must wait
	// for the lock of the paths instead of moving the index entry under the
	// rename's feet (the rename's own index step would then fail and undo
	// the header).
	f, _ := injOps(t)[0].prepare(t, true)
	type out struct {
		res ReconcileResult
		err error
	}
	done := make(chan out, 1)
	reached := make(chan struct{})
	f.st.afterPut = func() {
		f.st.onGet = func() { close(reached) } // the pass is at the header
		go func() {
			r, err := f.tr.Reconcile(0)
			done <- out{r, err}
		}()
		select {
		case <-reached:
		case <-time.After(10 * time.Second):
			t.Error("the pass never reached the header")
		}
	}
	if err := f.v.Rename("a/one.md", "b/c/two.md"); err != nil {
		t.Fatalf("the rename failed: %v", err)
	}
	select {
	case o := <-done:
		if o.err != nil || o.res.Failed != 0 {
			t.Fatalf("pass %+v %v", o.res, o.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never finished")
	}
	f.checkManifestObjects("rename with a concurrent pass", true)
	if _, err := f.v.ReadNote("b/c/two.md"); err != nil {
		t.Fatalf("renamed note: %v", err)
	}
	if _, err := f.v.ReadNote("a/one.md"); err == nil {
		t.Fatal("the old name came back")
	}
	idx, _ := f.v.index()
	id, _ := idx.Lookup("b/c/two.md")
	if got := f.localHeaderPath(id); got != "b/c/two.md" {
		t.Fatalf("local header path %q", got)
	}
}

func TestAlignHeaders_aHeaderAheadOfTheManifestIsAdoptedInManifestStoreAndCache(t *testing.T) {
	f := newInj(t, true)
	f.twoNotes()
	id := f.forgeHeader("a/one.md", "z/new.md")
	res, err := f.tr.Reconcile(0)
	if err != nil || res.Aligned != 1 || res.Failed != 0 {
		t.Fatalf("pass %+v %v", res, err)
	}
	if got := f.notePathOf(id); got != "z/new.md" {
		t.Fatalf("manifest says %q", got)
	}
	if got := f.localHeaderPath(id); got != "z/new.md" {
		t.Fatalf("cache header says %q", got)
	}
	f.checkManifestObjects("after align", true)
	// the object is unchanged since: the next pass reads nothing
	g0, _ := f.st.reads()
	res, err = f.tr.Reconcile(0)
	if g, _ := f.st.reads(); err != nil || res.Aligned != 0 || g != g0 {
		t.Fatalf("second pass %+v %v, %d store reads", res, err, g-g0)
	}
}

func TestAlignHeaders_aPassOverAnUnchangedNotebookReadsOnlyHeadersAndOnlyOnce(t *testing.T) {
	// QA-1.2: the cost of a pass is one header per note the first time and
	// nothing after, whatever the size of the notes.
	f := newInj(t, true)
	big := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	for _, p := range []string{"a.md", "b.md", "c.md"} {
		if _, err := f.v.Write(p, big, WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	f.restart()
	if res, err := f.tr.Reconcile(0); err != nil || res.Failed != 0 || res.Aligned != 0 {
		t.Fatalf("first pass %+v %v", res, err)
	}
	g1, b1 := f.st.reads()
	if g1 != 3 || b1 > 3*int64(crypt.MaxHeaderLen) {
		t.Fatalf("first pass: %d gets, %d bytes (notes are %d bytes each)", g1, b1, len(big))
	}
	t.Logf("first pass: %d gets, %d bytes for 3 notes of %d bytes", g1, b1, len(big))
	if _, err := f.tr.Reconcile(0); err != nil {
		t.Fatal(err)
	}
	if g2, b2 := f.st.reads(); g2 != g1 || b2 != b1 {
		t.Fatalf("second pass over an unchanged notebook read %d gets, %d bytes", g2-g1, b2-b1)
	}
	// a changed object is looked at again
	f.forgeHeader("b.md", "b2.md")
	if res, err := f.tr.Reconcile(0); err != nil || res.Aligned != 1 {
		t.Fatalf("changed object %+v %v", res, err)
	}
}

func TestAlignHeaders_aHeaderNameThatCannotBeTakenLeavesTheNoteAndCountsFailed(t *testing.T) {
	for _, tc := range []struct {
		name, header string
		failed       int
	}{
		{"empty path", "", 0},
		{"parent folder segment", "a/../x.md", 1},
		{"unclean path", "a//x.md", 1},
		{"a folder of that name", "a/sub", 1},
		{"a note of that name", "keep.md", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInj(t, true)
			f.twoNotes()
			id := f.forgeHeader("a/one.md", tc.header)
			res, err := f.tr.Reconcile(0)
			if err != nil || res.Aligned != 0 || res.Failed != tc.failed {
				t.Fatalf("pass %+v %v", res, err)
			}
			if got := f.notePathOf(id); got != "" && got != "a/one.md" {
				t.Fatalf("manifest says %q", got)
			}
			idx, _ := f.v.index()
			if got, ok := idx.Lookup("a/one.md"); !ok || got != id {
				t.Fatal("the note left its name")
			}
			if got := f.localHeaderPath(id); got != "a/one.md" {
				t.Fatalf("cache header says %q", got)
			}
		})
	}
}

func TestAlignHeaders_aStoreThatFailsLeavesTheNameIndexAlone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		arm    func(f *inj, id string)
		failed int
	}{
		{"listing fails", func(f *inj, _ string) { f.st.failAt = 1 }, 1},
		{"get fails", func(f *inj, _ string) { f.st.failAt = 2 }, 1},
		{"object vanished before the get", func(f *inj, id string) {
			f.st.onGet = func() { _ = f.mem.Delete(context.Background(), f.ks.Vault(id[:2], id)) }
		}, 0},
		{"object is not a sealed file", func(f *inj, id string) {
			junk := []byte("plain bytes, not sealed")
			_ = f.mem.Put(context.Background(), f.ks.Vault(id[:2], id), bytes.NewReader(junk), int64(len(junk)))
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInj(t, true)
			f.twoNotes()
			id := f.forgeHeader("a/one.md", "z/new.md")
			tc.arm(f, id)
			res, _ := f.tr.Reconcile(0)
			if res.Aligned != 0 || res.Failed != tc.failed {
				t.Fatalf("pass %+v", res)
			}
			idx, _ := f.v.index()
			if got, _ := idx.Lookup("a/one.md"); got != id {
				t.Fatal("the note left its name")
			}
		})
	}
}

func TestAlignHeaders_aManifestThatCannotBeSavedIsNotReportedAsAlignedAndKeepsTheOldName(t *testing.T) {
	f := newInj(t, true)
	f.twoNotes()
	id := f.forgeHeader("a/one.md", "z/new.md")
	if err := os.Chmod(f.root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.root, 0o700) })
	res, _ := f.tr.Reconcile(0)
	_ = os.Chmod(f.root, 0o700)
	if res.Aligned != 0 || res.Failed == 0 {
		t.Fatalf("pass %+v", res)
	}
	idx, _ := f.v.index()
	if got, _ := idx.Lookup("a/one.md"); got != id {
		t.Fatal("the in-memory index kept the new name although it was not saved")
	}
	if res, err := f.tr.Reconcile(0); err != nil || res.Aligned != 1 {
		t.Fatalf("the next pass %+v %v", res, err)
	}
}

func TestAlignHeaders_aNoteMovedWhileThePassReadItsHeaderIsLeftWhereItIs(t *testing.T) {
	f := newInj(t, true)
	f.twoNotes()
	id := f.forgeHeader("a/one.md", "z/new.md")
	f.st.onGet = func() {
		idx, _ := f.v.index()
		if err := idx.Rename("a/one.md", "m.md"); err != nil {
			t.Error(err)
		}
	}
	res, err := f.tr.Reconcile(0)
	if err != nil || res.Aligned != 0 || res.Failed != 0 {
		t.Fatalf("pass %+v %v", res, err)
	}
	idx, _ := f.v.index()
	if got, _ := idx.Lookup("m.md"); got != id {
		t.Fatal("the move was undone")
	}
}

func TestAlignHeaders_failedAlignmentsAreLoggedAsCountsWithoutNamesOrKeys(t *testing.T) {
	// QA-1.4: an operator can see why Failed stays above 0.
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { SetLogger(nil) })
	f := newInj(t, true)
	f.twoNotes()
	id := f.forgeHeader("a/one.md", "keep.md")
	if res, err := f.tr.Reconcile(0); err != nil || res.Failed != 1 {
		t.Fatalf("pass %+v %v", res, err)
	}
	out := buf.String()
	if !strings.Contains(out, `"msg":"vault: sealed header names not aligned"`) || !strings.Contains(out, `"failed":1`) || !strings.Contains(out, `"aligned":0`) {
		t.Fatalf("no WARN with counts: %s", out)
	}
	for _, secret := range []string{"keep.md", "one.md", id} {
		if strings.Contains(out, secret) {
			t.Fatalf("the log carries %q: %s", secret, out)
		}
	}
	if !strings.Contains(out, `"level":"WARN"`) {
		t.Fatalf("not a WARN: %s", out)
	}
}
