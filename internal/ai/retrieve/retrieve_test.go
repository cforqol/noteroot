package retrieve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/ai/chunker"
	"noteroot/internal/ai/config"
	"noteroot/internal/ai/embed"
	"noteroot/internal/ai/indexer"
	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/nrstub"
	"noteroot/internal/ai/store"
)

const tok = "nrt_TEST-TOKEN"

// bow is the bag-of-words embedder of the calibration fixture (the same hashing
// as nrstub.Embedder, so the numbers are those of the stub endpoint), with a
// switch to kill it.
type bow struct {
	mu   sync.Mutex
	down bool
	dim  int
}

func (b *bow) Model() string { return "bow" }
func (b *bow) set(down bool) { b.mu.Lock(); b.down = down; b.mu.Unlock() }
func (b *bow) Embed(_ context.Context, in []string) ([][]float32, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.down {
		return nil, fmt.Errorf("%w: refused", embed.ErrUnavailable)
	}
	// stopwords carry no topic: without this every question shares "how does the"
	// with every note and the cosines of gold and unrelated notes overlap
	clean := make([]string, len(in))
	for i, s := range in {
		clean[i] = strings.Join(Terms(s), " ")
	}
	return nrstub.BagOfWords(clean, b.dim), nil
}

type rig struct {
	t    *testing.T
	stub *nrstub.Stub
	ix   *indexer.Indexer
	emb  *bow
	r    *Retriever
	logs *bytes.Buffer
}

func newRig(t *testing.T, lim *Limits) *rig {
	t.Helper()
	g := &rig{t: t, emb: &bow{dim: 256}, logs: &bytes.Buffer{}}
	g.stub = nrstub.New(t, "work", tok)
	cl, err := nrclient.New(g.stub.URL(), tok, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "ai"), "work")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	log := slog.New(slog.NewTextHandler(g.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	g.ix = indexer.New(indexer.Options{
		Slug: "work", TokenName: "sidecar", Source: cl, Embedder: g.emb, Store: st, MaxNoteBytes: 1 << 20,
		Chunk: chunker.DefaultOptions(), Interval: time.Hour, Log: log,
	})
	l := Limits{Floor: config.DefaultRelevanceFloor, MaxChunks: 12, MaxTokens: 8000, PerFile: 2}
	if lim != nil {
		l = *lim
	}
	g.r = &Retriever{Slug: "work", Index: g.ix, Lex: cl, Limits: l, Log: log}
	return g
}

func (g *rig) put(path, title string, body string) {
	g.stub.Put(path, "---\nid: x\ntitle: "+title+"\n---\n# "+title+"\n\n"+body+"\n")
}

func (g *rig) index() {
	g.t.Helper()
	if err := g.ix.Reconcile(context.Background()); err != nil {
		g.t.Fatal(err)
	}
}

func paths(cs []store.Chunk) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Path)
	}
	return out
}

func TestRetrieve_hybridFindsTheNoteAndSendsASafeQuery(t *testing.T) {
	g := newRig(t, nil)
	g.put("raft.md", "Raft", "raft leader election uses randomized timeouts and terms")
	g.put("cook.md", "Cooking", "pasta tomato basil olive garlic dinner recipe")
	g.index()
	res, err := g.r.Retrieve(context.Background(), Request{Question: `How does the Raft "leader" election (work)?`})
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Chunks); len(got) == 0 || got[0] != "raft.md" {
		t.Fatalf("chunks = %v", got)
	}
	for _, c := range res.Chunks {
		if c.Path == "cook.md" {
			t.Error("unrelated note passed the floor")
		}
	}
	if res.Degraded {
		t.Error("not degraded")
	}
	q := g.stub.Queries()
	if len(q) != 1 || q[0] != `"raft" OR "leader" OR "election" OR "work"` {
		t.Errorf("lexical query = %v", q)
	}
}

func TestRetrieve_embedderDownDegradesToLexicalOnly(t *testing.T) {
	g := newRig(t, nil)
	g.put("raft.md", "Raft", "raft leader election")
	g.index()
	g.emb.set(true)
	res, err := g.r.Retrieve(context.Background(), Request{Question: "raft election"})
	if err != nil || !res.Degraded || len(res.Chunks) != 1 || res.Chunks[0].Path != "raft.md" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if !strings.Contains(g.logs.String(), "degraded") {
		t.Error("the degradation must be logged")
	}
}

func TestRetrieve_stopwordsOnlyQuestionSendsNothingToNoteroot(t *testing.T) {
	g := newRig(t, nil)
	g.put("raft.md", "Raft", "raft leader election")
	g.index()
	if _, err := g.r.Retrieve(context.Background(), Request{Question: "the of and"}); err != nil {
		t.Fatal(err)
	}
	if len(g.stub.Queries()) != 0 {
		t.Error("an empty query must not be sent to noteroot")
	}
}

func TestRetrieve_perFileCapAndChunkCap(t *testing.T) {
	g := newRig(t, &Limits{Floor: 0, MaxChunks: 12, MaxTokens: 8000, PerFile: 2})
	var big strings.Builder
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&big, "\n## Section %d\n\nlongword topic details %d %s\n", i, i, strings.Repeat("filler words here ", 60))
	}
	g.put("big.md", "Big", big.String())
	for i := 0; i < 14; i++ {
		g.put(fmt.Sprintf("n%02d.md", i), "N", "topic details here")
	}
	g.index()
	res, err := g.r.Retrieve(context.Background(), Request{Question: "topic details"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Chunks) != 12 {
		t.Errorf("chunk cap: %d", len(res.Chunks))
	}
	per := map[string]int{}
	for _, c := range res.Chunks {
		per[c.Path]++
	}
	for p, n := range per {
		if n > 2 {
			t.Errorf("%s has %d chunks", p, n)
		}
	}
}

func TestRetrieve_lockedNoteNeverReturnedAndIsPurged(t *testing.T) {
	g := newRig(t, nil)
	g.put("open.md", "Open", "raft consensus notes")
	g.put("secret/s.md", "Secret", "raft SECRET-PLAN consensus")
	g.index()
	g.stub.LockPath("secret")
	res, err := g.r.Retrieve(context.Background(), Request{Question: "raft consensus"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range res.Chunks {
		if strings.Contains(c.Text, "SECRET-PLAN") || c.Path == "secret/s.md" {
			t.Fatalf("locked text returned: %v", c.Path)
		}
	}
	if len(res.Chunks) != 1 || res.Chunks[0].Path != "open.md" {
		t.Errorf("chunks = %v", paths(res.Chunks))
	}
}

func TestRetrieve_failuresRefuse(t *testing.T) {
	cases := map[string]struct {
		do   func(g *rig)
		want error
	}{
		"noteroot down":      {func(g *rig) { g.stub.SetDown(true) }, nrclient.ErrUnavailable},
		"notebook locked":    {func(g *rig) { g.stub.LockNotebook(true) }, indexer.ErrNotebookLocked},
		"token rejected":     {func(g *rig) { g.stub.ExpireToken() }, nrclient.ErrTokenRejected},
		"encrypted notebook": {func(g *rig) { g.stub.SetEncrypted(nrstub.FlagTrue) }, indexer.ErrRefused},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			g.put("a.md", "A", "raft election")
			g.index()
			tc.do(g)
			res, err := g.r.Retrieve(context.Background(), Request{Question: "raft election"})
			if !errors.Is(err, tc.want) || len(res.Chunks) != 0 {
				t.Fatalf("err = %v chunks = %d, want %v", err, len(res.Chunks), tc.want)
			}
		})
	}
}

func TestRetrieve_aStoppedIndexRefusesBeforeAnyCall(t *testing.T) {
	g := newRig(t, nil)
	g.put("a.md", "A", "raft election")
	g.index()
	g.stub.ExpireToken()
	_ = g.ix.Reconcile(context.Background()) // the indexer learns the token is dead
	before := g.stub.Calls("search")
	if _, err := g.r.Retrieve(context.Background(), Request{Question: "raft"}); !errors.Is(err, indexer.ErrStopped) {
		t.Errorf("stopped index: %v", err)
	}
	if g.stub.Calls("search") != before {
		t.Error("no noteroot call may follow")
	}
}

func TestRetrieve_lexicalBadRequestIsNotFatal(t *testing.T) {
	g := newRig(t, nil)
	g.put("a.md", "A", "raft election")
	g.index()
	g.r.Lex = badLex{}
	res, err := g.r.Retrieve(context.Background(), Request{Question: "raft election"})
	if err != nil || len(res.Chunks) == 0 {
		t.Fatalf("semantic must carry on: %v %v", res, err)
	}
}

type badLex struct{}

func (badLex) Search(context.Context, string, string, int) ([]string, error) {
	return nil, errors.New("bad query")
}

func TestRetrieve_cancelledContextStops(t *testing.T) {
	g := newRig(t, nil)
	g.put("a.md", "A", "raft election")
	g.index()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.r.Retrieve(ctx, Request{Question: "raft"}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestRetrieve_anchorShapesTheLexicalQuery(t *testing.T) {
	g := newRig(t, nil)
	g.put("projects/gossip.md", "Gossip", "gossip protocol membership failure detector")
	g.index()
	_, err := g.r.Retrieve(context.Background(), Request{Question: "why does this fail", AnchorPath: "projects/gossip.md", AnchorHeading: "Failure detector"})
	if err != nil {
		t.Fatal(err)
	}
	q := g.stub.Queries()
	if len(q) != 1 || !strings.Contains(q[0], `"gossip"`) || !strings.Contains(q[0], `"detector"`) || !strings.Contains(q[0], `"projects"`) {
		t.Errorf("query = %v", q)
	}
	if _, err := g.r.Retrieve(context.Background(), Request{Question: "x raft", AnchorPath: "." + "./evil.md"}); err != nil {
		t.Fatal(err)
	}
	for _, s := range g.stub.Queries() {
		if strings.Contains(s, "evil") {
			t.Error("an invalid anchor must be ignored")
		}
	}
}

// TestCalibration records the relevance-floor numbers of the fake-embedder
// fixture (design 19). Gold chunks must clear the floor on their own; an
// off-topic question must retrieve nothing.
func TestCalibration_floorSeparatesGoldFromUnrelated(t *testing.T) {
	g := newRig(t, nil)
	corpus := map[string]string{
		"raft.md":       "raft leader election randomized timeouts terms log replication followers heartbeat",
		"gossip.md":     "gossip protocol membership failure detector suspicion epidemic dissemination",
		"btree.md":      "btree page split node fanout disk index range scan insertion",
		"pasta.md":      "pasta tomato basil garlic olive dinner recipe boil salt",
		"garden.md":     "garden tomato soil compost watering seedlings spring harvest",
		"running.md":    "marathon training pace long run recovery intervals shoes",
		"tls.md":        "tls handshake certificate cipher session resumption client server",
		"sqlite.md":     "sqlite wal journal checkpoint busy timeout transaction reader writer",
		"budget.md":     "budget rent savings monthly expenses spreadsheet categories",
		"kubernetes.md": "kubernetes pod deployment service ingress namespace scheduler node",
	}
	for p, b := range corpus {
		g.put(p, strings.TrimSuffix(p, ".md"), b)
	}
	g.index()
	gold := []struct{ q, path string }{
		{"how does leader election work in raft", "raft.md"},
		{"how are failures detected by gossip membership", "gossip.md"},
		{"what happens when a btree page splits", "btree.md"},
		{"recipe for pasta with tomato and basil", "pasta.md"},
		{"when to harvest tomato seedlings in the garden", "garden.md"},
		{"how should recovery runs fit in marathon training", "running.md"},
		{"how does tls session resumption work", "tls.md"},
		{"how does the sqlite wal checkpoint behave", "sqlite.md"},
		{"how do I categorize monthly expenses in my budget", "budget.md"},
		{"what does the kubernetes scheduler do with a pod", "kubernetes.md"},
	}
	minGold := float32(2)
	maxOther := float32(-2)
	for _, c := range gold {
		hits, err := g.ix.Semantic(context.Background(), c.q, 50)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]int64, len(hits))
		for i, h := range hits {
			ids[i] = h.ChunkID
		}
		by, _ := g.ix.ChunksByID(ids)
		for _, h := range hits {
			if by[h.ChunkID].Path == c.path {
				minGold = min(minGold, h.Score)
			} else {
				maxOther = max(maxOther, h.Score)
			}
		}
	}
	t.Logf("calibration (bow-256 fixture): min gold cosine %.3f, max other-note cosine %.3f, default floor %.2f", minGold, maxOther, config.DefaultRelevanceFloor)
	if minGold < config.DefaultRelevanceFloor {
		t.Errorf("the default floor %.2f drops a gold chunk (min gold %.3f)", config.DefaultRelevanceFloor, minGold)
	}
	if maxOther >= config.DefaultRelevanceFloor {
		t.Errorf("the default floor %.2f lets an unrelated note through (max %.3f)", config.DefaultRelevanceFloor, maxOther)
	}
	res, err := g.r.Retrieve(context.Background(), Request{Question: "quantum chromodynamics lattice gauge"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Chunks) != 0 {
		t.Errorf("off-topic question retrieved %v", paths(res.Chunks))
	}
}
