package index

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTags_afterBuildNormalizesAndSorts(t *testing.T) {
	v, idx := buildFixture(t)
	ctx := context.Background()
	writeNote(t, v.Root(), "b.md", "---\ntags: [\"#hub\", \" go \", hub, \"\"]\n---\nx\n")
	if _, err := idx.Build(ctx, v); err != nil {
		t.Fatal(err)
	}
	got, err := idx.Tags(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"start": {"index.md"},
		"hub":   {"b.md", "index.md"},
		"go":    {"b.md"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
}

func TestTags_updateEditRenameDelete(t *testing.T) {
	v, idx := buildFixture(t)
	ctx := context.Background()
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	root := v.Root()
	past := time.Now().Add(-time.Hour)

	// edit: drop "hub", add "new"
	writeNote(t, root, "index.md", "---\ntags: [start, new]\n---\nchanged body here\n")
	_ = os.Chtimes(filepath.Join(root, "index.md"), past, past)
	// rename
	if err := os.Rename(filepath.Join(root, "plain.md"), filepath.Join(root, "moved.md")); err != nil {
		t.Fatal(err)
	}
	writeNote(t, root, "moved.md", "---\ntags: [moved]\n---\nbody\n")
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	got, _ := idx.Tags(ctx)
	want := map[string][]string{"start": {"index.md"}, "new": {"index.md"}, "moved": {"moved.md"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after edit/rename tags = %v, want %v", got, want)
	}

	// delete the tagged notes
	_ = os.Remove(filepath.Join(root, "index.md"))
	_ = os.Remove(filepath.Join(root, "moved.md"))
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	got, _ = idx.Tags(ctx)
	if len(got) != 0 {
		t.Fatalf("tags after delete = %v, want none", got)
	}
}

// docTagsMigration is the schema_version that created doc_tags; later
// migrations append after it.
const docTagsMigration = 6

func TestTags_migrationBackfillsExistingIndex(t *testing.T) {
	v, idx := buildFixture(t)
	ctx := context.Background()
	if _, err := idx.Build(ctx, v); err != nil {
		t.Fatal(err)
	}
	// Simulate an index.db written before the doc_tags table existed.
	for _, q := range []string{`DROP TABLE doc_tags`, `ALTER TABLE docs DROP COLUMN simhash`, `DELETE FROM schema_version WHERE version >= ?`} {
		args := []any{}
		if strings.HasPrefix(q, "DELETE") {
			args = append(args, docTagsMigration)
		}
		if _, err := idx.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, idx.db.DB); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	got, _ := idx.Tags(ctx)
	want := map[string][]string{"start": {"index.md"}, "hub": {"index.md"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tags after migration backfill = %v, want %v", got, want)
	}
}

func TestTags_closedIndexErrors(t *testing.T) {
	_, idx := buildFixture(t)
	_ = idx.Close()
	if _, err := idx.Tags(context.Background()); err == nil {
		t.Fatal("expected error from closed index")
	}
}
