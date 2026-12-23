package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/git"
	"noteroot/internal/gitship"
	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
)

// gitDrill is a drill server whose notebook has its .notebook directory,
// where the bundles are staged.
func gitDrill(t *testing.T) (*Server, *bytes.Buffer) {
	t.Helper()
	srv, logs := drillServer(t)
	nb, _ := srv.reg.Get("work")
	if err := os.MkdirAll(nb.Layout.App(), 0o700); err != nil {
		t.Fatal(err)
	}
	return srv, logs
}

// gitShipServer is a server with S3 notes on and a vault with one commit.
func gitShipServer(t *testing.T) (*Server, *objstoretest.FakeS3, *bytes.Buffer) {
	t.Helper()
	srv, logs := gitDrill(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	srv.gitShip.delay = time.Millisecond
	return srv, f, logs
}

func vaultOf(t *testing.T, srv *Server) string {
	t.Helper()
	nb, ok := srv.reg.Get("work")
	if !ok {
		t.Fatal("no notebook")
	}
	return nb.Layout.Vault()
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@l"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitNote(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("# "+name), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "noteroot: test write")
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func gitObjects(f *objstoretest.FakeS3) []string {
	var out []string
	for _, k := range f.Keys() {
		if strings.Contains(k, "/work/git/") {
			out = append(out, k)
		}
	}
	return out
}

func readyGit(srv *Server) {
	srv.gitShip.mu.Lock()
	defer srv.gitShip.mu.Unlock()
	srv.gitShip.ready = map[string]bool{"work": true}
}

func TestGitShipShipsNewCommitsAndLogsNoContent(t *testing.T) {
	srv, f, logs := gitShipServer(t)
	readyGit(srv)
	head := commitNote(t, vaultOf(t, srv), "second.md")
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	if len(gitObjects(f)) != 2 {
		t.Fatalf("objects = %v", gitObjects(f))
	}
	if !strings.Contains(logs.String(), "git history shipped") {
		t.Errorf("no event: %s", logs.String())
	}
	for _, leak := range []string{"second.md", "noteroot: test write", offsiteSecret} {
		if strings.Contains(logs.String(), leak) {
			t.Errorf("log leaks %q", leak)
		}
	}
	// A second pass with nothing new does not touch the store again.
	n := len(f.Keys())
	if err := srv.shipGit(context.Background(), "work"); err != nil || len(f.Keys()) != n {
		t.Errorf("no-op ship: %v, objects %d -> %d", err, n, len(f.Keys()))
	}
	_ = head
}

func TestGitShipWaitsForTheRestorePass(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	commitNote(t, vaultOf(t, srv), "second.md")
	// Not ready: the first ship restores (nothing shipped yet), then ships.
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	if len(gitObjects(f)) != 2 {
		t.Fatalf("objects = %v", gitObjects(f))
	}
	srv.gitShip.mu.Lock()
	ready := srv.gitShip.ready["work"]
	srv.gitShip.mu.Unlock()
	if !ready {
		t.Error("the notebook was not marked ready after its restore check")
	}
}

func TestGitShipDebouncesCommitsIntoOneShip(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	readyGit(srv)
	var mu sync.Mutex
	runs := 0
	srv.gitShip.afterRun = func(string, error) { mu.Lock(); runs++; mu.Unlock() }
	srv.gitShip.delay = time.Hour // the timer must not fire on its own: the test decides when
	dir := vaultOf(t, srv)
	fl := git.New(dir, srv.log)
	fl.SetOnCommit(func() { srv.kickGitShip("work") })
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
		fl.MarkDirty(git.Op{Action: "write", Actor: "t"})
		if err := fl.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	srv.gitShip.mu.Lock()
	armed := len(srv.gitShip.timers)
	srv.gitShip.mu.Unlock()
	if armed != 1 {
		t.Fatalf("timers = %d, want one debounce for three commits", armed)
	}
	// The debounce expires: one ship carries all three commits.
	srv.gitShip.mu.Lock()
	if tm := srv.gitShip.timers["work"]; tm.Stop() {
		srv.gitShip.wg.Done() // what the timer's own function would have done
	}
	srv.gitShip.mu.Unlock()
	srv.runGitShip("work")
	mu.Lock()
	n := runs
	mu.Unlock()
	if n != 1 {
		t.Errorf("ships = %d, want 1 for three commits", n)
	}
	var m gitship.Manifest
	raw, _ := f.Object(manifestKey(f))
	if err := json.Unmarshal(raw, &m); err != nil || len(m.Bundles) != 1 {
		t.Fatalf("manifest %s: %v", raw, err)
	}
	if got := gitIn(t, dir, "rev-parse", "HEAD"); m.Bundles[0].Head != got {
		t.Errorf("shipped head %s, want %s", m.Bundles[0].Head, got)
	}
	srv.stopGitShip(context.Background())
}

func TestGitShipIsWiredIntoTheAutocommit(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	readyGit(srv)
	done := make(chan error, 2)
	srv.gitShip.afterRun = func(_ string, err error) { done <- err }
	if rr := putNoteReq(t, srv, "wired.md", "# wired"); rr.Code >= 300 {
		t.Fatalf("put: %d %s", rr.Code, rr.Body)
	}
	srv.gitMu.Lock()
	fl := srv.git["work"]
	srv.gitMu.Unlock()
	if fl == nil {
		t.Fatal("no flusher")
	}
	if err := fl.Flush(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a commit did not lead to a ship")
	}
	if len(gitObjects(f)) != 2 {
		t.Errorf("objects = %v", gitObjects(f))
	}
}

func TestGitShipDoesNothingWithoutTheNotesOptIn(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	srv.cfg.S3Notes = false
	readyGit(srv)
	srv.kickGitShip("work")
	srv.gitShip.mu.Lock()
	n := len(srv.gitShip.timers)
	srv.gitShip.mu.Unlock()
	if n != 0 {
		t.Error("a timer was armed without the opt-in")
	}
	srv.stopGitShip(context.Background())
	if len(gitObjects(f)) != 0 {
		t.Error("history reached the store without the opt-in")
	}
}

func TestGitShipSkipsWhileTheStoreIsReadOnlyAndResumes(t *testing.T) {
	srv, f, logs := gitShipServer(t)
	readyGit(srv)
	commitNote(t, vaultOf(t, srv), "second.md")
	for i := 0; i < objstore.DefaultFailAfter; i++ {
		srv.storeHealth.Report(objstore.ErrUnavailable)
	}
	if ro, _ := srv.storeHealth.ReadOnly(); !ro {
		t.Fatal("setup: the store is not read-only")
	}
	if err := srv.shipGit(context.Background(), "work"); !errors.Is(err, errStorageReadOnly) {
		t.Fatalf("err = %v, want errStorageReadOnly", err)
	}
	if len(gitObjects(f)) != 0 {
		t.Error("history was shipped while read-only")
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("read-only is not an error: %s", logs.String())
	}
	for i := 0; i < objstore.DefaultRecoverAfter; i++ {
		srv.storeHealth.Report(nil)
	}
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	if len(gitObjects(f)) != 2 {
		t.Errorf("objects after recovery = %v", gitObjects(f))
	}
}

func TestGitShipFailureReArmsWithBackoffAndKeepsTheManifest(t *testing.T) {
	srv, f, logs := gitShipServer(t)
	readyGit(srv)
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	before, _ := f.Object(manifestKey(f))
	commitNote(t, vaultOf(t, srv), "second.md")
	srv.cfg.S3Endpoint = "http://127.0.0.1:1" // nothing listens
	srv.notesRemote.mu.Lock()
	srv.notesRemote.store = nil
	srv.notesRemote.mu.Unlock()
	srv.offsite.sleep = func(context.Context, time.Duration) error { return nil }
	srv.gitShip.delay = time.Hour // the re-arm must not fire in the test
	srv.runGitShip("work")
	srv.gitShip.mu.Lock()
	armed, fails := len(srv.gitShip.timers), srv.gitShip.fails["work"]
	srv.gitShip.mu.Unlock()
	if armed != 1 || fails != 1 {
		t.Errorf("after a failure: timers %d, fails %d; want a retry armed", armed, fails)
	}
	after, _ := f.Object(manifestKey(f))
	if !bytes.Equal(before, after) {
		t.Error("a failed ship changed the manifest")
	}
	_ = logs
	srv.stopGitShip(context.Background())
}

func manifestKey(f *objstoretest.FakeS3) string {
	for _, k := range f.Keys() {
		if strings.HasSuffix(k, "/work/git/manifest") {
			return k
		}
	}
	return ""
}

// A fresh disk: the shipped history comes back, the notes (already
// hydrated) that are newer than it are committed on top.
func TestGitRestoreOnAFreshDiskThenCommitsTheNewerNotes(t *testing.T) {
	srvA, f, _ := gitShipServer(t)
	readyGit(srvA)
	head := commitNote(t, vaultOf(t, srvA), "second.md")
	if err := srvA.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}

	srvB, logs := gitDrill(t)
	srvB.cfg = srvA.cfg
	srvB.cfg.S3Endpoint = f.URL
	srvB.offsite.sleep = func(context.Context, time.Duration) error { return nil }
	dirB := vaultOf(t, srvB)
	if err := os.RemoveAll(filepath.Join(dirB, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirB, "newer.md"), []byte("# newer"), 0o644); err != nil {
		t.Fatal(err)
	}
	srvB.restoreGitHistories(context.Background())
	if got := gitIn(t, dirB, "rev-parse", "HEAD"); got != head {
		t.Fatalf("restored head %s, want %s", got, head)
	}
	// The restore queued a commit of what the notes hold now.
	srvB.gitMu.Lock()
	fl := srvB.git["work"]
	srvB.gitMu.Unlock()
	if fl == nil {
		t.Fatal("no commit was queued for the notes newer than the history")
	}
	if err := fl.Close(); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, dirB, "rev-list", "--count", "HEAD"); got != "3" {
		t.Errorf("commits = %s, want 3 (shipped two plus the restore commit)", got)
	}
	if !strings.Contains(logs.String(), "git history restored") {
		t.Errorf("no restore event: %s", logs.String())
	}
}

func TestGitRestoreWaitsWhileTheNotesCacheIsIncomplete(t *testing.T) {
	srvA, f, _ := gitShipServer(t)
	readyGit(srvA)
	if err := srvA.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	srvB, _ := gitDrill(t)
	srvB.cfg = srvA.cfg
	srvB.cfg.S3Endpoint = f.URL
	srvB.gitShip.delay = time.Hour
	dirB := vaultOf(t, srvB)
	if err := os.RemoveAll(filepath.Join(dirB, ".git")); err != nil {
		t.Fatal(err)
	}
	// Listing the notes fails: the cache cannot be completed.
	f.Inject = func(r *http.Request) int {
		if r.URL.Query().Get("list-type") != "" {
			return http.StatusInternalServerError
		}
		return 0
	}
	srvB.restoreGitHistories(context.Background())
	if gitHasHistory(dirB) {
		t.Error("the history was restored over a notes cache that is not complete: the next commit would record the missing notes as deleted")
	}
	srvB.gitShip.mu.Lock()
	ready := srvB.gitShip.ready["work"]
	srvB.gitShip.mu.Unlock()
	if ready {
		t.Error("the notebook must not be ready")
	}
	// The store recovers: the ship path completes the cache, then restores.
	f.Inject = nil
	srvB.notesRemote.mu.Lock()
	srvB.notesRemote.store = nil
	srvB.notesRemote.mu.Unlock()
	if err := srvB.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	if !gitHasHistory(dirB) {
		t.Error("the history was not restored after the store recovered")
	}
	srvB.stopGitShip(context.Background())
}

func TestGitRestoreFailureKeepsShippingWaiting(t *testing.T) {
	srv, _, logs := gitShipServer(t)
	srv.cfg.S3Endpoint = "http://127.0.0.1:1"
	srv.gitShip.delay = time.Hour
	srv.restoreGitHistories(context.Background())
	srv.gitShip.mu.Lock()
	ready := srv.gitShip.ready["work"]
	srv.gitShip.mu.Unlock()
	if ready {
		t.Error("shipping must wait while the shipped history cannot be read")
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("no warning: %s", logs.String())
	}
	srv.stopGitShip(context.Background())
}

func TestGitShipRewrittenHistoryNeedsTheRebaseMark(t *testing.T) {
	srv, f, logs := gitShipServer(t)
	readyGit(srv)
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	old, _ := f.Object(manifestKey(f))
	dir := vaultOf(t, srv)
	// The notebook's history is replaced (as an encryption does).
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	newHead := commitNote(t, dir, "sealed.md")

	if err := srv.shipGit(context.Background(), "work"); !errors.Is(err, gitship.ErrDiverged) {
		t.Fatalf("err = %v, want ErrDiverged", err)
	}
	if got, _ := f.Object(manifestKey(f)); !bytes.Equal(got, old) {
		t.Fatal("the store changed without the rebase mark")
	}
	if !strings.Contains(logs.String(), "reason=diverged") {
		t.Errorf("divergence not reported: %s", logs.String())
	}

	nb, _ := srv.reg.Get("work")
	srv.markGitRewritten(nb)
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Object(manifestKey(f)); !strings.Contains(string(got), newHead) {
		t.Errorf("manifest not rebased: %s", got)
	}
	// The mark is used up: a second divergence is refused again.
	srv.gitShip.mu.Lock()
	marked := srv.gitShip.rebase["work"]
	srv.gitShip.mu.Unlock()
	if marked {
		t.Error("the rebase mark was not cleared")
	}
}

func TestGitShipOnShutdownFlushesPendingCommitsWithinTheContext(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	readyGit(srv)
	srv.gitShip.delay = time.Hour
	head := commitNote(t, vaultOf(t, srv), "last.md")
	srv.kickGitShip("work") // an armed debounce that shutdown must cut short
	srv.stopGitShip(context.Background())
	got, _ := f.Object(manifestKey(f))
	if !strings.Contains(string(got), head) {
		t.Fatalf("the last commit was not shipped at shutdown: %s", got)
	}
	srv.gitShip.mu.Lock()
	left := len(srv.gitShip.timers)
	srv.gitShip.mu.Unlock()
	if left != 0 {
		t.Error("a timer survived the shutdown")
	}
	// After shutdown nothing arms again.
	srv.kickGitShip("work")
	srv.gitShip.mu.Lock()
	left = len(srv.gitShip.timers)
	srv.gitShip.mu.Unlock()
	if left != 0 {
		t.Error("a commit after shutdown armed a timer")
	}
}

func TestGitShipOnShutdownHonoursAnExpiredContext(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	readyGit(srv)
	commitNote(t, vaultOf(t, srv), "late.md")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv.stopGitShip(ctx)
	if len(gitObjects(f)) != 0 {
		t.Error("history was shipped after the shutdown deadline")
	}
}

func TestGitShipShutdownSkipsNotebooksNotRestoredYet(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	commitNote(t, vaultOf(t, srv), "x.md")
	srv.stopGitShip(context.Background()) // not ready: restore never ran
	if len(gitObjects(f)) != 0 {
		t.Error("a notebook that was never checked against the store was shipped at shutdown")
	}
}

func TestGitShipAFailedStartupRestoreIsRetriedByTheShipPath(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	good := srv.cfg.S3Endpoint
	srv.cfg.S3Endpoint = "http://127.0.0.1:1"
	srv.gitShip.delay = time.Hour
	if err := srv.shipGit(context.Background(), "work"); err == nil {
		t.Fatal("expected a failure")
	}
	srv.cfg.S3Endpoint = good
	srv.notesRemote.mu.Lock()
	srv.notesRemote.store = nil
	srv.notesRemote.mu.Unlock()
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	if len(gitObjects(f)) != 2 {
		t.Errorf("objects = %v", gitObjects(f))
	}
	srv.stopGitShip(context.Background())
}

// The whole path through New: a restart on a fresh disk brings the history
// back after the notes, and Shutdown ships the commits made meanwhile.
func TestGitShipBootRestoresThenShutdownShips(t *testing.T) {
	srvA, f, _ := gitShipServer(t)
	readyGit(srvA)
	head := commitNote(t, vaultOf(t, srvA), "second.md")
	if err := srvA.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	dir := vaultOf(t, srvA)
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil { // the history is gone from the disk
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "newer.md"), []byte("# newer than the history"), 0o644); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	srv := New(srvA.cfg, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), srvA.reg)
	stopBackgroundOnCleanup(t, srv)
	srv.gitShip.delay = time.Hour
	// The boot goroutine hydrates, then restores the history and marks the
	// notebook ready.
	deadline := time.Now().Add(20 * time.Second)
	for {
		srv.gitShip.mu.Lock()
		ok := srv.gitShip.ready["work"]
		srv.gitShip.mu.Unlock()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the boot restore never finished\n%s", logs.String())
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got := gitIn(t, dir, "rev-parse", "HEAD"); got != head {
		t.Fatalf("restored head %s, want %s\n%s", got, head, logs.String())
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The restore commit (notes newer than the history) was flushed by the
	// shutdown and shipped by its final pass.
	m, _ := f.Object(manifestKey(f))
	newHead := gitIn(t, dir, "rev-parse", "HEAD")
	if newHead == head || !strings.Contains(string(m), newHead) {
		t.Errorf("head %s not shipped at shutdown; manifest %s", newHead, m)
	}
}

// The mark of a rewritten history is a file: a restart between the
// rewrite and the ship still replaces the shipped plaintext history.
func TestGitShipRewriteMarkSurvivesARestart(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	readyGit(srv)
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	nb, _ := srv.reg.Get("work")
	srv.markGitRewritten(nb)
	dir := vaultOf(t, srv)
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	newHead := commitNote(t, dir, "sealed.md")

	var logs bytes.Buffer
	srv2 := New(srv.cfg, slog.New(slog.NewTextHandler(&logs, nil)), srv.reg) // the "restart": no memory of the mark
	stopBackgroundOnCleanup(t, srv2)
	t.Cleanup(func() { _ = srv2.Shutdown(context.Background()) })
	srv2.gitShip.mu.Lock() // New's restore goroutine may already be reading it
	srv2.gitShip.delay = time.Hour
	srv2.gitShip.mu.Unlock()
	if err := srv2.shipGit(context.Background(), "work"); err != nil {
		t.Fatalf("%v\n%s", err, logs.String())
	}
	if m, _ := f.Object(manifestKey(f)); !strings.Contains(string(m), newHead) {
		t.Errorf("the rewritten history was not shipped: %s", m)
	}
	if _, err := os.Stat(gitRebasePath(nb)); err == nil {
		t.Error("the mark outlived the ship that used it")
	}
}

// A write on a fresh disk before the restore ran must not become a local
// root commit that the shipped history can never join.
func TestGitCommitWaitsForTheRestoreOnAFreshDisk(t *testing.T) {
	srvA, f, _ := gitShipServer(t)
	readyGit(srvA)
	head := commitNote(t, vaultOf(t, srvA), "second.md")
	if err := srvA.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}

	srvB, _ := gitDrill(t)
	srvB.cfg = srvA.cfg
	srvB.cfg.S3Endpoint = f.URL
	srvB.gitShip.delay = time.Hour
	dirB := vaultOf(t, srvB)
	if err := os.RemoveAll(filepath.Join(dirB, ".git")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dirB, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dirB, "early.md"), []byte("# early"), 0o644); err != nil {
		t.Fatal(err)
	}
	nb, _ := srvB.reg.Get("work")
	srvB.markGitDirty(nb, git.Op{Action: "write", Path: "early.md", Actor: "t"})
	srvB.gitMu.Lock()
	fl := srvB.git["work"]
	srvB.gitMu.Unlock()
	if err := fl.Flush(); err != nil {
		t.Fatal(err)
	}
	if gitHasHistory(dirB) {
		t.Fatal("a commit was made before the history was restored")
	}
	if err := srvB.shipGit(context.Background(), "work"); err != nil { // the check against the store
		t.Fatal(err)
	}
	if got := gitIn(t, dirB, "rev-parse", "HEAD"); got != head {
		t.Fatalf("restored head %s, want %s", got, head)
	}
	if err := fl.Flush(); err != nil { // the held commit goes on top of it
		t.Fatal(err)
	}
	if got := gitIn(t, dirB, "rev-list", "--count", "HEAD"); got != "3" {
		t.Errorf("commits = %s, want shipped two plus the early write", got)
	}
	if err := srvB.shipGit(context.Background(), "work"); err != nil {
		t.Fatalf("the new history does not continue the shipped one: %v", err)
	}
	srvB.stopGitShip(context.Background())
}

func TestGitShipStopsAfterATerminalFailureAndLogsItOnce(t *testing.T) {
	srv, f, logs := gitShipServer(t)
	readyGit(srv)
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	dir := vaultOf(t, srv)
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	commitNote(t, dir, "other.md")
	srv.gitShip.delay = time.Hour
	srv.runGitShip("work") // diverged
	before, _ := f.Object(manifestKey(f))
	srv.gitShip.mu.Lock()
	why := srv.gitShip.stuck["work"]
	srv.gitShip.mu.Unlock()
	if why != "diverged" {
		t.Fatalf("stuck = %q, want diverged", why)
	}
	errs := strings.Count(logs.String(), "level=ERROR")
	srv.kickGitShip("work") // later commits no longer arm anything
	srv.gitShip.mu.Lock()
	armed := len(srv.gitShip.timers)
	srv.gitShip.mu.Unlock()
	if armed != 0 || strings.Count(logs.String(), "level=ERROR") != errs {
		t.Errorf("a stuck notebook kept trying: %d timers", armed)
	}
	if after, _ := f.Object(manifestKey(f)); !bytes.Equal(before, after) {
		t.Error("the store changed")
	}
	// The mark of a deliberate rewrite lifts it.
	nb, _ := srv.reg.Get("work")
	srv.markGitRewritten(nb)
	srv.gitShip.mu.Lock()
	why = srv.gitShip.stuck["work"]
	srv.gitShip.mu.Unlock()
	if why != "" {
		t.Error("a rewrite did not lift the stop")
	}
	srv.stopGitShip(context.Background())
}

func TestGitShipForgetsANotebookThatIsGone(t *testing.T) {
	srv, _, _ := gitShipServer(t)
	readyGit(srv)
	srv.gitShip.mu.Lock()
	srv.gitShip.shipped = map[string]string{"gone": "abc"}
	srv.gitShip.ready["gone"] = true
	srv.gitShip.mu.Unlock()
	srv.gitShip.delay = time.Hour
	srv.kickGitShip("gone")
	if err := srv.shipGit(context.Background(), "gone"); err != nil {
		t.Fatal(err)
	}
	srv.gitShip.mu.Lock()
	left := srv.gitShip.ready["gone"] || srv.gitShip.shipped["gone"] != "" || srv.gitShip.timers["gone"] != nil
	srv.gitShip.mu.Unlock()
	if left {
		t.Error("state of a deleted notebook was kept")
	}
	srv.stopGitShip(context.Background())
}

func TestGitShipLockWaitEndsWithTheContext(t *testing.T) {
	srv, _, _ := gitShipServer(t)
	if err := srv.gitShip.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer srv.gitShip.release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := srv.gitShip.acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}

func TestGitShipShutdownSharesTheBudgetAndSkipsUpToDateNotebooks(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	readyGit(srv)
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	n := len(f.Keys())
	srv.stopGitShip(context.Background()) // up to date: nothing is touched
	if len(f.Keys()) != n {
		t.Error("an up-to-date notebook was shipped again at shutdown")
	}
}

// A notebook created while the server runs: no history, nothing shipped.
// Its first commit is held only until the check against the store ran.
func TestGitCommitOfANewNotebookIsReleasedByTheFirstCheck(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	dir := vaultOf(t, srv)
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	done := make(chan error, 2)
	srv.gitShip.afterRun = func(_ string, err error) { done <- err }
	if err := os.WriteFile(filepath.Join(dir, "first.md"), []byte("# first"), 0o644); err != nil {
		t.Fatal(err)
	}
	nb, _ := srv.reg.Get("work")
	srv.markGitDirty(nb, git.Op{Action: "write", Path: "first.md", Actor: "t"}) // creates the flusher, which kicks the check
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the check against the store never ran")
	}
	srv.gitMu.Lock()
	fl := srv.git["work"]
	srv.gitMu.Unlock()
	if err := fl.Flush(); err != nil {
		t.Fatal(err)
	}
	if !gitHasHistory(dir) {
		t.Fatal("the first commit stayed held after the check")
	}
	select { // the commit's own kick ships it
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the first commit was not shipped")
	}
	if len(gitObjects(f)) != 2 {
		t.Errorf("objects = %v", gitObjects(f))
	}
	srv.stopGitShip(context.Background())
}

// A ship that waited for the run lock while the notebook was renamed must not
// upload under the old slug (#283).
func TestGitShipRereadsTheSlugAfterTheLockWait(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	readyGit(srv)
	commitNote(t, vaultOf(t, srv), "late.md")
	srv.gitShip.beforeLock = func() {
		if _, err := srv.reg.Rename("work", "play"); err != nil {
			t.Error(err)
		}
	}
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	if got := gitObjects(f); len(got) != 0 {
		t.Fatalf("a ship uploaded under the old slug: %v", got)
	}
}

// The last commit of a notebook, made while it is flushed for a rename, ships
// under the new slug (#283).
func TestGitShipRenameShipsTheLastDeltaUnderTheNewPrefix(t *testing.T) {
	srv, f, _ := gitShipServer(t)
	readyGit(srv)
	t.Cleanup(func() { srv.stopGitShip(context.Background()) })
	done := make(chan string, 4)
	srv.gitShip.afterRun = func(slug string, err error) {
		if err == nil {
			done <- slug
		}
	}
	if rr := putNoteReq(t, srv, "last.md", "# last"); rr.Code >= 300 {
		t.Fatalf("put: %d %s", rr.Code, rr.Body)
	}
	if code := renameNb(t, srv, "play"); code != http.StatusOK {
		t.Fatalf("rename: %d", code)
	}
	deadline := time.After(10 * time.Second)
	for shipped := false; !shipped; {
		select {
		case slug := <-done:
			shipped = slug == "play"
		case <-deadline:
			t.Fatal("no ship under the new slug")
		}
	}
	keys := f.Keys()
	if len(keysWith(keys, "/work/git/")) != 0 {
		t.Errorf("history under the old slug: %v", keysWith(keys, "/work/git/"))
	}
	if len(keysWith(keys, "/play/git/")) == 0 {
		t.Errorf("no history under the new slug: %v", keys)
	}
	srv.gitShip.mu.Lock()
	left := srv.gitShip.ready["work"] || srv.gitShip.timers["work"] != nil
	srv.gitShip.mu.Unlock()
	if left {
		t.Error("state of the old slug was kept")
	}
}

// Rename and delete wait for a ship in flight, and give up with 503 when the
// request ends first, changing nothing (#283).
func TestNotebookRenameAndDeleteWaitForTheShipLock(t *testing.T) {
	for _, tc := range []struct{ name, method, body string }{
		{"rename", http.MethodPatch, `{"slug":"play"}`},
		{"delete", http.MethodDelete, ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, f, _ := gitShipServer(t)
			if err := srv.gitShip.acquire(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer srv.gitShip.release()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			rec := notebookReqCtx(t, srv, ctx, tc.method, "/api/v1/notebooks/work", tc.body)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status %d %s, want 503", rec.Code, rec.Body)
			}
			if _, ok := srv.reg.Get("work"); !ok {
				t.Error("the notebook changed while the ship held the lock")
			}
			if len(f.Keys()) > 1 {
				t.Errorf("the store was touched: %v", f.Keys())
			}
		})
	}
}

func notebookReqCtx(t *testing.T, srv *Server, ctx context.Context, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}
