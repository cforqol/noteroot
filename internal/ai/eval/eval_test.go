package eval

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Synthetic notes n01.md .. n10.md; no real vault content.
func notePath(i int) string { return fmt.Sprintf("n%02d.md", i) }

type fakeAsker map[string]Answer

func (f fakeAsker) Ask(_ context.Context, q string) (Answer, error) {
	a, ok := f[q]
	if !ok {
		return Answer{}, errors.New("boom")
	}
	return a, nil
}

func near(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func TestParse_validatesEveryLine(t *testing.T) {
	good := "{\"question\":\"q1\",\"expected_paths\":[\"a.md\"],\"answer_must_cite\":[\"a.md\"]}\n\n{\"question\":\" q2 \",\"expected_paths\":[\"b.md\",\"c.md\"]}\n"
	qs, err := Parse(strings.NewReader(good))
	if err != nil || len(qs) != 2 || qs[1].Question != "q2" || qs[0].MustCite[0] != "a.md" {
		t.Fatalf("%v %+v", err, qs)
	}
	bad := map[string]string{
		"empty file":        "\n",
		"not json":          "nope\n",
		"unknown field":     `{"question":"q","expected_paths":["a.md"],"extra":1}` + "\n",
		"no question":       `{"question":" ","expected_paths":["a.md"]}` + "\n",
		"no expected":       `{"question":"q","expected_paths":[]}` + "\n",
		"empty path":        `{"question":"q","expected_paths":[""]}` + "\n",
		"escaping path":     `{"question":"q","expected_paths":["../x.md"]}` + "\n",
		"absolute path":     `{"question":"q","expected_paths":["/x.md"]}` + "\n",
		"bad must cite":     `{"question":"q","expected_paths":["a.md"],"answer_must_cite":["a\\x.md"]}` + "\n",
		"duplicate q":       `{"question":"q","expected_paths":["a.md"]}` + "\n" + `{"question":"q","expected_paths":["b.md"]}` + "\n",
		"trailing data":     `{"question":"q","expected_paths":["a.md"]} {}` + "\n",
		"second line broke": `{"question":"q","expected_paths":["a.md"]}` + "\n{\n",
	}
	for name, in := range bad {
		if _, err := Parse(strings.NewReader(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "gold-set.jsonl")
	if err := os.WriteFile(p, []byte(`{"question":"q","expected_paths":["a.md"]}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if qs, err := Load(p); err != nil || len(qs) != 1 {
		t.Fatal(err, qs)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing file accepted")
	}
	if err := os.WriteFile(p, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("error should name the file: %v", err)
	}
}

func TestMetrics(t *testing.T) {
	ret := []string{"x.md", "a.md", "x.md", "y.md", "z.md", "b.md"} // distinct order: x a y z b
	near(t, "recall", RecallAt(5, []string{"a.md", "b.md", "c.md"}, ret), 2.0/3)
	near(t, "rr", ReciprocalRank([]string{"c.md", "a.md"}, ret), 0.5)
	near(t, "recall none", RecallAt(5, []string{"q.md"}, ret), 0)
	near(t, "rr none", ReciprocalRank([]string{"q.md"}, ret), 0)
	near(t, "recall@1", RecallAt(1, []string{"a.md"}, ret), 0)
	near(t, "recall empty", RecallAt(5, nil, ret), 0)
}

func TestCoverage(t *testing.T) {
	text := "Raft elects a leader (n01.md:3-9).\n\nThis one cites a made up note (zz.md:1-2).\r\n\r\n\n  \nCites two (n02.md:4) and (n01.md:1).\n\nNothing cited here."
	c, n := Coverage(text, []string{"n01.md", "n02.md"})
	if n != 4 {
		t.Fatalf("paragraphs = %d", n)
	}
	near(t, "coverage", c, 0.5)
	if c, n := Coverage("  \n\n ", nil); c != 0 || n != 0 {
		t.Fatal(c, n)
	}
}

func TestRun_computesMeansAndRecordsFailures(t *testing.T) {
	qs := []Question{
		{Question: "q1", Expected: []string{notePath(1)}, MustCite: []string{notePath(1)}},
		{Question: "q2", Expected: []string{notePath(2), notePath(3)}, MustCite: []string{notePath(3)}},
		{Question: "q3", Expected: []string{notePath(9)}},
		{Question: "q4", Expected: []string{notePath(4)}},
	}
	a := fakeAsker{
		"q1": {Retrieved: []string{notePath(1), notePath(5)}, Text: "ok (n01.md:1-2).\n\nalso (n01.md:3)."},
		"q2": {Retrieved: []string{notePath(5), notePath(2)}, Text: "uncited.\n\nbut (n02.md:1)."},
		"q3": {Retrieved: []string{notePath(5)}}, // retrieval only: no provider
	}
	rep := Run(context.Background(), a, qs)
	if len(rep.Results) != 4 || rep.Failed != 1 || rep.Results[3].Err == "" {
		t.Fatalf("%+v", rep)
	}
	s := rep.Summary
	near(t, "recall5", s.Recall5, (1+0.5+0+0)/4)
	near(t, "mrr", s.MRR, (1+0.5)/4)
	near(t, "coverage", s.Coverage, (1+0.5)/2)
	if s.Questions != 4 || s.Answered != 2 || !s.CoverageMeasured() {
		t.Fatalf("%+v", s)
	}
	if !rep.Results[0].MustCiteOK || rep.Results[1].MustCiteOK || !rep.Results[2].MustCiteOK {
		t.Fatalf("must cite: %+v", rep.Results)
	}
	if s.MustCiteFailed != 1 {
		t.Fatal(s.MustCiteFailed)
	}
}

func TestRun_stopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rep := Run(ctx, fakeAsker{"q": {}}, []Question{{Question: "q", Expected: []string{"a.md"}}})
	if rep.Results[0].Err == "" {
		t.Fatal("cancelled run must record the error")
	}
}

func TestRun_emptyGoldSetHasNoNaN(t *testing.T) {
	rep := Run(context.Background(), fakeAsker{}, nil)
	if rep.Summary.Recall5 != 0 || rep.Summary.CoverageMeasured() {
		t.Fatalf("%+v", rep.Summary)
	}
}

func TestGate(t *testing.T) {
	base := &Baseline{Recall5: 0.80, MRR: 0.7, Coverage: 0.95}
	ok := Summary{Recall5: 0.75, Answered: 10, Coverage: 0.9, Questions: 10}
	if f := Gate(ok, base, GateOptions{}); len(f) != 0 {
		t.Fatalf("exactly 5 points and exactly 0.9 pass: %v", f)
	}
	drop := ok
	drop.Recall5 = 0.7499
	if f := Gate(drop, base, GateOptions{}); len(f) != 1 || !strings.Contains(f[0], "recall@5") {
		t.Fatal(f)
	}
	low := ok
	low.Coverage = 0.89
	if f := Gate(low, nil, GateOptions{}); len(f) != 1 || !strings.Contains(f[0], "coverage") {
		t.Fatal(f)
	}
	none := Summary{Recall5: 0.0, Questions: 3}
	if f := Gate(none, nil, GateOptions{}); len(f) != 1 || !strings.Contains(f[0], "not measured") {
		t.Fatalf("no answers must fail: %v", f)
	}
	if f := Gate(none, nil, GateOptions{RetrievalOnly: true}); len(f) != 0 {
		t.Fatalf("no absolute recall gate without a baseline: %v", f)
	}
	if f := Gate(Summary{Recall5: 0.1, Questions: 3}, base, GateOptions{RetrievalOnly: true}); len(f) != 1 {
		t.Fatal(f)
	}
	if f := Gate(Summary{}, nil, GateOptions{}); len(f) != 1 {
		t.Fatalf("an empty run is never green: %v", f)
	}
}

func TestBaselineRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "eval-baseline.json")
	s := Summary{Questions: 10, Answered: 8, Recall5: 0.8, MRR: 0.6, Coverage: 0.95}
	if err := WriteBaseline(p, s, "m1"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	b, err := ReadBaseline(p)
	if err != nil || b.Recall5 != 0.8 || b.Questions != 10 || b.Note != "m1" {
		t.Fatalf("%v %+v", err, b)
	}
	if _, err := ReadBaseline(filepath.Join(t.TempDir(), "x.json")); err == nil {
		t.Fatal("missing baseline accepted")
	}
	_ = os.WriteFile(p, []byte(`{"recall5":2}`), 0o600)
	if _, err := ReadBaseline(p); err == nil {
		t.Fatal("out of range baseline accepted")
	}
	_ = os.WriteFile(p, []byte(`junk`), 0o600)
	if _, err := ReadBaseline(p); err == nil {
		t.Fatal("junk accepted")
	}
	if err := WriteBaseline(filepath.Join(t.TempDir(), "no", "dir", "b.json"), s, ""); err == nil {
		t.Fatal("unwritable path accepted")
	}
}

func TestSample_isSeededAndOnlyAnswered(t *testing.T) {
	var rs []Result
	for i := 1; i <= 30; i++ {
		rs = append(rs, Result{Question: fmt.Sprintf("q%d", i), Answered: i%5 != 0, Text: "t"})
	}
	a, b, c := Sample(rs, 20, 7), Sample(rs, 20, 7), Sample(rs, 20, 8)
	if len(a) != 20 {
		t.Fatal(len(a))
	}
	same, diff := true, false
	for i := range a {
		if a[i].Question != b[i].Question {
			same = false
		}
		if a[i].Question != c[i].Question {
			diff = true
		}
		if !a[i].Answered {
			t.Fatal("unanswered sampled")
		}
	}
	if !same || !diff {
		t.Fatalf("same=%v diff=%v", same, diff)
	}
	if got := Sample(rs[:3], 20, 1); len(got) != 3 {
		t.Fatal(len(got))
	}
	if Sample(nil, 20, 1) != nil {
		t.Fatal("nil expected")
	}
}

func TestWriteSheet(t *testing.T) {
	p := filepath.Join(t.TempDir(), "review.md")
	items := []Result{{Question: "why?", Text: "because (n01.md:1)", Retrieved: []string{"n01.md"}}}
	if err := WriteSheet(p, items, 7); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	for _, w := range []string{"why?", "because (n01.md:1)", "supported by the cited note", "seed 7", "private"} {
		if !strings.Contains(string(b), w) {
			t.Errorf("sheet lacks %q:\n%s", w, b)
		}
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if err := WriteSheet(filepath.Join(t.TempDir(), "no", "x.md"), items, 1); err == nil {
		t.Fatal("unwritable accepted")
	}
}

func TestInsideRepo(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "sub"), 0o755)
	_ = os.Mkdir(filepath.Join(root, ".git"), 0o755)
	if !InsideRepo(filepath.Join(root, "sub", "gold-set.json")) {
		t.Fatal("inside a work tree not detected")
	}
	if InsideRepo(filepath.Join(t.TempDir(), "gold-set.json")) {
		t.Fatal("outside reported inside")
	}
	w := t.TempDir()
	_ = os.WriteFile(filepath.Join(w, ".git"), []byte("gitdir: x"), 0o600)
	if !InsideRepo(filepath.Join(w, "g.json")) {
		t.Fatal(".git file not detected")
	}
}

func TestFormat(t *testing.T) {
	rep := Report{Summary: Summary{Questions: 10, Answered: 9, Recall5: 0.8, MRR: 0.65, Coverage: 0.93}, Failed: 1}
	out := Format(rep, &Baseline{Recall5: 0.85, MRR: 0.6, Coverage: 0.95}, nil)
	for _, w := range []string{"recall@5", "0.800", "0.850", "-0.050", "mrr", "citation coverage", "0.930", "PASS"} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q:\n%s", w, out)
		}
	}
	out = Format(Report{Summary: Summary{Questions: 2}}, nil, []string{"recall@5 fell"})
	if !strings.Contains(out, "FAIL") || !strings.Contains(out, "recall@5 fell") || !strings.Contains(out, "n/a") {
		t.Fatal(out)
	}
}

// --- HTTP asker against a fake sidecar ---

func sse(w http.ResponseWriter, evs ...[2]string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range evs {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e[0], e[1])
	}
}

func fakeSidecar(t *testing.T, stream func(w http.ResponseWriter)) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /chat", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Noteroot-AI-Secret") != "s3" || r.Header.Get("X-Noteroot-Notebook") != "work" {
			http.Error(w, `{"error":"unauthorized"}`, 401)
			return
		}
		fmt.Fprint(w, `{"run_id":"r1"}`)
	})
	mux.HandleFunc("GET /chat/r1/stream", func(w http.ResponseWriter, r *http.Request) { stream(w) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func asker(srv *httptest.Server) *HTTPAsker {
	return &HTTPAsker{BaseURL: srv.URL, Secret: "s3", Slug: "work"}
}

func TestHTTPAsker_collectsRetrievalAndTokens(t *testing.T) {
	srv := fakeSidecar(t, func(w http.ResponseWriter) {
		sse(w,
			[2]string{"retrieval", `{"chunks":[{"path":"n01.md","line_start":1,"line_end":3},{"path":"n01.md","line_start":4,"line_end":5},{"path":"n02.md","line_start":1,"line_end":2}],"degraded":false}`},
			[2]string{"token", `{"text":"Hello "}`}, [2]string{"token", `{"text":"(n01.md:1)."}`},
			[2]string{"done", `{"run_id":"r1","status":"ok"}`})
	})
	a, err := asker(srv).Ask(context.Background(), "q")
	if err != nil || strings.Join(a.Retrieved, ",") != "n01.md,n02.md" || a.Text != "Hello (n01.md:1)." {
		t.Fatalf("%v %+v", err, a)
	}
}

func TestHTTPAsker_failures(t *testing.T) {
	srv := fakeSidecar(t, func(w http.ResponseWriter) { sse(w, [2]string{"done", `{}`}) })
	if _, err := (&HTTPAsker{BaseURL: srv.URL, Secret: "bad", Slug: "work"}).Ask(context.Background(), "q"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("wrong secret: %v", err)
	}
	if _, err := (&HTTPAsker{BaseURL: "http://127.0.0.1:1", Secret: "s3", Slug: "work"}).Ask(context.Background(), "q"); err == nil {
		t.Fatal("unreachable accepted")
	}
	if _, err := (&HTTPAsker{BaseURL: "://bad", Slug: "work"}).Ask(context.Background(), "q"); err == nil {
		t.Fatal("bad url accepted")
	}
	srv = fakeSidecar(t, func(w http.ResponseWriter) { sse(w, [2]string{"error", `{"code":"busy","message":"nope"}`}) })
	if _, err := asker(srv).Ask(context.Background(), "q"); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("%v", err)
	}
	// an error after the retrieval (no provider) is an answer without text
	srv = fakeSidecar(t, func(w http.ResponseWriter) {
		sse(w, [2]string{"retrieval", `{"chunks":[{"path":"a.md"}]}`}, [2]string{"error", `{"code":"no_provider","message":"x"}`})
	})
	a, err := asker(srv).Ask(context.Background(), "q")
	if err != nil || a.Text != "" || len(a.Retrieved) != 1 {
		t.Fatalf("%v %+v", err, a)
	}
	srv = fakeSidecar(t, func(w http.ResponseWriter) { sse(w, [2]string{"retrieval", `{bad`}) })
	if _, err := asker(srv).Ask(context.Background(), "q"); err == nil {
		t.Fatal("bad event accepted")
	}
	srv = fakeSidecar(t, func(w http.ResponseWriter) { sse(w, [2]string{"token", `{"text":"cut"}`}) })
	if _, err := asker(srv).Ask(context.Background(), "q"); err == nil || !strings.Contains(err.Error(), "done") {
		t.Fatalf("stream without done must fail: %v", err)
	}
	srv = fakeSidecar(t, func(w http.ResponseWriter) { http.Error(w, "no", 500) })
	if _, err := asker(srv).Ask(context.Background(), "q"); err == nil {
		t.Fatal("500 accepted")
	}
	for _, body := range []string{`{"run_id":""}`, `x`} {
		bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
		if _, err := (&HTTPAsker{BaseURL: bad.URL, Slug: "work"}).Ask(context.Background(), "q"); err == nil {
			t.Fatalf("%q accepted", body)
		}
		bad.Close()
	}
}
