package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A fake sidecar over a synthetic 10-note notebook: question "qN" is answered
// from note nNN.md, cited unless the question is "qN-bare".
func sidecar(t *testing.T, retrieveWrong bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /chat", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Noteroot-AI-Secret") != "s3" {
			http.Error(w, "no", 401)
			return
		}
		fmt.Fprint(w, `{"run_id":"r1"}`)
	})
	mux.HandleFunc("GET /chat/r1/stream", func(w http.ResponseWriter, r *http.Request) {
		path := "n01.md"
		if retrieveWrong {
			path = "n09.md"
		}
		fmt.Fprintf(w, "event: retrieval\ndata: {\"chunks\":[{\"path\":%q}]}\n\n", path)
		fmt.Fprintf(w, "event: token\ndata: {\"text\":\"fact (%s:1-2).\"}\n\n", path)
		fmt.Fprint(w, "event: done\ndata: {}\n\n")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func gold(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "gold-set.jsonl")
	body := ""
	for i := 1; i <= 10; i++ {
		body += fmt.Sprintf("{\"question\":\"q%d\",\"expected_paths\":[\"n01.md\"]}\n", i)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func exec(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), args, env(map[string]string{"AI_PROXY_SECRET": "s3"}), &out, &errb)
	return code, out.String(), errb.String()
}

func TestRun_baselineThenRegression(t *testing.T) {
	dir := t.TempDir()
	g, base, sheet := gold(t, dir), filepath.Join(dir, "eval-baseline.json"), filepath.Join(dir, "review.md")
	good := sidecar(t, false)
	code, out, errs := exec(t, "-gold", g, "-url", good.URL, "-slug", "work", "-write-baseline", base, "-review-sheet", sheet)
	if code != 0 || !strings.Contains(out, "PASS") || !strings.Contains(out, "1.000") {
		t.Fatalf("%d\n%s\n%s", code, out, errs)
	}
	if b, err := os.ReadFile(sheet); err != nil || !strings.Contains(string(b), "q1") {
		t.Fatalf("review sheet: %v", err)
	}
	if code, out, _ = exec(t, "-gold", g, "-url", good.URL, "-slug", "work", "-baseline", base); code != 0 {
		t.Fatalf("same run must pass: %d\n%s", code, out)
	}
	bad := sidecar(t, true)
	code, out, _ = exec(t, "-gold", g, "-url", bad.URL, "-slug", "work", "-baseline", base)
	if code != 1 || !strings.Contains(out, "FAIL") || !strings.Contains(out, "recall@5 fell") {
		t.Fatalf("regression must fail: %d\n%s", code, out)
	}
	// without a baseline there is no absolute recall gate
	if code, out, _ = exec(t, "-gold", g, "-url", bad.URL, "-slug", "work"); code != 0 {
		t.Fatalf("no baseline, no recall gate: %d\n%s", code, out)
	}
}

func TestRun_usageAndInputErrors(t *testing.T) {
	dir := t.TempDir()
	g := gold(t, dir)
	srv := sidecar(t, false)
	cases := map[string][]string{
		"no flags":         {},
		"bad flag":         {"-nope"},
		"no slug":          {"-gold", g, "-url", srv.URL},
		"missing gold":     {"-gold", filepath.Join(dir, "x"), "-url", srv.URL, "-slug", "work"},
		"missing baseline": {"-gold", g, "-url", srv.URL, "-slug", "work", "-baseline", filepath.Join(dir, "nope.json")},
		"bad write":        {"-gold", g, "-url", srv.URL, "-slug", "work", "-write-baseline", filepath.Join(dir, "no", "b.json")},
		"bad sheet":        {"-gold", g, "-url", srv.URL, "-slug", "work", "-review-sheet", filepath.Join(dir, "no", "r.md")},
	}
	for name, args := range cases {
		if code, _, errs := exec(t, args...); code != 2 || errs == "" {
			t.Errorf("%s: code %d, stderr %q", name, code, errs)
		}
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"-gold", g, "-url", srv.URL, "-slug", "work"}, env(nil), &out, &errb); code != 2 || !strings.Contains(errb.String(), "AI_PROXY_SECRET") {
		t.Fatalf("missing secret: %d %s", code, errb.String())
	}
}

func TestRun_warnsForPrivateFilesInsideARepo(t *testing.T) {
	root := t.TempDir()
	_ = os.Mkdir(filepath.Join(root, ".git"), 0o755)
	g := gold(t, root)
	srv := sidecar(t, false)
	_, _, errs := exec(t, "-gold", g, "-url", srv.URL, "-slug", "work")
	if !strings.Contains(errs, "warning") || !strings.Contains(errs, "work tree") {
		t.Fatalf("no warning: %q", errs)
	}
	// the review sheet holds answer text: refused inside a repo
	code, _, errs := exec(t, "-gold", g, "-url", srv.URL, "-slug", "work", "-review-sheet", filepath.Join(root, "review.md"))
	if code != 2 || !strings.Contains(errs, "review sheet") {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestRun_retrievalOnlyAndNoAnswers(t *testing.T) {
	dir := t.TempDir()
	g := gold(t, dir)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /chat", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"run_id":"r1"}`) })
	mux.HandleFunc("GET /chat/r1/stream", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "event: retrieval\ndata: {\"chunks\":[{\"path\":\"n01.md\"}]}\n\nevent: error\ndata: {\"code\":\"no_provider\"}\n\n")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if code, out, _ := exec(t, "-gold", g, "-url", srv.URL, "-slug", "work"); code != 1 || !strings.Contains(out, "not measured") {
		t.Fatalf("%d\n%s", code, out)
	}
	if code, out, _ := exec(t, "-gold", g, "-url", srv.URL, "-slug", "work", "-retrieval-only"); code != 0 || !strings.Contains(out, "n/a") {
		t.Fatalf("%d\n%s", code, out)
	}
}

func TestRun_cancelledRunFails(t *testing.T) {
	g := gold(t, t.TempDir())
	srv := sidecar(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errb bytes.Buffer
	code := run(ctx, []string{"-gold", g, "-url", srv.URL, "-slug", "work"}, env(map[string]string{"AI_PROXY_SECRET": "s3"}), &out, &errb)
	if code != 1 {
		t.Fatalf("%d\n%s", code, out.String())
	}
}

func TestRun_outageFailsTheGateAndKeepsTheBaseline(t *testing.T) {
	dir := t.TempDir()
	g, base := gold(t, dir), filepath.Join(dir, "eval-baseline.json")
	good := sidecar(t, false)
	if code, out, errs := exec(t, "-gold", g, "-url", good.URL, "-slug", "work", "-write-baseline", base); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out, errs)
	}
	before, _ := os.ReadFile(base)
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	code, out, errs := exec(t, "-gold", g, "-url", dead.URL, "-slug", "work", "-retrieval-only", "-write-baseline", base)
	if code != 1 || !strings.Contains(out, "every question failed") || !strings.Contains(out, "question 1 failed") || !strings.Contains(errs, "not written") {
		t.Fatalf("%d\n%s\n%s", code, out, errs)
	}
	if after, _ := os.ReadFile(base); string(after) != string(before) {
		t.Fatal("a failed run overwrote the baseline")
	}
}

func TestRun_refusesPlainHTTPToARemoteHost(t *testing.T) {
	g := gold(t, t.TempDir())
	code, _, errs := exec(t, "-gold", g, "-url", "http://ai.example.com", "-slug", "work")
	if code != 2 || !strings.Contains(errs, "allow-insecure") {
		t.Fatalf("%d %s", code, errs)
	}
}

func TestRun_baselineFromAnotherGoldSetIsRefused(t *testing.T) {
	dir := t.TempDir()
	g, base := gold(t, dir), filepath.Join(dir, "eval-baseline.json")
	srv := sidecar(t, false)
	if code, _, _ := exec(t, "-gold", g, "-url", srv.URL, "-slug", "work", "-write-baseline", base); code != 0 {
		t.Fatal(code)
	}
	other := filepath.Join(dir, "other.jsonl")
	_ = os.WriteFile(other, []byte("{\"question\":\"only\",\"expected_paths\":[\"n01.md\"]}\n"), 0o600)
	code, _, errs := exec(t, "-gold", other, "-url", srv.URL, "-slug", "work", "-baseline", base)
	if code != 2 || !strings.Contains(errs, "different gold set") {
		t.Fatalf("%d %s", code, errs)
	}
}
