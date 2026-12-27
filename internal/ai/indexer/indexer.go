// Package indexer keeps one notebook's ai-<slug>.db and resident vector matrix
// in step with noteroot (design 6.1, 6.4, 11.5).
//
// The reconcile sweep (GET tree, then GET raw with the stored ETag for what
// changed) is the correctness path. Webhook events are only hints to re-read
// one path sooner. Locks are not announced by any event, so the purge does not
// wait for the sweep: any 423, 403 or 404 on a read purges that path (or the
// notebook, for an encryption lock) at once, and Search revalidates every
// chunk it is about to return.
package indexer

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"noteroot/internal/ai/chunker"
	"noteroot/internal/ai/embed"
	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/store"
	"noteroot/internal/ai/vecindex"
)

// MaxResults is the most chunks one Search returns, and so the most notes it
// revalidates (design 6.4: at most 12 requests).
const MaxResults = 12

// Errors, matched with errors.Is.
var (
	// ErrRefused: the notebook is flagged encrypted, or the flag is missing or
	// unknown (treated as encrypted). Nothing is indexed and nothing is served.
	ErrRefused = errors.New("indexer: notebook is encrypted or its flag is unknown; refusing to index")
	// ErrNotebookLocked: noteroot answered 423 for the notebook.
	ErrNotebookLocked = errors.New("indexer: notebook is locked")
	// ErrStopped: noteroot rejected the token (expired or revoked); the indexer
	// does nothing until the sidecar is restarted with a new token.
	ErrStopped = errors.New("indexer: stopped, the token was rejected")
)

// State is the coarse status shown by /health.
type State string

// States.
const (
	StateStarting    State = "starting"
	StateIdle        State = "idle"
	StateIndexing    State = "indexing"
	StatePaused      State = "paused"      // the embedder is down; retrying with backoff
	StateLocked      State = "locked"      // noteroot answered 423; nothing indexed
	StateRefused     State = "refused"     // encrypted, or the flag is missing or unknown
	StateUnavailable State = "unavailable" // noteroot cannot be reached
	StateStopped     State = "stopped"     // the token was rejected
)

// Reason codes accompany a State. They are fixed strings, never free text.
const (
	ReasonEncrypted        = "encrypted"
	ReasonFlagMissing      = "encrypted_flag_missing"
	ReasonEncryptionLocked = "encryption_locked"
	ReasonContentLocked    = "content_locked"
	ReasonTokenRejected    = "token_rejected"
	ReasonUnavailable      = "noteroot_unavailable"
	ReasonEmbedderDown     = "embedder_down"
)

// Source is the part of the noteroot API the indexer reads. nrclient.Client
// implements it.
type Source interface {
	Tree(ctx context.Context, slug string) (*nrclient.Tree, error)
	Raw(ctx context.Context, slug, notePath, ifNoneMatch string, maxBytes int64) (*nrclient.Raw, error)
}

// Embedder turns texts into vectors. embed.Client implements it.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Model() string
}

// Backoff bounds the wait between attempts while the embedder is down.
type Backoff struct{ Min, Max time.Duration }

// Options configure an Indexer.
type Options struct {
	Slug      string
	TokenName string // the sidecar's own actor is "token:<name>"
	Source    Source
	Embedder  Embedder
	Store     *store.Store
	Vec       *vecindex.Index // created when nil

	Ignored      func(path string) bool // the notebook's ignore globs
	MaxNoteBytes int64
	Chunk        chunker.Options

	Interval time.Duration // reconcile period, default 5 minutes
	Debounce time.Duration // webhook debounce, default 2 s
	Backoff  Backoff       // default 1 s to 1 minute

	// Sleep waits d or until ctx ends; tests inject a recorder. Jitter spreads d.
	Sleep  func(ctx context.Context, d time.Duration) error
	Jitter func(d time.Duration) time.Duration
	Log    *slog.Logger
}

// Hint is a webhook event reduced to what the indexer needs.
type Hint struct {
	Event string // note.write, note.delete, note.rename, note.restore
	Path  string
	From  string // note.rename: the old path
	Actor string
	SHA   string // data.sha of a write
}

// Status is the indexer's state for /health and the panel.
type Status struct {
	State         State
	Reason        string
	Files, Chunks int
	Failed        int // notes that could not be indexed in the last sweep
	Model         string
	LastReconcile time.Time
}

// Result is one retrieved chunk. The chunk's note was revalidated against
// noteroot by Search.
type Result struct {
	Chunk store.Chunk
	Score float32
}

// Indexer is safe for concurrent use; sweeps and hint jobs run one at a time.
type Indexer struct {
	slug, actor string
	src         Source
	emb         Embedder
	st          *store.Store
	vec         *vecindex.Index
	ignored     func(string) bool
	maxBytes    int64
	chunkOpt    chunker.Options
	interval    time.Duration
	debounce    time.Duration
	backoff     Backoff
	sleep       func(context.Context, time.Duration) error
	jitter      func(time.Duration) time.Duration
	log         *slog.Logger

	mu      sync.Mutex // one sweep or hint job at a time
	refused bool       // a read saw a lock, 403 or 404 (guarded by mu)

	smu    sync.Mutex
	status Status

	pmu     sync.Mutex
	pending map[string]Hint
	wake    chan struct{}
	force   chan struct{}
}

// New builds an Indexer. Call Load before Run to fill the resident matrix.
func New(o Options) *Indexer {
	ix := &Indexer{
		slug: o.Slug, actor: "token:" + o.TokenName, src: o.Source, emb: o.Embedder, st: o.Store, vec: o.Vec,
		ignored: o.Ignored, maxBytes: o.MaxNoteBytes, chunkOpt: o.Chunk, interval: o.Interval, debounce: o.Debounce,
		backoff: o.Backoff, sleep: o.Sleep, jitter: o.Jitter, log: o.Log,
		pending: map[string]Hint{}, wake: make(chan struct{}, 1), force: make(chan struct{}, 1),
		status: Status{State: StateStarting},
	}
	if ix.vec == nil {
		ix.vec = vecindex.New()
	}
	if ix.interval <= 0 {
		ix.interval = 5 * time.Minute
	}
	if ix.debounce <= 0 {
		ix.debounce = 2 * time.Second
	}
	if ix.backoff.Min <= 0 {
		ix.backoff.Min = time.Second
	}
	if ix.backoff.Max < ix.backoff.Min {
		ix.backoff.Max = time.Minute
	}
	if ix.sleep == nil {
		ix.sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	if ix.log == nil {
		ix.log = slog.New(slog.DiscardHandler)
	}
	ix.log = ix.log.With("notebook", o.Slug)
	ix.status.Model = ix.emb.Model()
	return ix
}

// Load fills the resident matrix from the store (at startup).
func (ix *Indexer) Load() error {
	byPath := map[string][]vecindex.Entry{}
	var order []string
	err := ix.st.LoadVectors(func(c store.Chunk) error {
		if _, ok := byPath[c.Path]; !ok {
			order = append(order, c.Path)
		}
		byPath[c.Path] = append(byPath[c.Path], vecindex.Entry{ChunkID: c.ID, Path: c.Path, Model: c.Model, Vec: c.Vec})
		return nil
	})
	if err != nil {
		return err
	}
	for _, p := range order {
		if err := ix.vec.Replace(p, byPath[p]); err != nil {
			ix.log.Warn("skipping unusable stored vectors", "err", err)
		}
	}
	ix.log.Info("resident matrix loaded", "rows", ix.vec.Len())
	return nil
}

// Status returns the current state with live counts.
func (ix *Indexer) Status() Status {
	ix.smu.Lock()
	s := ix.status
	ix.smu.Unlock()
	s.Files, s.Chunks, _ = ix.st.Counts()
	return s
}

func (ix *Indexer) setState(s State, reason string) {
	ix.smu.Lock()
	ix.status.State, ix.status.Reason = s, reason
	ix.smu.Unlock()
}

func (ix *Indexer) state() State {
	ix.smu.Lock()
	defer ix.smu.Unlock()
	return ix.status.State
}

// skipPath reports whether a notebook path is never indexed: not markdown,
// under ai/ or .notebook/, an unsafe path, or matching an ignore glob.
func (ix *Indexer) skipPath(p string) bool {
	if p == "" || p != path.Clean(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "../") || strings.Contains(p, "\\") {
		return true
	}
	if !strings.EqualFold(path.Ext(p), ".md") {
		return true
	}
	if strings.HasPrefix(p, "ai/") || strings.HasPrefix(p, ".notebook/") {
		return true
	}
	return ix.ignored != nil && ix.ignored(p)
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "ai-" + hex.EncodeToString(b)
}

func (ix *Indexer) purgePath(p, why string) {
	n, err := ix.st.DeletePath(p)
	if err != nil {
		ix.log.Error("purge failed; the path may still be in the index", "err", err)
	}
	ix.vec.Remove(p)
	ix.log.Info("purged note from the index", "reason", why, "chunks", n)
	ix.log.Debug("purged path", "path", p)
}

func (ix *Indexer) purgeAll(why string) {
	if err := ix.st.DeleteAll(); err != nil {
		ix.log.Error("purge failed; the notebook may still be in the index", "err", err)
	}
	ix.vec.Reset()
	ix.log.Info("purged notebook from the index", "reason", why)
}

// wide handles an error that concerns the whole notebook. It reports whether
// err was one, in which case the state is set and the second value is the error
// to return.
func (ix *Indexer) wide(err error) (error, bool) {
	switch {
	case errors.Is(err, nrclient.ErrTokenRejected):
		ix.setState(StateStopped, ReasonTokenRejected)
		ix.log.Error("token rejected, indexing stopped until the sidecar is restarted with a valid token", "err", err)
		return err, true
	case errors.Is(err, nrclient.ErrEncryptionLocked):
		ix.purgeAll("encryption_locked")
		ix.setState(StateLocked, ReasonEncryptionLocked)
		return fmt.Errorf("%w: %w", ErrNotebookLocked, err), true
	case errors.Is(err, nrclient.ErrEncryptedRefused):
		ix.purgeAll("encrypted")
		ix.setState(StateRefused, ReasonEncrypted)
		return fmt.Errorf("%w: %w", ErrRefused, err), true
	case errors.Is(err, nrclient.ErrUnavailable):
		ix.setState(StateUnavailable, ReasonUnavailable)
		ix.log.Warn("noteroot unavailable; not indexing and not answering from the index", "err", err)
		return err, true
	}
	return err, false
}

// listing reads the tree and applies every notebook-wide verdict: a lock, a
// 403 or 404, an encrypted or unknown flag purges the whole notebook and sets
// the state. A nil error means the tree is safe to index from.
func (ix *Indexer) listing(ctx context.Context) (*nrclient.Tree, error) {
	tree, err := ix.src.Tree(ctx, ix.slug)
	if err != nil {
		if errors.Is(err, nrclient.ErrLocked) || errors.Is(err, nrclient.ErrForbidden) || errors.Is(err, nrclient.ErrNotFound) {
			ix.purgeAll("content_locked")
			ix.setState(StateLocked, ReasonContentLocked)
			return nil, fmt.Errorf("%w: %w", ErrNotebookLocked, err)
		}
		if e, ok := ix.wide(err); ok {
			return nil, e
		}
		ix.setState(StateUnavailable, ReasonUnavailable)
		ix.log.Warn("listing failed; not indexing", "err", err)
		return nil, err
	}
	if tree.RootLocked {
		ix.purgeAll("content_locked")
		ix.setState(StateLocked, ReasonContentLocked)
		return nil, ErrNotebookLocked
	}
	switch {
	case tree.Encrypted == nil:
		ix.purgeAll("flag_missing")
		ix.setState(StateRefused, ReasonFlagMissing)
		ix.log.Warn("the encrypted flag is absent or unknown; treating the notebook as encrypted and refusing to index")
		return nil, fmt.Errorf("%w: flag missing", ErrRefused)
	case *tree.Encrypted:
		ix.purgeAll("encrypted")
		ix.setState(StateRefused, ReasonEncrypted)
		ix.log.Warn("the notebook is flagged encrypted; refusing to index")
		return nil, fmt.Errorf("%w: flagged encrypted", ErrRefused)
	}
	return tree, nil
}

// purgeGone drops every stored note that the tree no longer lists (deleted,
// or behind a lock: a locked folder's children are not listed) and returns the
// purged paths. The caller holds ix.mu.
func (ix *Indexer) purgeGone(tree *nrclient.Tree) []string {
	states, err := ix.st.States()
	if err != nil {
		ix.log.Error("cannot list stored notes to purge", "err", err)
		return nil
	}
	listed := map[string]bool{}
	for _, n := range tree.Notes {
		if !ix.skipPath(n.Path) {
			listed[n.Path] = true
		}
	}
	var gone []string
	for p := range states {
		if !listed[p] {
			gone = append(gone, p)
		}
	}
	sort.Strings(gone)
	for _, p := range gone {
		ix.purgePath(p, "vanished_or_locked")
	}
	return gone
}

// syncAfterLock runs when a read saw a lock, 403 or 404: one tree read and a
// purge of everything else that is no longer readable, so no row of a locked
// note outlives the request that noticed. The caller holds ix.mu.
func (ix *Indexer) syncAfterLock(ctx context.Context) {
	tree, err := ix.listing(ctx)
	if err != nil {
		return
	}
	ix.purgeGone(tree)
}

// Reconcile is the sweep: list the notebook, drop what vanished or got locked,
// and (re)index what changed.
func (ix *Indexer) Reconcile(ctx context.Context) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.state() == StateStopped {
		return ErrStopped
	}
	start := time.Now()
	ctx = nrclient.WithRequestID(ctx, newID())
	tree, err := ix.listing(ctx)
	if err != nil {
		return err
	}
	ix.setState(StateIndexing, "")

	states, err := ix.st.States()
	if err != nil {
		ix.setState(StateIdle, "")
		return err
	}
	want := map[string]nrclient.Note{}
	for _, n := range tree.Notes {
		if !ix.skipPath(n.Path) {
			want[n.Path] = n
		}
	}
	gone := ix.purgeGone(tree)
	for _, p := range gone {
		delete(states, p)
	}
	paths := make([]string, 0, len(want))
	for p := range want {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	model := ix.emb.Model()
	var indexed, skipped, failed int
	for _, p := range paths {
		n := want[p]
		st, have := states[p]
		if have && st.Size == n.Size && st.MTime == n.MTime &&
			((st.Status == store.StatusIndexed && st.ModelID == model) || strings.HasPrefix(st.Status, "skip:")) {
			continue
		}
		if n.Size > ix.maxBytes {
			if _, err := ix.st.ReplaceFile(store.FileState{Path: p, Size: n.Size, MTime: n.MTime, Status: "skip:too_large"}, nil); err != nil {
				failed++
				continue
			}
			ix.vec.Remove(p)
			skipped++
			continue
		}
		err := ix.withPause(ctx, func() error { return ix.indexOne(ctx, p, n.Size, n.MTime, st, have) })
		switch {
		case err == nil:
			if s, _, _ := ix.st.State(p); strings.HasPrefix(s.Status, "skip:") {
				skipped++
			} else {
				indexed++
			}
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			ix.setState(StateIdle, "")
			return err
		default:
			if e, ok := ix.wide(err); ok {
				return e
			}
			failed++
			ix.log.Warn("note not indexed; the next sweep retries it", "err", err)
			ix.log.Debug("note not indexed", "path", p)
		}
	}
	ix.smu.Lock()
	ix.status.State, ix.status.Reason, ix.status.Failed, ix.status.LastReconcile = StateIdle, "", failed, time.Now()
	ix.smu.Unlock()
	ix.log.Info("reconcile complete", "listed", len(tree.Notes), "indexed", indexed, "skipped", skipped,
		"purged", len(gone), "failed", failed, "duration_ms", time.Since(start).Milliseconds())
	return nil
}

// withPause runs f, and while the embedder is unavailable waits with
// exponential backoff and tries again. Indexing resumes where it stopped.
func (ix *Indexer) withPause(ctx context.Context, f func() error) error {
	delay := ix.backoff.Min
	paused := false
	for {
		err := f()
		if !errors.Is(err, embed.ErrUnavailable) {
			if paused {
				ix.setState(StateIndexing, "")
				ix.log.Info("embedder is back, indexing resumed")
			}
			return err
		}
		paused = true
		ix.setState(StatePaused, ReasonEmbedderDown)
		wait := delay
		if ix.jitter != nil {
			wait = ix.jitter(delay)
		}
		ix.log.Warn("embedder unavailable, indexing paused", "retry_in_ms", wait.Milliseconds())
		if err := ix.sleep(ctx, wait); err != nil {
			ix.setState(StateIdle, "")
			return err
		}
		delay = min(delay*2, ix.backoff.Max)
	}
}

func chunkHash(embedText string) string {
	sum := sha256.Sum256([]byte(embedText))
	return hex.EncodeToString(sum[:])
}

// indexOne fetches one note and replaces its chunks. size is -1 when unknown
// (a webhook job). A lock, 403 or 404 purges the path and is not an error.
func (ix *Indexer) indexOne(ctx context.Context, p string, size, mtime int64, st store.FileState, have bool) error {
	model := ix.emb.Model()
	inm := ""
	if have && st.ETag != "" && ((st.Status == store.StatusIndexed && st.ModelID == model) || strings.HasPrefix(st.Status, "skip:")) {
		inm = st.ETag
	}
	raw, err := ix.src.Raw(ctx, ix.slug, p, inm, ix.maxBytes)
	if err != nil {
		switch {
		case errors.Is(err, nrclient.ErrTooLarge):
			if _, e := ix.st.ReplaceFile(store.FileState{Path: p, Size: max(size, 0), MTime: mtime, Status: "skip:too_large"}, nil); e != nil {
				return e
			}
			ix.vec.Remove(p)
			return nil
		case errors.Is(err, nrclient.ErrLocked), errors.Is(err, nrclient.ErrForbidden), errors.Is(err, nrclient.ErrNotFound):
			ix.purgePath(p, "read_refused")
			ix.refused = true
			return nil
		}
		return err
	}
	if raw.NotModified {
		return ix.st.TouchState(p, size, mtime)
	}
	if size < 0 {
		size = int64(len(raw.Body))
	}
	fs := store.FileState{Path: p, ETag: raw.ETag, Size: size, MTime: mtime, ModelID: model, Status: store.StatusIndexed}
	doc, err := chunker.Parse(p, raw.Body, ix.chunkOpt)
	if reason := skipReason(doc, err); reason != "" {
		fs.Status, fs.ModelID = "skip:"+reason, ""
		if _, e := ix.st.ReplaceFile(fs, nil); e != nil {
			return e
		}
		ix.vec.Remove(p)
		return nil
	}
	have2, err := ix.st.VectorsByHash(p, model)
	if err != nil {
		return err
	}
	hashes := make([]string, len(doc.Chunks))
	var need []string
	for i, c := range doc.Chunks {
		hashes[i] = chunkHash(c.EmbedText)
		if _, ok := have2[hashes[i]]; !ok {
			need = append(need, c.EmbedText)
		}
	}
	fresh, err := ix.emb.Embed(ctx, need)
	if err != nil {
		return err
	}
	byHash := map[string][]float32{}
	for h, v := range have2 {
		byHash[h] = v
	}
	k := 0
	for i := range doc.Chunks {
		if _, ok := byHash[hashes[i]]; !ok {
			byHash[hashes[i]] = fresh[k]
			k++
		}
	}
	rows := make([]store.Chunk, len(doc.Chunks))
	for i, c := range doc.Chunks {
		rows[i] = store.Chunk{
			Ordinal: c.Ordinal, ByteStart: c.ByteStart, ByteEnd: c.ByteEnd, LineStart: c.LineStart, LineEnd: c.LineEnd,
			Breadcrumb: c.Breadcrumb, Title: doc.Meta.Title, Tags: doc.Meta.Tags, Text: c.Text, Hash: hashes[i],
			ETag: raw.ETag, Model: model, Vec: byHash[hashes[i]],
		}
	}
	saved, err := ix.st.ReplaceFile(fs, rows)
	if err != nil {
		return err
	}
	entries := make([]vecindex.Entry, len(saved))
	for i, c := range saved {
		entries[i] = vecindex.Entry{ChunkID: c.ID, Path: p, Model: model, Vec: c.Vec}
	}
	if err := ix.vec.Replace(p, entries); err != nil {
		ix.purgePath(p, "unusable_vectors")
		return err
	}
	return nil
}

func skipReason(doc chunker.Doc, err error) string {
	if errors.Is(err, chunker.ErrFrontmatter) {
		return "frontmatter"
	}
	return chunker.Skip(doc.Meta)
}

// Hint records a webhook event. It only queues a re-check of one path; the
// content always comes from the API. Events from the sidecar's own token, for
// ai/ or unsafe paths, and of other kinds are dropped.
func (ix *Indexer) Hint(h Hint) {
	switch h.Event {
	case "note.write", "note.restore", "note.delete", "note.rename":
	default:
		return
	}
	if h.Actor == ix.actor || ix.skipPath(h.Path) && !(h.Event == "note.rename" && h.From != "" && !ix.skipPath(h.From)) {
		return
	}
	ix.pmu.Lock()
	ix.pending[h.Path] = h
	ix.pmu.Unlock()
	select {
	case ix.wake <- struct{}{}:
	default:
	}
}

// Pending is the number of paths queued by hints.
func (ix *Indexer) Pending() int {
	ix.pmu.Lock()
	defer ix.pmu.Unlock()
	return len(ix.pending)
}

// Trigger asks Run for a sweep now.
func (ix *Indexer) Trigger() {
	select {
	case ix.force <- struct{}{}:
	default:
	}
}

// Drain processes the queued hints, one job per path. Hints are ignored until
// a sweep has found the notebook safe to index, and again whenever it is not.
func (ix *Indexer) Drain(ctx context.Context) {
	ix.pmu.Lock()
	jobs := ix.pending
	ix.pending = map[string]Hint{}
	ix.pmu.Unlock()
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if s := ix.state(); s != StateIdle && s != StateIndexing {
		return
	}
	paths := make([]string, 0, len(jobs))
	for p := range jobs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	ctx = nrclient.WithRequestID(ctx, newID())
	ix.refused = false
	defer func() {
		if ix.refused && ix.state() != StateStopped {
			ix.refused = false
			ix.syncAfterLock(ctx)
		}
	}()
	for _, p := range paths {
		if ctx.Err() != nil {
			return
		}
		h := jobs[p]
		if h.Event == "note.rename" && h.From != "" && !ix.skipPath(h.From) {
			ix.verifyGone(ctx, h.From)
		}
		if h.Event == "note.delete" && ix.skipPath(p) {
			continue
		}
		if ix.skipPath(p) {
			continue
		}
		st, have, err := ix.st.State(p)
		if err != nil {
			continue
		}
		if have && h.SHA != "" && h.SHA == st.ETag && st.Status == store.StatusIndexed {
			continue
		}
		err = ix.withPause(ctx, func() error { return ix.indexOne(ctx, p, -1, 0, st, have) })
		if err != nil {
			if _, ok := ix.wide(err); ok {
				return
			}
			ix.log.Warn("hinted note not indexed; the next sweep retries it", "err", err)
		}
	}
}

// verifyGone purges p only if noteroot confirms it is gone or locked; a hint
// alone (replayable by anyone who captured it) never deletes a row.
func (ix *Indexer) verifyGone(ctx context.Context, p string) {
	_, err := ix.src.Raw(ctx, ix.slug, p, "", ix.maxBytes)
	if errors.Is(err, nrclient.ErrLocked) || errors.Is(err, nrclient.ErrForbidden) || errors.Is(err, nrclient.ErrNotFound) {
		ix.purgePath(p, "renamed")
		ix.refused = true
	}
}

// Run sweeps at startup and every interval, and processes hints after the
// debounce, until ctx ends.
func (ix *Indexer) Run(ctx context.Context) {
	_ = ix.Reconcile(ctx)
	t := time.NewTimer(ix.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = ix.Reconcile(ctx)
			t.Reset(ix.interval)
		case <-ix.force:
			_ = ix.Reconcile(ctx)
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			t.Reset(ix.interval)
		case <-ix.wake:
			if ix.sleepDebounce(ctx) != nil {
				return
			}
			ix.Drain(ctx)
		}
	}
}

func (ix *Indexer) sleepDebounce(ctx context.Context) error {
	t := time.NewTimer(ix.debounce)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Search embeds the query, finds the nearest chunks and returns at most k
// (12) of them. Every note behind a chunk is revalidated through GET raw
// first: a lock, 403 or 404 purges it on the spot, a changed note drops the
// stale chunk and queues a re-read, and if noteroot cannot be reached nothing
// is returned (the index is not answered from blind).
func (ix *Indexer) Search(ctx context.Context, query string, k int) ([]Result, error) {
	if k <= 0 {
		return nil, nil
	}
	k = min(k, MaxResults)
	switch ix.state() {
	case StateStopped:
		return nil, ErrStopped
	case StateRefused:
		return nil, ErrRefused
	case StateLocked:
		return nil, ErrNotebookLocked
	}
	vs, err := ix.emb.Embed(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	hits := ix.vec.Search(vs[0], ix.emb.Model(), k)
	ids := make([]int64, len(hits))
	for i, h := range hits {
		ids[i] = h.ChunkID
	}
	chunks, err := ix.st.ChunksByID(ids)
	if err != nil {
		return nil, err
	}
	ctx = nrclient.WithRequestID(ctx, newID())
	valid := map[string]bool{}
	var out []Result
	refused := false
	defer func() {
		if refused {
			ix.mu.Lock()
			defer ix.mu.Unlock()
			ix.syncAfterLock(ctx)
		}
	}()
	for _, h := range hits {
		c, ok := chunks[h.ChunkID]
		if !ok {
			continue
		}
		v, seen := valid[c.Path]
		if !seen {
			if v, err = ix.revalidate(ctx, c, &refused); err != nil {
				return nil, err
			}
			valid[c.Path] = v
		}
		if v {
			c.Vec = nil
			out = append(out, Result{Chunk: c, Score: h.Score})
		}
	}
	return out, nil
}

// revalidate compares the note's current ETag with the one the chunk was built
// from. noteroot's GET raw answers 200 with an ETag header and ignores
// If-None-Match, so the header decides; a 304 is accepted too. *refused is set
// when the read saw a lock, 403 or 404.
func (ix *Indexer) revalidate(ctx context.Context, c store.Chunk, refused *bool) (bool, error) {
	raw, err := ix.src.Raw(ctx, ix.slug, c.Path, c.ETag, ix.maxBytes)
	switch {
	case err == nil && (raw.NotModified || raw.ETag == c.ETag):
		return true, nil
	case err == nil:
		ix.Hint(Hint{Event: "note.write", Path: c.Path})
		return false, nil
	case errors.Is(err, nrclient.ErrLocked), errors.Is(err, nrclient.ErrForbidden), errors.Is(err, nrclient.ErrNotFound):
		ix.purgePath(c.Path, "revalidation_refused")
		*refused = true
		return false, nil
	case errors.Is(err, nrclient.ErrTooLarge):
		ix.purgePath(c.Path, "grew_past_limit")
		return false, nil
	}
	if e, ok := ix.wide(err); ok {
		return false, e
	}
	return false, err
}
