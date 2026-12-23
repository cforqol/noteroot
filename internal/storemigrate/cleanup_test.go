package storemigrate

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/objstore"
)

// The local cleanup (#358, decision D2): attachment copies are removed only
// after the object store is proven to hold the same bytes.

// spy records what reaches the store and can fail or hook a call.
type spy struct {
	objstore.Store
	mu       sync.Mutex
	puts     int
	deletes  int
	heads    []string
	failGet  func(key string) error
	onGet    func(key string)
	failHead func(key string) error
	onClose  func()
	badBody  bool
}

type hookCloser struct {
	io.Reader
	onClose func()
}

func (h hookCloser) Close() error {
	if h.onClose != nil {
		h.onClose()
	}
	return nil
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, objstore.ErrUnavailable }

func (s *spy) Put(ctx context.Context, k string, r io.Reader, n int64) error {
	s.mu.Lock()
	s.puts++
	s.mu.Unlock()
	return s.Store.Put(ctx, k, r, n)
}

func (s *spy) Delete(ctx context.Context, k string) error {
	s.mu.Lock()
	s.deletes++
	s.mu.Unlock()
	return s.Store.Delete(ctx, k)
}

func (s *spy) Head(ctx context.Context, k string) (objstore.Info, error) {
	s.mu.Lock()
	s.heads = append(s.heads, k)
	s.mu.Unlock()
	if s.failHead != nil {
		if err := s.failHead(k); err != nil {
			return objstore.Info{}, err
		}
	}
	return s.Store.Head(ctx, k)
}

func (s *spy) Get(ctx context.Context, k string) (io.ReadCloser, error) {
	if s.onGet != nil {
		s.onGet(k)
	}
	if s.failGet != nil {
		if err := s.failGet(k); err != nil {
			return nil, err
		}
	}
	if s.badBody {
		return hookCloser{Reader: brokenReader{}, onClose: s.onClose}, nil
	}
	rc, err := s.Store.Get(ctx, k)
	if err != nil || s.onClose == nil {
		return rc, err
	}
	return hookCloser{Reader: rc, onClose: s.onClose}, nil
}

type cleanEnv struct {
	t     *testing.T
	st    *spy
	books []LocalBook
	logs  *bytes.Buffer
}

func newCleanEnv(t *testing.T, books ...string) *cleanEnv {
	t.Helper()
	e := &cleanEnv{t: t, st: &spy{Store: objstore.NewMem()}, logs: &bytes.Buffer{}}
	for _, b := range books {
		e.books = append(e.books, book(t, b))
	}
	return e
}

// both puts the same bytes locally (named by their sha) and in the store.
func (e *cleanEnv) both(b int, body string) string {
	e.t.Helper()
	sha := shaOf(body)
	write(e.t, blobPath(e.books[b], sha), body)
	if err := e.st.Store.Put(context.Background(), sha, strings.NewReader(body), int64(len(body))); err != nil {
		e.t.Fatal(err)
	}
	return sha
}

func (e *cleanEnv) run(ctx context.Context) CleanupResult {
	e.t.Helper()
	return CleanBlobs(ctx, CleanupDeps{
		Store: e.st, Books: e.books, ObjTimeout: 5 * time.Second,
		Log: slog.New(slog.NewTextHandler(e.logs, nil)),
	})
}

func (e *cleanEnv) exists(b int, sha string) bool {
	_, err := os.Lstat(blobPath(e.books[b], sha))
	return err == nil
}

func (e *cleanEnv) wantNoWrites() {
	e.t.Helper()
	if e.st.puts != 0 || e.st.deletes != 0 {
		e.t.Fatalf("the object store was written: %d puts, %d deletes", e.st.puts, e.st.deletes)
	}
}

func TestCleanup_equalFilesAreRemovedAndTheStoreIsOnlyRead(t *testing.T) {
	e := newCleanEnv(t, "a", "b")
	s1 := e.both(0, "picture")
	s2 := e.both(1, "second picture")
	note := filepath.Join(e.books[0].Vault, "n.md")
	write(t, note, "# keep")
	write(t, filepath.Join(e.books[0].Trash, "t.md"), "# keep")

	r := e.run(context.Background())
	if r.Removed != 2 || r.Skipped != 0 || r.Failed != 0 || r.Left != 0 || r.RemovedBytes != int64(len("picture")+len("second picture")) {
		t.Fatalf("%+v", r)
	}
	if e.exists(0, s1) || e.exists(1, s2) {
		t.Fatal("a verified copy is still there")
	}
	if _, err := os.Stat(filepath.Dir(blobPath(e.books[0], s1))); !os.IsNotExist(err) {
		t.Fatal("the empty prefix directory was not pruned")
	}
	for _, p := range []string{note, filepath.Join(e.books[0].Trash, "t.md")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("a note or trash file was touched: %v", err)
		}
	}
	if got := e.st.heads; len(got) != 2 || got[0] != s1 {
		t.Fatalf("heads %v: the live reader key is the bare sha", got)
	}
	for _, k := range []string{s1, s2} {
		if _, err := e.st.Store.Head(context.Background(), k); err != nil {
			t.Fatalf("an object left the store: %v", err)
		}
	}
	e.wantNoWrites()
	if out := e.logs.String(); strings.Contains(out, s1) || !strings.Contains(out, "removed=2") {
		t.Fatalf("logs must carry counts, never keys: %s", out)
	}
}

func TestCleanup_oneByteDifferenceKeepsTheFile(t *testing.T) {
	e := newCleanEnv(t, "a")
	body := "picture"
	sha := shaOf(body)
	write(t, blobPath(e.books[0], sha), body)
	// the same size, one byte different
	_ = e.st.Store.Put(context.Background(), sha, strings.NewReader("picturX"), 7)
	r := e.run(context.Background())
	if r.Removed != 0 || r.Skipped != 1 || r.Left != 1 || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
	e.wantNoWrites()
}

func TestCleanup_aDifferentSizeKeepsTheFileWithoutReadingTheBody(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := shaOf("picture")
	write(t, blobPath(e.books[0], sha), "picture")
	_ = e.st.Store.Put(context.Background(), sha, strings.NewReader("pic"), 3)
	gets := 0
	e.st.onGet = func(string) { gets++ }
	if r := e.run(context.Background()); r.Skipped != 1 || r.Removed != 0 || !e.exists(0, sha) || gets != 0 {
		t.Fatalf("%+v gets %d", r, gets)
	}
}

func TestCleanup_aLocalFileThatDiffersFromTheStoreCopyIsKept(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := shaOf("picture")
	// the store holds the right bytes; the local copy rotted in place
	_ = e.st.Store.Put(context.Background(), sha, strings.NewReader("picture"), 7)
	write(t, blobPath(e.books[0], sha), "picturX")
	if r := e.run(context.Background()); r.Skipped != 1 || r.Removed != 0 || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aSealedCopyIdenticalToTheStoreCopyIsRemoved(t *testing.T) {
	e := newCleanEnv(t, "a")
	// an encrypted notebook: the file is sealed, so its bytes never hash to
	// the (plaintext) sha in its name; the store holds the very same bytes
	sha := shaOf("picture")
	sealed := "sealed-bytes-of-the-picture"
	write(t, blobPath(e.books[0], sha), sealed)
	_ = e.st.Store.Put(context.Background(), sha, strings.NewReader(sealed), int64(len(sealed)))
	r := e.run(context.Background())
	if r.Removed != 1 || r.Skipped != 0 || r.Left != 0 || e.exists(0, sha) || r.RemovedBytes != int64(len(sealed)) {
		t.Fatalf("%+v", r)
	}
	e.wantNoWrites()
}

func TestCleanup_aStoreCopyThatDiffersKeepsTheFile(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := shaOf("picture")
	write(t, blobPath(e.books[0], sha), "picture")
	// same size, other bytes
	_ = e.st.Store.Put(context.Background(), sha, strings.NewReader("pictuXe"), 7)
	if r := e.run(context.Background()); r.Skipped != 1 || r.Removed != 0 || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aMissingStoreCopyKeepsTheFile(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := shaOf("picture")
	write(t, blobPath(e.books[0], sha), "picture")
	r := e.run(context.Background())
	if r.Skipped != 1 || r.Failed != 0 || r.Removed != 0 || !e.exists(0, sha) || r.Left != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aStoreCopyThatVanishesBetweenHeadAndGetKeepsTheFile(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	e.st.failGet = func(string) error { return objstore.ErrNotFound }
	if r := e.run(context.Background()); r.Skipped != 1 || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aSymlinkIsNeverFollowedOrRemoved(t *testing.T) {
	e := newCleanEnv(t, "a")
	body := "picture"
	sha := shaOf(body)
	outside := filepath.Join(t.TempDir(), "target")
	write(t, outside, body)
	_ = e.st.Store.Put(context.Background(), sha, strings.NewReader(body), int64(len(body)))
	if err := os.MkdirAll(filepath.Dir(blobPath(e.books[0], sha)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, blobPath(e.books[0], sha)); err != nil {
		t.Skip("no symlinks here")
	}
	r := e.run(context.Background())
	if r.Skipped != 1 || r.Removed != 0 || r.Left != 0 {
		t.Fatalf("%+v", r)
	}
	if fi, err := os.Lstat(blobPath(e.books[0], sha)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was removed")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("the target was removed")
	}
	if n, _, _ := LocalBlobTotals(context.Background(), e.books); n != 0 {
		t.Fatalf("a link counted as a local copy: %d", n)
	}
}

func TestCleanup_aSymlinkedPrefixDirectoryIsIgnored(t *testing.T) {
	e := newCleanEnv(t, "a")
	body := "picture"
	sha := shaOf(body)
	realDir := filepath.Join(t.TempDir(), "elsewhere")
	write(t, filepath.Join(realDir, sha), body)
	_ = e.st.Store.Put(context.Background(), sha, strings.NewReader(body), int64(len(body)))
	if err := os.Symlink(realDir, filepath.Join(e.books[0].Resources, sha[:2])); err != nil {
		t.Skip("no symlinks here")
	}
	r := e.run(context.Background())
	if r.Removed != 0 || r.Skipped != 0 {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(filepath.Join(realDir, sha)); err != nil {
		t.Fatal("a file behind a link was removed")
	}
}

func TestCleanup_onlyWellFormedNamesAreCandidates(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := shaOf("picture")
	res := e.books[0].Resources
	write(t, filepath.Join(res, "zz", strings.Repeat("z", 64)), "x")                               // not hex
	write(t, filepath.Join(res, sha[:2], "short"), "x")                                            // not a sha
	write(t, filepath.Join(res, "ff", sha), "x")                                                   // wrong prefix directory
	write(t, filepath.Join(res, "loose"), "x")                                                     // no prefix directory
	write(t, filepath.Join(res, sha[:2], strings.ToUpper(sha)), "x")                               // upper case
	if err := os.MkdirAll(filepath.Join(res, shaOf("dir")[:2], shaOf("dir")), 0o755); err != nil { // a directory named like a sha
		t.Fatal(err)
	}
	n, _, err := LocalBlobTotals(context.Background(), e.books)
	if err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	r := e.run(context.Background())
	if r.Removed != 0 || r.Failed != 0 || len(e.st.heads) != 0 { // only the directory named like a sha is looked at, never asked about, and kept
		t.Fatalf("%+v heads %v", r, e.st.heads)
	}
	if r.Skipped != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aStoreFailureMidwayStopsAndARerunFinishes(t *testing.T) {
	e := newCleanEnv(t, "a")
	var shas []string
	for _, b := range []string{"one", "two", "three"} {
		shas = append(shas, e.both(0, b))
	}
	sort.Strings(shas)
	calls := 0
	e.st.failGet = func(string) error {
		calls++
		if calls == 2 {
			return objstore.ErrUnavailable
		}
		return nil
	}
	r := e.run(context.Background())
	if r.Removed != 1 || r.Failed != 1 || !r.Aborted || r.Left != 2 {
		t.Fatalf("%+v", r)
	}
	if e.exists(0, shas[0]) || !e.exists(0, shas[1]) || !e.exists(0, shas[2]) {
		t.Fatal("only the verified file may be gone")
	}
	e.st.failGet = nil
	r = e.run(context.Background())
	if r.Removed != 2 || r.Failed != 0 || r.Aborted || r.Left != 0 {
		t.Fatalf("rerun %+v", r)
	}
	e.wantNoWrites()
}

func TestCleanup_aHeadFailureAbortsAndKeepsEverything(t *testing.T) {
	for _, err := range []error{objstore.ErrUnavailable, objstore.ErrTimeout, objstore.ErrAccessDenied, errors.New("boom")} {
		e := newCleanEnv(t, "a")
		sha := e.both(0, "picture")
		e.st.failHead = func(string) error { return err }
		r := e.run(context.Background())
		if r.Failed != 1 || !r.Aborted || r.Removed != 0 || !e.exists(0, sha) {
			t.Fatalf("%v: %+v", err, r)
		}
		if strings.Contains(e.logs.String(), "boom") {
			t.Fatal("an error text reached the log")
		}
	}
}

func TestCleanup_aRerunIsIdempotent(t *testing.T) {
	e := newCleanEnv(t, "a")
	e.both(0, "picture")
	if r := e.run(context.Background()); r.Removed != 1 {
		t.Fatalf("%+v", r)
	}
	r := e.run(context.Background())
	if r.Removed != 0 || r.Skipped != 0 || r.Failed != 0 || r.Left != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aFileChangedWhileItWasVerifiedIsKept(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	e.st.onGet = func(string) {
		// a new file with other content takes the place of the verified one
		p := blobPath(e.books[0], sha)
		_ = os.Remove(p)
		write(t, p, "other!!")
	}
	r := e.run(context.Background())
	if r.Removed != 0 || r.Skipped != 1 || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aFileThatGrewWhileItWasHashedIsKept(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	e.st.onGet = func(string) {
		f, _ := os.OpenFile(blobPath(e.books[0], sha), os.O_APPEND|os.O_WRONLY, 0)
		_, _ = f.WriteString("more")
		_ = f.Close()
	}
	r := e.run(context.Background())
	if r.Removed != 0 || r.Skipped != 1 || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_theSameShaInTwoNotebooksIsVerifiedForEach(t *testing.T) {
	e := newCleanEnv(t, "a", "b")
	sha := e.both(0, "picture")
	write(t, blobPath(e.books[1], sha), "picture")
	if r := e.run(context.Background()); r.Removed != 2 || e.exists(0, sha) || e.exists(1, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aCancelledContextStopsBeforeTouchingAnything(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := e.run(ctx)
	if r.Removed != 0 || !r.Aborted || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aCancelDuringTheRunStopsAfterTheCurrentFile(t *testing.T) {
	e := newCleanEnv(t, "a")
	e.both(0, "one")
	e.both(0, "two")
	ctx, cancel := context.WithCancel(context.Background())
	e.st.onGet = func(string) { cancel() }
	r := e.run(ctx)
	if !r.Aborted || r.Removed+r.Failed > 1 || r.Left < 1 {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_missingOrUnreadableDirectories(t *testing.T) {
	e := newCleanEnv(t, "a")
	e.books = append(e.books, LocalBook{Slug: "none"}, LocalBook{Slug: "gone", Resources: filepath.Join(t.TempDir(), "absent")})
	if r := e.run(context.Background()); r.Removed != 0 || r.Failed != 0 || r.Aborted {
		t.Fatalf("%+v", r)
	}
	file := filepath.Join(t.TempDir(), "afile")
	write(t, file, "x")
	e.books = []LocalBook{{Slug: "bad", Resources: file}}
	r := e.run(context.Background())
	if !r.Aborted || r.Failed != 1 {
		t.Fatalf("an unreadable directory must be reported: %+v", r)
	}
	if _, _, err := LocalBlobTotals(context.Background(), e.books); err == nil {
		t.Fatal("no error")
	}
}

func TestLocalBlobTotals_countsRegularFilesAndTheirBytes(t *testing.T) {
	e := newCleanEnv(t, "a", "b")
	e.both(0, "picture")
	e.both(1, "other")
	n, b, err := LocalBlobTotals(context.Background(), e.books)
	if err != nil || n != 2 || b != int64(len("picture")+len("other")) {
		t.Fatalf("%d %d %v", n, b, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := LocalBlobTotals(ctx, e.books); err == nil {
		t.Fatal("a cancelled count must fail")
	}
}

func TestReadOnly_refusesWritesAndDeletes(t *testing.T) {
	inner := &spy{Store: objstore.NewMem()}
	ro := ReadOnly(inner)
	if err := ro.Put(context.Background(), "k", strings.NewReader("x"), 1); !errors.Is(err, objstore.ErrUnsupported) {
		t.Fatal(err)
	}
	if err := ro.Delete(context.Background(), "k"); !errors.Is(err, objstore.ErrUnsupported) {
		t.Fatal(err)
	}
	if inner.puts != 0 || inner.deletes != 0 {
		t.Fatal("a write reached the store")
	}
	_ = inner.Store.Put(context.Background(), "k", strings.NewReader("x"), 1)
	if _, err := ro.Head(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
}

// swap puts a new file in place of the one at p without freeing its inode first.
func swap(t *testing.T, p, body string) {
	t.Helper()
	tmp := p + ".new"
	write(t, tmp, body)
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
}

func TestCleanup_aFileReplacedBeforeItIsHashedIsKept(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	e.st.failHead = func(string) error { swap(t, blobPath(e.books[0], sha), "picture"); return nil }
	if r := e.run(context.Background()); r.Removed != 0 || r.Skipped != 1 || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aFileTruncatedBeforeItIsHashedIsKept(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	e.st.failHead = func(string) error { return os.Truncate(blobPath(e.books[0], sha), 3) }
	if r := e.run(context.Background()); r.Removed != 0 || r.Skipped != 1 || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_anUnreadableFileIsKept(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	p := blobPath(e.books[0], sha)
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if r := e.run(context.Background()); r.Removed != 0 || r.Skipped != 1 || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aBodyThatBreaksMidReadFailsTheRunAndKeepsTheFile(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	e.st.badBody = true
	if r := e.run(context.Background()); r.Failed != 1 || !r.Aborted || !e.exists(0, sha) {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aFileThatCannotBeUnlinkedIsReportedAndKept(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	dir := filepath.Dir(blobPath(e.books[0], sha))
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if r := e.run(context.Background()); r.Failed != 1 || r.Removed != 0 || !e.exists(0, sha) || !r.Aborted {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_aCancelBetweenFilesStopsTheRun(t *testing.T) {
	e := newCleanEnv(t, "a")
	e.both(0, "one")
	e.both(0, "two")
	ctx, cancel := context.WithCancel(context.Background())
	e.st.onClose = cancel
	r := e.run(ctx)
	if !r.Aborted || r.Removed != 1 || r.Left != 1 || r.Failed != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_anUnreadablePrefixDirectoryIsReported(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	dir := filepath.Dir(blobPath(e.books[0], sha))
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if r := e.run(context.Background()); !r.Aborted || r.Failed != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestCleanup_anUnreachableResourcesPathIsReported(t *testing.T) {
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(filepath.Join(locked, "res"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	books := []LocalBook{{Slug: "x", Resources: filepath.Join(locked, "res")}}
	if _, _, err := LocalBlobTotals(context.Background(), books); err == nil {
		t.Fatal("no error")
	}
}

func TestCleanup_theDefaultLoggerIsSilentAndSafe(t *testing.T) {
	st := objstore.NewMem()
	b := book(t, "a")
	sha := shaOf("picture")
	write(t, blobPath(b, sha), "picture")
	_ = st.Put(context.Background(), sha, strings.NewReader("picture"), 7)
	if r := CleanBlobs(context.Background(), CleanupDeps{Store: st, Books: []LocalBook{b}, ObjTimeout: time.Second}); r.Removed != 1 {
		t.Fatalf("%+v", r)
	}
}
