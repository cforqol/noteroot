package vecindex

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"testing"
)

func randVec(r *rand.Rand, dim int) []float32 {
	v := make([]float32, dim)
	for i := range v {
		v[i] = float32(r.NormFloat64())
	}
	return v
}

func naive(entries map[int64]Entry, q []float32, model string, k int) []Hit {
	nq, _ := Normalize(q)
	var hits []Hit
	for _, e := range entries {
		if e.Model != model {
			continue
		}
		nv, _ := Normalize(e.Vec)
		var s float32
		for i := range nv {
			s += nv[i] * nq[i]
		}
		hits = append(hits, Hit{ChunkID: e.ChunkID, Path: e.Path, Score: s})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ChunkID < hits[j].ChunkID
	})
	if len(hits) > k {
		hits = hits[:k]
	}
	return hits
}

func same(t *testing.T, got, want []Hit) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d hits, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i].ChunkID != want[i].ChunkID || math.Abs(float64(got[i].Score-want[i].Score)) > 1e-5 {
			t.Fatalf("hit %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestSearch_matchesBruteForceThroughAddsReplacesAndRemoves(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	ix := New()
	state := map[int64]Entry{}
	byPath := map[string][]int64{}
	var next int64
	put := func(path string, n int) {
		for _, id := range byPath[path] {
			delete(state, id)
		}
		byPath[path] = nil
		var es []Entry
		for i := 0; i < n; i++ {
			next++
			e := Entry{ChunkID: next, Path: path, Model: "m1", Vec: randVec(r, 16)}
			es = append(es, e)
			state[next] = e
			byPath[path] = append(byPath[path], next)
		}
		if err := ix.Replace(path, es); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 40; i++ {
		put(fmt.Sprintf("n%d.md", i), 1+i%4)
	}
	for round := 0; round < 60; round++ {
		p := fmt.Sprintf("n%d.md", r.Intn(50))
		switch r.Intn(3) {
		case 0:
			for _, id := range byPath[p] {
				delete(state, id)
			}
			byPath[p] = nil
			ix.Remove(p)
		default:
			put(p, r.Intn(5))
		}
		q := randVec(r, 16)
		same(t, ix.Search(q, "m1", 7), naive(state, q, "m1", 7))
	}
	if ix.Len() != len(state) {
		t.Errorf("Len = %d, want %d", ix.Len(), len(state))
	}
}

func TestSearch_modelsAreSeparateMatrices(t *testing.T) {
	ix := New()
	if err := ix.Replace("a.md", []Entry{
		{ChunkID: 1, Path: "a.md", Model: "old", Vec: []float32{1, 0, 0}},
		{ChunkID: 2, Path: "a.md", Model: "new", Vec: []float32{1, 0, 0, 0}},
	}); err != nil {
		t.Fatal(err)
	}
	if h := ix.Search([]float32{1, 0, 0}, "old", 5); len(h) != 1 || h[0].ChunkID != 1 {
		t.Errorf("old = %+v", h)
	}
	if h := ix.Search([]float32{1, 0, 0, 0}, "new", 5); len(h) != 1 || h[0].ChunkID != 2 {
		t.Errorf("new = %+v", h)
	}
	if h := ix.Search([]float32{1, 0, 0, 0}, "old", 5); h != nil {
		t.Errorf("query of the wrong dimension answered: %+v", h)
	}
	if h := ix.Search([]float32{1, 0, 0}, "absent", 5); h != nil {
		t.Errorf("unknown model answered: %+v", h)
	}
	ix.Remove("a.md")
	if ix.Len() != 0 || ix.Search([]float32{1, 0, 0}, "old", 5) != nil {
		t.Error("remove left rows behind")
	}
}

func TestReplace_rejectsBadVectorsAndLeavesIndexUntouched(t *testing.T) {
	ix := New()
	good := Entry{ChunkID: 1, Path: "a.md", Model: "m", Vec: []float32{1, 2, 3}}
	if err := ix.Replace("a.md", []Entry{good}); err != nil {
		t.Fatal(err)
	}
	if err := ix.Replace("b.md", []Entry{{ChunkID: 9, Path: "b.md", Model: "m", Vec: []float32{3, 2, 1}}}); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]Entry{
		"zero":     {ChunkID: 2, Path: "a.md", Model: "m", Vec: []float32{0, 0, 0}},
		"nan":      {ChunkID: 2, Path: "a.md", Model: "m", Vec: []float32{float32(math.NaN()), 1, 1}},
		"inf":      {ChunkID: 2, Path: "a.md", Model: "m", Vec: []float32{float32(math.Inf(1)), 1, 1}},
		"empty":    {ChunkID: 2, Path: "a.md", Model: "m"},
		"dim":      {ChunkID: 2, Path: "a.md", Model: "m", Vec: []float32{1, 2}},
		"no model": {ChunkID: 2, Path: "a.md", Vec: []float32{1, 2, 3}},
	} {
		if err := ix.Replace("a.md", []Entry{bad}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if ix.Len() != 2 {
		t.Errorf("failed Replace changed the index: Len = %d", ix.Len())
	}
}

func TestSearch_edgeArguments(t *testing.T) {
	ix := New()
	_ = ix.Replace("a.md", []Entry{{ChunkID: 1, Path: "a.md", Model: "m", Vec: []float32{1, 0}}})
	if ix.Search([]float32{1, 0}, "m", 0) != nil || ix.Search([]float32{1, 0}, "m", -1) != nil {
		t.Error("k <= 0 answered")
	}
	if ix.Search([]float32{0, 0}, "m", 3) != nil {
		t.Error("zero query answered")
	}
	if h := ix.Search([]float32{3, 0}, "m", 50); len(h) != 1 || math.Abs(float64(h[0].Score)-1) > 1e-6 {
		t.Errorf("k above size: %+v", h)
	}
	ix.Reset()
	if ix.Len() != 0 {
		t.Error("Reset kept rows")
	}
}

func TestNormalize(t *testing.T) {
	v, ok := Normalize([]float32{3, 4})
	if !ok || math.Abs(float64(v[0])-0.6) > 1e-6 {
		t.Errorf("Normalize = %v %v", v, ok)
	}
	if _, ok := Normalize(nil); ok {
		t.Error("nil normalised")
	}
}

func TestConcurrentUse(t *testing.T) {
	ix := New()
	done := make(chan struct{})
	go func() {
		defer close(done)
		r := rand.New(rand.NewSource(2))
		for i := 0; i < 200; i++ {
			_ = ix.Replace(fmt.Sprintf("p%d", i%10), []Entry{{ChunkID: int64(i), Path: "p", Model: "m", Vec: randVec(r, 8)}})
		}
	}()
	r := rand.New(rand.NewSource(3))
	for i := 0; i < 200; i++ {
		ix.Search(randVec(r, 8), "m", 5)
	}
	<-done
}

// BenchmarkSearch records brute-force cosine latency at several sizes for the
// vector-count threshold calibration (design 6.3: move to HNSW above 100 ms p95).
func BenchmarkSearch(b *testing.B) {
	const dim = 768
	for _, n := range []int{10_000, 50_000, 100_000, 200_000} {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			r := rand.New(rand.NewSource(1))
			ix := New()
			const per = 100
			for f := 0; f < n/per; f++ {
				es := make([]Entry, per)
				for i := range es {
					es[i] = Entry{ChunkID: int64(f*per + i), Path: fmt.Sprint("f", f), Model: "m", Vec: randVec(r, dim)}
				}
				if err := ix.Replace(fmt.Sprint("f", f), es); err != nil {
					b.Fatal(err)
				}
			}
			q := randVec(r, dim)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ix.Search(q, "m", 50)
			}
		})
	}
}
