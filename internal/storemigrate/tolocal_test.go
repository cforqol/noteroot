package storemigrate

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/storecfg"
)

// The move back from the object store to this server's disks (#359): the
// store is the source (read only, notes and live attachments), the notebooks'
// own directories the destination.

// countStore counts every call that could change the store.
type countStore struct {
	objstore.Store
	puts, deletes atomic.Int64
}

func (c *countStore) Put(ctx context.Context, k string, r io.Reader, n int64) error {
	c.puts.Add(1)
	return c.Store.Put(ctx, k, r, n)
}

func (c *countStore) Delete(ctx context.Context, k string) error {
	c.deletes.Add(1)
	return c.Store.Delete(ctx, k)
}

type backEnv struct {
	mem  *objstore.Mem
	st   *countStore
	view *ToLocalView
	sink *LocalStore
	work LocalBook
	sec  LocalBook
	d    Deps
	pic  string
}

func newBack(t *testing.T) *backEnv {
	t.Helper()
	mem := objstore.NewMem()
	e := &backEnv{mem: mem, st: &countStore{Store: mem}, pic: shaOf("pic")}
	for k, v := range map[string]string{
		srcID + "/work/vault/a.md":                         "# a from S3",
		srcID + "/work/vault/sub%20dir/b.md":               "# b",
		srcID + "/work/vault/notes.txt":                    "not a note",
		srcID + "/work/trash/old.md":                       "# old",
		srcID + "/work/trash/old.md.json":                  `{"name":"old.md"}`,
		srcID + "/work/git/manifest":                       "[]",
		srcID + "/work/backups/1-manifest.json":            "{}",
		srcID + "/work/platform/p.db":                      "db",
		srcID + "/work/meta/prefs.json":                    "{}",
		srcID + "/secret/vault/ab/" + opaqueA:              "sealed-a",
		srcID + "/secret/trash/" + opaqueB:                 "sealed-trash",
		srcID + "/.key-fingerprint":                        "fp",
		e.pic:                                              "pic",
		shaOf("orphan"):                                    "orphan",
		"00000000000000000000000000000099/work/vault/z.md": "other store",
	} {
		put(t, mem, k, v)
	}
	put(t, mem, objstore.MarkerKey, `{"store_id":"`+srcID+`","format_version":1}`)

	e.work, e.sec = book(t, "work"), book(t, "secret")
	e.sink = &LocalStore{ID: dstID, Sink: true, Books: []LocalBook{e.work, e.sec}}
	live := func(_ context.Context, slug string) (map[string]bool, error) {
		if slug == "work" {
			return map[string]bool{e.pic: true, shaOf("never uploaded"): true}, nil
		}
		return nil, nil
	}
	e.view = ToLocalSource(e.st, srcID, func() []string { return []string{"work", "secret"} }, live, func(key string) bool {
		_, err := e.sink.DirOf(dstID + strings.TrimPrefix(key, srcID))
		return err == nil
	})
	e.d = Deps{
		Src: e.view, Dst: e.sink, Dir: t.TempDir(), Sleep: func(context.Context, time.Duration) error { return nil },
		Notebooks: func() []string { return []string{"work", "secret"} }, LiveBlobs: live,
	}
	return e
}

func (e *backEnv) run(t *testing.T) (storecfg.Migration, error) {
	t.Helper()
	ctx := context.Background()
	plan, err := BuildPlan(ctx, e.d, srcID)
	if err != nil {
		t.Fatal(err)
	}
	m, err := StartKind(e.d, storecfg.KindToLocal, nil, testLoc, srcID, dstID, plan)
	if err != nil {
		t.Fatal(err)
	}
	return m, Run(ctx, e.d, &m)
}

func TestToLocalView_showsOnlyNotesTrashAndTheLiveAttachmentsUnderScopedKeys(t *testing.T) {
	e := newBack(t)
	want := []string{
		objstore.MarkerKey,
		srcID + "/secret/trash/" + opaqueB,
		srcID + "/secret/vault/ab/" + opaqueA,
		srcID + "/work/blobs/" + e.pic,
		srcID + "/work/trash/old.md",
		srcID + "/work/trash/old.md.json",
		srcID + "/work/vault/a.md",
		srcID + "/work/vault/sub%20dir/b.md",
	}
	eq(t, keys(t, e.view), want)
	// notes.txt (no notebook could hold it), the live attachment that was never
	// uploaded and the attachment nothing references stay in the store
	if got := e.view.Skipped(); got != 3 {
		t.Fatalf("skipped %d, want 3", got)
	}
	// a live attachment is read through the scoped key, which falls back to the bare sha
	info, err := e.view.Head(context.Background(), srcID+"/work/blobs/"+e.pic)
	if err != nil || info.Size != 3 {
		t.Fatalf("%+v %v", info, err)
	}
	if body, ok := get(t, e.view, srcID+"/work/blobs/"+e.pic); !ok || body != "pic" {
		t.Fatalf("%q %v", body, ok)
	}
	if body, ok := get(t, e.view, srcID+"/work/vault/a.md"); !ok || body != "# a from S3" {
		t.Fatalf("%q %v", body, ok)
	}
	// the view is a read-only one
	ctx := context.Background()
	if err := e.view.Put(ctx, srcID+"/work/vault/x.md", strings.NewReader("x"), 1); !errors.Is(err, objstore.ErrUnsupported) {
		t.Errorf("put: %v", err)
	}
	if err := e.view.Delete(ctx, srcID+"/work/vault/a.md"); !errors.Is(err, objstore.ErrUnsupported) {
		t.Errorf("delete: %v", err)
	}
	if e.st.puts.Load() != 0 || e.st.deletes.Load() != 0 { // the seeding goes through mem, not the counter
		t.Errorf("puts %d deletes %d", e.st.puts.Load(), e.st.deletes.Load())
	}
}

func TestToLocalView_pagesCoverEveryKeyOnceAndHonourThePrefix(t *testing.T) {
	e := newBack(t)
	all := keys(t, e.view) // pages of 2
	if len(all) != 8 {
		t.Fatalf("%v", all)
	}
	got := listKeys(t, e.view, srcID+"/work/", 1)
	eq(t, got, []string{
		srcID + "/work/blobs/" + e.pic, srcID + "/work/trash/old.md", srcID + "/work/trash/old.md.json",
		srcID + "/work/vault/a.md", srcID + "/work/vault/sub%20dir/b.md",
	})
	if _, err := e.view.List(context.Background(), "/bad", "", 10); err == nil {
		t.Error("an invalid prefix was accepted")
	}
}

func TestToLocalView_aNotebookWhoseAttachmentsCannotBeListedFailsTheListing(t *testing.T) {
	e := newBack(t)
	v := ToLocalSource(e.st, srcID, func() []string { return []string{"work"} },
		func(context.Context, string) (map[string]bool, error) { return nil, errors.New("db") }, nil)
	if _, err := v.List(context.Background(), "", "", 10); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	// a store failure is passed on
	v = ToLocalSource(failingList{}, srcID, func() []string { return nil }, nil, nil)
	if _, err := v.List(context.Background(), "", "", 10); err == nil {
		t.Fatal("no error")
	}
	// so is a failing head of an attachment (not a missing one)
	bad := ToLocalSource(headFails{e.st}, srcID, func() []string { return []string{"work"} },
		func(context.Context, string) (map[string]bool, error) { return map[string]bool{e.pic: true}, nil }, nil)
	if _, err := bad.List(context.Background(), "", "", 10); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
}

type failingList struct{ objstore.Store }

func (failingList) List(context.Context, string, string, int) (objstore.Page, error) {
	return objstore.Page{}, objstore.ErrUnavailable
}

type headFails struct{ objstore.Store }

func (headFails) Head(context.Context, string) (objstore.Info, error) {
	return objstore.Info{}, objstore.ErrUnavailable
}

func TestToLocalView_aMissingOrInvalidSlugOrShaIsSkippedOrRefused(t *testing.T) {
	e := newBack(t)
	v := ToLocalSource(e.st, srcID, func() []string { return []string{"Not A Slug", "work"} },
		func(_ context.Context, slug string) (map[string]bool, error) {
			return map[string]bool{"not-a-sha": true, e.pic: true}, nil
		}, nil)
	got := listKeys(t, v, srcID+"/work/blobs/", 0)
	eq(t, got, []string{srcID + "/work/blobs/" + e.pic})
	if _, err := v.Head(context.Background(), srcID+"/work/blobs/not-a-sha"); err == nil {
		t.Error("a bad sha was looked up")
	}
}

func TestNeedToLocal_countsOnlyWhatIsMissingOrDifferentLocallyPerDirectory(t *testing.T) {
	e := newBack(t)
	write(t, filepath.Join(e.work.Vault, "a.md"), "# a stale and longer than the S3 copy") // different size
	write(t, filepath.Join(e.work.Vault, "sub dir", "b.md"), "# b")                        // same size: no need
	write(t, filepath.Join(e.work.Vault, "local-only.md"), "mine")                         // not in S3: not counted
	n, err := NeedToLocal(context.Background(), e.view, srcID, e.sink)
	if err != nil {
		t.Fatal(err)
	}
	// a.md (differs), old.md and its record (missing), the attachment, two sealed objects
	wantBytes := int64(len("# a from S3") + len("# old") + len(`{"name":"old.md"}`) + 3 + len("sealed-a") + len("sealed-trash"))
	if n.Objects != 6 || n.Bytes != wantBytes || n.Replaced != 1 || n.New != 5 {
		t.Fatalf("%+v want %d", n, wantBytes)
	}
	if n.ByDir[e.work.Vault] != int64(len("# a from S3")) || n.ByDir[e.work.Trash] != int64(len("# old")+len(`{"name":"old.md"}`)) ||
		n.ByDir[e.work.Resources] != 3 || n.ByDir[e.sec.Vault] != int64(len("sealed-a")) || n.ByDir[e.sec.Trash] != int64(len("sealed-trash")) {
		t.Fatalf("%v", n.ByDir)
	}
}

func TestNeedToLocal_aFailingListingIsAnError(t *testing.T) {
	e := newBack(t)
	if _, err := NeedToLocal(context.Background(), failingList{}, srcID, e.sink); err == nil {
		t.Fatal("no error")
	}
}

func TestToLocal_copiesIntoTheRealDirectoriesAndNeverWritesTheStore(t *testing.T) {
	e := newBack(t)
	write(t, filepath.Join(e.work.Vault, "a.md"), "# a stale")      // replaced by the S3 truth
	write(t, filepath.Join(e.work.Vault, "sub dir", "b.md"), "# b") // identical: left alone
	write(t, filepath.Join(e.work.Vault, "local-only.md"), "mine")  // never deleted
	old := time.Date(2021, 5, 6, 7, 8, 9, 0, time.UTC)
	same := filepath.Join(e.work.Vault, "sub dir", "b.md")
	if err := os.Chtimes(same, old, old); err != nil {
		t.Fatal(err)
	}
	m, err := e.run(t)
	if err != nil {
		t.Fatal(err)
	}
	if m.State != storecfg.MigrationComplete || m.Kind != storecfg.KindToLocal || m.Verified != 7 {
		t.Fatalf("%+v", m)
	}
	for path, want := range map[string]string{
		filepath.Join(e.work.Vault, "a.md"): "# a from S3",
		same:                                "# b",
		filepath.Join(e.work.Vault, "local-only.md"): "mine",
		filepath.Join(e.work.Trash, "old.md"):        "# old",
		filepath.Join(e.work.Trash, "old.md.json"):   `{"name":"old.md"}`,
		blobPath(e.work, e.pic):                      "pic",
		filepath.Join(e.sec.Vault, "ab", opaqueA):    "sealed-a",
		filepath.Join(e.sec.Trash, opaqueB):          "sealed-trash",
	} {
		if got := read(t, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if fi, _ := os.Stat(same); !fi.ModTime().Equal(old) {
		t.Error("an identical file was rewritten")
	}
	// what the store only keeps for itself did not come
	for _, p := range []string{filepath.Join(e.work.Vault, "notes.txt"), filepath.Join(e.work.Vault, "git"), blobPath(e.work, shaOf("orphan"))} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s was copied", p)
		}
	}
	if e.st.puts.Load() != 0 || e.st.deletes.Load() != 0 {
		t.Fatalf("the store was written: %d puts, %d deletes", e.st.puts.Load(), e.st.deletes.Load())
	}
	p, ok, err := storecfg.ReadPending(e.d.Dir)
	if err != nil || !ok || p.Choice != storecfg.ChoiceToLocal || p.Notes != storecfg.ModeLocal || p.StoreID != srcID || p.Location != testLoc {
		t.Fatalf("pending %+v %v %v", p, ok, err)
	}
}

func TestToLocal_aKilledCopyResumesAndSkipsWhatIsVerified(t *testing.T) {
	e := newBack(t)
	ctx := context.Background()
	plan, _ := BuildPlan(ctx, e.d, srcID)
	m, _ := StartKind(e.d, storecfg.KindToLocal, nil, testLoc, srcID, dstID, plan)
	killed := errors.New("kill")
	e.d.Hook = func(n int64) error {
		if n == 3 {
			return killed
		}
		return nil
	}
	if err := Run(ctx, e.d, &m); !errors.Is(err, killed) {
		t.Fatalf("%v", err)
	}
	rec, _, _ := storecfg.ReadMigration(e.d.Dir)
	if rec.Verified != 3 {
		t.Fatalf("%+v", rec)
	}
	// a verified file is not written again: poison its mtime and see it stay
	var first string
	for _, p := range []string{filepath.Join(e.sec.Trash, opaqueB), filepath.Join(e.sec.Vault, "ab", opaqueA)} {
		if _, err := os.Stat(p); err == nil {
			first = p
		}
	}
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(first, old, old); err != nil {
		t.Fatal(err)
	}
	e.d.Hook = nil
	if err := Run(ctx, e.d, &m); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(first); !fi.ModTime().Equal(old) {
		t.Error("a verified file was written again")
	}
	if read(t, filepath.Join(e.work.Trash, "old.md")) != "# old" {
		t.Fatal("not finished")
	}
	if e.st.puts.Load() != 0 || e.st.deletes.Load() != 0 {
		t.Fatal("the store was written")
	}
}

func TestToLocal_anObjectGoneFromTheStoreMidCopyFailsTheRunAndTheResumeCarriesOn(t *testing.T) {
	e := newBack(t)
	ctx := context.Background()
	plan, _ := BuildPlan(ctx, e.d, srcID)
	m, _ := StartKind(e.d, storecfg.KindToLocal, nil, testLoc, srcID, dstID, plan)
	e.d.Hook = func(n int64) error {
		if n == 3 { // the first object of the work unit, whose listing is taken
			// somebody removed a note in the store, behind the listing's back
			_ = e.mem.Delete(ctx, srcID+"/work/trash/old.md")
		}
		return nil
	}
	if err := Run(ctx, e.d, &m); err == nil || m.State != storecfg.MigrationFailed {
		t.Fatalf("%v %+v", err, m)
	}
	e.d.Hook = nil
	if err := Run(ctx, e.d, &m); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(e.work.Trash, "old.md")); err == nil {
		t.Fatal("a removed note was copied")
	}
}

func TestToLocal_aLocalWriteErrorStopsTheRunWithAReasonAndLeavesWhatWasCopied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	e := newBack(t)
	if err := os.Chmod(e.work.Trash, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.work.Trash, 0o755) })
	m, err := e.run(t)
	if err == nil || m.State != storecfg.MigrationFailed || m.Reason != "local_write" {
		t.Fatalf("%v %+v", err, m)
	}
	if _, ok, _ := storecfg.ReadPending(e.d.Dir); ok {
		t.Fatal("a switch was queued after a failed copy")
	}
	if err := os.Chmod(e.work.Trash, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), e.d, &m); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(e.work.Trash, "old.md")) != "# old" || e.st.puts.Load() != 0 {
		t.Fatal("not finished")
	}
}

func TestToLocal_aStoreThatIsNotTheRecordedOneStopsTheRun(t *testing.T) {
	e := newBack(t)
	put(t, e.mem, objstore.MarkerKey, `{"store_id":"00000000000000000000000000000077","format_version":1}`)
	m, err := e.run(t)
	if !errors.Is(err, ErrSourceChanged) || m.Reason != "source_changed" {
		t.Fatalf("%v %+v", err, m)
	}
	if _, err := os.Lstat(filepath.Join(e.work.Vault, "a.md")); err == nil {
		t.Fatal("copied from the wrong store")
	}
}

func TestToLocal_aChangeInTheStoreAfterItsUnitWasCopiedIsCarriedOverByReconcile(t *testing.T) {
	e := newBack(t)
	ctx := context.Background()
	plan, _ := BuildPlan(ctx, e.d, srcID)
	m, _ := StartKind(e.d, storecfg.KindToLocal, nil, testLoc, srcID, dstID, plan)
	e.d.Hook = func(n int64) error {
		if n == 6 { // the first note of the work notebook is verified
			put(t, e.mem, srcID+"/work/vault/a.md", "# a changed in the store meanwhile")
			put(t, e.mem, srcID+"/work/vault/late.md", "# late")
		}
		return nil
	}
	if err := Run(ctx, e.d, &m); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(e.work.Vault, "a.md")) != "# a changed in the store meanwhile" ||
		read(t, filepath.Join(e.work.Vault, "late.md")) != "# late" {
		t.Fatal("reconcile did not carry the change over")
	}
}
