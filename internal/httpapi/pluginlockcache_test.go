package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/plugins"
	"noteroot/internal/state"
)

// QA-1.1: a plugin that reads thousands of notes must not open the state
// database for each one.
func TestPluginNoteStore_lockListIsCachedPerNotebook(t *testing.T) {
	c := newBypassClient(t)
	st := &pluginNoteStore{s: c.srv, slug: "work"}
	ctx := context.Background()
	if _, err := st.Read(ctx, "top.md"); err != nil { // warms the cache and the first open
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < 5000; i++ {
		if _, err := st.Read(ctx, "top.md"); err != nil {
			t.Fatal(err)
		}
	}
	// an open of the state database is about 2 ms: 5000 of them take 10 s
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("5000 reads took %v", d)
	}
}

func TestPluginNoteStore_cacheExpiresAndLockChangesInvalidateIt(t *testing.T) {
	c := newBypassClient(t)
	now := time.Now()
	c.srv.pluginLocks.now = func() time.Time { return now }
	st := &pluginNoteStore{s: c.srv, slug: "work"}
	ctx := context.Background()
	if _, err := st.Read(ctx, "top.md"); err != nil {
		t.Fatal(err)
	}
	// a lock set through the API is seen at once
	if rec := c.setLock("top.md", "note", bypassPW); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if _, err := st.Read(ctx, "top.md"); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("a locked note is read through a stale cache: %v", err)
	}
	// ... and so is its removal
	if rec := c.unlock("top.md", bypassPW); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.do(http.MethodDelete, "/n/work/contentlock?path=top.md&kind=note", "", csrfHdr); rec.Code != http.StatusOK {
		t.Fatalf("remove lock = %d %s", rec.Code, rec.Body)
	}
	if _, err := st.Read(ctx, "top.md"); err != nil {
		t.Fatalf("an unlocked note stays hidden: %v", err)
	}

	// a lock written behind the server's back is seen once the entry expires
	writeLockDirect(t, c, "top.md")
	if _, err := st.Read(ctx, "top.md"); err != nil {
		t.Fatalf("read inside the ttl = %v, want the cached answer", err)
	}
	now = now.Add(pluginLockTTL + time.Millisecond)
	if _, err := st.Read(ctx, "top.md"); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("read after the ttl = %v, want not found", err)
	}
}

func writeLockDirect(t *testing.T, c *lockClient, path string) {
	t.Helper()
	db, _, err := state.Open(context.Background(), bypassNb(c).Layout.StateDB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.SetLockConfig(context.Background(), path, state.KindNote, "h", "s"); err != nil {
		t.Fatal(err)
	}
}

// an unreadable lock list is an error, never cached as "no locks"
func TestPluginNoteStore_failureIsNotCached(t *testing.T) {
	c := newBypassClient(t)
	st := &pluginNoteStore{s: c.srv, slug: "work"}
	blockStateDB(t, bypassNb(c))
	if _, err := st.Read(context.Background(), "top.md"); err == nil {
		t.Fatal("read without lock state")
	}
	if _, err := st.Read(context.Background(), "top.md"); err == nil {
		t.Fatal("the failure was cached as an empty lock list")
	}
}

// the plugin's own context may be cancelled: the lock list is still read
func TestPluginNoteStore_cancelledContextStillChecksLocks(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[0].set(t, c)
	st := &pluginNoteStore{s: c.srv, slug: "work"}
	if _, err := st.Read(cancelledCtx(), "a/secret.md"); !errors.Is(err, plugins.ErrNotFound) {
		t.Fatalf("Read = %v, want not found", err)
	}
}

// SEC-19.3: a slow load of one notebook blocks neither another notebook nor an
// invalidate, and concurrent gets of one notebook share a single load.
func TestPluginLockCache_loadOfOneNotebookBlocksNoOther(t *testing.T) {
	var c pluginLockCache
	release := make(chan struct{})
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := c.get("slow", func() ([]string, error) {
			close(started)
			<-release
			return []string{"a"}, nil
		})
		done <- err
	}()
	<-started

	got := make(chan []string, 1)
	go func() {
		p, _ := c.get("other", func() ([]string, error) { return []string{"b"}, nil })
		got <- p
	}()
	select {
	case p := <-got:
		if len(p) != 1 || p[0] != "b" {
			t.Fatalf("other = %v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a load of one notebook blocked another")
	}
	inv := make(chan struct{})
	go func() { c.invalidate("slow"); close(inv) }()
	select {
	case <-inv:
	case <-time.After(2 * time.Second):
		t.Fatal("invalidate waited for a load")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// the load that began before the invalidate is not kept
	n := 0
	if _, err := c.get("slow", func() ([]string, error) { n++; return nil, nil }); err != nil || n != 1 {
		t.Fatalf("err=%v loads=%d, want a fresh load after the invalidate", err, n)
	}
}

func TestPluginLockCache_concurrentGetsShareOneLoad(t *testing.T) {
	var c pluginLockCache
	var loads atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := c.get("nb", func() ([]string, error) {
				loads.Add(1)
				time.Sleep(20 * time.Millisecond)
				return []string{"x"}, nil
			})
			if err != nil || len(p) != 1 {
				t.Errorf("get = %v %v", p, err)
			}
		}()
	}
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("loads = %d, want 1", n)
	}
}

func TestPluginLockCache_waitForALoadIsBounded(t *testing.T) {
	old := pluginLockLoadWait
	pluginLockLoadWait = 50 * time.Millisecond
	defer func() { pluginLockLoadWait = old }()
	var c pluginLockCache
	release := make(chan struct{})
	started := make(chan struct{})
	go func() {
		_, _ = c.get("nb", func() ([]string, error) { close(started); <-release; return nil, nil })
	}()
	<-started
	if _, err := c.get("nb", func() ([]string, error) { return nil, nil }); !errors.Is(err, errPluginLockBusy) {
		t.Fatalf("err = %v, want busy", err)
	}
	close(release)
}

func TestPluginLockCache_failedLoadIsNotCached(t *testing.T) {
	var c pluginLockCache
	boom := errors.New("boom")
	if _, err := c.get("nb", func() ([]string, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if p, err := c.get("nb", func() ([]string, error) { return []string{"x"}, nil }); err != nil || len(p) != 1 {
		t.Fatalf("%v %v", p, err)
	}
}
