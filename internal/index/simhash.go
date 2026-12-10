package index

import (
	"context"
	"fmt"
	"hash/fnv"
	"math/bits"
	"strings"
	"sync/atomic"
	"unicode"
)

const (
	// MinWords is the shortest body that gets a fingerprint. Below it a
	// handful of shared words would make unrelated notes look alike.
	MinWords = 20
	// NearDistance is the largest Hamming distance between two fingerprints
	// that still counts as a near-duplicate. Unrelated texts sit around
	// 32 of 64 bits; a few edited words in a long note move well under it.
	NearDistance = 10
	// shingleWords is the shingle width: three consecutive words keep
	// word order in the fingerprint without making it brittle.
	shingleWords = 3
)

// simhashComputed counts fingerprints computed, so a test can prove that
// an edit recomputes one note and not the whole vault.
var simhashComputed atomic.Int64

// SimHash returns the 64 bit SimHash of the text over word shingles. Words
// are runs of letters and digits, lowercased, so markup, punctuation and
// case do not matter. ok is false when the text has fewer than MinWords
// words.
func SimHash(text string) (fp uint64, ok bool) {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(words) < MinWords {
		return 0, false
	}
	simhashComputed.Add(1)
	var weights [64]int
	for i := 0; i+shingleWords <= len(words); i++ {
		h := fnv.New64a()
		_, _ = h.Write([]byte(strings.Join(words[i:i+shingleWords], " ")))
		sum := h.Sum64()
		for b := 0; b < 64; b++ {
			if sum&(1<<uint(b)) != 0 {
				weights[b]++
			} else {
				weights[b]--
			}
		}
	}
	for b, w := range weights {
		if w > 0 {
			fp |= 1 << uint(b)
		}
	}
	return fp, true
}

// Hamming is the number of differing bits between two fingerprints.
func Hamming(a, b uint64) int { return bits.OnesCount64(a ^ b) }

// Fingerprints returns the SimHash of every indexed note that has one,
// keyed by path.
func (x *Index) Fingerprints(ctx context.Context) (map[string]uint64, error) {
	rows, err := x.db.QueryContext(ctx, `SELECT path, simhash FROM docs WHERE simhash IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("fingerprints: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]uint64{}
	for rows.Next() {
		var p string
		var fp int64 // SQLite integers are signed; the bit pattern is the fingerprint
		if err := rows.Scan(&p, &fp); err != nil {
			return nil, fmt.Errorf("fingerprints: %w", err)
		}
		out[p] = uint64(fp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("fingerprints: %w", err)
	}
	return out, nil
}
