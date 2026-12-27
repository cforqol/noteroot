package retrieve

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"noteroot/internal/ai/indexer"
	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/store"
	"noteroot/internal/ai/vecindex"
)

const candidates = 50

// Index is what retrieval needs from one notebook's indexer.
type Index interface {
	Ready() error
	Semantic(ctx context.Context, query string, k int) ([]vecindex.Hit, error)
	ChunksByID(ids []int64) (map[int64]store.Chunk, error)
	ChunksByPaths(paths []string) ([]store.Chunk, error)
	Revalidate(ctx context.Context, chunks []store.Chunk) ([]store.Chunk, error)
	Classify(err error) error
}

// Lexical is noteroot's search (nrclient.Client implements it).
type Lexical interface {
	Search(ctx context.Context, slug, q string, limit int) ([]string, error)
}

// Request is one question.
type Request struct {
	Question      string
	AnchorPath    string // the note open in the panel, if any
	AnchorHeading string
}

// Result is the context for the prompt. Every chunk was revalidated.
type Result struct {
	Chunks   []store.Chunk
	Degraded bool // the embedder was down: lexical ranking only
}

// Retriever runs hybrid retrieval for one notebook.
type Retriever struct {
	Slug   string
	Index  Index
	Lex    Lexical
	Limits Limits
	Log    *slog.Logger
}

func (r *Retriever) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

// fatalLexical lists the failures that end the run instead of degrading it:
// without a working noteroot nothing can be revalidated.
func fatalLexical(err error) bool {
	for _, t := range []error{nrclient.ErrTokenRejected, nrclient.ErrUnavailable, nrclient.ErrEncryptedRefused,
		nrclient.ErrEncryptionLocked, nrclient.ErrLocked, indexer.ErrStopped, indexer.ErrRefused, indexer.ErrNotebookLocked} {
		if errors.Is(err, t) {
			return true
		}
	}
	return false
}

// Retrieve finds, fuses, caps and revalidates the chunks for a question. It
// returns an error, and no chunk, when noteroot cannot confirm the notes.
func (r *Retriever) Retrieve(ctx context.Context, req Request) (Result, error) {
	if err := r.Index.Ready(); err != nil {
		return Result{}, err
	}
	anchor, heading := req.AnchorPath, req.AnchorHeading
	if !ValidAnchor(anchor) {
		anchor, heading = "", ""
	}
	lexText, semText := Shape(req.Question, anchor, heading)

	var lexPaths []string
	if q := FTSQuery(lexText); q != "" {
		var err error
		if lexPaths, err = r.Lex.Search(ctx, r.Slug, q, candidates); err != nil {
			if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
			err = r.Index.Classify(err)
			if fatalLexical(err) {
				return Result{}, err
			}
			r.log().Warn("lexical search failed; continuing with the semantic ranking only", "err", err)
			lexPaths = nil
		}
	}

	var res Result
	hits, err := r.Index.Semantic(ctx, semText, candidates)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return Result{}, ctx.Err()
	case errors.Is(err, indexer.ErrStopped), errors.Is(err, indexer.ErrRefused), errors.Is(err, indexer.ErrNotebookLocked):
		return Result{}, err
	default:
		res.Degraded = true
		r.log().Warn("embedder unavailable: degraded to the lexical ranking", "err", err)
	}

	semIDs := make([]int64, len(hits))
	sem := map[int64]float32{}
	for i, h := range hits {
		semIDs[i] = h.ChunkID
		sem[h.ChunkID] = h.Score
	}
	lexIDs, err := r.lexicalChunks(lexPaths, Terms(lexText), sem)
	if err != nil {
		return Result{}, err
	}
	lex := map[int64]bool{}
	for _, id := range lexIDs {
		lex[id] = true
	}
	order := RRF(semIDs, lexIDs)
	ids := make([]int64, len(order))
	for i, s := range order {
		ids[i] = s.ID
	}
	chunks, err := r.Index.ChunksByID(ids)
	if err != nil {
		return Result{}, err
	}
	picked := Select(order, chunks, sem, lex, r.Limits)
	if res.Chunks, err = r.Index.Revalidate(ctx, picked); err != nil {
		return Result{}, err
	}
	r.log().Debug("retrieval done", "semantic", len(hits), "lexical_notes", len(lexPaths), "selected", len(picked), "kept", len(res.Chunks), "degraded", res.Degraded)
	return res, nil
}

// maxLexicalNotes bounds the notes whose chunks a question loads.
const maxLexicalNotes = 50

// lexicalChunks maps noteroot's note hits to chunk ids, in the note ranking
// (the lexical list returns notes, not chunks, design 7.1): for each note the
// chunk the semantic search already ranked highest, else the chunk with most
// query terms.
func (r *Retriever) lexicalChunks(paths, terms []string, sem map[int64]float32) ([]int64, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	// bounded: at most maxLexicalNotes notes are loaded per question
	if len(paths) > maxLexicalNotes {
		paths = paths[:maxLexicalNotes]
	}
	cs, err := r.Index.ChunksByPaths(paths)
	if err != nil {
		return nil, err
	}
	best := map[string]store.Chunk{}
	bestScore := map[string]float64{}
	for _, c := range cs {
		low := strings.ToLower(c.Breadcrumb + " " + c.Text)
		n := 0.0
		for _, t := range terms {
			if strings.Contains(low, t) {
				n++
			}
		}
		if s, ok := sem[c.ID]; ok {
			n += 1000 + float64(s) // a semantic hit of the same note wins
		}
		if _, seen := best[c.Path]; !seen || n > bestScore[c.Path] {
			best[c.Path], bestScore[c.Path] = c, n
		}
	}
	var ids []int64
	for _, p := range paths {
		if c, ok := best[p]; ok {
			ids = append(ids, c.ID)
		}
	}
	return ids, nil
}
