package indexer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/ai/chunker"
	"noteroot/internal/ai/embed"
	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/nrstub"
	"noteroot/internal/ai/store"
	"noteroot/internal/ai/vecindex"
)

const secretToken = "nrt_SECRET-TOKEN-VALUE"

// fakeEmb is a bag-of-words embedder that can be killed and revived.
type fakeEmb struct {
	mu        sync.Mutex
	down      bool
	calls     int
	texts     int
	failAfter int // fail every call after this many, -1 = never
}

func (f *fakeEmb) Model() string { return "fake-1" }

func (f *fakeEmb) Embed(_ context.Context, in []string) ([][]float32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.down || (f.failAfter >= 0 && f.calls > f.failAfter) {
		return nil, fmt.Errorf("%w: connection refused", embed.ErrUnavailable)
	}
	f.texts += len(in)
	out := make([][]float32, len(in))
	for i, s := range in {
		v := make([]float32, 32)
		v[0] = 0.01
		for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
			h := fnv.New32a()
			_, _ = h.Write([]byte(w))
			v[h.Sum32()%32]++
		}
		out[i] = v
	}
	return out, nil
}

func (f *fakeEmb) kill()   { f.mu.Lock(); f.down = true; f.mu.Unlock() }
func (f *fakeEmb) revive() { f.mu.Lock(); f.down = false; f.failAfter = -1; f.mu.Unlock() }
func (f *fakeEmb) textCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.texts
}

type env struct {
	t      *testing.T
	stub   *nrstub.Stub
	ix     *Indexer
	st     *store.Store
	vec    *vecindex.Index
	emb    *fakeEmb
	sleeps []time.Duration
	onSlp  func(n int)
	logs   *bytes.Buffer
}

func note(title string, words ...string) string {
	return "---\nid: 0193f2a4\ntitle: " + title + "\n---\n# " + title + "\n\n" + strings.Join(words, " ") + "\n"
}

func newEnv(t *testing.T, mutate func(*Options)) *env {
	t.Helper()
	e := &env{t: t, emb: &fakeEmb{failAfter: -1}, logs: &bytes.Buffer{}, vec: vecindex.New()}
	e.stub = nrstub.New(t, "work", secretToken)
	cl, err := nrclient.New(e.stub.URL(), secretToken, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	e.st, err = store.Open(filepath.Join(t.TempDir(), "ai"), "work")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.st.Close() })
	opt := Options{
		Slug: "work", TokenName: "sidecar", Source: cl, Embedder: e.emb, Store: e.st, Vec: e.vec,
		Ignored:      func(p string) bool { return strings.HasPrefix(p, "private/") },
		MaxNoteBytes: 4096, Chunk: chunker.DefaultOptions(),
		Interval: time.Hour, Debounce: 5 * time.Millisecond,
		Backoff: Backoff{Min: time.Second, Max: 8 * time.Second},
		Sleep: func(_ context.Context, d time.Duration) error {
			e.sleeps = append(e.sleeps, d)
			if e.onSlp != nil {
				e.onSlp(len(e.sleeps))
			}
			return nil
		},
		Log: slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if mutate != nil {
		mutate(&opt)
	}
	e.ix = New(opt)
	return e
}

func (e *env) reconcile() error {
	e.t.Helper()
	return e.ix.Reconcile(context.Background())
}

func (e *env) mustReconcile() {
	e.t.Helper()
	if err := e.reconcile(); err != nil {
		e.t.Fatalf("Reconcile: %v", err)
	}
}

func (e *env) counts() (files, chunks int) {
	e.t.Helper()
	f, c, err := e.st.Counts()
	if err != nil {
		e.t.Fatal(err)
	}
	return f, c
}

func (e *env) chunkPaths() []string {
	e.t.Helper()
	seen := map[string]bool{}
	err := e.st.LoadVectors(func(c store.Chunk) error { seen[c.Path] = true; return nil })
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (e *env) searchPaths(q string) []string {
	e.t.Helper()
	res, err := e.ix.Search(context.Background(), q, 5)
	if err != nil {
		e.t.Fatalf("Search: %v", err)
	}
	var out []string
	for _, r := range res {
		out = append(out, r.Chunk.Path)
	}
	return out
}

func TestReconcile_indexesNotesAndSkipsWhatItMust(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha", "apple"))
	e.stub.Put("sub/b.md", note("B", "beta", "banana"))
	e.stub.Put("c.txt", "not markdown")
	e.stub.Put("ai/answer.md", "---\nsource: ai\n---\nx\n")
	e.stub.Put(".notebook/state.md", "internal")
	e.stub.Put("private/z.md", note("Z", "zulu"))
	e.stub.Put("big.md", strings.Repeat("x", 5000))
	e.stub.Put("generated.md", "---\nsource: ai\n---\nmodel text\n")
	e.stub.Put("unreviewed.md", "---\ntags: [ai-unreviewed]\n---\nmodel text\n")
	e.stub.Put("broken.md", "---\ntitle: [unclosed\n---\ntext\n")
	e.mustReconcile()

	if got := strings.Join(e.chunkPaths(), ","); got != "a.md,sub/b.md" {
		t.Fatalf("indexed = %s", got)
	}
	asked := strings.Join(e.stub.RawPaths(), ",")
	for _, never := range []string{"c.txt", "ai/answer.md", ".notebook", "private/", "big.md"} {
		if strings.Contains(asked, never) {
			t.Errorf("fetched %s: %s", never, asked)
		}
	}
	st, _ := e.st.States()
	for p, want := range map[string]string{
		"big.md": "skip:too_large", "generated.md": "skip:ai_generated",
		"unreviewed.md": "skip:ai_unreviewed", "broken.md": "skip:frontmatter",
		"a.md": store.StatusIndexed,
	} {
		if st[p].Status != want {
			t.Errorf("%s status = %q, want %q", p, st[p].Status, want)
		}
	}
	for _, p := range []string{"c.txt", "ai/answer.md", ".notebook/state.md", "private/z.md"} {
		if _, ok := st[p]; ok {
			t.Errorf("%s has a state row", p)
		}
	}
	if s := e.ix.Status(); s.State != StateIdle || s.Files != 6 || s.Chunks != 2 || s.Model != "fake-1" {
		t.Errorf("status = %+v", s)
	}
}

func TestReconcile_unchangedNotebookCostsNoReadsAndNoEmbeds(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.stub.Put("b.md", note("B", "beta"))
	e.mustReconcile()
	reads, embeds := len(e.stub.RawPaths()), e.emb.textCount()
	e.mustReconcile()
	if len(e.stub.RawPaths()) != reads || e.emb.textCount() != embeds {
		t.Errorf("second sweep read %d more notes and embedded %d more chunks", len(e.stub.RawPaths())-reads, e.emb.textCount()-embeds)
	}
}

func TestReconcile_outOfBandEditIsCaughtAndOnlyNewChunksAreEmbedded(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.MaxNoteBytes = 64 << 10 })
	long := "# Top\n\n" + strings.Repeat("alpha beta gamma ", 200) + "\n\n# Second\n\n" + strings.Repeat("delta epsilon ", 200) + "\n"
	e.stub.Put("a.md", long)
	e.mustReconcile()
	before := e.emb.textCount()
	if before < 2 {
		t.Fatalf("expected a multi chunk note, got %d chunks", before)
	}
	// What git pull does: new content, new mtime, no event.
	e.stub.Put("a.md", strings.Replace(long, "delta epsilon", "omega sigma", 1))
	e.mustReconcile()
	if added := e.emb.textCount() - before; added < 1 || added >= before {
		t.Errorf("re-embedded %d of %d chunks", added, before)
	}
	if got := e.searchPaths("omega sigma"); len(got) == 0 || got[0] != "a.md" {
		t.Errorf("edit not searchable: %v", got)
	}
}

func TestReconcile_missedWebhookEventsAreRepairedBySweep(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("keep.md", note("K", "keep"))
	e.stub.Put("gone.md", note("G", "gone"))
	e.stub.Put("old/name.md", note("N", "renamed"))
	e.mustReconcile()
	// Create, delete and rename happen with no webhook delivered at all.
	e.stub.Put("fresh.md", note("F", "fresh"))
	e.stub.Remove("gone.md")
	e.stub.Remove("old/name.md")
	e.stub.Put("new/name.md", note("N", "renamed"))
	e.mustReconcile()
	if got := strings.Join(e.chunkPaths(), ","); got != "fresh.md,keep.md,new/name.md" {
		t.Errorf("after sweep: %s", got)
	}
	if e.vec.Len() != 3 {
		t.Errorf("resident matrix has %d rows", e.vec.Len())
	}
}

func TestReconcile_embedderKilledMidIndexPausesAndResumesWithBackoff(t *testing.T) {
	e := newEnv(t, nil)
	for i := 0; i < 6; i++ {
		e.stub.Put(fmt.Sprintf("n%d.md", i), note(fmt.Sprint("N", i), "word", fmt.Sprint("w", i)))
	}
	e.emb.failAfter = 2 // two notes go through, then the embedder dies
	var states []State
	e.onSlp = func(n int) {
		states = append(states, e.ix.Status().State)
		if n == 4 {
			e.emb.revive()
		}
	}
	e.mustReconcile()
	if fmt.Sprint(e.sleeps) != "[1s 2s 4s 8s]" {
		t.Errorf("backoff = %v", e.sleeps)
	}
	for _, s := range states {
		if s != StatePaused {
			t.Errorf("status while waiting = %s", s)
		}
	}
	if f, c := e.counts(); f != 6 || c != 6 || e.vec.Len() != 6 {
		t.Errorf("files=%d chunks=%d rows=%d", f, c, e.vec.Len())
	}
	if s := e.ix.Status(); s.State != StateIdle || s.Reason != "" {
		t.Errorf("final status = %+v", s)
	}
	if !strings.Contains(e.logs.String(), "embedder unavailable") {
		t.Errorf("no WARN for the outage:\n%s", e.logs)
	}
}

func TestReconcile_cancelDuringPauseStops(t *testing.T) {
	e := newEnv(t, func(o *Options) {
		o.Sleep = func(ctx context.Context, _ time.Duration) error { return context.Canceled }
	})
	e.stub.Put("a.md", note("A", "alpha"))
	e.emb.kill()
	if err := e.reconcile(); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestReconcile_encryptedFlagMissingMeansRefuse(t *testing.T) {
	for name, tc := range map[string]struct {
		mode   string
		reason string
	}{
		"absent": {nrstub.FlagAbsent, ReasonFlagMissing},
		"string": {nrstub.FlagString, ReasonFlagMissing},
		"true":   {nrstub.FlagTrue, ReasonEncrypted},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.stub.Put("a.md", note("A", "alpha"))
			e.stub.SetEncrypted(tc.mode)
			if err := e.reconcile(); !errors.Is(err, ErrRefused) {
				t.Fatalf("err = %v", err)
			}
			if f, c := e.counts(); f != 0 || c != 0 {
				t.Errorf("rows left: %d %d", f, c)
			}
			if got := e.stub.RawPaths(); len(got) != 0 {
				t.Errorf("read notes of a refused notebook: %v", got)
			}
			if s := e.ix.Status(); s.State != StateRefused || s.Reason != tc.reason {
				t.Errorf("status = %+v", s)
			}
		})
	}
}

func TestReconcile_apiErrorRefusesToIndexButKeepsWhatIsThere(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.mustReconcile()
	e.stub.SetDown(true)
	if err := e.reconcile(); !errors.Is(err, nrclient.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if s := e.ix.Status(); s.State != StateUnavailable || s.Reason != ReasonUnavailable {
		t.Errorf("status = %+v", s)
	}
	e.stub.Put("b.md", note("B", "beta"))
	if got := e.chunkPaths(); len(got) != 1 {
		t.Errorf("indexed during an outage: %v", got)
	}
	// With noteroot unreachable the index must not answer: nothing can be revalidated.
	if _, err := e.ix.Search(context.Background(), "alpha", 5); !errors.Is(err, nrclient.ErrUnavailable) {
		t.Errorf("Search during outage: %v", err)
	}
	e.stub.SetDown(false)
	e.mustReconcile()
	if got := strings.Join(e.chunkPaths(), ","); got != "a.md,b.md" {
		t.Errorf("after recovery: %s", got)
	}
}

func TestTransition_encryptingLaterPurgesOnNextListing(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.mustReconcile()
	e.stub.SetEncrypted(nrstub.FlagTrue)
	if err := e.reconcile(); !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
	if f, c := e.counts(); f != 0 || c != 0 || e.vec.Len() != 0 {
		t.Errorf("rows left: files=%d chunks=%d vec=%d", f, c, e.vec.Len())
	}
	e.stub.SetEncrypted(nrstub.FlagFalse) // decrypted again: indexing resumes
	e.mustReconcile()
	if f, _ := e.counts(); f != 1 {
		t.Errorf("not resumed: %d", f)
	}
}

func TestTransition_lockedNotebookAtSweepPurgesAndResumes(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.mustReconcile()
	readsBefore := len(e.stub.RawPaths())
	e.stub.LockNotebook(true)
	if err := e.reconcile(); !errors.Is(err, ErrNotebookLocked) {
		t.Fatalf("err = %v", err)
	}
	if f, c := e.counts(); f != 0 || c != 0 || e.vec.Len() != 0 {
		t.Errorf("rows left: %d %d %d", f, c, e.vec.Len())
	}
	if s := e.ix.Status(); s.State != StateLocked || s.Reason != ReasonEncryptionLocked {
		t.Errorf("status = %+v", s)
	}
	if got := e.stub.RawPaths(); len(got) != readsBefore {
		t.Errorf("read while locked: %v", got)
	}
	e.stub.LockNotebook(false)
	e.mustReconcile()
	if s := e.ix.Status(); s.State != StateIdle {
		t.Errorf("status after unlock = %+v", s)
	}
	if f, _ := e.counts(); f != 1 {
		t.Errorf("not re-indexed: %d", f)
	}
}

// Lock tests per level: lock after indexing, then ask, with no sweep in between.
func TestLockPerLevel_searchPurgesWithinTheRequest(t *testing.T) {
	levels := map[string]struct {
		lock      func(e *env)
		locked    []string
		notebook  bool
		wantFiles int
	}{
		"note":     {func(e *env) { e.stub.LockPath("dir/b.md") }, []string{"dir/b.md"}, false, 2},
		"folder":   {func(e *env) { e.stub.LockPath("dir") }, []string{"dir/b.md", "dir/c.md"}, false, 1},
		"notebook": {func(e *env) { e.stub.LockNotebook(true) }, []string{"a.md", "dir/b.md", "dir/c.md"}, true, 0},
	}
	for name, lv := range levels {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.stub.Put("a.md", note("A", "shared", "alpha"))
			e.stub.Put("dir/b.md", note("B", "shared", "beta"))
			e.stub.Put("dir/c.md", note("C", "shared", "gamma"))
			e.mustReconcile()
			if err := e.st.PutRun(store.Run{ID: "r1", CreatedAt: 1, Status: "done", Answer: "locked text"}, []string{"dir/b.md"}); err != nil {
				t.Fatal(err)
			}
			treeCalls := e.stub.Calls("tree")
			lv.lock(e)
			res, err := e.ix.Search(context.Background(), "shared", 5)
			if lv.notebook {
				if !errors.Is(err, ErrNotebookLocked) {
					t.Fatalf("err = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			for _, r := range res {
				for _, p := range lv.locked {
					if r.Chunk.Path == p {
						t.Errorf("locked chunk returned: %s", p)
					}
				}
			}
			if e.stub.Calls("tree") > treeCalls+1 {
				t.Error("more than the one lock-triggered listing ran: the purge must not depend on the sweep")
			}
			st, _ := e.st.States()
			for _, p := range lv.locked {
				if _, ok := st[p]; ok {
					t.Errorf("file_state row for %s remains", p)
				}
			}
			if f, _ := e.counts(); f != lv.wantFiles {
				t.Errorf("files = %d, want %d", f, lv.wantFiles)
			}
			if got := e.chunkPaths(); len(got) != lv.wantFiles {
				t.Errorf("chunk rows for %v", got)
			}
			if e.vec.Len() != lv.wantFiles {
				t.Errorf("resident rows = %d, want %d", e.vec.Len(), lv.wantFiles)
			}
			if runs, _ := e.st.RunCount(); runs != 0 && contains(lv.locked, "dir/b.md") {
				t.Errorf("run row citing a locked note remains")
			}
			if lv.notebook {
				if s := e.ix.Status(); s.State != StateLocked {
					t.Errorf("status = %+v", s)
				}
			}
		})
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestLockPerLevel_sweepPurgesLockedNodes(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.stub.Put("dir/b.md", note("B", "beta"))
	e.stub.Put("dir/deep/c.md", note("C", "gamma"))
	e.stub.Put("n.md", note("N", "delta"))
	e.mustReconcile()
	e.stub.LockPath("dir")
	e.stub.LockPath("n.md")
	e.mustReconcile()
	if got := strings.Join(e.chunkPaths(), ","); got != "a.md" {
		t.Errorf("after lock: %s", got)
	}
	e.stub.UnlockPath("dir")
	e.mustReconcile()
	if got := strings.Join(e.chunkPaths(), ","); got != "a.md,dir/b.md,dir/deep/c.md" {
		t.Errorf("after unlock: %s", got)
	}
}

func TestSearch_forbiddenAndMissingNotesArePurged(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "shared"))
	e.stub.Put("b.md", note("B", "shared"))
	e.mustReconcile()
	e.stub.Remove("b.md") // 404 on revalidation
	res, err := e.ix.Search(context.Background(), "shared", 5)
	if err != nil || len(res) != 1 || res[0].Chunk.Path != "a.md" {
		t.Fatalf("res = %v %v", res, err)
	}
	if got := strings.Join(e.chunkPaths(), ","); got != "a.md" {
		t.Errorf("rows = %s", got)
	}
}

func TestSearch_encryptedRefusalFromRawPurgesEverything(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "shared"))
	e.mustReconcile()
	e.stub.SetEncrypted(nrstub.FlagTrue)
	if _, err := e.ix.Search(context.Background(), "shared", 5); !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v", err)
	}
	if f, c := e.counts(); f != 0 || c != 0 {
		t.Errorf("rows left: %d %d", f, c)
	}
}

func TestSearch_changedNoteIsDroppedAndQueuedForReindex(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "shared", "old"))
	e.mustReconcile()
	e.stub.Put("a.md", note("A", "shared", "new"))
	res, err := e.ix.Search(context.Background(), "shared", 5)
	if err != nil || len(res) != 0 {
		t.Fatalf("stale chunk served: %v %v", res, err)
	}
	if e.ix.Pending() != 1 {
		t.Errorf("pending = %d", e.ix.Pending())
	}
	e.ix.Drain(context.Background())
	if got := e.searchPaths("shared new"); len(got) != 1 {
		t.Errorf("after reindex: %v", got)
	}
}

func TestSearch_revalidatesAtMostTwelveNotes(t *testing.T) {
	e := newEnv(t, nil)
	for i := 0; i < 30; i++ {
		e.stub.Put(fmt.Sprintf("n%02d.md", i), note("N", "shared"))
	}
	e.mustReconcile()
	before := len(e.stub.RawPaths())
	res, err := e.ix.Search(context.Background(), "shared", 50)
	if err != nil || len(res) != 12 {
		t.Fatalf("res=%d err=%v", len(res), err)
	}
	if n := len(e.stub.RawPaths()) - before; n > 12 {
		t.Errorf("%d revalidation requests", n)
	}
}

func TestSearch_citationOffsetsMatchTheRawBytes(t *testing.T) {
	e := newEnv(t, nil)
	body := "---\nid: 0193f2a4-injected\ntitle: Raft\ntags: [a]\n---\n# Raft\n\nleader election needs a quorum\n\n## Logs\n\nreplicated log entries\n"
	e.stub.Put("raft.md", body)
	e.mustReconcile()
	cl, _ := nrclient.New(e.stub.URL(), secretToken, time.Second)
	raw, err := cl.Raw(context.Background(), "work", "raft.md", "", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.ix.Search(context.Background(), "quorum leader", 5)
	if err != nil || len(res) == 0 {
		t.Fatalf("%v %v", res, err)
	}
	for _, r := range res {
		c := r.Chunk
		if string(raw.Body[c.ByteStart:c.ByteEnd]) != c.Text || c.ETag != raw.ETag {
			t.Errorf("offsets %d-%d do not address the fetched bytes", c.ByteStart, c.ByteEnd)
		}
		if c.LineStart < 6 {
			t.Errorf("line %d is inside the frontmatter", c.LineStart)
		}
	}
}

func TestSearch_topFiveHoldsTheNoteForTenQuestions(t *testing.T) {
	e := newEnv(t, nil)
	topics := []string{"raft consensus leader", "sourdough starter flour", "kubernetes pod scheduler", "marathon training pace",
		"tax return deduction", "guitar chord progression", "garden tomato blight", "sqlite wal checkpoint", "espresso grind extraction", "telescope aperture focal"}
	for i, tp := range topics {
		e.stub.Put(fmt.Sprintf("t%d.md", i), note(fmt.Sprint("Topic", i), tp, "general filler words about everything"))
	}
	for i := 0; i < 20; i++ {
		e.stub.Put(fmt.Sprintf("noise%d.md", i), note("Noise", "random", fmt.Sprint("filler", i), "general filler words"))
	}
	e.mustReconcile()
	for i, tp := range topics {
		got := e.searchPaths("how does " + tp + " work")
		if !contains(got, fmt.Sprintf("t%d.md", i)) {
			t.Errorf("question %d: top5 = %v", i, got)
		}
	}
}

func TestSourceAINoteMovedOutOfAIIsNotIndexedUntilReviewed(t *testing.T) {
	e := newEnv(t, nil)
	gen := "---\nsource: ai\nmodel: m\ntags: [ai, ai-unreviewed]\n---\nunreviewed model text\n"
	e.stub.Put("ai/answer.md", gen)
	e.mustReconcile()
	e.stub.Remove("ai/answer.md")
	e.stub.Put("notes/answer.md", gen) // moved: nothing was stripped
	e.mustReconcile()
	if got := e.chunkPaths(); len(got) != 0 {
		t.Fatalf("unreviewed AI text indexed: %v", got)
	}
	e.stub.Put("notes/answer.md", "---\nmodel: m\ntags: [ai]\n---\nreviewed text\n") // Mark reviewed
	e.mustReconcile()
	if got := strings.Join(e.chunkPaths(), ","); got != "notes/answer.md" {
		t.Errorf("after review: %s", got)
	}
}

func TestTokenExpiry_stopsCleanlyWithoutRetryStorm(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.mustReconcile()
	e.stub.ExpireToken()
	if err := e.reconcile(); !errors.Is(err, nrclient.ErrTokenRejected) {
		t.Fatalf("err = %v", err)
	}
	s := e.ix.Status()
	if s.State != StateStopped || s.Reason != ReasonTokenRejected {
		t.Fatalf("status = %+v", s)
	}
	calls := e.stub.Calls("tree") + e.stub.Calls("raw")
	for i := 0; i < 5; i++ {
		if err := e.reconcile(); !errors.Is(err, ErrStopped) {
			t.Errorf("sweep after stop: %v", err)
		}
		e.ix.Hint(Hint{Event: "note.write", Path: "a.md"})
		e.ix.Drain(context.Background())
	}
	if _, err := e.ix.Search(context.Background(), "alpha", 3); !errors.Is(err, ErrStopped) {
		t.Errorf("Search after stop: %v", err)
	}
	if n := e.stub.Calls("tree") + e.stub.Calls("raw"); n != calls {
		t.Errorf("%d requests after the token was rejected", n-calls)
	}
	if e.sleeps != nil {
		t.Errorf("slept (retried) after a rejected token: %v", e.sleeps)
	}
	if !strings.Contains(e.logs.String(), "token rejected") {
		t.Errorf("no ERROR for the rejected token:\n%s", e.logs)
	}
}

func TestHints(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.stub.Put("old.md", note("O", "omega"))
	e.mustReconcile()
	reads := len(e.stub.RawPaths())

	// Ignored: own actor, ai/ paths, other events, non-markdown, ignored globs.
	for _, h := range []Hint{
		{Event: "note.write", Path: "x.md", Actor: "token:sidecar"},
		{Event: "note.write", Path: "ai/x.md"},
		{Event: "note.write", Path: "../x.md"},
		{Event: "folder.create", Path: "x.md"},
		{Event: "note.write", Path: "x.txt"},
		{Event: "note.write", Path: "private/x.md"},
	} {
		e.ix.Hint(h)
	}
	if e.ix.Pending() != 0 {
		t.Fatalf("pending = %d", e.ix.Pending())
	}

	// A write with the hash we already hold is deduplicated without a read.
	st, _, _ := e.st.State("a.md")
	e.ix.Hint(Hint{Event: "note.write", Path: "a.md", SHA: st.ETag})
	e.ix.Hint(Hint{Event: "note.write", Path: "a.md", SHA: st.ETag})
	e.ix.Drain(context.Background())
	if len(e.stub.RawPaths()) != reads {
		t.Error("duplicate hint caused a read")
	}

	e.stub.Put("new.md", note("N", "novel"))
	e.stub.Remove("old.md")
	e.stub.Put("moved.md", note("M", "moved"))
	e.stub.Remove("a.md")
	e.ix.Hint(Hint{Event: "note.write", Path: "new.md"})
	e.ix.Hint(Hint{Event: "note.write", Path: "new.md"}) // one job per path
	e.ix.Hint(Hint{Event: "note.delete", Path: "old.md"})
	e.ix.Hint(Hint{Event: "note.rename", Path: "moved.md", From: "a.md"})
	if e.ix.Pending() != 3 {
		t.Fatalf("pending = %d", e.ix.Pending())
	}
	e.ix.Drain(context.Background())
	if got := strings.Join(e.chunkPaths(), ","); got != "moved.md,new.md" {
		t.Errorf("after hints: %s", got)
	}
	e.mustReconcile() // the next sweep settles mtimes without re-embedding
	before := e.emb.textCount()
	e.mustReconcile()
	if e.emb.textCount() != before {
		t.Error("sweep re-embedded")
	}
}

func TestHints_ignoredUntilTheFirstSweepAndWhileLocked(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.ix.Hint(Hint{Event: "note.write", Path: "a.md"})
	e.ix.Drain(context.Background())
	if len(e.stub.RawPaths()) != 0 {
		t.Error("hint acted on before the first sweep decided the notebook is safe")
	}
	e.stub.LockNotebook(true)
	_ = e.reconcile()
	e.ix.Hint(Hint{Event: "note.write", Path: "a.md"})
	e.ix.Drain(context.Background())
	if len(e.stub.RawPaths()) != 0 {
		t.Error("hint read a locked notebook")
	}
}

func TestRun_sweepsHintsAndStops(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Interval = 20 * time.Millisecond })
	e.stub.Put("a.md", note("A", "alpha"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.ix.Run(ctx); close(done) }()
	waitFor(t, func() bool { f, _ := e.counts(); return f == 1 })
	e.stub.Put("b.md", note("B", "beta"))
	waitFor(t, func() bool { f, _ := e.counts(); return f == 2 }) // the interval, no webhook
	e.stub.Remove("a.md")
	e.ix.Hint(Hint{Event: "note.delete", Path: "a.md"})
	waitFor(t, func() bool { f, _ := e.counts(); return f == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestRun_triggerForcesASweep(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.ix.Run(ctx)
	waitFor(t, func() bool { f, _ := e.counts(); return f == 1 })
	e.stub.Put("b.md", note("B", "beta"))
	e.ix.Trigger()
	waitFor(t, func() bool { f, _ := e.counts(); return f == 2 })
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("condition not reached in time")
}

func TestLoad_fillsTheResidentMatrixFromTheStore(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.stub.Put("b.md", note("B", "beta"))
	e.mustReconcile()
	fresh := vecindex.New()
	ix2 := New(Options{Slug: "work", TokenName: "s", Source: e.ix.src, Embedder: e.emb, Store: e.st, Vec: fresh, Chunk: chunker.DefaultOptions(), MaxNoteBytes: 4096})
	if err := ix2.Load(); err != nil || fresh.Len() != 2 {
		t.Errorf("Load: %v rows=%d", err, fresh.Len())
	}
}

func TestReconcile_permanentEmbedFailureIsRetriedNextSweepNotForever(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.stub.Put("b.md", note("B", "beta"))
	bad := &failOne{fakeEmb: e.emb, poison: "alpha"}
	e.ix.emb = bad
	e.mustReconcile()
	if got := strings.Join(e.chunkPaths(), ","); got != "b.md" {
		t.Fatalf("indexed = %s", got)
	}
	if s := e.ix.Status(); s.Failed != 1 || s.State != StateIdle {
		t.Errorf("status = %+v", s)
	}
	bad.poison = ""
	e.mustReconcile()
	if got := strings.Join(e.chunkPaths(), ","); got != "a.md,b.md" {
		t.Errorf("after fix: %s", got)
	}
}

type failOne struct {
	*fakeEmb
	poison string
}

func (f *failOne) Embed(ctx context.Context, in []string) ([][]float32, error) {
	for _, s := range in {
		if f.poison != "" && strings.Contains(s, f.poison) {
			return nil, &embed.StatusError{Code: 400}
		}
	}
	return f.fakeEmb.Embed(ctx, in)
}

func TestLogs_carryNoTokenAndNoNoteText(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "ZEBRA-NOTE-TEXT"))
	e.mustReconcile()
	e.stub.LockPath("a.md")
	_, _ = e.ix.Search(context.Background(), "ZEBRA-QUESTION", 3)
	e.stub.ExpireToken()
	_ = e.reconcile()
	out := e.logs.String()
	for _, bad := range []string{secretToken, "ZEBRA-NOTE-TEXT", "ZEBRA-QUESTION"} {
		if strings.Contains(out, bad) {
			t.Errorf("log leaks %q", bad)
		}
	}
	for _, want := range []string{"reconcile complete", "purged", "notebook=work"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}

func TestSearch_edgeCases(t *testing.T) {
	e := newEnv(t, nil)
	if res, err := e.ix.Search(context.Background(), "q", 0); err != nil || res != nil {
		t.Errorf("k=0: %v %v", res, err)
	}
	e.emb.kill()
	if _, err := e.ix.Search(context.Background(), "q", 3); !errors.Is(err, embed.ErrUnavailable) {
		t.Errorf("embedder down: %v", err)
	}
	e.emb.revive()
	e.stub.Put("a.md", note("A", "alpha"))
	if res, err := e.ix.Search(context.Background(), "alpha", 3); err != nil || len(res) != 0 {
		t.Errorf("before the first sweep: %v %v", res, err)
	}
}

func TestStatus_beforeFirstSweep(t *testing.T) {
	e := newEnv(t, nil)
	if s := e.ix.Status(); s.State != StateStarting {
		t.Errorf("status = %+v", s)
	}
}

// memSource serves notes from memory, for the size benchmark without HTTP.
type memSource struct {
	files map[string]string
	order []string
}

func (m *memSource) Tree(context.Context, string) (*nrclient.Tree, error) {
	f := false
	t := &nrclient.Tree{Encrypted: &f}
	for _, p := range m.order {
		t.Notes = append(t.Notes, nrclient.Note{Path: p, Size: int64(len(m.files[p])), MTime: 1})
	}
	return t, nil
}

func (m *memSource) Raw(_ context.Context, _, p, _ string, _ int64) (*nrclient.Raw, error) {
	return &nrclient.Raw{Body: []byte(m.files[p]), ETag: nrstub.ETag(m.files[p])}, nil
}

func buildNotes(tb testing.TB, notes int) (*Indexer, *store.Store, *vecindex.Index) {
	tb.Helper()
	ms := &memSource{files: map[string]string{}}
	for i := 0; i < notes; i++ {
		var b strings.Builder
		for h := 0; h < 5; h++ {
			fmt.Fprintf(&b, "# Heading %d of note %d\n\n%s\n\n", h, i, strings.Repeat(fmt.Sprintf("content%d word%d ", i, h), 40))
		}
		p := fmt.Sprintf("d%d/n%d.md", i%40, i)
		ms.files[p] = b.String()
		ms.order = append(ms.order, p)
	}
	st, err := store.Open(filepath.Join(tb.TempDir(), "ai"), "work")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = st.Close() })
	vec := vecindex.New()
	opt := chunker.OptionsFor(1200)
	opt.TargetMin = 1 // one chunk per heading section: 5 per note
	ix := New(Options{Slug: "work", TokenName: "s", Source: ms, Embedder: &fakeEmb{failAfter: -1}, Store: st, Vec: vec,
		MaxNoteBytes: 1 << 20, Chunk: opt, Backoff: Backoff{Min: time.Second, Max: time.Second}})
	return ix, st, vec
}

func TestReconcile_bulkBuildIsFast(t *testing.T) {
	ix, st, vec := buildNotes(t, 100) // 500 chunks; the 10k phase 1 exit is BenchmarkReconcile10kChunks
	start := time.Now()
	if err := ix.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	_, chunks, _ := st.Counts()
	if chunks < 500 || vec.Len() != chunks {
		t.Fatalf("chunks=%d rows=%d", chunks, vec.Len())
	}
	t.Logf("%d chunks in %v with a fake embedder", chunks, took)
	if took > 20*time.Second { // about 0.2 s plain; the 10k exit criterion is 10 minutes
		t.Errorf("%d chunks took %v", chunks, took)
	}
}

// BenchmarkReconcile10kChunks is the phase 1 exit: a 10k-chunk index (2,000
// notes of five sections) builds from scratch, embedder faked.
func BenchmarkReconcile10kChunks(b *testing.B) {
	for i := 0; i < b.N; i++ {
		ix, _, _ := buildNotes(b, 2000)
		if err := ix.Reconcile(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

// scripted wraps a Source and fails chosen calls.
type scripted struct {
	Source
	treeErr error
	tree    *nrclient.Tree
	rawErr  map[string]error
}

func (s *scripted) Tree(ctx context.Context, slug string) (*nrclient.Tree, error) {
	if s.treeErr != nil {
		return nil, s.treeErr
	}
	if s.tree != nil {
		return s.tree, nil
	}
	return s.Source.Tree(ctx, slug)
}

func (s *scripted) Raw(ctx context.Context, slug, p, inm string, max int64) (*nrclient.Raw, error) {
	if err := s.rawErr[p]; err != nil {
		return nil, err
	}
	return s.Source.Raw(ctx, slug, p, inm, max)
}

func TestReconcile_treeLevelFailures(t *testing.T) {
	cases := map[string]struct {
		err   error
		tree  *nrclient.Tree
		want  error
		state State
	}{
		"content lock 423":   {err: nrclient.ErrLocked, want: ErrNotebookLocked, state: StateLocked},
		"root locked":        {tree: &nrclient.Tree{RootLocked: true}, want: ErrNotebookLocked, state: StateLocked},
		"enc refused 403":    {err: nrclient.ErrEncryptedRefused, want: ErrRefused, state: StateRefused},
		"unavailable":        {err: nrclient.ErrUnavailable, want: nrclient.ErrUnavailable, state: StateUnavailable},
		"unclassified error": {err: errors.New("weird"), state: StateUnavailable},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.stub.Put("a.md", note("A", "alpha"))
			e.mustReconcile()
			e.ix.src = &scripted{Source: e.ix.src, treeErr: tc.err, tree: tc.tree}
			err := e.reconcile()
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("err = %v", err)
			}
			if s := e.ix.Status().State; s != tc.state {
				t.Errorf("state = %s", s)
			}
			if tc.state == StateLocked || tc.state == StateRefused {
				if f, _ := e.counts(); f != 0 {
					t.Errorf("rows left: %d", f)
				}
			}
		})
	}
}

func TestIndexOne_rawFailures(t *testing.T) {
	e := newEnv(t, nil)
	names := []string{"big.md", "forbid.md", "gone.md", "flaky.md", "pw.md"}
	for _, p := range names {
		e.stub.Put(p, note(p, "content"))
	}
	e.mustReconcile()
	for _, p := range names {
		e.stub.Put(p, note(p, "changed")) // a new mtime forces a read
	}
	e.ix.src = &scripted{Source: e.ix.src, rawErr: map[string]error{
		"big.md": nrclient.ErrTooLarge, "forbid.md": nrclient.ErrForbidden, "gone.md": nrclient.ErrNotFound,
		"flaky.md": errors.New("boom"),
	}}
	e.mustReconcile()
	st, _ := e.st.States()
	if st["big.md"].Status != "skip:too_large" {
		t.Errorf("big = %+v", st["big.md"])
	}
	if _, ok := st["forbid.md"]; ok {
		t.Error("403 note kept")
	}
	if _, ok := st["gone.md"]; ok {
		t.Error("404 note kept")
	}
	if s := e.ix.Status(); s.Failed != 1 {
		t.Errorf("failed = %d", s.Failed)
	}
	e.ix.src.(*scripted).rawErr = map[string]error{"pw.md": nrclient.ErrTokenRejected}
	e.stub.Put("pw.md", note("pw", "again"))
	if err := e.reconcile(); !errors.Is(err, nrclient.ErrTokenRejected) {
		t.Errorf("token rejected mid sweep: %v", err)
	}
	if e.ix.Status().State != StateStopped {
		t.Error("not stopped")
	}
}

func TestReconcile_oversizeInTreeIsSkippedWithoutARead(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("huge.md", strings.Repeat("x", 5000))
	e.mustReconcile()
	if len(e.stub.RawPaths()) != 0 {
		t.Error("oversize note was fetched")
	}
	if st, _, _ := e.st.State("huge.md"); st.Status != "skip:too_large" {
		t.Errorf("state = %+v", st)
	}
	e.mustReconcile() // recorded: not examined again
	if len(e.stub.RawPaths()) != 0 {
		t.Error("re-read")
	}
}

func TestHints_renameDeleteAndErrorPaths(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.mustReconcile()
	e.stub.Remove("a.md")
	e.stub.Put("b.md", note("B", "beta"))
	e.ix.Hint(Hint{Event: "note.rename", Path: "b.md", From: "a.md"})
	e.ix.Hint(Hint{Event: "note.write", Path: "ai/x.md"}) // dropped
	e.ix.Drain(context.Background())
	if got := strings.Join(e.chunkPaths(), ","); got != "b.md" {
		t.Errorf("after rename: %s", got)
	}
	// A rename into ai/ removes the old path and indexes nothing new.
	e.ix.Hint(Hint{Event: "note.rename", Path: "ai/b.md", From: "b.md"})
	e.stub.Remove("b.md")
	e.ix.Drain(context.Background())
	if got := e.chunkPaths(); len(got) != 0 {
		t.Errorf("after move into ai: %v", got)
	}
	// A token rejection during a hint job stops the indexer.
	e.ix.src = &scripted{Source: e.ix.src, rawErr: map[string]error{"c.md": nrclient.ErrTokenRejected}}
	e.ix.Hint(Hint{Event: "note.write", Path: "c.md"})
	e.ix.Drain(context.Background())
	if e.ix.Status().State != StateStopped {
		t.Error("hint job did not stop on a rejected token")
	}
	// A cancelled context ends the drain.
	e2 := newEnv(t, nil)
	e2.stub.Put("a.md", note("A", "alpha"))
	e2.mustReconcile()
	e2.ix.Hint(Hint{Event: "note.write", Path: "a.md"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e2.ix.Drain(ctx)
}

func TestHints_transientFailureIsLoggedAndSweepRetries(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.mustReconcile()
	e.ix.src = &scripted{Source: e.ix.src, rawErr: map[string]error{"a.md": errors.New("boom")}}
	e.ix.Hint(Hint{Event: "note.write", Path: "a.md"})
	e.ix.Drain(context.Background())
	if !strings.Contains(e.logs.String(), "hinted note not indexed") {
		t.Error("no WARN for the failed hint")
	}
}

func TestSearch_gatesAndRevalidationFailures(t *testing.T) {
	fail := func(err error) func(e *env) {
		return func(e *env) {
			e.ix.src = &scripted{Source: e.ix.src, rawErr: map[string]error{"a.md": err}}
		}
	}
	for name, tc := range map[string]struct {
		set    func(e *env)
		want   error
		anyErr bool
		purged bool
	}{
		"stopped":                           {set: func(e *env) { e.ix.setState(StateStopped, ReasonTokenRejected) }, want: ErrStopped},
		"refused":                           {set: func(e *env) { e.ix.setState(StateRefused, ReasonEncrypted) }, want: ErrRefused},
		"locked":                            {set: func(e *env) { e.ix.setState(StateLocked, ReasonEncryptionLocked) }, want: ErrNotebookLocked},
		"token rejected while revalidating": {set: fail(nrclient.ErrTokenRejected), want: nrclient.ErrTokenRejected},
		"other error":                       {set: fail(errors.New("boom")), anyErr: true},
		"grew past the limit":               {set: fail(nrclient.ErrTooLarge), purged: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.stub.Put("a.md", note("A", "alpha"))
			e.mustReconcile()
			tc.set(e)
			res, err := e.ix.Search(context.Background(), "alpha", 3)
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("err = %v", err)
			}
			if tc.anyErr && err == nil {
				t.Error("unknown revalidation error swallowed")
			}
			if len(res) != 0 {
				t.Errorf("results: %v", res)
			}
			if tc.purged && len(e.chunkPaths()) != 0 {
				t.Errorf("rows = %v", e.chunkPaths())
			}
		})
	}
}

func TestWithPause_jitter(t *testing.T) {
	e := newEnv(t, func(o *Options) {
		o.Jitter = func(d time.Duration) time.Duration { return d / 2 }
	})
	e.stub.Put("a.md", note("A", "alpha"))
	e.emb.kill()
	e.onSlp = func(n int) {
		if n == 2 {
			e.emb.revive()
		}
	}
	e.mustReconcile()
	if fmt.Sprint(e.sleeps) != "[500ms 1s]" {
		t.Errorf("sleeps = %v", e.sleeps)
	}
}

func TestNew_defaultsAndRealSleep(t *testing.T) {
	e := newEnv(t, nil)
	ix := New(Options{Slug: "work", TokenName: "s", Source: e.ix.src, Embedder: e.emb, Store: e.st})
	if ix.interval != 5*time.Minute || ix.debounce != 2*time.Second || ix.backoff.Min != time.Second || ix.backoff.Max != time.Minute {
		t.Errorf("defaults = %v %v %+v", ix.interval, ix.debounce, ix.backoff)
	}
	if err := ix.sleep(context.Background(), time.Millisecond); err != nil {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ix.sleep(ctx, time.Hour); err == nil {
		t.Error("cancelled sleep returned nil")
	}
}

func TestRun_stopsDuringDebounce(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Debounce = time.Hour })
	e.stub.Put("a.md", note("A", "alpha"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.ix.Run(ctx); close(done) }()
	waitFor(t, func() bool { f, _ := e.counts(); return f == 1 })
	e.ix.Hint(Hint{Event: "note.write", Path: "a.md"})
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop while debouncing")
	}
}

// A lock seen on one retrieved note must purge the locked rows that the query
// did not retrieve, inside the same request (more notes than k).
func TestLockSignal_purgesRowsOutsideTheHitSetInTheSameRequest(t *testing.T) {
	levels := map[string]struct {
		lock       func(e *env)
		goneAll    bool
		wantStates []string
	}{
		"note":     {func(e *env) { e.stub.LockPath("dir/b.md"); e.stub.LockPath("dir/c.md") }, false, []string{"dir/d.md", "other.md"}},
		"folder":   {func(e *env) { e.stub.LockPath("dir") }, false, []string{"other.md"}},
		"notebook": {func(e *env) { e.stub.LockNotebook(true) }, true, nil},
	}
	for name, lv := range levels {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.stub.Put("dir/b.md", note("B", "needle", "xylophone"))
			e.stub.Put("dir/c.md", note("C", "walrus", "quartz"))
			e.stub.Put("dir/d.md", note("D", "pelican", "marble"))
			e.stub.Put("other.md", note("O", "ostrich", "granite"))
			e.mustReconcile()
			lv.lock(e)
			res, err := e.ix.Search(context.Background(), "needle xylophone", 1)
			if lv.goneAll {
				if !errors.Is(err, ErrNotebookLocked) {
					t.Fatalf("err = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if len(res) != 0 {
				t.Errorf("results = %v", res)
			}
			st, _ := e.st.States()
			var got []string
			for p := range st {
				got = append(got, p)
			}
			sort.Strings(got)
			if strings.Join(got, ",") != strings.Join(lv.wantStates, ",") {
				t.Errorf("file_state rows = %v, want %v", got, lv.wantStates)
			}
			if got := e.chunkPaths(); strings.Join(got, ",") != strings.Join(lv.wantStates, ",") {
				t.Errorf("chunk rows = %v, want %v", got, lv.wantStates)
			}
			if e.vec.Len() != len(lv.wantStates) {
				t.Errorf("resident rows = %d, want %d", e.vec.Len(), len(lv.wantStates))
			}
		})
	}
}

// Tree-level 403 or 404 means the notebook is not readable: purge it.
func TestReconcile_treeForbiddenOrMissingPurgesTheNotebook(t *testing.T) {
	for name, terr := range map[string]error{"403": nrclient.ErrForbidden, "404": nrclient.ErrNotFound} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.stub.Put("a.md", note("A", "alpha"))
			e.mustReconcile()
			e.ix.src = &scripted{Source: e.ix.src, treeErr: terr}
			if err := e.reconcile(); !errors.Is(err, ErrNotebookLocked) {
				t.Fatalf("err = %v", err)
			}
			if f, c := e.counts(); f != 0 || c != 0 || e.vec.Len() != 0 {
				t.Errorf("rows left: %d %d %d", f, c, e.vec.Len())
			}
		})
	}
}

// Real noteroot's GET raw ignores If-None-Match and always answers 200 with an
// ETag header; revalidation must compare the header, not wait for a 304.
type noCond struct{ Source }

func (n noCond) Raw(ctx context.Context, slug, p, _ string, max int64) (*nrclient.Raw, error) {
	return n.Source.Raw(ctx, slug, p, "", max)
}

func TestSearch_revalidatesByETagHeaderWithoutConditionalRequests(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha", "needle"))
	e.mustReconcile()
	e.ix.src = noCond{e.ix.src}
	if got := e.searchPaths("needle"); len(got) != 1 || got[0] != "a.md" {
		t.Fatalf("unchanged note must still be served, got %v", got)
	}
	e.stub.Put("a.md", note("A", "alpha", "needle", "edited"))
	if got := e.searchPaths("needle"); len(got) != 0 {
		t.Errorf("changed note served: %v", got)
	}
	if e.ix.Pending() != 1 {
		t.Errorf("pending = %d, want a queued re-read", e.ix.Pending())
	}
}

// A replayed delete or rename hint must not purge a note that still exists.
func TestHints_replayedDeleteOrRenameDoesNotPurgeWithoutVerification(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.stub.Put("b.md", note("B", "beta"))
	e.mustReconcile()
	e.ix.Hint(Hint{Event: "note.delete", Path: "a.md"})
	e.ix.Hint(Hint{Event: "note.rename", Path: "c.md", From: "b.md"})
	e.ix.Drain(context.Background())
	if got := strings.Join(e.chunkPaths(), ","); got != "a.md,b.md" {
		t.Errorf("replayed hints purged: %s", got)
	}
}
