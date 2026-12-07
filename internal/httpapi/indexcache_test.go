package httpapi

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

type cacheFixture struct {
	srv *Server
	c   *indexCache
	now time.Time
	mu  sync.Mutex
}

func newCacheFixture(t *testing.T, files map[string]string) (*cacheFixture, *vault.Vault) {
	return newCacheFixtureTB(t, files)
}

func newCacheFixtureTB(t testing.TB, files map[string]string) (*cacheFixture, *vault.Vault) {
	t.Helper()
	reg := notesFixture(t, files)
	srv := newTestServer(t, config.AuthNone, reg)
	f := &cacheFixture{srv: srv, c: srv.idxc, now: time.Unix(1_000_000, 0)}
	f.c.now = func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now }
	nb, _ := reg.Get("work")
	return f, vault.Open(nb.Layout.Vault())
}

func (f *cacheFixture) advance(d time.Duration) { f.mu.Lock(); f.now = f.now.Add(d); f.mu.Unlock() }

func hitPaths(t *testing.T, f *cacheFixture, q string) []string {
	t.Helper()
	nb, _ := f.srv.reg.Get("work")
	h, err := f.c.open(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	hits, err := h.Index().Search(context.Background(), q, 10)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range hits {
		out = append(out, x.Path)
	}
	return out
}

func TestIndexCache_reusesOneHandlePerNotebook(t *testing.T) {
	f, _ := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	h1, err := f.c.open(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := f.c.open(context.Background(), nb)
	if h1.Index() != h2.Index() {
		t.Fatal("expected the same cached *index.Index for two opens")
	}
	_ = h1.Close()
	// A cached handle must survive a request's Close.
	if _, err := h2.Index().Search(context.Background(), "alpha", 5); err != nil {
		t.Fatalf("cached index closed by request Close: %v", err)
	}
}

func TestIndexCache_throttledRefreshSkipsWithinTTLAndForceDoesNot(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, _ := f.c.open(ctx, nb)
	if err := h.Refresh(ctx, v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	writeVaultFile(t, nb.Layout.Vault(), "b.md", "bravo")

	f.advance(f.c.ttl / 2)
	if err := h.Refresh(ctx, v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	if got := hitPaths(t, f, "bravo"); len(got) != 0 {
		t.Fatalf("throttled refresh inside TTL scanned the vault: %v", got)
	}

	if err := h.Refresh(ctx, v, refreshForce); err != nil {
		t.Fatal(err)
	}
	if got := hitPaths(t, f, "bravo"); len(got) != 1 || got[0] != "b.md" {
		t.Fatalf("forced refresh missed new note: %v", got)
	}

	writeVaultFile(t, nb.Layout.Vault(), "c.md", "charlie")
	f.advance(f.c.ttl + time.Millisecond)
	if err := h.Refresh(ctx, v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	if got := hitPaths(t, f, "charlie"); len(got) != 1 {
		t.Fatalf("refresh after TTL missed new note: %v", got)
	}
}

func TestIndexCache_dropClosesAndReopens(t *testing.T) {
	f, _ := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	h1, _ := f.c.open(context.Background(), nb)
	first := h1.Index()
	f.c.drop("work")
	if _, err := first.Search(context.Background(), "alpha", 5); err == nil {
		t.Fatal("dropped index should be closed")
	}
	h2, err := f.c.open(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	if h2.Index() == first {
		t.Fatal("expected a fresh index after drop")
	}
	f.c.drop("nope") // unknown slug is a no-op
}

func TestIndexCache_closeAll(t *testing.T) {
	f, _ := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	h, _ := f.c.open(context.Background(), nb)
	idx := h.Index()
	f.c.closeAll()
	if _, err := idx.Search(context.Background(), "alpha", 5); err == nil {
		t.Fatal("closeAll should close cached indexes")
	}
}

func TestIndexCache_encryptedNotebookIsNeverCached(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	enc := *nb
	enc.Manifest.Encryption = &notebooks.Encryption{Enabled: true}
	h1, err := f.c.open(context.Background(), &enc)
	if err != nil {
		t.Fatal(err)
	}
	if err := h1.Refresh(context.Background(), v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	h2, _ := f.c.open(context.Background(), &enc)
	if h1.Index() == h2.Index() {
		t.Fatal("encrypted notebook index must be opened per request")
	}
	if len(f.c.m) != 0 {
		t.Fatalf("encrypted notebook leaked into cache: %d entries", len(f.c.m))
	}
	_ = h1.Close()
	_ = h2.Close()
}

func TestIndexCache_concurrentRefreshAndSearch(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			h, err := f.c.open(ctx, nb)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = h.Close() }()
			if err := h.Refresh(ctx, v, refreshForce); err != nil {
				t.Error(err)
			}
			if _, err := h.Index().Search(ctx, "alpha", 5); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

func TestIndexCache_logsDecisionsAtDebug(t *testing.T) {
	var buf bytes.Buffer
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	f.c.log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, _ := f.c.open(ctx, nb)
	_ = h.Refresh(ctx, v, refreshThrottled)
	_ = h.Refresh(ctx, v, refreshThrottled)
	f.c.drop("work")
	out := buf.String()
	for _, want := range []string{"index cache open", "index cache refresh skipped", "index cache drop"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
}

// End to end: repeated note GETs inside the TTL must not walk the vault
// again, yet a write through the API is visible to the very next GET.
func TestNoteGet_usesThrottledIndexAndWritesForceRefresh(t *testing.T) {
	reg := notesFixture(t, map[string]string{"a.md": "see [[b]]\n", "b.md": "bee\n"})
	srv := newTestServer(t, config.AuthNone, reg)
	if rec := get(t, srv, notePath("a.md"), nil); rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	nb, _ := reg.Get("work")
	writeVaultFile(t, nb.Layout.Vault(), "c.md", "external [[a]]\n")
	rec := get(t, srv, notePath("a.md"), nil)
	if strings.Contains(rec.Body.String(), "c.md") {
		t.Fatalf("external edit inside TTL should not be indexed yet: %s", rec.Body)
	}
	// Force path (what every mutation does).
	srv.reindex(context.Background(), nb, vault.Open(nb.Layout.Vault()))
	rec = get(t, srv, notePath("a.md"), nil)
	if !strings.Contains(rec.Body.String(), "c.md") {
		t.Fatalf("backlink from forced reindex missing: %s", rec.Body)
	}
}
