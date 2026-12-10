package index

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// NoteChanged compares one note on disk with its docs row, the same
// mtime and size signal Update uses, without walking the vault (#221).
func TestNoteChanged(t *testing.T) {
	ctx := context.Background()
	v, idx := buildFixture(t)
	if _, err := idx.Build(ctx, v); err != nil {
		t.Fatal(err)
	}
	root := v.Root()
	later := time.Now().Add(2 * time.Hour)

	changed := func(rel string) bool {
		t.Helper()
		got, err := idx.NoteChanged(ctx, v, rel)
		if err != nil {
			t.Fatalf("NoteChanged(%q): %v", rel, err)
		}
		return got
	}

	if changed("plain.md") {
		t.Error("an untouched note reported as changed")
	}
	if changed("projects/plan.md") {
		t.Error("an untouched note in a folder reported as changed")
	}

	// Content changed: size differs.
	writeNote(t, root, "plain.md", "a much longer line than before about submarines\n")
	if !changed("plain.md") {
		t.Error("an edited note (new size) not reported")
	}
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	if changed("plain.md") {
		t.Error("still reported after an Update indexed it")
	}

	// Same size, only the mtime moved (a sync tool restoring a version).
	p := filepath.Join(root, "plain.md")
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	if !changed("plain.md") {
		t.Error("a note with a new mtime and the same size not reported")
	}

	// A note the index has never seen.
	writeNote(t, root, "fresh.md", "new\n")
	if !changed("fresh.md") {
		t.Error("a note missing from the index not reported")
	}

	// A note the index holds that is gone from disk.
	if err := os.Remove(filepath.Join(root, "index.md")); err != nil {
		t.Fatal(err)
	}
	if !changed("index.md") {
		t.Error("a note removed from disk not reported")
	}

	// Neither on disk nor indexed: nothing to refresh.
	if changed("never/was.md") {
		t.Error("a path that exists nowhere reported as changed")
	}
}

func TestNoteChanged_errors(t *testing.T) {
	ctx := context.Background()
	v, idx := buildFixture(t)
	if _, err := idx.Build(ctx, v); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.NoteChanged(ctx, v, "../escape.md"); err == nil {
		t.Error("a path outside the vault must be an error")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := idx.NoteChanged(cancelled, v, "plain.md"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: err = %v, want context.Canceled", err)
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.NoteChanged(ctx, v, "plain.md"); err == nil {
		t.Error("a closed index must be an error")
	}
}
