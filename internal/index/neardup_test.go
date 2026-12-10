package index

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"noteroot/internal/vault"
)

// editedNote is a long note whose body is seed's prose with the listed words
// changed, under its own title.
func editedNote(title string, seed int64, n int, changed ...int) string {
	w := prose(seed, n)
	for _, i := range changed {
		w[i] = "changed" + w[i]
	}
	return "---\ntitle: " + title + "\n---\n" + strings.Join(w, " ") + "\n"
}

func dupFixture(t *testing.T) (*Index, context.Context) {
	t.Helper()
	root := t.TempDir()
	writeNote(t, root, "a.md", editedNote("Alpha", 20, 150))
	writeNote(t, root, "dir/b.md", editedNote("Beta", 20, 150, 10, 70, 120)) // near a
	writeNote(t, root, "c.md", editedNote("Gamma", 20, 150, 5))              // near a
	writeNote(t, root, "x.md", editedNote("Other", 21, 150))
	writeNote(t, root, "y.md", editedNote("Other2", 22, 150))
	writeNote(t, root, "short.md", "tiny\n")
	idx := openTestIndex(t)
	ctx := context.Background()
	if _, err := idx.Build(ctx, vault.Open(root)); err != nil {
		t.Fatal(err)
	}
	return idx, ctx
}

func TestNearDuplicates_groupsNearNotesAndSkipsUnrelatedAndShort(t *testing.T) {
	idx, ctx := dupFixture(t)
	groups, err := idx.NearDuplicates(ctx, NearDistance, 50, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 {
		t.Fatalf("groups = %+v, want exactly one", groups)
	}
	g := groups[0]
	var paths []string
	for _, m := range g.Members {
		paths = append(paths, m.Path)
	}
	if !reflect.DeepEqual(paths, []string{"a.md", "c.md", "dir/b.md"}) || g.Size != 3 {
		t.Fatalf("members = %v size %d", paths, g.Size)
	}
	if g.Members[0].Distance != 0 || g.Members[0].Title != "Alpha" || g.Members[2].Distance == 0 || g.Members[2].Distance > NearDistance {
		t.Errorf("members = %+v", g.Members)
	}
}

func TestNearDuplicates_isDeterministic(t *testing.T) {
	idx, ctx := dupFixture(t)
	first, _ := idx.NearDuplicates(ctx, NearDistance, 50, 20)
	for i := 0; i < 5; i++ {
		again, _ := idx.NearDuplicates(ctx, NearDistance, 50, 20)
		if !reflect.DeepEqual(first, again) {
			t.Fatalf("run %d differs:\n%+v\n%+v", i, first, again)
		}
	}
}

func TestNearDuplicates_zeroDistanceOnlyExactFingerprints(t *testing.T) {
	idx, ctx := dupFixture(t)
	groups, err := idx.NearDuplicates(ctx, 0, 50, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 0 {
		t.Fatalf("groups = %+v, want none at distance 0", groups)
	}
}

func TestNearDuplicates_limitsGroupsAndMembers(t *testing.T) {
	root := t.TempDir()
	for g := 0; g < 3; g++ {
		for i := 0; i < 4; i++ {
			writeNote(t, root, fmt.Sprintf("g%d-%d.md", g, i), editedNote("T", int64(30+g), 150, i))
		}
	}
	idx := openTestIndex(t)
	ctx := context.Background()
	if _, err := idx.Build(ctx, vault.Open(root)); err != nil {
		t.Fatal(err)
	}
	groups, err := idx.NearDuplicates(ctx, NearDistance, 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want 2 (limit)", len(groups))
	}
	for _, g := range groups {
		if len(g.Members) != 3 || g.Size != 4 {
			t.Errorf("members %d size %d, want 3 shown of 4", len(g.Members), g.Size)
		}
	}
}

// Bucketing must find exactly the pairs an all-pairs scan finds.
func TestNearDuplicates_matchesAllPairsScan(t *testing.T) {
	idx, ctx := dupFixture(t)
	fps, _ := idx.Fingerprints(ctx)
	for _, k := range []int{0, 3, 10, 16} {
		pairs := map[[2]string]bool{}
		for a, fa := range fps {
			for b, fb := range fps {
				if a < b && Hamming(fa, fb) <= k {
					pairs[[2]string{a, b}] = true
				}
			}
		}
		got := nearPairs(fps, k)
		if len(got) != len(pairs) {
			t.Errorf("k=%d: bucketed %d pairs, all-pairs %d", k, len(got), len(pairs))
		}
	}
}

func TestNearDuplicates_closedIndexErrors(t *testing.T) {
	idx := openTestIndex(t)
	_ = idx.Close()
	if _, err := idx.NearDuplicates(context.Background(), NearDistance, 5, 5); err == nil {
		t.Fatal("want an error")
	}
}

func TestNearDuplicates_cancelledContext(t *testing.T) {
	idx, _ := dupFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := idx.NearDuplicates(ctx, NearDistance, 5, 5); err == nil {
		t.Fatal("want an error")
	}
}

func BenchmarkNearDuplicates_3000(b *testing.B) {
	r := rand.New(rand.NewSource(77))
	fps := map[string]uint64{}
	for i := 0; i < 3000; i++ {
		fps[fmt.Sprintf("n%04d.md", i)] = r.Uint64()
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		nearPairs(fps, NearDistance)
	}
}
