package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/ai/config"
	"noteroot/internal/ai/indexer"
	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/prompt"
	"noteroot/internal/ai/provider"
	"noteroot/internal/ai/retrieve"
	"noteroot/internal/ai/store"
)

const apiKey = "sk-SECRET-KEY"

type fakeRet struct {
	mu   sync.Mutex
	res  retrieve.Result
	err  error
	reqs []retrieve.Request
}

func (f *fakeRet) Retrieve(_ context.Context, r retrieve.Request) (retrieve.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, r)
	return f.res, f.err
}

type fakeIdx struct {
	ready    error
	revalErr error
	drop     map[string]bool
	// dropAfterAnswer refuses this path from the (faked) retrieval
	// is not revalidated here, so this only hits the citation check.
	dropAfterAnswer string
	probed          [][]string
	// purge makes a dropped path behave like a locked note: the real
	// indexer deletes it, and the runs linked to it, from the store.
	purge bool
	st    *store.Store
}

func (f *fakeIdx) Ready() error { return f.ready }
func (f *fakeIdx) Revalidate(_ context.Context, cs []store.Chunk) ([]store.Chunk, error) {
	var paths []string
	var out []store.Chunk
	for _, c := range cs {
		paths = append(paths, c.Path)
		if !f.drop[c.Path] && c.Path != f.dropAfterAnswer {
			out = append(out, c)
		} else if f.purge && f.st != nil {
			_, _ = f.st.DeletePath(c.Path)
		}
	}
	f.probed = append(f.probed, paths)
	return out, f.revalErr
}

type fakeProv struct {
	mu         sync.Mutex
	configured bool
	reqs       []provider.Request
	script     func(ctx context.Context, emit func(string) error) (provider.Usage, error)
}

func (f *fakeProv) Configured() bool { return f.configured }
func (f *fakeProv) Model() string    { return "m1" }
func (f *fakeProv) Stream(ctx context.Context, r provider.Request, emit func(string) error) (provider.Usage, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	f.mu.Unlock()
	return f.script(ctx, emit)
}
func (f *fakeProv) calls() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.reqs) }

func say(parts ...string) func(context.Context, func(string) error) (provider.Usage, error) {
	return func(_ context.Context, emit func(string) error) (provider.Usage, error) {
		for _, p := range parts {
			if err := emit(p); err != nil {
				return provider.Usage{}, err
			}
		}
		return provider.Usage{In: 100, Out: 20}, nil
	}
}

type rig struct {
	t    *testing.T
	c    *Chat
	ret  *fakeRet
	idx  *fakeIdx
	prov *fakeProv
	st   *store.Store
	logs *bytes.Buffer
	now  time.Time
}

func ck(id int64, path, text string) store.Chunk {
	return store.Chunk{ID: id, Path: path, LineStart: 3, LineEnd: 9, Text: text, ETag: "e" + path}
}

func newRig(t *testing.T, mutate func(*Options)) *rig {
	t.Helper()
	g := &rig{t: t, ret: &fakeRet{}, idx: &fakeIdx{}, logs: &bytes.Buffer{}, now: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)}
	g.ret.res = retrieve.Result{Chunks: []store.Chunk{ck(1, "a/raft.md", "leaders are elected by votes"), ck(2, "b.md", "terms increase")}}
	g.prov = &fakeProv{configured: true, script: say("Leaders win ", "(a/raft.md:3-9).\n")}
	var err error
	g.st, err = store.Open(filepath.Join(t.TempDir(), "ai"), "work")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.st.Close() })
	o := Options{
		Slug: "work", Retriever: g.ret, Index: g.idx, Store: g.st, Provider: g.prov, ProviderAllowed: true,
		ProviderCfg: &config.Provider{InputUSDPerMTok: 10, OutputUSDPerMTok: 20},
		DailyRuns:   200, MonthlyUSD: 15, Now: func() time.Time { return g.now },
		Log: slog.New(slog.NewJSONHandler(g.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if mutate != nil {
		mutate(&o)
	}
	g.c = New(o)
	return g
}

type events []Event

func (g *rig) run(q string) (events, error) {
	g.t.Helper()
	id, err := g.c.Start(Input{Question: q})
	if err != nil {
		g.t.Fatalf("Start: %v", err)
	}
	r, err := g.c.Claim(id)
	if err != nil {
		g.t.Fatal(err)
	}
	var evs events
	err = r.Stream(context.Background(), "req-1", func(e Event) error { evs = append(evs, e); return nil })
	return evs, err
}

func (e events) names() string {
	var n []string
	for _, ev := range e {
		n = append(n, ev.Name)
	}
	return strings.Join(n, ",")
}

func (e events) text() string {
	var sb strings.Builder
	for _, ev := range e {
		if t, ok := ev.Data.(TokenData); ok {
			sb.WriteString(t.Text)
		}
	}
	return sb.String()
}

func (e events) last() Event { return e[len(e)-1] }

func TestStart_refusalsComeBeforeAnyWork(t *testing.T) {
	cases := map[string]struct {
		mutate func(*Options)
		in     Input
		want   error
	}{
		"no provider":     {func(o *Options) { o.Provider = nil }, Input{Question: "q"}, ErrNoProvider},
		"not configured":  {func(o *Options) { o.Provider = &fakeProv{} }, Input{Question: "q"}, ErrNoProvider},
		"no cloud opt-in": {func(o *Options) { o.ProviderAllowed = false }, Input{Question: "q"}, ErrProviderNotAllowed},
		"empty":           {nil, Input{Question: "  \n"}, ErrBadQuestion},
		"too long":        {nil, Input{Question: strings.Repeat("a", MaxQuestionBytes+1)}, ErrBadQuestion},
		"nul":             {nil, Input{Question: "a\x00b"}, ErrBadQuestion},
		"invalid utf8":    {nil, Input{Question: "a\xffb"}, ErrBadQuestion},
		"index locked":    {func(o *Options) { o.Index = &fakeIdx{ready: indexer.ErrNotebookLocked} }, Input{Question: "q"}, indexer.ErrNotebookLocked},
		"index stopped":   {func(o *Options) { o.Index = &fakeIdx{ready: indexer.ErrStopped} }, Input{Question: "q"}, indexer.ErrStopped},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, tc.mutate)
			if _, err := g.c.Start(tc.in); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if len(g.ret.reqs) != 0 || g.prov.calls() != 0 {
				t.Error("a refused question must trigger no retrieval and no provider call")
			}
			if n, _ := g.st.LedgerRunsSince(0); n != 0 {
				t.Error("a refused question must not reserve a run")
			}
		})
	}
}

func TestStart_dailyRunCapUsesTheLedgerAndResetsAtMidnightUTC(t *testing.T) {
	g := newRig(t, func(o *Options) { o.DailyRuns = 2 })
	for i := 0; i < 2; i++ {
		if _, err := g.c.Start(Input{Question: "q"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.c.Start(Input{Question: "q"}); !errors.Is(err, ErrDailyCap) {
		t.Fatalf("third run: %v", err)
	}
	// purging the run table (a note purge does it) must not reopen the cap
	if err := g.st.DeleteAll(); err != nil {
		t.Fatal(err)
	}
	if _, err := g.c.Start(Input{Question: "q"}); !errors.Is(err, ErrDailyCap) {
		t.Fatalf("after purge: %v", err)
	}
	g.now = g.now.Add(24 * time.Hour)
	if _, err := g.c.Start(Input{Question: "q"}); err != nil {
		t.Fatalf("next day: %v", err)
	}
}

func TestStart_monthlySpendCap(t *testing.T) {
	g := newRig(t, nil)
	if err := g.st.AddLedger(store.Ledger{RunID: "old", At: g.now.Add(-time.Hour).Unix(), USD: 15}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.c.Start(Input{Question: "q"}); !errors.Is(err, ErrMonthlyCap) {
		t.Fatalf("at the cap: %v", err)
	}
	g.now = time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	if _, err := g.c.Start(Input{Question: "q"}); err != nil {
		t.Fatalf("next month: %v", err)
	}
	off := newRig(t, func(o *Options) { o.MonthlyUSD, o.DailyRuns = 0, 0 })
	_ = off.st.AddLedger(store.Ledger{RunID: "old", At: off.now.Unix(), USD: 1e6})
	if _, err := off.c.Start(Input{Question: "q"}); err != nil {
		t.Errorf("a zero cap is disabled: %v", err)
	}
}

func TestStart_waitingRunsAreBoundedAndExpire(t *testing.T) {
	g := newRig(t, func(o *Options) { o.DailyRuns = 0 })
	var first string
	for i := 0; i < maxWaiting; i++ {
		id, err := g.c.Start(Input{Question: "q"})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = id
		}
	}
	if _, err := g.c.Start(Input{Question: "q"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("over the bound: %v", err)
	}
	g.now = g.now.Add(pendingTTL + time.Second)
	if _, err := g.c.Claim(first); !errors.Is(err, ErrUnknownRun) {
		t.Errorf("expired run claimed: %v", err)
	}
	if _, err := g.c.Start(Input{Question: "q"}); err != nil {
		t.Errorf("expired entries must be swept: %v", err)
	}
}

func TestClaim_onceOnly(t *testing.T) {
	g := newRig(t, nil)
	id, _ := g.c.Start(Input{Question: "q"})
	if r, err := g.c.Claim(id); err != nil || r.ID() != id {
		t.Fatalf("first claim: %v", err)
	}
	if _, err := g.c.Claim(id); !errors.Is(err, ErrUnknownRun) {
		t.Errorf("second claim: %v", err)
	}
	if _, err := g.c.Claim("nope"); !errors.Is(err, ErrUnknownRun) {
		t.Errorf("unknown: %v", err)
	}
}

func TestStream_happyPathOrderPromptCitationAuditAndCost(t *testing.T) {
	g := newRig(t, nil)
	id, _ := g.c.Start(Input{Question: "How do leaders win?", AnchorPath: "a/raft.md", AnchorHeading: "Elec\x07tion\n"})
	r, _ := g.c.Claim(id)
	var evs events
	if err := r.Stream(context.Background(), "req-1", func(e Event) error { evs = append(evs, e); return nil }); err != nil {
		t.Fatal(err)
	}
	if got := evs.names(); got != "retrieval,token,usage,citation,done" {
		t.Fatalf("events = %s", got)
	}
	if rd := evs[0].Data.(RetrievalData); len(rd.Chunks) != 2 || rd.Chunks[0] != (Source{"a/raft.md", 3, 9}) || rd.Degraded {
		t.Errorf("retrieval = %+v", rd)
	}
	if evs.text() != "Leaders win (a/raft.md:3-9).\n" {
		t.Errorf("text = %q", evs.text())
	}
	if u := evs[2].Data.(UsageData); u.TokensIn != 100 || u.TokensOut != 20 || u.USD != 100*10/1e6+20*20/1e6 {
		t.Errorf("usage = %+v", u)
	}
	if c := evs[3].Data.(CitationData); c != (CitationData{"a/raft.md", 3, 9}) {
		t.Errorf("citation = %+v", c)
	}
	if d := evs.last().Data.(DoneData); d.RunID != id || d.Status != "ok" {
		t.Errorf("done = %+v", d)
	}
	req := g.prov.reqs[0]
	if req.System != prompt.System || req.MaxOutputTokens != 2000 ||
		!strings.Contains(req.User, `<note path="a/raft.md" lines="3-9">`) || !strings.Contains(req.User, "How do leaders win?") {
		t.Errorf("provider request = %+v", req)
	}
	if got := g.ret.reqs[0]; got.AnchorPath != "a/raft.md" || got.AnchorHeading != "Elec tion" {
		t.Errorf("retrieve request = %+v", got)
	}
	runs, err := g.c.Runs(10)
	if err != nil || len(runs) != 1 || runs[0].RunID != id || runs[0].Status != "ok" || runs[0].QuestionLen != 19 || !strings.Contains(string(runs[0].Retrieved), "a/raft.md") {
		t.Fatalf("runs = %+v %v", runs, err)
	}
	if n, _ := g.st.LedgerRunsSince(0); n != 1 {
		t.Errorf("one run must be one ledger run, got %d", n)
	}
	if usd, _ := g.st.LedgerUSDSince(0); usd != 100*10/1e6+20*20/1e6 {
		t.Errorf("ledger usd = %v", usd)
	}
	if len(g.idx.probed) != 1 || len(g.idx.probed[0]) != 1 || g.idx.probed[0][0] != "a/raft.md" {
		t.Errorf("citation revalidation = %v", g.idx.probed)
	}
}

func TestStream_modelOutputIsSanitizedAndForgedCitationsDropped(t *testing.T) {
	g := newRig(t, nil)
	g.prov.script = say("See ![x](https://evil.example/?d=leaders are elected) and [l](http://evil.example)\n",
		"cites (evil/made-up.md:1-2) (../../etc.md:1-1) (b.md:1-4)\n")
	evs, err := g.run("q")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(evs.text(), "evil.example") || strings.Contains(evs.text(), "http") {
		t.Errorf("remote content in the stream: %q", evs.text())
	}
	var cites []CitationData
	for _, e := range evs {
		if c, ok := e.Data.(CitationData); ok {
			cites = append(cites, c)
		}
	}
	if len(cites) != 1 || cites[0].Path != "b.md" {
		t.Errorf("citations = %+v", cites)
	}
	runs, _ := g.st.RecentRuns(1)
	if strings.Contains(runs[0].Answer, "evil.example") {
		t.Error("the audit row holds unsanitized output")
	}
}

func TestStream_aCitedNoteThatChangedOrVanishedIsNotCited(t *testing.T) {
	g := newRig(t, nil)
	g.idx.drop = map[string]bool{"b.md": true}
	g.prov.script = say("a (a/raft.md:1-2) b (b.md:1-2)\n")
	evs, _ := g.run("q")
	if got := strings.Count(evs.names(), "citation"); got != 1 {
		t.Errorf("citations = %d, want only the still-valid one", got)
	}
	g2 := newRig(t, nil)
	g2.idx.revalErr = nrclient.ErrUnavailable
	g2.prov.script = say("a (a/raft.md:1-2)\n")
	evs, _ = g2.run("q")
	if strings.Contains(evs.names(), "citation") || evs.last().Name != "done" {
		t.Errorf("no citation without confirmation: %s", evs.names())
	}
}

func TestStream_noRetrievedNotesMeansNoProviderCall(t *testing.T) {
	g := newRig(t, nil)
	g.ret.res = retrieve.Result{}
	evs, err := g.run("q")
	if err != nil || g.prov.calls() != 0 || evs.names() != "retrieval,token,usage,done" || evs.text() != noContext {
		t.Fatalf("err %v calls %d events %s", err, g.prov.calls(), evs.names())
	}
	if d := evs.last().Data.(DoneData); d.Status != "no_context" {
		t.Errorf("status = %s", d.Status)
	}
}

func TestStream_degradedRetrievalIsReportedAndRecorded(t *testing.T) {
	g := newRig(t, nil)
	g.ret.res.Degraded = true
	evs, _ := g.run("q")
	if !evs[0].Data.(RetrievalData).Degraded || evs.last().Data.(DoneData).Status != "degraded" {
		t.Errorf("events = %s", evs.names())
	}
	if runs, _ := g.st.RecentRuns(1); runs[0].Status != "degraded" {
		t.Errorf("run status = %s", runs[0].Status)
	}
}

func TestStream_retrievalFailuresRefuseWithAStableCode(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		code string
	}{
		"noteroot down":  {fmt.Errorf("x: %w", nrclient.ErrUnavailable), "noteroot_unavailable"},
		"notebook lock":  {fmt.Errorf("%w: %w", indexer.ErrNotebookLocked, nrclient.ErrEncryptionLocked), "locked"},
		"token rejected": {nrclient.ErrTokenRejected, "token_rejected"},
		"stopped":        {indexer.ErrStopped, "token_rejected"},
		"encrypted":      {indexer.ErrRefused, "encrypted"},
		"other":          {errors.New("disk on fire " + apiKey), "internal"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			g.ret.res, g.ret.err = retrieve.Result{}, tc.err
			evs, err := g.run("q")
			if err != nil || evs.names() != "error" {
				t.Fatalf("err %v events %s", err, evs.names())
			}
			e := evs[0].Data.(ErrorData)
			if e.Code != tc.code || strings.Contains(e.Message, apiKey) || strings.Contains(e.Message, "disk") {
				t.Errorf("error = %+v", e)
			}
			if g.prov.calls() != 0 {
				t.Error("nothing may reach the provider")
			}
			if runs, _ := g.st.RecentRuns(1); runs[0].Status != "error" {
				t.Errorf("run = %+v", runs)
			}
		})
	}
}

func TestStream_providerFailuresBecomeErrorEventsAndNoDone(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		code string
	}{
		"401":     {provider.ErrUnauthorized, "provider_unauthorized"},
		"429":     {provider.ErrRateLimited, "provider_rate_limited"},
		"5xx":     {provider.ErrUnavailable, "provider_unavailable"},
		"timeout": {context.DeadlineExceeded, "timeout"},
		"other":   {errors.New("boom"), "internal"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			g.prov.script = func(context.Context, func(string) error) (provider.Usage, error) { return provider.Usage{}, tc.err }
			evs, err := g.run("q")
			if err != nil || evs.names() != "retrieval,error" || evs.last().Data.(ErrorData).Code != tc.code {
				t.Fatalf("err %v events %s", err, evs.names())
			}
			if usd, _ := g.st.LedgerUSDSince(0); usd != 0 {
				t.Error("a failed call with no output must not be billed")
			}
		})
	}
}

func TestStream_aPartialAnswerBeforeAFailureIsBilledByEstimate(t *testing.T) {
	g := newRig(t, nil)
	g.prov.script = func(_ context.Context, emit func(string) error) (provider.Usage, error) {
		_ = emit("partial answer\n")
		return provider.Usage{}, provider.ErrUnavailable
	}
	evs, _ := g.run("q")
	if evs.names() != "retrieval,token,error" {
		t.Fatalf("events = %s", evs.names())
	}
	if usd, _ := g.st.LedgerUSDSince(0); usd <= 0 {
		t.Error("the tokens already produced cost money")
	}
}

func TestStream_clientCancellationStopsTheProviderAndIsRecorded(t *testing.T) {
	g := newRig(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	sawCancel := make(chan struct{})
	g.prov.script = func(ctx context.Context, emit func(string) error) (provider.Usage, error) {
		cancel()
		<-ctx.Done()
		close(sawCancel)
		return provider.Usage{}, ctx.Err()
	}
	id, _ := g.c.Start(Input{Question: "q"})
	r, _ := g.c.Claim(id)
	var evs events
	err := r.Stream(ctx, "", func(e Event) error { evs = append(evs, e); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	select {
	case <-sawCancel:
	default:
		t.Error("the provider call did not see the cancellation")
	}
	if strings.Contains(evs.names(), "error") || strings.Contains(evs.names(), "done") {
		t.Errorf("a cancelled run sends no terminal event: %s", evs.names())
	}
	if runs, _ := g.st.RecentRuns(1); runs[0].Status != "cancelled" {
		t.Errorf("status = %s", runs[0].Status)
	}
}

func TestStream_aSendFailureEndsTheRun(t *testing.T) {
	for _, failAt := range []string{"retrieval", "token", "usage", "citation", "done"} {
		t.Run(failAt, func(t *testing.T) {
			g := newRig(t, nil)
			id, _ := g.c.Start(Input{Question: "q"})
			r, _ := g.c.Claim(id)
			gone := errors.New("client gone")
			err := r.Stream(context.Background(), "", func(e Event) error {
				if e.Name == failAt {
					return gone
				}
				return nil
			})
			if !errors.Is(err, gone) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	g := newRig(t, nil)
	g.ret.res = retrieve.Result{}
	id, _ := g.c.Start(Input{Question: "q"})
	r, _ := g.c.Claim(id)
	gone := errors.New("client gone")
	if err := r.Stream(context.Background(), "", func(Event) error { return gone }); !errors.Is(err, gone) {
		t.Errorf("no-context path: %v", err)
	}
}

func TestStream_inputCapDropsTrailingChunks(t *testing.T) {
	g := newRig(t, func(o *Options) { o.MaxInputTokens = 600 })
	big := strings.Repeat("word ", 150) // about 190 tokens each
	g.ret.res.Chunks = []store.Chunk{ck(1, "a.md", big), ck(2, "b.md", big), ck(3, "c.md", big)}
	evs, _ := g.run("q")
	if n := len(evs[0].Data.(RetrievalData).Chunks); n != 1 {
		t.Errorf("chunks kept = %d", n)
	}
	if tokens := prompt.Tokens(g.prov.reqs[0].System, g.prov.reqs[0].User); tokens > 600 {
		t.Errorf("request is %d tokens", tokens)
	}
}

func TestStream_usageIsEstimatedWhenTheProviderOmitsIt(t *testing.T) {
	g := newRig(t, nil)
	g.prov.script = func(_ context.Context, emit func(string) error) (provider.Usage, error) {
		return provider.Usage{}, emit("some answer\n")
	}
	evs, _ := g.run("q")
	u := evs[len(evs)-2].Data.(UsageData)
	if u.TokensIn == 0 || u.TokensOut == 0 || u.USD <= 0 {
		t.Errorf("usage = %+v", u)
	}
}

func TestStream_logsCarryIdsAndCountsButNoTextOrKeys(t *testing.T) {
	g := newRig(t, nil)
	g.ret.res.Chunks[0].Text = "CHUNK-TEXT-MARKER " + apiKey
	g.prov.script = say("ANSWER-TEXT-MARKER (a/raft.md:1-2)\n")
	g.ret.err = nil
	if _, err := g.run("QUESTION-TEXT-MARKER"); err != nil {
		t.Fatal(err)
	}
	log := g.logs.String()
	for _, bad := range []string{"QUESTION-TEXT-MARKER", "CHUNK-TEXT-MARKER", "ANSWER-TEXT-MARKER", apiKey} {
		if strings.Contains(log, bad) {
			t.Errorf("log leaks %q:\n%s", bad, log)
		}
	}
	var rec map[string]any
	for _, ln := range strings.Split(strings.TrimSpace(log), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(ln), &m) == nil && m["msg"] == "run finished" {
			rec = m
		}
	}
	for _, k := range []string{"run_id", "notebook", "question_len", "chunks", "tokens_in", "tokens_out", "usd", "retrieval_ms", "generation_ms", "status", "request_id"} {
		if _, ok := rec[k]; !ok {
			t.Errorf("run log lacks %q: %v", k, rec)
		}
	}
	if rec["request_id"] != "req-1" {
		t.Errorf("request_id = %v", rec["request_id"])
	}
}

func TestStream_unsafeRequestIDIsDropped(t *testing.T) {
	g := newRig(t, nil)
	id, _ := g.c.Start(Input{Question: "q"})
	r, _ := g.c.Claim(id)
	_ = r.Stream(context.Background(), "bad id\nforged line", func(Event) error { return nil })
	if strings.Contains(g.logs.String(), "forged") {
		t.Error("log injection through the request id")
	}
}

func TestStream_auditWriteFailureIsLoggedNotFatal(t *testing.T) {
	g := newRig(t, nil)
	id, _ := g.c.Start(Input{Question: "q"})
	r, _ := g.c.Claim(id)
	_ = g.st.Close()
	var evs events
	_ = r.Stream(context.Background(), "", func(e Event) error { evs = append(evs, e); return nil })
	if evs.last().Name != "done" || !strings.Contains(g.logs.String(), "audit row not written") || !strings.Contains(g.logs.String(), "ledger row not written") {
		t.Errorf("events %s logs %s", evs.names(), g.logs.String())
	}
}

func TestFailure_mapsEveryTypedError(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{ErrBadQuestion, 400, "bad_request"}, {ErrNoProvider, 503, "no_provider"}, {ErrProviderNotAllowed, 403, "provider_not_allowed"},
		{ErrDailyCap, 429, "daily_cap"}, {ErrMonthlyCap, 429, "monthly_cap"}, {ErrBusy, 429, "busy"}, {ErrUnknownRun, 404, "unknown_run"},
		{indexer.ErrNotebookLocked, 423, "locked"}, {nrclient.ErrLocked, 423, "locked"}, {nrclient.ErrUnavailable, 503, "noteroot_unavailable"},
		{indexer.ErrStopped, 503, "token_rejected"}, {indexer.ErrRefused, 409, "encrypted"}, {provider.ErrUnauthorized, 502, "provider_unauthorized"},
		{errors.New("x"), 500, "internal"},
	} {
		if s, c, m := Failure(tc.err); s != tc.status || c != tc.code || m == "" {
			t.Errorf("Failure(%v) = %d %s %q", tc.err, s, c, m)
		}
	}
}

func TestRuns_closedStoreErrors(t *testing.T) {
	g := newRig(t, nil)
	_ = g.st.Close()
	if _, err := g.c.Runs(5); err == nil {
		t.Error("expected an error")
	}
	if _, err := g.c.Start(Input{Question: "q"}); err == nil {
		t.Error("a closed ledger must refuse, not run uncapped")
	}
	g2 := newRig(t, func(o *Options) { o.DailyRuns = 0 })
	_ = g2.st.Close()
	if _, err := g2.c.Start(Input{Question: "q"}); err == nil {
		t.Error("monthly lookup error must refuse")
	}
	g3 := newRig(t, func(o *Options) { o.DailyRuns, o.MonthlyUSD = 0, 0 })
	_ = g3.st.Close()
	if _, err := g3.c.Start(Input{Question: "q"}); err == nil {
		t.Error("reservation error must refuse")
	}
}

func TestCleanHeading(t *testing.T) {
	if got := cleanHeading(strings.Repeat("é", 300)); len([]rune(got)) != maxHeadingRunes {
		t.Errorf("len = %d", len([]rune(got)))
	}
}

func TestStart_reservesWorstCaseCostSoParallelStartsCannotOvershootTheMonthlyCap(t *testing.T) {
	// worst case per run: 8000 in x $10/M + 2000 out x $20/M = $0.12
	g := newRig(t, func(o *Options) { o.MonthlyUSD = 0.25; o.MaxConcurrent = 100 })
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, capped := 0, 0
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := g.c.Start(Input{Question: "q"})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
			} else if errors.Is(err, ErrMonthlyCap) {
				capped++
			}
		}()
	}
	wg.Wait()
	if ok != 2 || capped != 10 {
		t.Fatalf("accepted %d capped %d, want 2 and 10", ok, capped)
	}
}

func TestStream_settlesTheReservationToTheActualCost(t *testing.T) {
	g := newRig(t, nil)
	id, _ := g.c.Start(Input{Question: "q"})
	if usd, _ := g.st.LedgerUSDSince(0); usd < 0.119 || usd > 0.121 {
		t.Fatalf("reserved %v", usd)
	}
	r, _ := g.c.Claim(id)
	_ = r.Stream(context.Background(), "", func(Event) error { return nil })
	if usd, _ := g.st.LedgerUSDSince(0); usd != 100*10/1e6+20*20/1e6 {
		t.Errorf("settled %v", usd)
	}
}

func TestStart_anExpiredUnclaimedRunReleasesItsReservation(t *testing.T) {
	g := newRig(t, nil)
	_, _ = g.c.Start(Input{Question: "q"})
	g.now = g.now.Add(pendingTTL + time.Second)
	_, _ = g.c.Start(Input{Question: "q"})
	if usd, _ := g.st.LedgerUSDSince(0); usd > 0.121 {
		t.Errorf("only the live run may hold a reservation, got %v", usd)
	}
}

func TestClaim_capsConcurrentRunsAndFreesTheSlotWhenARunEnds(t *testing.T) {
	g := newRig(t, func(o *Options) { o.MaxConcurrent = 1 })
	block := make(chan struct{})
	started := make(chan struct{})
	g.prov.script = func(ctx context.Context, emit func(string) error) (provider.Usage, error) {
		close(started)
		<-block
		return provider.Usage{}, nil
	}
	id1, _ := g.c.Start(Input{Question: "q"})
	id2, _ := g.c.Start(Input{Question: "q"})
	r1, err := g.c.Claim(id1)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = r1.Stream(context.Background(), "", func(Event) error { return nil }); close(done) }()
	<-started
	if _, err := g.c.Claim(id2); !errors.Is(err, ErrBusy) {
		t.Fatalf("second concurrent claim: %v", err)
	}
	close(block)
	<-done
	if _, err := g.c.Claim(id2); err != nil {
		t.Errorf("the slot must be free again: %v", err)
	}
}

func TestStream_linksTheRunToEveryRetrievedNoteNotOnlyCited(t *testing.T) {
	g := newRig(t, nil)
	if _, err := g.run("q"); err != nil { // answer cites a/raft.md only; b.md is retrieved, uncited
		t.Fatal(err)
	}
	if _, err := g.st.DeletePath("b.md"); err != nil {
		t.Fatal(err)
	}
	if rs, _ := g.c.Runs(10); len(rs) != 0 {
		t.Errorf("a lock of a retrieved note must remove the run, %d left", len(rs))
	}
}

func TestStream_reservationIsReleasedOnEveryExit(t *testing.T) {
	cases := map[string]func(g *rig){
		"no context":        func(g *rig) { g.ret.res = retrieve.Result{} },
		"retrieval failure": func(g *rig) { g.ret.err = errors.New("boom") },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			setup(g)
			_, _ = g.run("q")
			if usd, _ := g.st.LedgerUSDSince(0); usd != 0 {
				t.Errorf("reservation still held after the run: %v", usd)
			}
		})
	}
}

func TestStream_aCitedNoteLockedAfterTheAnswerLeavesNoTextAtRest(t *testing.T) {
	g := newRig(t, nil)
	g.idx.dropAfterAnswer = "a/raft.md"
	_, _ = g.run("q")
	runs, err := g.st.RecentRuns(5)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.Answer != "" || r.Retrieved != "[]" {
			t.Errorf("run kept text or paths after a note was refused: %+v", r)
		}
	}
}

func near(a, b float64) bool { d := a - b; return d < 1e-9 && d > -1e-9 }

func TestUsage_totalsMatchTheLedgerAcrossDayAndMonthBoundaries(t *testing.T) {
	g := newRig(t, func(o *Options) { o.DailyRuns, o.MonthlyUSD = 50, 20 })
	// now is 2026-12-15 10:00 UTC
	at := func(d, h, m, s int, month time.Month) int64 {
		return time.Date(2026, month, d, h, m, s, 0, time.UTC).Unix()
	}
	for _, l := range []store.Ledger{
		{RunID: "last-month", At: at(30, 23, 59, 59, time.November), USD: 0.5},
		{RunID: "month-start", At: at(1, 0, 0, 0, time.December), USD: 1},
		{RunID: "yesterday", At: at(14, 23, 59, 59, time.December), USD: 0.25},
		{RunID: "midnight", At: at(15, 0, 0, 0, time.December), USD: 0.125},
		{RunID: "settled", At: at(15, 9, 0, 0, time.December), USD: 2},
	} {
		if err := g.st.AddLedger(l); err != nil {
			t.Fatal(err)
		}
	}
	// the reservation of 2 becomes the real cost
	if err := g.st.SettleLedger(store.Ledger{RunID: "settled", At: at(15, 18, 0, 0, time.December), USD: 0.0625}); err != nil {
		t.Fatal(err)
	}
	u, err := g.c.Usage()
	if err != nil {
		t.Fatal(err)
	}
	want := Usage{DayRuns: 2, DayCap: 50, DayUSD: 0.1875, MonthRuns: 4, MonthUSD: 1.4375, MonthCap: 20}
	if u.DayRuns != want.DayRuns || u.DayCap != want.DayCap || !near(u.DayUSD, want.DayUSD) ||
		u.MonthRuns != want.MonthRuns || !near(u.MonthUSD, want.MonthUSD) || u.MonthCap != want.MonthCap {
		t.Errorf("usage = %+v, want %+v", u, want)
	}
	// the next day, the day counters restart and the month stays
	g.now = g.now.Add(24 * time.Hour)
	u, err = g.c.Usage()
	if err != nil || u.DayRuns != 0 || u.DayUSD != 0 || u.MonthRuns != 4 || !near(u.MonthUSD, 1.4375) {
		t.Errorf("next day = %+v %v", u, err)
	}
	// the next month, everything restarts
	g.now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	u, err = g.c.Usage()
	if err != nil || u.MonthRuns != 0 || u.MonthUSD != 0 || u.DayRuns != 0 {
		t.Errorf("next month = %+v %v", u, err)
	}
}

func TestUsage_zeroCapsAndAnEmptyLedger(t *testing.T) {
	g := newRig(t, func(o *Options) { o.DailyRuns, o.MonthlyUSD = 0, 0 })
	u, err := g.c.Usage()
	if err != nil || u != (Usage{}) {
		t.Errorf("usage = %+v %v, want zeros (no cap)", u, err)
	}
}

func TestUsage_countsARunThatWasJustAccepted(t *testing.T) {
	g := newRig(t, nil)
	if _, err := g.c.Start(Input{Question: "raft"}); err != nil {
		t.Fatal(err)
	}
	u, err := g.c.Usage()
	if err != nil || u.DayRuns != 1 || u.MonthRuns != 1 || u.DayCap != 200 || u.MonthCap != 15 {
		t.Errorf("usage = %+v %v", u, err)
	}
}

func TestUsage_jsonFieldNames(t *testing.T) {
	b, _ := json.Marshal(Usage{})
	for _, k := range []string{"day_runs", "day_cap", "day_usd", "month_runs", "month_usd", "month_cap"} {
		if !strings.Contains(string(b), `"`+k+`"`) {
			t.Errorf("%s missing from %s", k, b)
		}
	}
}

func TestUsage_storeErrorIsReturned(t *testing.T) {
	g := newRig(t, nil)
	_ = g.st.Close()
	if _, err := g.c.Usage(); err == nil {
		t.Error("a closed store must fail Usage")
	}
}
