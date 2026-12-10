package httpapi

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/index"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

// countUpdates wraps the cache's update so a test can see whether a
// refresh really scanned the vault.
func countUpdates(f *cacheFixture) *atomic.Int64 {
	var n atomic.Int64
	inner := f.c.update
	f.c.update = func(ctx context.Context, idx *index.Index, v *vault.Vault) error {
		n.Add(1)
		return inner(ctx, idx, v)
	}
	return &n
}

// warmedHandle opens the work notebook's cached index and runs the first
// forced refresh, so the throttle window is open.
func warmedHandle(t *testing.T, f *cacheFixture, v *vault.Vault) *indexHandle {
	t.Helper()
	nb, _ := f.srv.reg.Get("work")
	h, err := f.c.open(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Refresh(context.Background(), v, refreshForce); err != nil {
		t.Fatal(err)
	}
	return h
}

func vaultPath(f *cacheFixture, rel string) string {
	nb, _ := f.srv.reg.Get("work")
	return filepath.Join(nb.Layout.Vault(), filepath.FromSlash(rel))
}

// An edit made behind the server's back is seen by the next throttled
// refresh even inside the TTL; a quiet vault still costs no scan (#221).
func TestIndexCache_quietVaultSkipsTheScanWithinTTL(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha", "d/b.md": "bravo"})
	updates := countUpdates(f)
	h := warmedHandle(t, f, v)
	base := updates.Load()
	for i := 0; i < 5; i++ {
		f.advance(f.c.ttl / 10)
		if err := h.Refresh(context.Background(), v, refreshThrottled); err != nil {
			t.Fatal(err)
		}
	}
	if got := updates.Load() - base; got != 0 {
		t.Fatalf("a vault nobody touched was scanned %d times inside the TTL", got)
	}
}

func TestIndexCache_externalChangesAreSeenWithinTTL(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, f *cacheFixture)
		query  string
		want   []string
	}{
		{"note added at the root", func(t *testing.T, f *cacheFixture) {
			writeVaultFile(t, filepath.Dir(vaultPath(f, "a.md")), "new.md", "zulu")
		}, "zulu", []string{"new.md"}},
		{"note added in a folder", func(t *testing.T, f *cacheFixture) {
			writeVaultFile(t, filepath.Dir(vaultPath(f, "d/b.md")), "new.md", "zulu")
		}, "zulu", []string{"d/new.md"}},
		{"note in a new folder", func(t *testing.T, f *cacheFixture) {
			writeVaultFile(t, filepath.Dir(vaultPath(f, "a.md")), "fresh/deep/new.md", "zulu")
		}, "zulu", []string{"fresh/deep/new.md"}},
		{"note removed", func(t *testing.T, f *cacheFixture) {
			if err := os.Remove(vaultPath(f, "a.md")); err != nil {
				t.Fatal(err)
			}
		}, "alpha", nil},
		{"note renamed", func(t *testing.T, f *cacheFixture) {
			if err := os.Rename(vaultPath(f, "a.md"), vaultPath(f, "renamed.md")); err != nil {
				t.Fatal(err)
			}
		}, "alpha", []string{"renamed.md"}},
		{"note moved between folders", func(t *testing.T, f *cacheFixture) {
			if err := os.Rename(vaultPath(f, "d/b.md"), vaultPath(f, "a2.md")); err != nil {
				t.Fatal(err)
			}
		}, "bravo", []string{"a2.md"}},
		{"folder removed", func(t *testing.T, f *cacheFixture) {
			if err := os.RemoveAll(filepath.Dir(vaultPath(f, "d/b.md"))); err != nil {
				t.Fatal(err)
			}
		}, "bravo", nil},
		{"note replaced by atomic rename", func(t *testing.T, f *cacheFixture) {
			tmp := vaultPath(f, "a.md.tmp")
			if err := os.WriteFile(tmp, []byte("zulu replaced it"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, vaultPath(f, "a.md")); err != nil {
				t.Fatal(err)
			}
		}, "zulu", []string{"a.md"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, v := newCacheFixture(t, map[string]string{"a.md": "alpha", "d/b.md": "bravo"})
			h := warmedHandle(t, f, v)
			// The mtime clock of some filesystems is coarse; make the
			// change land in a later tick than the snapshot.
			time.Sleep(20 * time.Millisecond)
			tc.change(t, f)
			f.advance(f.c.ttl / 4) // well inside the window
			if err := h.Refresh(context.Background(), v, refreshThrottled); err != nil {
				t.Fatal(err)
			}
			got := hitPaths(t, f, tc.query)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("hits for %q = %v, want %v", tc.query, got, tc.want)
			}
		})
	}
}

func TestIndexCache_refreshNoteSeesAnInPlaceEdit(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha", "d/b.md": "bravo"})
	updates := countUpdates(f)
	h := warmedHandle(t, f, v)
	ctx := context.Background()

	// Nothing changed: the note check is free of scans.
	base := updates.Load()
	f.advance(f.c.ttl / 4)
	if err := h.RefreshNote(ctx, v, "a.md"); err != nil {
		t.Fatal(err)
	}
	if got := updates.Load() - base; got != 0 {
		t.Fatalf("an unchanged note caused %d scans", got)
	}

	// Rewritten in place (directory mtime does not move): only the note
	// check can see it.
	if err := os.WriteFile(vaultPath(f, "a.md"), []byte("alpha zulu rewritten"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.RefreshNote(ctx, v, "a.md"); err != nil {
		t.Fatal(err)
	}
	if got := hitPaths(t, f, "zulu"); len(got) != 1 || got[0] != "a.md" {
		t.Fatalf("in place edit not indexed by the note check: %v", got)
	}
	if got := updates.Load() - base; got != 1 {
		t.Fatalf("the edit caused %d scans, want 1", got)
	}

	// A note that is not there: no scan on its account, no error.
	base = updates.Load()
	if err := h.RefreshNote(ctx, v, "ghost.md"); err != nil {
		t.Fatal(err)
	}
	if got := updates.Load() - base; got != 0 {
		t.Fatalf("a path that exists nowhere caused %d scans", got)
	}
}

// A change the probe cannot name (a directory it never saw, or a vault
// root it cannot read) falls back to scanning rather than going stale.
func TestIndexCache_unreadableSnapshotForcesAScan(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	updates := countUpdates(f)
	h := warmedHandle(t, f, v)
	h.entry.stamps = nil
	base := updates.Load()
	f.advance(f.c.ttl / 4)
	if err := h.Refresh(context.Background(), v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	if got := updates.Load() - base; got != 1 {
		t.Fatalf("no snapshot: %d scans, want 1", got)
	}
	if h.entry.stamps == nil {
		t.Fatal("the scan did not record a new snapshot")
	}
}

func TestIndexCache_failedUpdateKeepsTheOldSnapshot(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	h := warmedHandle(t, f, v)
	old := h.entry.stamps
	time.Sleep(20 * time.Millisecond)
	writeVaultFile(t, filepath.Dir(vaultPath(f, "a.md")), "b.md", "bravo")
	inner := f.c.update
	f.c.update = func(context.Context, *index.Index, *vault.Vault) error { return os.ErrPermission }
	f.advance(f.c.ttl / 4)
	if err := h.Refresh(context.Background(), v, refreshThrottled); err == nil {
		t.Fatal("the injected failure was swallowed")
	}
	f.c.update = inner
	f.advance(f.c.ttl / 4)
	if err := h.Refresh(context.Background(), v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	if got := hitPaths(t, f, "bravo"); len(got) != 1 {
		t.Fatalf("the change was lost after a failed refresh (old snapshot %v): %v", old, got)
	}
}

func TestIndexCache_logsWhyAnInsideTTLRefreshRan(t *testing.T) {
	var buf bytes.Buffer
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	f.c.log = slog.New(slog.NewTextHandler(lockedWriter{&buf}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := warmedHandle(t, f, v)
	time.Sleep(20 * time.Millisecond)
	writeVaultFile(t, filepath.Dir(vaultPath(f, "a.md")), "b.md", "bravo")
	f.advance(f.c.ttl / 4)
	if err := h.Refresh(context.Background(), v, refreshThrottled); err != nil {
		t.Fatal(err)
	}
	out := string(lockedBytes(&buf))
	if !strings.Contains(out, "index cache refresh forced") || !strings.Contains(out, "reason=files_changed") {
		t.Errorf("no debug line for the change-driven refresh:\n%s", out)
	}
	if strings.Contains(out, "a.md") || strings.Contains(out, "b.md") {
		t.Errorf("the log names notes:\n%s", out)
	}
}

func TestDirStamps(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"a/b", ".git/objects", "c"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stamps, err := dirStamps(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"", "a", "a/b", "c"} {
		if _, ok := stamps[want]; !ok {
			t.Errorf("directory %q missing from %v", want, stamps)
		}
	}
	for k := range stamps {
		if strings.HasPrefix(k, ".git") {
			t.Errorf("ignored directory %q was stamped", k)
		}
	}
	if dirsChanged(root, stamps) {
		t.Error("an untouched tree reported as changed")
	}
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(root, "a", "b", "x.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !dirsChanged(root, stamps) {
		t.Error("a file added in a nested directory not noticed")
	}
	if _, err := dirStamps(filepath.Join(root, "nope")); err == nil {
		t.Error("a missing root must be an error")
	}
	if !dirsChanged(filepath.Join(root, "nope"), stamps) {
		t.Error("a missing root must count as changed")
	}
}

// A refresh racing external edits and forced refreshes must neither lose a
// note nor corrupt the index; run with -race.
func TestIndexCache_externalEditsRaceRefreshes(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	h := warmedHandle(t, f, v)
	dir := filepath.Dir(vaultPath(f, "a.md"))
	ctx := context.Background()

	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				mode := refreshThrottled
				if i%5 == 0 {
					mode = refreshForce
				}
				if err := h.Refresh(ctx, v, mode); err != nil {
					t.Error(err)
					return
				}
				if err := h.RefreshNote(ctx, v, "a.md"); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for i := 0; i < 8; i++ {
		writeVaultFile(t, dir, "w"+string(rune('a'+i))+".md", "marker "+string(rune('a'+i)))
		time.Sleep(2 * time.Millisecond)
	}
	wg.Wait()

	if err := h.Refresh(ctx, v, refreshForce); err != nil {
		t.Fatal(err)
	}
	if got := hitPaths(t, f, "marker"); len(got) != 8 {
		t.Fatalf("indexed %d of 8 externally added notes: %v", len(got), got)
	}
}

// End to end through the handlers: an external add shows up in the tags
// and an external backlink on the next note open, with no wait.
func TestHandlers_seeExternalEditsWithoutWaiting(t *testing.T) {
	reg := notesFixture(t, map[string]string{"a.md": "see [[b]]\n", "b.md": "bee\n"})
	srv := newTestServer(t, config.AuthNone, reg)
	if rec := get(t, srv, notePath("a.md"), nil); rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	nb, _ := reg.Get("work")
	time.Sleep(20 * time.Millisecond)
	writeVaultFile(t, nb.Layout.Vault(), "c.md", "---\ntags: [outside]\n---\nexternal [[a]]\n")

	rec := get(t, srv, "/n/work/tags", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "outside") {
		t.Fatalf("tags did not reflect the external note: %d %s", rec.Code, rec.Body)
	}

	time.Sleep(20 * time.Millisecond)
	writeVaultFile(t, nb.Layout.Vault(), "d.md", "another [[a]]\n")
	rec = get(t, srv, notePath("a.md"), nil)
	if !strings.Contains(rec.Body.String(), "d.md") {
		t.Fatalf("note open missed the external backlink: %s", rec.Body)
	}
}

// The note check failing (a path outside the vault) never blocks the open:
// it logs and falls back to the throttled refresh.
func TestIndexCache_refreshNoteSurvivesAFailedCheck(t *testing.T) {
	var buf bytes.Buffer
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	f.c.log = slog.New(slog.NewTextHandler(lockedWriter{&buf}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	updates := countUpdates(f)
	h := warmedHandle(t, f, v)
	base := updates.Load()
	f.advance(f.c.ttl / 4)
	if err := h.RefreshNote(context.Background(), v, "../outside.md"); err != nil {
		t.Fatalf("a failed note check must not fail the open: %v", err)
	}
	if got := updates.Load() - base; got != 0 {
		t.Fatalf("a failed check caused %d scans", got)
	}
	if !strings.Contains(string(lockedBytes(&buf)), "index note check failed") {
		t.Errorf("the failed check was not logged:\n%s", string(lockedBytes(&buf)))
	}
}

// An encrypted notebook's handle is per request and always updates; the
// note check is skipped for it (its index is not the cached one).
func TestIndexCache_refreshNoteOnAnEncryptedHandleJustUpdates(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	enc := *nb
	enc.Manifest.Encryption = &notebooks.Encryption{Enabled: true}
	updates := countUpdates(f)
	h, err := f.c.open(context.Background(), &enc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if err := h.RefreshNote(context.Background(), v, "a.md"); err != nil {
		t.Fatal(err)
	}
	if got := updates.Load(); got != 1 {
		t.Fatalf("encrypted refresh scanned %d times, want 1", got)
	}
}

// A directory the walk cannot read is left out of the snapshot instead of
// failing it; the rest still counts.
func TestDirStamps_skipsAnUnreadableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	stamps, err := dirStamps(root)
	if err != nil {
		t.Fatalf("an unreadable subdirectory failed the walk: %v", err)
	}
	if _, ok := stamps[""]; !ok {
		t.Errorf("root missing: %v", stamps)
	}
	if _, ok := stamps["locked/inner"]; ok {
		t.Errorf("an unreadable directory's child was stamped: %v", stamps)
	}
}
