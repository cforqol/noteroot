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

// Inside the TTL a throttled refresh scans only when a directory changed
// (#221); a forced refresh always scans; after the TTL it scans again.
func TestIndexCache_throttledRefreshScansOnlyWhenTheVaultChanged(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	updates := countUpdates(f)
	h, _ := f.c.open(ctx, nb)
	if err := h.Refresh(ctx, v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	if got := updates.Load(); got != 1 {
		t.Fatalf("the first refresh scanned %d times, want 1", got)
	}

	f.advance(f.c.ttl / 2)
	if err := h.Refresh(ctx, v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	if got := updates.Load(); got != 1 {
		t.Fatalf("a quiet vault inside the TTL was scanned (%d scans)", got)
	}

	time.Sleep(20 * time.Millisecond)
	writeVaultFile(t, nb.Layout.Vault(), "b.md", "bravo")
	if err := h.Refresh(ctx, v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	if got := hitPaths(t, f, "bravo"); len(got) != 1 || got[0] != "b.md" {
		t.Fatalf("a note added outside the server was missed inside the TTL: %v", got)
	}

	if err := h.Refresh(ctx, v, refreshForce); err != nil {
		t.Fatal(err)
	}
	if got := updates.Load(); got != 3 {
		t.Fatalf("a forced refresh did not scan (%d scans)", got)
	}

	f.advance(f.c.ttl + time.Millisecond)
	if err := h.Refresh(ctx, v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	if got := updates.Load(); got != 4 {
		t.Fatalf("a refresh after the TTL did not scan (%d scans)", got)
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
	f.c.log = slog.New(slog.NewTextHandler(lockedWriter{&buf}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, _ := f.c.open(ctx, nb)
	_ = h.Refresh(ctx, v, refreshThrottled)
	_ = h.Refresh(ctx, v, refreshThrottled)
	f.c.drop("work")
	out := string(lockedBytes(&buf))
	for _, want := range []string{"index cache open", "index cache refresh skipped", "index cache drop"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
}

// End to end: repeated note GETs inside the TTL do not scan an untouched
// vault, and a note added behind the server's back is in the very next GET
// (#221). A write through the API is, as always, visible at once.
func TestNoteGet_usesThrottledIndexAndSeesExternalAdds(t *testing.T) {
	reg := notesFixture(t, map[string]string{"a.md": "see [[b]]\n", "b.md": "bee\n"})
	srv := newTestServer(t, config.AuthNone, reg)
	updates := countUpdates(&cacheFixture{c: srv.idxc})
	if rec := get(t, srv, notePath("a.md"), nil); rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	base := updates.Load()
	for i := 0; i < 3; i++ {
		get(t, srv, notePath("a.md"), nil)
	}
	if got := updates.Load() - base; got != 0 {
		t.Fatalf("GETs of an untouched vault scanned it %d times", got)
	}

	nb, _ := reg.Get("work")
	time.Sleep(20 * time.Millisecond)
	writeVaultFile(t, nb.Layout.Vault(), "c.md", "external [[a]]\n")
	rec := get(t, srv, notePath("a.md"), nil)
	if !strings.Contains(rec.Body.String(), "c.md") {
		t.Fatalf("external note inside the TTL missing from backlinks: %s", rec.Body)
	}
	// Force path (what every mutation does).
	srv.reindex(context.Background(), nb, vault.Open(nb.Layout.Vault()))
	rec = get(t, srv, notePath("a.md"), nil)
	if !strings.Contains(rec.Body.String(), "c.md") {
		t.Fatalf("backlink from forced reindex missing: %s", rec.Body)
	}
}
