package httpapi

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/notebooks"
	"noteroot/internal/state"
)

// SEC-19.1/19.2: load must never turn into a way to read a locked note.

// blockIndexDB makes the search index unopenable (directories at index.db and
// at its quarantine target) while the lock state stays readable.
func blockIndexDB(t *testing.T, nb *notebooks.Notebook) {
	t.Helper()
	p := nb.Layout.IndexDB()
	if err := os.MkdirAll(filepath.Join(p+".corrupt", "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

// rawGet is one cookie-less GET, safe to call from many goroutines.
func rawGet(srv *Server, target string) (int, string) {
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec.Code, rec.Body.String()
}

func setLockTimeouts(t *testing.T, open time.Duration) {
	t.Helper()
	old := lockOpenTimeout
	lockOpenTimeout = open
	t.Cleanup(func() { lockOpenTimeout = old })
}

// readsOfLocked asserts every read of the covered note refuses: 423, or 503
// when the lock state could not be read; never 200 and never the secret.
func readsOfLocked(t *testing.T, srv *Server, l bypassLock, tries int) (locked, unavailable int) {
	t.Helper()
	q := url.QueryEscape(l.covered)
	for i := 0; i < tries; i++ {
		for _, target := range []string{
			"/n/work/note?path=" + q, "/n/work/raw?path=" + q,
			"/n/work/note/export?path=" + q, "/n/work/note/history?path=" + q,
		} {
			code, body := rawGet(srv, target)
			switch code {
			case http.StatusLocked:
				locked++
			case http.StatusServiceUnavailable:
				unavailable++
			default:
				t.Errorf("GET %s = %d, want 423 or 503", target, code)
			}
			if strings.Contains(body, bypassSecret) {
				t.Fatalf("GET %s leaked the locked note", target)
			}
		}
	}
	return locked, unavailable
}

func flood(srv *Server, workers int, stop *atomic.Bool, targets ...string) *sync.WaitGroup {
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for n := 0; !stop.Load(); n++ {
				rawGet(srv, targets[(i+n)%len(targets)])
			}
		}(i)
	}
	return &wg
}

// The reviewer's repro: a flood of ordinary requests, then reads of the locked
// note. Whatever the queue does, none of them may return 200.
func TestLockLoad_floodOfOrdinaryRequestsNeverOpensALockedNote(t *testing.T) {
	for _, l := range bypassLocks {
		t.Run(l.name, func(t *testing.T) {
			c := newBypassClient(t)
			l.set(t, c)
			c.cookie = ""
			var stop atomic.Bool
			wg := flood(c.srv, 60, &stop, "/n/work/note?path=g/plain.md", "/n/work/raw?path=top.md")
			locked, _ := readsOfLocked(t, c.srv, l, 6)
			stop.Store(true)
			wg.Wait()
			if locked == 0 {
				t.Error("no read was answered 423")
			}
		})
	}
}

// The same flood with the open budget cut to nothing: opens time out in the
// queue and every guarded request answers 503 instead of going on.
func TestLockLoad_timedOutLockStateIsRefusedNotSkipped(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[0].set(t, c)
	setLockTimeouts(t, time.Nanosecond)
	var stop atomic.Bool
	wg := flood(c.srv, 60, &stop, "/n/work/note?path=g/plain.md")
	_, unavailable := readsOfLocked(t, c.srv, bypassLocks[0], 20)
	stop.Store(true)
	wg.Wait()
	if unavailable == 0 {
		t.Error("a timed out lock state was not refused")
	}
	if code, _ := rawGet(c.srv, "/n/work/note?path=g/plain.md"); code != http.StatusServiceUnavailable {
		t.Errorf("an unlocked note with no lock state = %d, want 503", code)
	}
}

// A lock held on state.db from outside (a backup, another process) is no
// bypass: 503 while it lasts, 423 and 200 again after.
func TestLockLoad_externallyHeldExclusiveLockAnswers503(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[0].set(t, c)
	c.cookie = ""
	setLockTimeouts(t, 300*time.Millisecond)
	state.SetBusyTimeout(100 * time.Millisecond)
	t.Cleanup(func() { state.SetBusyTimeout(5 * time.Second) })

	ext, err := sql.Open("sqlite", "file:"+bypassNb(c).Layout.StateDB()+"?_pragma=journal_mode(WAL)&_pragma=locking_mode(EXCLUSIVE)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ext.Close() }()
	ext.SetMaxOpenConns(1)
	if _, err := ext.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS held (x)`); err != nil {
		t.Fatal(err)
	}

	locked, unavailable := readsOfLocked(t, c.srv, bypassLocks[0], 1)
	if locked != 0 || unavailable == 0 {
		t.Errorf("while held: locked=%d unavailable=%d, want only 503", locked, unavailable)
	}
	if code, _ := rawGet(c.srv, "/n/work/note?path=top.md"); code != http.StatusServiceUnavailable {
		t.Errorf("an unlocked note while the state is held = %d, want 503", code)
	}

	_ = ext.Close()
	if locked, _ := readsOfLocked(t, c.srv, bypassLocks[0], 1); locked == 0 {
		t.Error("after release the locked note is not 423")
	}
	if code, _ := rawGet(c.srv, "/n/work/note?path=top.md"); code != http.StatusOK {
		t.Errorf("an unlocked note after release = %d, want 200", code)
	}
}

// The integrity check no longer runs per request, and a cancelled request
// context still decides correctly.
func TestLockLoad_cancelledContextsStillGuardAfterTheFirstOpen(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[0].set(t, c)
	c.cookie = ""
	rawGet(c.srv, "/n/work/note?path=top.md") // the state is verified now
	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rec := httptest.NewRecorder()
		c.srv.http.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/n/work/note?path=a/secret.md", nil).WithContext(ctx))
		if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), bypassSecret) {
			t.Fatalf("cancelled read = %d", rec.Code)
		}
	}
}

// A failed lock-state read of the cache headers keeps attachments uncached.
func TestLockLoad_cacheControlFailsClosed(t *testing.T) {
	c := newBypassClient(t)
	blockStateDB(t, bypassNb(c))
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if got := c.srv.resourceCacheControl(r, bypassNb(c), "public"); got != "no-store" {
		t.Errorf("cache control = %q, want no-store", got)
	}
}

// QA-2.1: the retention sweep leaves entries of a locked place alone.
func TestLockLoad_retentionSweepSkipsLockedPlaces(t *testing.T) {
	c := newBypassClient(t)
	nameLocked := c.trashNote("a/secret.md")
	nameOpen := c.trashNote("g/plain.md")
	locks := bypassLock{"folder", "a", "folder", "a/secret.md", ""}
	locks.set(t, c)
	tr := bypassNb(c).Layout.Trash()
	ageSidecar(t, tr, nameLocked, -40*24)
	ageSidecar(t, tr, nameOpen, -40*24)

	if n := c.srv.purgeNotebookTrash(context.Background(), bypassNb(c)); n != 1 {
		t.Fatalf("purged = %d, want 1 (the unlocked place only)", n)
	}
	if _, err := os.Stat(filepath.Join(tr, nameLocked)); err != nil {
		t.Errorf("the entry of the locked place was purged: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tr, nameOpen)); err == nil {
		t.Error("the entry of the unlocked place survived")
	}

	// with the lock gone it expires like any other
	if rec := c.unlock("a", bypassPW); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.do(http.MethodDelete, "/n/work/contentlock?path=a&kind=folder", "", csrfHdr); rec.Code != http.StatusOK {
		t.Fatalf("remove lock = %d %s", rec.Code, rec.Body)
	}
	if n := c.srv.purgeNotebookTrash(context.Background(), bypassNb(c)); n != 1 {
		t.Fatalf("purged after unlock = %d, want 1", n)
	}
}

// ... and an unreadable lock list skips the sweep altogether.
func TestLockLoad_retentionSweepSkippedWithoutLockState(t *testing.T) {
	c := newBypassClient(t)
	name := c.trashNote("g/plain.md")
	tr := bypassNb(c).Layout.Trash()
	ageSidecar(t, tr, name, -40*24)
	for _, f := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(bypassNb(c).Layout.StateDB() + f)
	}
	blockStateDB(t, bypassNb(c))
	if n := c.srv.purgeNotebookTrash(context.Background(), bypassNb(c)); n != 0 {
		t.Fatalf("purged = %d, want 0", n)
	}
	if _, err := os.Stat(filepath.Join(tr, name)); err != nil {
		t.Errorf("entry gone: %v", err)
	}
}
