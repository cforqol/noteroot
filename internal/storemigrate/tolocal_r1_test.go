package storemigrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/storecfg"
	"noteroot/internal/vault"
)

// Round 1 of the review of #359: what the move leaves in the store, the cost
// of the snapshot, the reason of a disk failure, the name index of sealed
// notes, leftovers of the sink and the hardening of its writes.

type headCount struct {
	objstore.Store
	n atomic.Int64
}

func (h *headCount) Head(ctx context.Context, k string) (objstore.Info, error) {
	h.n.Add(1)
	return h.Store.Head(ctx, k)
}

func TestToLocalView_oneHeadPerAttachmentForAWholeRunNotPerUnit(t *testing.T) {
	const perBook = 4
	slugs := []string{"alpha", "beta", "gamma"}
	mem := objstore.NewMem()
	put(t, mem, objstore.MarkerKey, `{"store_id":"`+srcID+`","format_version":1}`)
	lives := map[string]map[string]bool{}
	sink := &LocalStore{ID: dstID, Sink: true}
	for _, sl := range slugs {
		sink.Books = append(sink.Books, book(t, sl))
		lives[sl] = map[string]bool{}
		put(t, mem, srcID+"/"+sl+"/vault/n.md", "# n")
		for i := 0; i < perBook; i++ {
			sha := shaOf(fmt.Sprintf("%s-%d", sl, i))
			lives[sl][sha] = true
			put(t, mem, srcID+"/"+sl+"/blobs/"+sha, "blob")
		}
	}
	live := func(_ context.Context, slug string) (map[string]bool, error) { return lives[slug], nil }
	hc := &headCount{Store: mem}
	newView := func() *ToLocalView {
		return ToLocalSource(hc, srcID, func() []string { return slugs }, live, func(key string) bool {
			_, err := sink.DirOf(dstID + strings.TrimPrefix(key, srcID))
			return err == nil
		})
	}
	view := newView()
	d := Deps{Src: view, Dst: sink, Dir: t.TempDir(), Notebooks: func() []string { return slugs }, LiveBlobs: live,
		Sleep: func(context.Context, time.Duration) error { return nil }}
	ctx := context.Background()
	plan, err := BuildPlan(ctx, d, srcID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NeedToLocal(ctx, view, srcID, sink); err != nil {
		t.Fatal(err)
	}
	m, err := StartKind(d, storecfg.KindToLocal, nil, testLoc, srcID, dstID, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, d, &m); err != nil {
		t.Fatal(err)
	}
	if m.Verified != int64(len(slugs)*(perBook+1)) {
		t.Fatalf("verified %d", m.Verified)
	}
	if got := hc.n.Load(); got != int64(len(slugs)*perBook) {
		t.Fatalf("%d HEAD requests for %d attachments: the snapshot was rebuilt per unit", got, len(slugs)*perBook)
	}
	// a new run opens a new view, which asks again
	before := hc.n.Load()
	if _, err := newView().List(ctx, "", "", 10); err != nil {
		t.Fatal(err)
	}
	if got := hc.n.Load() - before; got != int64(len(slugs)*perBook) {
		t.Fatalf("a fresh view made %d HEAD requests", got)
	}
}

func TestToLocalView_countsWhatStaysInTheStoreOrphansAndNeverUploaded(t *testing.T) {
	e := newBack(t)
	put(t, e.mem, srcID+"/work/blobs/"+shaOf("scoped orphan"), "x") // referenced by no notebook
	put(t, e.mem, srcID+"/work/vault/ab/"+opaqueA, "sealed")        // a plain notebook cannot hold a sealed id
	if _, err := e.view.List(context.Background(), "", "", 10); err != nil {
		t.Fatal(err)
	}
	// notes.txt, the sealed id in a plain notebook, the never uploaded live
	// attachment, the legacy orphan and the scoped orphan
	if got := e.view.Skipped(); got != 5 {
		t.Fatalf("skipped %d", got)
	}
	for _, k := range keys(t, e.view) {
		if strings.Contains(k, "/work/vault/ab/") {
			t.Fatalf("listed %s", k)
		}
	}
}

func TestToLocalView_aFailingOrphanListingFailsTheListing(t *testing.T) {
	e := newBack(t)
	for name, f := range map[string]*failNth{
		"scoped": {Store: e.st, prefix: srcID + "/work/blobs/", nth: 1},
		"legacy": {Store: e.st, prefix: "", nth: 2},
	} {
		v := ToLocalSource(f, srcID, func() []string { return []string{"work"} },
			func(context.Context, string) (map[string]bool, error) { return map[string]bool{}, nil }, nil)
		if _, err := v.List(context.Background(), "", "", 10); !errors.Is(err, objstore.ErrUnavailable) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// failNth fails the nth listing of a prefix.
type failNth struct {
	objstore.Store
	prefix string
	nth    int
	calls  int
}

func (f *failNth) List(ctx context.Context, prefix, token string, limit int) (objstore.Page, error) {
	if prefix == f.prefix {
		if f.calls++; f.calls == f.nth {
			return objstore.Page{}, objstore.ErrUnavailable
		}
	}
	return f.Store.List(ctx, prefix, token, limit)
}

func TestToLocal_aLocalWriteFailureIsReportedAsTheDiskNotTheStore(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		reason string
	}{
		"disk full":   {&os.PathError{Op: "write", Err: syscall.ENOSPC}, "insufficient_space"},
		"quota":       {&os.PathError{Op: "write", Err: syscall.EDQUOT}, "insufficient_space"},
		"permission":  {&os.PathError{Op: "open", Err: syscall.EACCES}, "local_write"},
		"input error": {&os.PathError{Op: "sync", Err: syscall.EIO}, "local_write"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newBack(t)
			e.d.Dst = failingPut{e.sink, localWrite(tc.err)}
			m, err := e.run(t)
			if err == nil || m.State != storecfg.MigrationFailed || m.Reason != tc.reason {
				t.Fatalf("%v %+v", err, m)
			}
			if strings.Contains(err.Error(), "/") {
				t.Fatalf("the error carries a path: %v", err)
			}
		})
	}
	if !errors.Is(localWrite(syscall.ENOSPC), ErrLocalWrite) || errors.Is(localWrite(syscall.EIO), ErrNoSpace) {
		t.Fatal("the kinds are mixed up")
	}
}

type failingPut struct {
	*LocalStore
	err error
}

func (f failingPut) Put(context.Context, string, io.Reader, int64) error { return f.err }

func TestSink_aFailingWriteOfTheDiskIsALocalWriteAndASourceFailureIsNot(t *testing.T) {
	s, bs := sinkFor(t, "work")
	// the temp file is closed behind the sink's back: its writes fail
	s.afterTemp = nil
	boom := errors.New("source broke")
	err := s.Put(context.Background(), dstID+"/work/vault/a.md", &errReader{boom}, 3)
	if !errors.Is(err, boom) || errors.Is(err, ErrLocalWrite) {
		t.Fatalf("a failing source was taken for a failing disk: %v", err)
	}
	f, ferr := os.Create(filepath.Join(bs["work"].Vault, "closed"))
	if ferr != nil {
		t.Fatal(ferr)
	}
	_ = f.Close()
	if _, werr := (tagWriter{f}).Write([]byte("x")); !errors.Is(werr, ErrLocalWrite) {
		t.Fatalf("%v", werr)
	}
}

func TestSink_aSealedNoteOfAPlainNotebookIsRefusedAndMarksNothing(t *testing.T) {
	s, bs := sinkFor(t, "work")
	err := sinkPut(t, s, dstID+"/work/vault/ab/"+opaqueA, "sealed")
	if !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("%v", err)
	}
	if _, err := os.Lstat(filepath.Join(bs["work"].Vault, vault.ManifestFile)); err == nil {
		t.Fatal("the notebook was flipped to the opaque layout")
	}
	if _, err := s.DirOf(dstID + "/work/vault/ab/" + opaqueA); err == nil {
		t.Fatal("the key has a directory")
	}
}

func TestToLocal_newSealedNotesMakeTheNameIndexRebuildAfterASuccessfulRun(t *testing.T) {
	e := newBack(t)
	manifest := filepath.Join(e.sec.Vault, vault.ManifestFile)
	write(t, manifest, "a stale index of a restored data directory")
	write(t, filepath.Join(e.work.Vault, vault.ManifestFile), "must not be touched: a plain notebook")
	var seen string
	e.d.Hook = func(n int64) error {
		if n == 2 { // the sealed trash entry and the sealed note are verified
			seen = read(t, manifest)
			return errors.New("killed")
		}
		return nil
	}
	m, err := e.run(t)
	if err == nil {
		t.Fatal("the run was not stopped")
	}
	if seen == "" {
		t.Fatal("the index was emptied before the run was done")
	}
	e.d.Hook = nil
	if err := Run(context.Background(), e.d, &m); err != nil { // the resume knows from the mark on disk
		t.Fatal(err)
	}
	if got := read(t, manifest); got != "" {
		t.Fatalf("the index was kept: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(e.sec.Vault, staleNames)); err == nil {
		t.Fatal("the mark stays")
	}
	if read(t, filepath.Join(e.work.Vault, vault.ManifestFile)) == "" {
		t.Fatal("a notebook without new sealed notes lost its index")
	}
	// a second move that writes no new sealed note leaves the index alone
	write(t, manifest, "index of the app")
	m2, err := e.run(t)
	if err != nil || m2.State != storecfg.MigrationComplete {
		t.Fatalf("%v %+v", err, m2)
	}
	if read(t, manifest) != "index of the app" {
		t.Fatal("an index without news was emptied")
	}
}

func TestSink_resettingTheIndexNeverFollowsALinkAndReportsADiskError(t *testing.T) {
	s, bs := sinkFor(t, "secret")
	v := bs["secret"].Vault
	outside := filepath.Join(t.TempDir(), "outside")
	write(t, outside, "keep me")
	if err := os.Symlink(outside, filepath.Join(v, vault.ManifestFile)); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(v, staleNames), "")
	if err := s.RebuildNames(); err != nil {
		t.Fatal(err)
	}
	if read(t, outside) != "keep me" {
		t.Fatal("the link was written through")
	}
	if _, err := os.Lstat(filepath.Join(v, staleNames)); err == nil {
		t.Fatal("the mark stays")
	}
	// a source has nothing to rebuild, a missing directory is skipped
	if err := (&LocalStore{ID: srcID}).RebuildNames(); err != nil {
		t.Fatal(err)
	}
	gone := &LocalStore{ID: dstID, Sink: true, Books: []LocalBook{{Slug: "x", Vault: filepath.Join(t.TempDir(), "none")}}}
	if err := gone.RebuildNames(); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		return
	}
	// an index that cannot be emptied is an error, and the mark stays for the next run
	s2, bs2 := sinkFor(t, "secret")
	v2 := bs2["secret"].Vault
	write(t, filepath.Join(v2, vault.ManifestFile), "index")
	write(t, filepath.Join(v2, staleNames), "")
	if err := os.Chmod(filepath.Join(v2, vault.ManifestFile), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := s2.RebuildNames(); !errors.Is(err, ErrLocalWrite) {
		t.Fatalf("%v", err)
	}
	if _, err := os.Lstat(filepath.Join(v2, staleNames)); err != nil {
		t.Fatal("the mark was dropped although the index was kept")
	}
}

func TestToLocal_hiddenTempsOfTheSinkAreSweptBeforeAndAfterEveryRun(t *testing.T) {
	e := newBack(t)
	outside := filepath.Join(t.TempDir(), "outside")
	write(t, outside, "keep me")
	old := []string{
		filepath.Join(e.work.Vault, "sub dir", ".b.md.nrtmp"),
		filepath.Join(e.work.Trash, ".old.md.nrtmp"),
		filepath.Join(e.work.Resources, "22", ".x.nrtmp"),
	}
	for _, p := range old {
		write(t, p, "leftover")
	}
	link := filepath.Join(e.work.Vault, ".l.md.nrtmp")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(e.work.Vault, ".keep.md"), "a dot file that is not a temp")
	var during string
	e.d.Hook = func(n int64) error {
		if n == 3 { // a write that is cut off leaves its temp
			during = filepath.Join(e.work.Vault, ".cut.md.nrtmp")
			write(t, during, "half")
			return errors.New("cancelled")
		}
		return nil
	}
	m, err := e.run(t)
	if err == nil {
		t.Fatal("not stopped")
	}
	for _, p := range append(old, link, during) {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s stays", filepath.Base(p))
		}
	}
	if read(t, outside) != "keep me" {
		t.Fatal("a link was followed")
	}
	if read(t, filepath.Join(e.work.Vault, ".keep.md")) == "" {
		t.Fatal("a file that is no temp was removed")
	}
	// a temp from a kill is gone at the start of the next run
	write(t, filepath.Join(e.work.Vault, ".killed.md.nrtmp"), "half")
	e.d.Hook = nil
	if err := Run(context.Background(), e.d, &m); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(e.work.Vault, ".killed.md.nrtmp")); err == nil {
		t.Fatal("the leftover stays")
	}
	// a source and an unreadable directory are no trouble
	(&LocalStore{ID: srcID}).SweepTemps()
	(&LocalStore{ID: dstID, Sink: true, Books: []LocalBook{{Slug: "x", Vault: filepath.Join(t.TempDir(), "none")}}}).SweepTemps()
}

func TestSink_aParentSwappedForALinkAfterTheCheckCannotLeadTheWriteOutOfTheNotebook(t *testing.T) {
	s, bs := sinkFor(t, "work")
	v := bs["work"].Vault
	if err := sinkPut(t, s, dstID+"/work/vault/sub/first.md", "one"); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	s.afterTemp = func() {
		// between the checks and the rename a local actor swaps the folder
		_ = os.Rename(filepath.Join(v, "sub"), filepath.Join(v, "sub.moved"))
		_ = os.Symlink(outside, filepath.Join(v, "sub"))
	}
	if err := sinkPut(t, s, dstID+"/work/vault/sub/second.md", "two"); err == nil {
		t.Fatal("the write went through the swapped folder")
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("something was written outside the notebook: %v", ents)
	}
}

func TestSink_aFolderThatCannotBeMadeIsALocalWriteError(t *testing.T) {
	s, bs := sinkFor(t, "work")
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	if err := os.Chmod(bs["work"].Vault, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bs["work"].Vault, 0o755) })
	if err := sinkPut(t, s, dstID+"/work/vault/new/a.md", "x"); !errors.Is(err, ErrLocalWrite) {
		t.Fatalf("%v", err)
	}
}
