package httpapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/index"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

// countingUpdate wraps the real update and counts its calls.
func countingUpdate(n *atomic.Int32) func(context.Context, *index.Index, *vault.Vault) error {
	return func(ctx context.Context, idx *index.Index, v *vault.Vault) error {
		n.Add(1)
		_, err := idx.Update(ctx, v)
		return err
	}
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition never became true")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestWarm_startsTheBuildWithoutWaitingForIt(t *testing.T) {
	f, v := newCacheFixture(t, manyNotes(4, "t"))
	g := newBuildGate(2)
	f.c.progressHook = g.hook
	nb, _ := f.srv.reg.Get("work")

	returned := make(chan struct{})
	go func() { f.c.warm(context.Background(), nb, v); close(returned) }()
	waitFor(t, g.reached) // the build is running, held at its second note
	waitFor(t, returned)  // and warm did not wait for it
	close(g.release)

	// A later search finds a warm index: the blocking refresh joins the
	// finished run instead of starting from nothing.
	waitUntil(t, func() bool { return len(hitPaths(t, f, "body")) == 4 })
}

func TestWarm_buildsOncePerNotebook(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	var calls atomic.Int32
	f.c.update = countingUpdate(&calls)
	nb, _ := f.srv.reg.Get("work")
	for i := 0; i < 5; i++ {
		f.c.warm(context.Background(), nb, v)
	}
	waitUntil(t, func() bool { return calls.Load() >= 1 })
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Errorf("update ran %d times, want 1", got)
	}
	// the counter moves when the build starts: wait for it to finish (slow under -race)
	waitUntil(t, func() bool { return reflect.DeepEqual(hitPaths(t, f, "alpha"), []string{"a.md"}) })
}

func TestWarm_failedBuildIsRetriedByTheNextWarm(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	var calls atomic.Int32
	f.c.update = func(ctx context.Context, idx *index.Index, v *vault.Vault) error {
		if calls.Add(1) == 1 {
			return errors.New("disk on fire")
		}
		_, err := idx.Update(ctx, v)
		return err
	}
	nb, _ := f.srv.reg.Get("work")
	f.c.warm(context.Background(), nb, v)
	waitUntil(t, func() bool { return calls.Load() == 1 })
	time.Sleep(50 * time.Millisecond) // let the failed run settle

	f.c.warm(context.Background(), nb, v) // reports and forgets the failure
	f.c.warm(context.Background(), nb, v) // retries
	waitUntil(t, func() bool { return len(hitPaths(t, f, "alpha")) == 1 })
}

func TestWarm_encryptedNotebookIsLeftAlone(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	var calls atomic.Int32
	f.c.update = countingUpdate(&calls)
	nb, _ := f.srv.reg.Get("work")
	enc := *nb
	enc.Manifest.Encryption = &notebooks.Encryption{Enabled: true}
	f.c.warm(context.Background(), &enc, v)
	time.Sleep(50 * time.Millisecond)
	if calls.Load() != 0 || len(f.c.m) != 0 {
		t.Errorf("encrypted notebook warmed: %d updates, %d cache entries", calls.Load(), len(f.c.m))
	}
}

func TestTree_warmsTheIndexOfAPlainNotebook(t *testing.T) {
	f, _ := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	var calls atomic.Int32
	f.c.update = countingUpdate(&calls)
	if rec := get(t, f.srv, "/n/work/tree", nil); rec.Code != http.StatusOK {
		t.Fatalf("tree: %d", rec.Code)
	}
	waitUntil(t, func() bool { return calls.Load() == 1 })
	if rec := get(t, f.srv, "/n/work/tree", nil); rec.Code != http.StatusOK {
		t.Fatalf("tree again: %d", rec.Code)
	}
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Errorf("update ran %d times for two tree requests, want 1", got)
	}
}

func TestTree_neverOpenedNotebookIsNeverIndexed(t *testing.T) {
	f, _ := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	time.Sleep(20 * time.Millisecond)
	if len(f.c.m) != 0 {
		t.Errorf("cache has %d entries before any request", len(f.c.m))
	}
}

func TestWarm_indexThatCannotOpenIsLoggedNotFatal(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	broken := *nb
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken.Layout = notebooks.NewLayout(file)
	broken.Manifest.Slug = "broken"
	f.c.warm(context.Background(), &broken, v) // must neither panic nor cache
	if _, cached := f.c.m["broken"]; cached {
		t.Error("a notebook whose index cannot open was cached")
	}
}
