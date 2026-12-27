// Package vecindex is the resident matrix for brute-force cosine search
// (design 6.3). Vectors are normalised on the way in, so a dot product is the
// cosine. There is one matrix per embedding model: after a model change both
// stay resident until the old rows are replaced, and a search only sees the
// model it asks for.
package vecindex

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
)

// ErrVector is returned for a vector that cannot be indexed.
var ErrVector = errors.New("vecindex: unusable vector")

// Entry is one chunk's vector. Vec is copied and normalised by Replace.
type Entry struct {
	ChunkID int64
	Path    string
	Model   string
	Vec     []float32
}

// Hit is a search result, best first.
type Hit struct {
	ChunkID int64
	Path    string
	Score   float32
}

type row struct {
	id   int64
	path string
}

type matrix struct {
	dim    int
	data   []float32
	rows   []row
	byPath map[string][]int
}

// Index is safe for concurrent use.
type Index struct {
	mu sync.RWMutex
	ms map[string]*matrix
}

// New returns an empty index.
func New() *Index { return &Index{ms: map[string]*matrix{}} }

// Normalize returns a unit-length copy, or false for an empty, zero or
// non-finite vector.
func Normalize(v []float32) ([]float32, bool) {
	if len(v) == 0 {
		return nil, false
	}
	var sum float64
	for _, x := range v {
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return nil, false
		}
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return nil, false
	}
	inv := float32(1 / math.Sqrt(sum))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out, true
}

// Replace swaps every row of path for entries. It validates first and changes
// nothing when an entry is unusable.
func (ix *Index) Replace(path string, entries []Entry) error {
	norm := make([][]float32, len(entries))
	for i, e := range entries {
		v, ok := Normalize(e.Vec)
		if e.Model == "" || !ok {
			return fmt.Errorf("%w: chunk %d", ErrVector, e.ChunkID)
		}
		norm[i] = v
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	dims := map[string]int{}
	for i, e := range entries {
		want, seen := dims[e.Model]
		if !seen {
			want = 0
			if m := ix.ms[e.Model]; m != nil && len(m.rows)-len(m.byPath[path]) > 0 {
				want = m.dim
			}
		}
		if want != 0 && len(norm[i]) != want {
			return fmt.Errorf("%w: chunk %d has dimension %d, model %q uses %d", ErrVector, e.ChunkID, len(norm[i]), e.Model, want)
		}
		dims[e.Model] = len(norm[i])
	}
	ix.removeLocked(path)
	for i, e := range entries {
		m := ix.ms[e.Model]
		if m == nil {
			m = &matrix{byPath: map[string][]int{}}
			ix.ms[e.Model] = m
		}
		if len(m.rows) == 0 {
			m.dim = len(norm[i])
		}
		m.byPath[path] = append(m.byPath[path], len(m.rows))
		m.rows = append(m.rows, row{id: e.ChunkID, path: path})
		m.data = append(m.data, norm[i]...)
	}
	return nil
}

// Remove drops every row of path.
func (ix *Index) Remove(path string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.removeLocked(path)
}

func (ix *Index) removeLocked(path string) {
	for name, m := range ix.ms {
		idxs := m.byPath[path]
		// Highest first: a swap-delete only moves rows from the end.
		sort.Sort(sort.Reverse(sort.IntSlice(idxs)))
		for _, i := range idxs {
			last := len(m.rows) - 1
			if i != last {
				m.rows[i] = m.rows[last]
				copy(m.data[i*m.dim:(i+1)*m.dim], m.data[last*m.dim:(last+1)*m.dim])
				moved := m.byPath[m.rows[i].path]
				for j, v := range moved {
					if v == last {
						moved[j] = i
					}
				}
			}
			m.rows = m.rows[:last]
			m.data = m.data[:last*m.dim]
		}
		delete(m.byPath, path)
		if len(m.rows) == 0 {
			delete(ix.ms, name)
		}
	}
}

// Reset empties the index.
func (ix *Index) Reset() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.ms = map[string]*matrix{}
}

// Len is the number of rows over all models.
func (ix *Index) Len() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	n := 0
	for _, m := range ix.ms {
		n += len(m.rows)
	}
	return n
}

// Search returns the k best rows of model by cosine similarity, ties broken by
// chunk id. A query of the wrong dimension or an unknown model finds nothing.
func (ix *Index) Search(q []float32, model string, k int) []Hit {
	nq, ok := Normalize(q)
	if !ok || k <= 0 {
		return nil
	}
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	m := ix.ms[model]
	if m == nil || m.dim != len(nq) {
		return nil
	}
	top := make([]Hit, 0, k+1)
	for i, r := range m.rows {
		v := m.data[i*m.dim : (i+1)*m.dim]
		s := dot(v, nq)
		if len(top) == k && !better(s, r.id, top[k-1]) {
			continue
		}
		pos := sort.Search(len(top), func(p int) bool { return better(s, r.id, top[p]) })
		top = append(top, Hit{})
		copy(top[pos+1:], top[pos:])
		top[pos] = Hit{ChunkID: r.id, Path: r.path, Score: s}
		if len(top) > k {
			top = top[:k]
		}
	}
	return top
}

func better(score float32, id int64, than Hit) bool {
	if score != than.Score {
		return score > than.Score
	}
	return id < than.ChunkID
}

// dot is unrolled with independent accumulators: the plain loop is bound by the
// add latency chain and bounds checks, and this is the whole search cost.
func dot(a, b []float32) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	for ; i < len(a); i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}
