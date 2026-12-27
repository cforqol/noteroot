package indexer

import (
	"context"

	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/store"
	"noteroot/internal/ai/vecindex"
)

// Ready reports why the notebook cannot be served right now, or nil.
func (ix *Indexer) Ready() error {
	switch ix.state() {
	case StateStopped:
		return ErrStopped
	case StateRefused:
		return ErrRefused
	case StateLocked:
		return ErrNotebookLocked
	}
	return nil
}

// Semantic embeds query and returns the k nearest chunks of the current model.
// An embedder outage is the embed.ErrUnavailable the caller degrades on.
func (ix *Indexer) Semantic(ctx context.Context, query string, k int) ([]vecindex.Hit, error) {
	if err := ix.Ready(); err != nil {
		return nil, err
	}
	if k <= 0 {
		return nil, nil
	}
	vs, err := ix.emb.Embed(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	return ix.vec.Search(vs[0], ix.emb.Model(), k), nil
}

// ChunksByID returns the stored chunks that exist.
func (ix *Indexer) ChunksByID(ids []int64) (map[int64]store.Chunk, error) {
	return ix.st.ChunksByID(ids)
}

// ChunksByPaths returns the stored chunks of the given notes.
func (ix *Indexer) ChunksByPaths(paths []string) ([]store.Chunk, error) {
	return ix.st.ChunksByPaths(paths)
}

// Revalidate checks every chunk's note against noteroot (GET raw) and returns
// the chunks that are still current, in order, without vectors. A lock, 403 or
// 404 purges the note on the spot, a changed note drops its stale chunks and
// queues a re-read, and if noteroot cannot be reached nothing is returned: the
// index is never answered from blind (design 6.4, 13).
func (ix *Indexer) Revalidate(ctx context.Context, chunks []store.Chunk) ([]store.Chunk, error) {
	ctx = nrclient.WithRequestID(ctx, newID())
	valid := map[string]bool{}
	var out []store.Chunk
	refused := false
	defer func() {
		if refused {
			ix.mu.Lock()
			defer ix.mu.Unlock()
			ix.syncAfterLock(ctx)
		}
	}()
	for _, c := range chunks {
		v, seen := valid[c.Path]
		if !seen {
			var err error
			if v, err = ix.revalidate(ctx, c, &refused); err != nil {
				return nil, err
			}
			valid[c.Path] = v
		}
		if v {
			c.Vec = nil
			out = append(out, c)
		}
	}
	return out, nil
}

// Classify applies the verdicts that concern the whole notebook (a token
// rejection, an encryption lock, an encrypted flag, an outage) to an error
// from a noteroot read made outside the indexer, so the state and the purge
// happen exactly as they do for the indexer's own reads.
func (ix *Indexer) Classify(err error) error {
	if e, ok := ix.wide(err); ok {
		return e
	}
	return err
}
