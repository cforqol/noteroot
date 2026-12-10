package index

import "context"

// ProgressFunc receives how many notes a Build or Update has read so far
// and how many it found in the vault. It runs on the indexing goroutine
// between notes, so it must be cheap and must not call back into the index.
type ProgressFunc func(done, total int)

type progressKey struct{}

// WithProgress returns ctx carrying fn: Build and Update report to it while
// they read the vault (#222). A nil fn leaves ctx unchanged.
func WithProgress(ctx context.Context, fn ProgressFunc) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, progressKey{}, fn)
}

func reportProgress(ctx context.Context, done, total int) {
	if fn, ok := ctx.Value(progressKey{}).(ProgressFunc); ok {
		fn(done, total)
	}
}
