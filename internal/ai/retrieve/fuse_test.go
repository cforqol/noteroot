package retrieve

import (
	"math"
	"testing"

	"noteroot/internal/ai/store"
)

func TestRRF_k60AtChunkLevel(t *testing.T) {
	got := RRF([]int64{1, 2, 3}, []int64{3, 1, 4})
	byID := map[int64]float64{}
	for _, s := range got {
		byID[s.ID] = s.Score
	}
	want := map[int64]float64{
		1: 1.0/61 + 1.0/62, // rank 1 and 2
		2: 1.0 / 62,
		3: 1.0/63 + 1.0/61, // rank 3 and 1
		4: 1.0 / 63,
	}
	for id, w := range want {
		if math.Abs(byID[id]-w) > 1e-12 {
			t.Errorf("score(%d) = %v, want %v", id, byID[id], w)
		}
	}
	order := []int64{got[0].ID, got[1].ID, got[2].ID, got[3].ID}
	if order[0] != 1 && order[0] != 3 || order[3] != 4 {
		t.Errorf("order = %v", order)
	}
}

func TestRRF_degradesToTheSingleListAndIsDeterministic(t *testing.T) {
	got := RRF(nil, []int64{9, 7, 8})
	if len(got) != 3 || got[0].ID != 9 || got[1].ID != 7 || got[2].ID != 8 {
		t.Fatalf("single list order = %v", got)
	}
	if RRF(nil, nil) != nil {
		t.Error("no lists must give no result")
	}
	// A tie (same score) is broken by id, so runs are reproducible.
	tie := RRF([]int64{5}, []int64{2})
	if tie[0].ID != 2 || tie[1].ID != 5 {
		t.Errorf("tie order = %v", tie)
	}
	dup := RRF([]int64{1, 1, 2})
	if len(dup) != 2 || math.Abs(dup[0].Score-1.0/61) > 1e-12 {
		t.Errorf("a repeated id must count once at its first rank: %v", dup)
	}
}

func ch(id int64, path string, start int, text string) store.Chunk {
	return store.Chunk{ID: id, Path: path, ByteStart: start, Text: text}
}

func TestSelect_maxTwoPerFileFloorAndCaps(t *testing.T) {
	chunks := map[int64]store.Chunk{
		1: ch(1, "a.md", 0, "x"), 2: ch(2, "a.md", 10, "x"), 3: ch(3, "a.md", 20, "x"),
		4: ch(4, "b.md", 0, "x"), 5: ch(5, "c.md", 0, "x"),
	}
	order := []Scored{{ID: 1}, {ID: 2}, {ID: 3}, {ID: 4}, {ID: 5}}
	sem := map[int64]float32{1: 0.9, 2: 0.8, 3: 0.7, 4: 0.1, 5: 0.6}
	lex := map[int64]bool{}
	got := Select(order, chunks, sem, lex, Limits{Floor: 0.3, MaxChunks: 12, MaxTokens: 8000, PerFile: 2})
	ids := idsOf(got)
	if len(ids) != 3 || ids[0] != 1 || ids[1] != 2 || ids[2] != 5 {
		t.Fatalf("selected %v, want [1 2 5] (a.md capped at 2, b.md under the floor)", ids)
	}
}

func TestSelect_lexicalEvidenceRescuesAChunkBelowTheFloor(t *testing.T) {
	chunks := map[int64]store.Chunk{1: ch(1, "a.md", 0, "x"), 2: ch(2, "b.md", 0, "x")}
	got := Select([]Scored{{ID: 1}, {ID: 2}}, chunks, map[int64]float32{1: 0.05, 2: 0.05}, map[int64]bool{2: true},
		Limits{Floor: 0.3, MaxChunks: 12, MaxTokens: 8000, PerFile: 2})
	if ids := idsOf(got); len(ids) != 1 || ids[0] != 2 {
		t.Fatalf("selected %v, want only the lexically matched chunk", ids)
	}
}

func TestSelect_capsChunksTokensAndDedupes(t *testing.T) {
	chunks := map[int64]store.Chunk{}
	var order []Scored
	for i := int64(1); i <= 20; i++ {
		chunks[i] = ch(i, string(rune('a'+i))+".md", 0, "word")
		order = append(order, Scored{ID: i})
	}
	lim := Limits{Floor: 0, MaxChunks: 12, MaxTokens: 8000, PerFile: 2}
	if got := Select(order, chunks, nil, nil, lim); len(got) != 12 {
		t.Errorf("chunk cap: got %d", len(got))
	}
	big := map[int64]store.Chunk{}
	for i := int64(1); i <= 5; i++ {
		big[i] = ch(i, string(rune('a'+i))+".md", 0, string(make([]byte, 12000))) // 3000 tokens each
	}
	got := Select(order[:5], big, nil, nil, lim)
	if len(got) != 2 {
		t.Errorf("token cap: got %d chunks, want 2 (2 x 3000 fits 8000, a third does not)", len(got))
	}
	dup := map[int64]store.Chunk{1: ch(1, "a.md", 0, "x"), 2: ch(2, "a.md", 0, "x"), 3: ch(3, "a.md", 9, "x")}
	got = Select([]Scored{{ID: 1}, {ID: 2}, {ID: 3}}, dup, nil, nil, lim)
	if ids := idsOf(got); len(ids) != 2 || ids[0] != 1 || ids[1] != 3 {
		t.Errorf("(path, byte_start) dedupe: %v", ids)
	}
	if got := Select([]Scored{{ID: 99}}, chunks, nil, nil, lim); len(got) != 0 {
		t.Error("an id without a stored chunk must be skipped")
	}
}

func idsOf(cs []store.Chunk) []int64 {
	var out []int64
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}
