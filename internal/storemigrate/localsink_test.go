package storemigrate

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/vault"
)

// The destination side of the move back to disk (#359): a LocalStore in Sink
// mode writes straight into the notebooks' real directories.

func sinkFor(t *testing.T, slugs ...string) (*LocalStore, map[string]LocalBook) {
	t.Helper()
	s := &LocalStore{ID: dstID, Sink: true}
	books := map[string]LocalBook{}
	for _, sl := range slugs {
		b := book(t, sl)
		s.Books = append(s.Books, b)
		books[sl] = b
	}
	return s, books
}

func sinkPut(t *testing.T, s *LocalStore, key, body string) error {
	t.Helper()
	return s.Put(context.Background(), key, strings.NewReader(body), int64(len(body)))
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSink_writesEveryKindOfObjectWhereTheNotebookKeepsIt(t *testing.T) {
	s, bs := sinkFor(t, "work", "secret")
	w, o := bs["work"], bs["secret"]
	sha := shaOf("pic")
	cases := map[string]struct{ path, body string }{
		dstID + "/work/vault/index.md":                            {filepath.Join(w.Vault, "index.md"), "# i"},
		dstID + "/work/vault/sub%20dir/my%20note%20%C3%A9.md":     {filepath.Join(w.Vault, "sub dir", "my note é.md"), "# é"},
		dstID + "/work/trash/old.md":                              {filepath.Join(w.Trash, "old.md"), "# old"},
		dstID + "/work/trash/old.md.json":                         {filepath.Join(w.Trash, "old.md.json"), `{"name":"old.md"}`},
		dstID + "/work/blobs/" + sha:                              {blobPath(w, sha), "pic"},
		dstID + "/secret/vault/ab/" + opaqueA:                     {filepath.Join(o.Vault, "ab", opaqueA), "sealed"},
		dstID + "/secret/trash/" + opaqueB:                        {filepath.Join(o.Trash, opaqueB), "sealed-trash"},
		dstID + "/work/vault/" + url.PathEscape("100% fun #1.md"): {filepath.Join(w.Vault, "100% fun #1.md"), "x"},
		dstID + "/work/vault/a/b/c/deep.md":                       {filepath.Join(w.Vault, "a", "b", "c", "deep.md"), "deep"},
	}
	for key, c := range cases {
		if err := sinkPut(t, s, key, c.body); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if got := read(t, c.path); got != c.body {
			t.Errorf("%s: %q", key, got)
		}
		info, err := s.Head(context.Background(), key)
		if err != nil || info.Size != int64(len(c.body)) {
			t.Errorf("head %s: %+v %v", key, info, err)
		}
		rc, err := s.Get(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(b) != c.body {
			t.Errorf("get %s: %q", key, b)
		}
		if fi, _ := os.Stat(c.path); fi.Mode().Perm() != 0o644 {
			t.Errorf("%s mode %v", key, fi.Mode())
		}
	}
	// what the sink wrote is what a listing of the same disks shows
	keys := listKeys(t, s, "", 3)
	if len(keys) != len(cases) {
		t.Fatalf("listing %v", keys)
	}
}

func TestSink_aSealedNoteMarksTheOpaqueLayoutOnceAndKeepsAManifest(t *testing.T) {
	s, bs := sinkFor(t, "secret")
	o := bs["secret"]
	if err := sinkPut(t, s, dstID+"/secret/vault/ab/"+opaqueA, "sealed"); err != nil {
		t.Fatal(err)
	}
	if !vault.IsOpaque(o.Vault) {
		t.Fatal("the layout was not marked")
	}
	write(t, filepath.Join(o.Vault, vault.ManifestFile), "an index")
	if err := sinkPut(t, s, dstID+"/secret/vault/cd/"+opaqueB, "sealed-2"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(o.Vault, vault.ManifestFile)); got != "an index" {
		t.Fatalf("manifest %q", got)
	}
}

func TestSink_aMissingNotebookDirectoryIsCreated(t *testing.T) {
	root := t.TempDir()
	b := LocalBook{Slug: "new", Vault: filepath.Join(root, "nb", "vault"), Trash: filepath.Join(root, "nb", "trash"), Resources: filepath.Join(root, "nb", "res")}
	s := &LocalStore{ID: dstID, Sink: true, Books: []LocalBook{b}}
	if err := sinkPut(t, s, dstID+"/new/vault/a.md", "x"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(b.Vault, "a.md")); got != "x" {
		t.Fatal(got)
	}
}

func TestSink_aDifferentFileIsReplacedAndAnIdenticalOneIsLeftAlone(t *testing.T) {
	s, bs := sinkFor(t, "work")
	p := filepath.Join(bs["work"].Vault, "a.md")
	write(t, p, "old local")
	key := dstID + "/work/vault/a.md"
	if err := sinkPut(t, s, key, "new from S3"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != "new from S3" {
		t.Fatalf("%q", got)
	}
	// same size, other bytes: replaced; same bytes: untouched (mtime kept)
	if err := sinkPut(t, s, key, "NEW FROM S3"); err != nil || read(t, p) != "NEW FROM S3" {
		t.Fatalf("same size: %v", err)
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if err := sinkPut(t, s, key, "NEW FROM S3"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); !fi.ModTime().Equal(old) {
		t.Fatalf("an identical file was rewritten: %v", fi.ModTime())
	}
	if ents, _ := os.ReadDir(bs["work"].Vault); len(ents) != 1 {
		t.Fatalf("a temp file is left: %v", ents)
	}
}

func TestSink_aReplacedFileKeepsItsMode(t *testing.T) {
	s, bs := sinkFor(t, "work")
	p := filepath.Join(bs["work"].Vault, "a.md")
	write(t, p, "old")
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sinkPut(t, s, dstID+"/work/vault/a.md", "newer"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

func TestSink_keysThatCouldReachOutsideOrNameNoNoteAreRefused(t *testing.T) {
	s, bs := sinkFor(t, "work")
	outside := filepath.Join(filepath.Dir(bs["work"].Vault), "escape.md")
	bad := []string{
		dstID + "/work/vault/%2e%2e/escape.md",
		dstID + "/work/vault/..%2Fescape.md",
		dstID + "/work/vault/sub/..%2F..%2Fescape.md",
		dstID + "/work/vault/%2Fetc%2Fx.md",
		dstID + "/work/vault/a%5Cb.md",
		dstID + "/work/vault/.hidden.md",
		dstID + "/work/vault/sub/.git/x.md",
		dstID + "/work/vault/a.txt",                 // not a note
		dstID + "/work/vault/%41.md",                // not the canonical encoding of A.md
		dstID + "/work/vault/zz/" + opaqueA,         // id does not start with its fan-out
		dstID + "/work/vault/a%00.md",               // NUL
		dstID + "/work/vault/",                      // no name
		dstID + "/work/trash/a/b.md",                // two segments
		dstID + "/work/trash/.x.md",                 // dot name
		dstID + "/work/trash/x.txt",                 // not a trash name
		dstID + "/work/trash/x.md.json.json",        // a record of a record
		dstID + "/work/blobs/" + "../" + shaOf("a"), // path in a sha
		dstID + "/work/blobs/notasha",
		dstID + "/work/git/manifest",
		dstID + "/work/backups/x",
		dstID + "/work",
		dstID + "/nope/vault/a.md", // not a notebook of this sink
		srcID + "/work/vault/a.md", // another store
		"bare" + shaOf("x"),        // a legacy blob is not a sink key
		dstID + "/work/vault/a.md/../b.md",
	}
	for _, key := range bad {
		err := sinkPut(t, s, key, "x")
		if err == nil {
			t.Errorf("%q was written", key)
		} else if !errors.Is(err, objstore.ErrBadKey) {
			t.Errorf("%q: %v", key, err)
		}
		if _, err := s.Head(context.Background(), key); err == nil {
			t.Errorf("%q: head answered", key)
		}
	}
	if _, err := os.Lstat(outside); err == nil {
		t.Fatal("a file escaped the vault")
	}
	if got := listKeys(t, s, "", 0); len(got) != 0 {
		t.Fatalf("something was written: %v", got)
	}
}

func TestSink_aSymlinkInTheWayIsRefusedAndNeverFollowed(t *testing.T) {
	s, bs := sinkFor(t, "work")
	w := bs["work"]
	elsewhere := t.TempDir()
	write(t, filepath.Join(elsewhere, "victim.md"), "untouched")

	// a directory of the vault that is a link to another place
	if err := os.Symlink(elsewhere, filepath.Join(w.Vault, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := sinkPut(t, s, dstID+"/work/vault/linked/new.md", "x"); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("dir link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(elsewhere, "new.md")); err == nil {
		t.Fatal("wrote through a directory link")
	}
	// the target itself is a link
	if err := os.Symlink(filepath.Join(elsewhere, "victim.md"), filepath.Join(w.Vault, "l.md")); err != nil {
		t.Fatal(err)
	}
	if err := sinkPut(t, s, dstID+"/work/vault/l.md", "pwned"); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("file link: %v", err)
	}
	if read(t, filepath.Join(elsewhere, "victim.md")) != "untouched" {
		t.Fatal("wrote through a file link")
	}
	// reading through either is a miss
	for _, k := range []string{"linked/victim.md", "l.md"} {
		if _, err := s.Head(context.Background(), dstID+"/work/vault/"+k); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("head %s: %v", k, err)
		}
		if _, err := s.Get(context.Background(), dstID+"/work/vault/"+k); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("get %s: %v", k, err)
		}
	}
	// a directory where a note must go
	if err := os.Mkdir(filepath.Join(w.Vault, "d.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sinkPut(t, s, dstID+"/work/vault/d.md", "x"); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("dir in place of a note: %v", err)
	}
	// a file where a folder must go
	write(t, filepath.Join(w.Vault, "f"), "file")
	if err := sinkPut(t, s, dstID+"/work/vault/f/x.md", "x"); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("file in place of a folder: %v", err)
	}
}

func TestSink_aSymlinkedNotebookRootIsResolvedAndUsed(t *testing.T) {
	s, bs := sinkFor(t, "work")
	real := t.TempDir()
	if err := os.RemoveAll(bs["work"].Vault); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, bs["work"].Vault); err != nil {
		t.Fatal(err)
	}
	if err := sinkPut(t, s, dstID+"/work/vault/a.md", "x"); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(real, "a.md")) != "x" {
		t.Fatal("not written to the linked root")
	}
}

func TestSink_aFailedOrShortOrLongBodyLeavesTheOldFileAndNoTemp(t *testing.T) {
	s, bs := sinkFor(t, "work")
	p := filepath.Join(bs["work"].Vault, "a.md")
	write(t, p, "precious")
	key := dstID + "/work/vault/a.md"
	ctx := context.Background()
	boom := errors.New("boom")
	bodies := map[string]struct {
		r    io.Reader
		size int64
	}{
		"dies midway": {io.MultiReader(strings.NewReader("par"), &errReader{boom}), 10},
		"short":       {strings.NewReader("short"), 10},
		"long":        {strings.NewReader("much longer than declared"), 4},
	}
	for name, b := range bodies {
		if err := s.Put(ctx, key, b.r, b.size); err == nil {
			t.Errorf("%s: no error", name)
		}
		if read(t, p) != "precious" {
			t.Errorf("%s: the old file changed", name)
		}
		if ents, _ := os.ReadDir(bs["work"].Vault); len(ents) != 1 {
			t.Errorf("%s: a temp file is left: %v", name, ents)
		}
	}
	// the cause of a dying source reaches the caller
	if err := s.Put(ctx, key, io.MultiReader(&errReader{ErrVerify}), 3); !errors.Is(err, ErrVerify) {
		t.Fatalf("%v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Put(cctx, key, strings.NewReader("x"), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

type errReader struct{ err error }

func (e *errReader) Read([]byte) (int, error) { return 0, e.err }

func TestSink_aKillBetweenTheTempFileAndTheRenameLeavesOldBytesAndAHiddenTemp(t *testing.T) {
	s, bs := sinkFor(t, "work")
	w := bs["work"]
	p := filepath.Join(w.Vault, "a.md")
	write(t, p, "precious")
	key := dstID + "/work/vault/a.md"
	s.afterTemp = func() { panic("killed") }
	func() {
		defer func() { _ = recover() }()
		_ = sinkPut(t, s, key, "the new bytes")
	}()
	if read(t, p) != "precious" {
		t.Fatal("the old file changed before the rename")
	}
	if ents, _ := os.ReadDir(w.Vault); len(ents) != 2 {
		t.Fatalf("expected the file and one temp: %v", ents)
	}
	// the leftover is not a note and is not listed
	if got := listKeys(t, s, "", 0); len(got) != 1 || got[0] != key {
		t.Fatalf("listing %v", got)
	}
	// after the restart the same write goes through and sweeps its own temp
	s.afterTemp = nil
	if err := sinkPut(t, s, key, "the new bytes"); err != nil {
		t.Fatal(err)
	}
	if read(t, p) != "the new bytes" {
		t.Fatal("not replaced")
	}
	if ents, _ := os.ReadDir(w.Vault); len(ents) != 1 {
		t.Fatalf("the temp was not reused: %v", ents)
	}
}

func TestSink_aLeftoverTempThatIsALinkIsRemovedNotFollowed(t *testing.T) {
	s, bs := sinkFor(t, "work")
	w := bs["work"]
	victim := filepath.Join(t.TempDir(), "victim")
	write(t, victim, "untouched")
	if err := os.Symlink(victim, filepath.Join(w.Vault, ".a.md.nrtmp")); err != nil {
		t.Fatal(err)
	}
	if err := sinkPut(t, s, dstID+"/work/vault/a.md", "x"); err != nil {
		t.Fatal(err)
	}
	if read(t, victim) != "untouched" {
		t.Fatal("wrote through the temp link")
	}
}

func TestSink_aWriteErrorOfTheDiskIsReportedAndLeavesNothing(t *testing.T) {
	s, bs := sinkFor(t, "work")
	w := bs["work"]
	if err := os.Chmod(w.Vault, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(w.Vault, 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	if err := sinkPut(t, s, dstID+"/work/vault/a.md", "x"); err == nil {
		t.Fatal("no error")
	}
	if err := os.Chmod(w.Vault, 0o755); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(w.Vault); len(ents) != 0 {
		t.Fatalf("%v", ents)
	}
}

func TestSink_aSourceCannotBeWrittenAndNothingCanBeDeleted(t *testing.T) {
	src := &LocalStore{ID: srcID}
	if err := src.Put(context.Background(), srcID+"/a/vault/a.md", strings.NewReader("x"), 1); !errors.Is(err, objstore.ErrUnsupported) {
		t.Errorf("source put: %v", err)
	}
	s, _ := sinkFor(t, "a")
	for _, st := range []*LocalStore{src, s} {
		if err := st.Delete(context.Background(), st.ID+"/a/vault/a.md"); !errors.Is(err, objstore.ErrUnsupported) {
			t.Errorf("delete: %v", err)
		}
	}
	if err := (&LocalStore{ID: "bad", Sink: true}).Put(context.Background(), "x", strings.NewReader(""), 0); err == nil {
		t.Error("an invalid id wrote")
	}
}

func TestSink_headAndGetSeeAFileWrittenBehindItsBackWithoutAWalk(t *testing.T) {
	s, bs := sinkFor(t, "work")
	key := dstID + "/work/vault/late.md"
	if _, err := s.Head(context.Background(), key); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	write(t, filepath.Join(bs["work"].Vault, "late.md"), "now")
	if info, err := s.Head(context.Background(), key); err != nil || info.Size != 3 {
		t.Fatalf("%+v %v", info, err)
	}
	// the marker is the sink's own id
	mk, err := objstore.ReadMarker(context.Background(), s)
	if err != nil || mk.StoreID != dstID {
		t.Fatalf("%+v %v", mk, err)
	}
	// a notebook whose directories are not there yet has nothing
	if _, err := (&LocalStore{ID: dstID, Sink: true, Books: []LocalBook{{Slug: "x", Vault: filepath.Join(t.TempDir(), "none")}}}).Head(context.Background(), dstID+"/x/vault/a.md"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestSink_dirOfNamesTheDirectoryAnObjectWouldLandIn(t *testing.T) {
	s, bs := sinkFor(t, "work")
	w := bs["work"]
	sha := shaOf("p")
	for key, want := range map[string]string{
		dstID + "/work/vault/a.md":   w.Vault,
		dstID + "/work/trash/a.md":   w.Trash,
		dstID + "/work/blobs/" + sha: w.Resources,
	} {
		if got, err := s.DirOf(key); err != nil || got != want {
			t.Errorf("%s: %q %v", key, got, err)
		}
	}
	if _, err := s.DirOf(dstID + "/work/git/x"); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("%v", err)
	}
}

func TestSink_aNotebookDirectoryThatCannotBeMadeOrMarkedOrATempThatCannotBeClearedIsAnError(t *testing.T) {
	// a notebook directory below a plain file cannot be created
	f := filepath.Join(t.TempDir(), "file")
	write(t, f, "x")
	s := &LocalStore{ID: dstID, Sink: true, Books: []LocalBook{{Slug: "w", Vault: filepath.Join(f, "vault")}}}
	if err := sinkPut(t, s, dstID+"/w/vault/a.md", "x"); !errors.Is(err, ErrLocalWrite) {
		t.Fatalf("mkdir: %v", err)
	}
	// a hidden temp that is a non-empty directory cannot be replaced
	s2, bs := sinkFor(t, "w")
	if err := os.MkdirAll(filepath.Join(bs["w"].Vault, ".a.md.nrtmp", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sinkPut(t, s2, dstID+"/w/vault/a.md", "x"); !errors.Is(err, ErrLocalWrite) {
		t.Fatalf("temp: %v", err)
	}
	if os.Geteuid() == 0 {
		return
	}
	// a vault that cannot take the layout marker
	s3, bs3 := sinkFor(t, "w")
	s3.Books[0].Encrypted = true
	if err := os.Chmod(bs3["w"].Vault, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bs3["w"].Vault, 0o755) })
	if err := sinkPut(t, s3, dstID+"/w/vault/ab/"+opaqueA, "x"); !errors.Is(err, ErrLocalWrite) {
		t.Fatalf("marker: %v", err)
	}
}
