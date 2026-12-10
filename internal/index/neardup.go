package index

import (
	"context"
	"fmt"
	"sort"
)

// DupMember is one note of a near-duplicate group. Distance is its Hamming
// distance to the first member of the group (0 for that one).
type DupMember struct {
	Path     string
	Title    string
	Distance int
}

// DupGroup is a set of notes linked by fingerprint distance. Members holds
// at most the requested number of notes, in path order; Size is the real
// group size.
type DupGroup struct {
	Members []DupMember
	Size    int
}

// NearDuplicates groups the notes whose fingerprints are within maxDistance
// of each other (a note joins a group when it is near any member). Groups are
// sorted by size, largest first, then by first path, and cut to maxGroups;
// each lists at most maxMembers notes. It only reads the index.
func (x *Index) NearDuplicates(ctx context.Context, maxDistance, maxGroups, maxMembers int) ([]DupGroup, error) {
	fps, err := x.Fingerprints(ctx)
	if err != nil {
		return nil, err
	}
	titles, err := x.titles(ctx)
	if err != nil {
		return nil, err
	}
	parent := map[string]string{}
	find := func(p string) string {
		for parent[p] != p {
			parent[p] = parent[parent[p]]
			p = parent[p]
		}
		return p
	}
	for p := range fps {
		parent[p] = p
	}
	for _, pr := range nearPairs(fps, maxDistance) {
		a, b := find(pr[0]), find(pr[1])
		if a != b {
			if b < a {
				a, b = b, a
			}
			parent[b] = a
		}
	}
	byRoot := map[string][]string{}
	for p := range fps {
		r := find(p)
		byRoot[r] = append(byRoot[r], p)
	}
	var groups []DupGroup
	for _, paths := range byRoot {
		if len(paths) < 2 {
			continue
		}
		sort.Strings(paths)
		g := DupGroup{Size: len(paths)}
		for i, p := range paths {
			if i == maxMembers {
				break
			}
			g.Members = append(g.Members, DupMember{Path: p, Title: titles[p], Distance: Hamming(fps[paths[0]], fps[p])})
		}
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Size != groups[j].Size {
			return groups[i].Size > groups[j].Size
		}
		return groups[i].Members[0].Path < groups[j].Members[0].Path
	})
	if len(groups) > maxGroups {
		groups = groups[:maxGroups]
	}
	return groups, nil
}

func (x *Index) titles(ctx context.Context) (map[string]string, error) {
	rows, err := x.db.QueryContext(ctx, `SELECT path, title FROM docs WHERE simhash IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("titles: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var p, t string
		if err := rows.Scan(&p, &t); err != nil {
			return nil, fmt.Errorf("titles: %w", err)
		}
		out[p] = t
	}
	return out, rows.Err()
}

// nearPairs returns every pair of paths (first < second) whose fingerprints
// differ in at most k bits, without comparing all pairs. The 64 bits are cut
// into k+1 blocks; two fingerprints that differ in at most k bits agree on at
// least one whole block (pigeonhole), so only notes that share a block value
// are compared.
func nearPairs(fps map[string]uint64, k int) [][2]string {
	blocks := k + 1
	if blocks > 64 {
		blocks = 64
	}
	type key struct {
		block int
		bits  uint64
	}
	buckets := map[key][]string{}
	for p, fp := range fps {
		for b := 0; b < blocks; b++ {
			lo, hi := b*64/blocks, (b+1)*64/blocks
			v := (fp >> uint(lo)) & (1<<uint(hi-lo) - 1)
			buckets[key{b, v}] = append(buckets[key{b, v}], p)
		}
	}
	seen := map[[2]string]bool{}
	var out [][2]string
	for _, paths := range buckets {
		for i := 0; i < len(paths); i++ {
			for j := i + 1; j < len(paths); j++ {
				a, b := paths[i], paths[j]
				if b < a {
					a, b = b, a
				}
				pr := [2]string{a, b}
				if seen[pr] || Hamming(fps[a], fps[b]) > k {
					continue
				}
				seen[pr] = true
				out = append(out, pr)
			}
		}
	}
	return out
}
