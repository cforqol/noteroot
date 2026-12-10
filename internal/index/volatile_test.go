package index

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"noteroot/internal/vault"
)

func volatilePaths(t *testing.T) (idxPath, statePath string) {
	t.Helper()
	dir := t.TempDir()
	idxPath = filepath.Join(dir, "index.db")
	statePath = filepath.Join(dir, "state.db")
	t.Cleanup(func() { SetVolatile(idxPath, false) })
	return
}

func openAt(t *testing.T, idxPath, statePath string) *Index {
	t.Helper()
	idx, _, err := Open(context.Background(), idxPath, statePath)
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func TestVolatileIndexNeverTouchesDiskAndSurvivesReopen(t *testing.T) {
	idxPath, statePath := volatilePaths(t)
	// A stale plaintext index from before encryption is removed.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.WriteFile(idxPath+suffix, []byte("OLD-PLAINTEXT-INDEX"), 0o644)
	}
	SetVolatile(idxPath, true)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(idxPath + suffix); err == nil {
			t.Fatalf("stale %q survived SetVolatile", "index.db"+suffix)
		}
	}

	root := t.TempDir()
	writeNote(t, root, "a.md", "---\ntitle: Alpha\n---\nsecret gardening words\n")
	v := vault.Open(root)

	first := openAt(t, idxPath, statePath)
	if _, err := first.Build(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	// A later request (a new Index) sees the same in-memory data.
	second := openAt(t, idxPath, statePath)
	defer func() { _ = second.Close() }()
	hits, err := second.Search(context.Background(), "gardening", 10)
	if err != nil || len(hits) != 1 || hits[0].Path != "a.md" {
		t.Fatalf("hits=%v err=%v", hits, err)
	}
	if _, err := os.Stat(idxPath); err == nil {
		t.Fatal("volatile index was written to disk")
	}
	ents, _ := os.ReadDir(filepath.Dir(idxPath))
	for _, e := range ents {
		if e.Name() != "state.db" && e.Name() != "state.db-wal" && e.Name() != "state.db-shm" {
			t.Fatalf("unexpected file next to state.db: %s", e.Name())
		}
	}
}

func TestDropVolatileForgetsContentButStaysVolatile(t *testing.T) {
	idxPath, statePath := volatilePaths(t)
	SetVolatile(idxPath, true)
	root := t.TempDir()
	writeNote(t, root, "a.md", "needle haystack\n")
	idx := openAt(t, idxPath, statePath)
	_, _ = idx.Build(context.Background(), vault.Open(root))
	_ = idx.Close()

	DropVolatile(idxPath)
	again := openAt(t, idxPath, statePath)
	defer func() { _ = again.Close() }()
	hits, err := again.Search(context.Background(), "needle", 10)
	if err != nil || len(hits) != 0 {
		t.Fatalf("dropped index still answers: %v %v", hits, err)
	}
	if _, err := os.Stat(idxPath); err == nil {
		t.Fatal("dropped volatile index fell back to disk")
	}
	DropVolatile(filepath.Join(t.TempDir(), "never-registered")) // harmless
}

func TestSetVolatileOffReturnsToDisk(t *testing.T) {
	idxPath, statePath := volatilePaths(t)
	SetVolatile(idxPath, true)
	SetVolatile(idxPath, false)
	idx := openAt(t, idxPath, statePath)
	_ = idx.Close()
	if _, err := os.Stat(idxPath); err != nil {
		t.Fatalf("index not on disk after volatile off: %v", err)
	}
	SetVolatile(idxPath, false) // idempotent
}

func TestVolatileIndexesAreIsolatedPerPath(t *testing.T) {
	aPath, aState := volatilePaths(t)
	bPath, bState := volatilePaths(t)
	SetVolatile(aPath, true)
	SetVolatile(bPath, true)
	root := t.TempDir()
	writeNote(t, root, "a.md", "onlyinA\n")
	a := openAt(t, aPath, aState)
	_, _ = a.Build(context.Background(), vault.Open(root))
	_ = a.Close()
	b := openAt(t, bPath, bState)
	defer func() { _ = b.Close() }()
	if hits, _ := b.Search(context.Background(), "onlyinA", 10); len(hits) != 0 {
		t.Fatal("notebooks share one in-memory index")
	}
}

func TestVolatileIndexConcurrentUse(t *testing.T) {
	idxPath, statePath := volatilePaths(t)
	SetVolatile(idxPath, true)
	root := t.TempDir()
	writeNote(t, root, "a.md", "concurrent words\n")
	v := vault.Open(root)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			idx, _, err := Open(context.Background(), idxPath, statePath)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = idx.Close() }()
			if _, err := idx.Update(context.Background(), v); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}
