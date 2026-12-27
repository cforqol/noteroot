package retrieve

import (
	"sort"

	"noteroot/internal/ai/chunker"
	"noteroot/internal/ai/store"
)

// RRFK is the Reciprocal Rank Fusion constant (design 7.1).
const RRFK = 60

// Scored is a chunk id with its fused score.
type Scored struct {
	ID    int64
	Score float64
}

// RRF fuses ranked lists of chunk ids: score = sum 1/(RRFK + rank), rank from
// 1. A repeated id counts once, at its first rank. Ties break on the best rank
// and then the id, so a run is reproducible.
func RRF(lists ...[]int64) []Scored {
	score := map[int64]float64{}
	best := map[int64]int{}
	for _, l := range lists {
		seen := map[int64]bool{}
		rank := 0
		for _, id := range l {
			if seen[id] {
				continue
			}
			seen[id] = true
			rank++
			score[id] += 1 / float64(RRFK+rank)
			if b, ok := best[id]; !ok || rank < b {
				best[id] = rank
			}
		}
	}
	if len(score) == 0 {
		return nil
	}
	out := make([]Scored, 0, len(score))
	for id, s := range score {
		out = append(out, Scored{ID: id, Score: s})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.Score != b.Score:
			return a.Score > b.Score
		case best[a.ID] != best[b.ID]:
			return best[a.ID] < best[b.ID]
		}
		return a.ID < b.ID
	})
	return out
}

// Limits bound what Select returns.
type Limits struct {
	Floor     float32 // minimum cosine for a chunk with no lexical evidence
	MaxChunks int
	MaxTokens int
	PerFile   int
}

// Select walks the fused order and keeps a chunk when it is stored, new by
// (path, byte_start), within the per-file cap, and relevant: it matched the
// lexical search, or its cosine reaches the floor. The walk stops at the chunk
// and token caps; a chunk that would pass the token cap is skipped, a later
// smaller one may still fit.
func Select(order []Scored, chunks map[int64]store.Chunk, sem map[int64]float32, lex map[int64]bool, lim Limits) []store.Chunk {
	type key struct {
		path  string
		start int
	}
	seen := map[key]bool{}
	perFile := map[string]int{}
	tokens := 0
	var out []store.Chunk
	for _, s := range order {
		if len(out) >= lim.MaxChunks {
			break
		}
		c, ok := chunks[s.ID]
		if !ok {
			continue
		}
		k := key{c.Path, c.ByteStart}
		if seen[k] || perFile[c.Path] >= lim.PerFile {
			continue
		}
		if !lex[s.ID] && sem[s.ID] < lim.Floor {
			continue
		}
		t := chunker.Tokens(c.Text)
		if tokens+t > lim.MaxTokens {
			continue
		}
		seen[k] = true
		perFile[c.Path]++
		tokens += t
		out = append(out, c)
	}
	return out
}
