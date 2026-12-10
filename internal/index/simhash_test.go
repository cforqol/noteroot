package index

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"noteroot/internal/vault"
)

// prose returns n pseudo-words from a seeded generator, so two seeds give
// unrelated texts and the same seed always gives the same text.
func prose(seed int64, n int) []string {
	r := rand.New(rand.NewSource(seed))
	words := make([]string, n)
	for i := range words {
		words[i] = fmt.Sprintf("w%dx%d", r.Intn(5000), r.Intn(7))
	}
	return words
}

func TestSimHash_identicalTextGivesEqualFingerprints(t *testing.T) {
	text := strings.Join(prose(1, 120), " ")
	a, okA := SimHash(text)
	b, okB := SimHash(text)
	if !okA || !okB || a != b {
		t.Fatalf("a=%x(%v) b=%x(%v)", a, okA, b, okB)
	}
}

func TestSimHash_distanceTable(t *testing.T) {
	base := prose(2, 150)
	edit := func(idx ...int) string {
		w := append([]string(nil), base...)
		for _, i := range idx {
			w[i] = "changed" + w[i]
		}
		return strings.Join(w, " ")
	}
	cases := []struct {
		name  string
		other string
		near  bool
	}{
		{"same text", strings.Join(base, " "), true},
		{"markup and case differ", strings.ToUpper(strings.Join(base, "  **")), true},
		{"three words changed", edit(10, 70, 120), true},
		{"unrelated text", strings.Join(prose(3, 150), " "), false},
	}
	ref, _ := SimHash(strings.Join(base, " "))
	for _, tc := range cases {
		got, ok := SimHash(tc.other)
		if !ok {
			t.Fatalf("%s: no fingerprint", tc.name)
		}
		d := Hamming(ref, got)
		if near := d <= NearDistance; near != tc.near {
			t.Errorf("%s: distance %d, near=%v want %v (NearDistance %d)", tc.name, d, near, tc.near, NearDistance)
		}
	}
}

func TestSimHash_shortTextHasNoFingerprint(t *testing.T) {
	for _, s := range []string{"", "   ", "just a few words here", strings.Join(prose(4, MinWords-1), " ")} {
		if fp, ok := SimHash(s); ok {
			t.Errorf("%q: got %x, want none", s, fp)
		}
	}
	if _, ok := SimHash(strings.Join(prose(4, MinWords), " ")); !ok {
		t.Errorf("MinWords words must be enough")
	}
}

func TestHamming(t *testing.T) {
	if Hamming(0, 0) != 0 || Hamming(0, ^uint64(0)) != 64 || Hamming(0b1011, 0b0001) != 2 {
		t.Fatal("Hamming is wrong")
	}
}

func fpNote(seed int64, n int) string {
	return "---\ntitle: T" + fmt.Sprint(seed) + "\ntags: [x]\n---\n# Heading\n\n" + strings.Join(prose(seed, n), " ") + "\n"
}

func TestBuild_storesFingerprintsOfLongNotesOnly(t *testing.T) {
	root := t.TempDir()
	writeNote(t, root, "long.md", fpNote(5, 80))
	writeNote(t, root, "short.md", "tiny note\n")
	idx := openTestIndex(t)
	if _, err := idx.Build(context.Background(), vault.Open(root)); err != nil {
		t.Fatal(err)
	}
	fps, err := idx.Fingerprints(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(fps) != 1 {
		t.Fatalf("fingerprints = %v, want only long.md", fps)
	}
	// Frontmatter is not part of the fingerprint.
	want, _ := SimHash("Heading " + strings.Join(prose(5, 80), " "))
	if got := fps["long.md"]; got != want {
		t.Errorf("fingerprint %x differs from the body fingerprint %x", got, want)
	}
}

func TestUpdate_fingerprintsFollowEditRenameAndDelete(t *testing.T) {
	root := t.TempDir()
	writeNote(t, root, "a.md", fpNote(6, 80))
	writeNote(t, root, "b.md", fpNote(7, 80))
	writeNote(t, root, "c.md", fpNote(8, 80))
	idx := openTestIndex(t)
	ctx := context.Background()
	v := vault.Open(root)
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	writeNote(t, root, "a.md", fpNote(9, 80)) // edit
	writeNote(t, root, "c.md", "now short\n") // drops below the minimum
	must(t, os.Rename(filepath.Join(root, "b.md"), filepath.Join(root, "moved.md")))
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	got, err := idx.Fingerprints(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fresh := openTestIndex(t)
	if _, err := fresh.Build(ctx, v); err != nil {
		t.Fatal(err)
	}
	want, _ := fresh.Fingerprints(ctx)
	if !reflect.DeepEqual(got, want) || len(got) != 2 {
		t.Fatalf("after Update %v, after Build %v", got, want)
	}
}

func TestUpdate_oneEditRecomputesOnlyThatNote(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 20; i++ {
		writeNote(t, root, fmt.Sprintf("n%02d.md", i), fpNote(int64(100+i), 80))
	}
	idx := openTestIndex(t)
	ctx := context.Background()
	v := vault.Open(root)
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	before := simhashComputed.Load()
	writeNote(t, root, "n03.md", fpNote(999, 80))
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	if n := simhashComputed.Load() - before; n != 1 {
		t.Errorf("recomputed %d fingerprints for a one-note edit, want 1", n)
	}
}

func TestMigrate_fingerprintBackfillsAnExistingIndex(t *testing.T) {
	root := t.TempDir()
	writeNote(t, root, "a.md", fpNote(11, 80))
	idx := openTestIndex(t)
	ctx := context.Background()
	v := vault.Open(root)
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	// An index written before the column existed has no fingerprint and
	// is cleared by the migration, so the next Update re-reads every note.
	for _, q := range []string{
		`ALTER TABLE docs DROP COLUMN simhash`,
		`DELETE FROM schema_version WHERE version >= ` + fmt.Sprint(len(migrations)),
		`DELETE FROM docs`, `DELETE FROM docs_fts`,
	} {
		if _, err := idx.db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if err := Migrate(ctx, idx.db.DB); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	if fps, _ := idx.Fingerprints(ctx); len(fps) != 1 {
		t.Fatalf("fingerprints = %v", fps)
	}
}

func TestFingerprints_closedIndexErrors(t *testing.T) {
	idx := openTestIndex(t)
	_ = idx.Close()
	if _, err := idx.Fingerprints(context.Background()); err == nil {
		t.Fatal("want an error")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func BenchmarkSimHash_note(b *testing.B) {
	text := strings.Join(prose(12, 400), " ")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		SimHash(text)
	}
}
