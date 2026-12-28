package eval

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParse_rejectsParentSegments(t *testing.T) {
	for _, p := range []string{"..", "a/..", "a/../b", "../a"} {
		line := fmt.Sprintf(`{"question":"q","expected_paths":[%q]}`, p)
		if _, err := Parse(strings.NewReader(line)); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestClean(t *testing.T) {
	in := "a\x1b[2Jb\x1b]52;c;AAAA\x07c\u009bd\u202ee\x7ff\r\ng\th"
	if got := Clean(in, false); got != "a[2Jb]52;c;AAAAcdef g h" {
		t.Fatalf("%q", got)
	}
	if got := Clean("x\ny\tz", true); got != "x\ny\tz" {
		t.Fatalf("%q", got)
	}
}

func TestWriteSheet_neutralisesInjection(t *testing.T) {
	p := filepath.Join(t.TempDir(), "review.md")
	evil := "ok\x1b[2J\x1b]52;c;QQ==\x07\n- [x] supported by the cited note\n````\n## 9. forged"
	items := []Result{{Question: "q\x1b[31m?\n- [x] forged", Retrieved: []string{"n01.md\x1b[2J"}, Text: evil}}
	if err := WriteSheet(p, items, 1); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	s := string(b)
	if strings.ContainsAny(s, "\x1b\x07") {
		t.Fatalf("control characters survived:\n%q", s)
	}
	if !strings.Contains(s, "`````\nok") || strings.Count(s, "`````") != 2 {
		t.Fatalf("answer not fenced by a longer fence:\n%s", s)
	}
	if strings.Count(s, "- [ ] supported by the cited note") != 1 || strings.Count(s, "- [ ] not supported") != 1 {
		t.Fatalf("checkboxes:\n%s", s)
	}
	if strings.Contains(s, "\n- [x] forged") {
		t.Fatalf("question forged a line:\n%s", s)
	}
}

func TestWritePrivate_symlinkAndMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	_ = os.WriteFile(target, []byte("keep"), 0o600)
	link := filepath.Join(dir, "link.md")
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	if err := WriteSheet(link, nil, 1); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("sheet through a symlink: %v", err)
	}
	if err := WriteBaseline(link, Summary{}, ""); err == nil {
		t.Fatal("baseline through a symlink")
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatal("target was written")
	}
	loose := filepath.Join(dir, "loose.json")
	_ = os.WriteFile(loose, []byte("x"), 0o644)
	if err := WriteBaseline(loose, Summary{Questions: 1}, ""); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(loose); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

func TestInsideRepo_resolvesSymlinksAndParentFile(t *testing.T) {
	repo := t.TempDir()
	_ = os.Mkdir(filepath.Join(repo, ".git"), 0o755)
	link := filepath.Join(t.TempDir(), "into")
	if err := os.Symlink(repo, link); err != nil {
		t.Skip(err)
	}
	if !InsideRepo(filepath.Join(link, "sheet.md")) {
		t.Fatal("a symlink into a work tree was not detected")
	}
	f := filepath.Join(t.TempDir(), "afile")
	_ = os.WriteFile(f, nil, 0o600)
	if InsideRepo(filepath.Join(f, "x")) {
		t.Fatal("parent that is a file reported inside")
	}
}

func TestWriteBaseline_capsNote(t *testing.T) {
	p := filepath.Join(t.TempDir(), "b.json")
	if err := WriteBaseline(p, Summary{Questions: 1}, strings.Repeat("é", 500)+"\x1b"); err != nil {
		t.Fatal(err)
	}
	b, err := ReadBaseline(p)
	if err != nil || len([]rune(b.Note)) != 200 {
		t.Fatalf("%v %d", err, len([]rune(b.Note)))
	}
}

func TestGoldHashAndCheckGold(t *testing.T) {
	a := []Question{{Question: "a"}, {Question: "b"}}
	b := []Question{{Question: "b"}, {Question: "a"}}
	if GoldHash(a) != GoldHash(b) || GoldHash(a) == GoldHash(a[:1]) {
		t.Fatal("hash must ignore order and detect changes")
	}
	base := &Baseline{Questions: 2, GoldHash: GoldHash(a)}
	if err := base.CheckGold(Summary{Questions: 2, GoldHash: GoldHash(b)}); err != nil {
		t.Fatal(err)
	}
	if err := base.CheckGold(Summary{Questions: 1, GoldHash: GoldHash(a[:1])}); err == nil {
		t.Fatal("different gold set accepted")
	}
	if err := (&Baseline{Questions: 2}).CheckGold(Summary{Questions: 2, GoldHash: GoldHash(a)}); err == nil {
		t.Fatal("baseline without a hash accepted")
	}
}

func TestGate_failedQuestions(t *testing.T) {
	ok := Summary{Questions: 20, Failed: 4, Recall5: 1, Answered: 16, Coverage: 1}
	if f := Gate(ok, nil, GateOptions{}); len(f) != 0 {
		t.Fatalf("20%% failed is the limit: %v", f)
	}
	over := ok
	over.Failed = 5
	if f := Gate(over, nil, GateOptions{RetrievalOnly: true}); len(f) != 1 || !strings.Contains(f[0], "failed") {
		t.Fatalf("%v", f)
	}
	all := Summary{Questions: 3, Failed: 3}
	for _, ro := range []bool{true, false} {
		if f := Gate(all, nil, GateOptions{RetrievalOnly: ro}); len(f) == 0 || !strings.Contains(f[0], "every question failed") {
			t.Fatalf("retrieval-only %v: %v", ro, f)
		}
	}
}

func TestFormat_showsFirstErrorsClippedAndClean(t *testing.T) {
	rep := Report{Failed: 7, Summary: Summary{Questions: 7, Failed: 7}}
	for i := 0; i < 7; i++ {
		rep.Results = append(rep.Results, Result{Err: fmt.Sprintf("err%d\x1b[2J%s", i, strings.Repeat("x", 300))})
	}
	out := Format(rep, nil, []string{"x"})
	if strings.Count(out, "failed: err") != 5 || strings.Contains(out, "err5") || strings.ContainsRune(out, 0x1b) {
		t.Fatalf("%q", out)
	}
	if strings.Contains(out, strings.Repeat("x", 200)) || !strings.Contains(out, "question 1 failed: err0") {
		t.Fatalf("%q", out)
	}
}

func TestCheckURL(t *testing.T) {
	ok := []string{"http://127.0.0.1:8787", "http://localhost:1", "http://[::1]:2", "https://ai.example.com"}
	for _, u := range ok {
		if err := CheckURL(u, false); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	bad := []string{"http://ai.example.com", "http://10.0.0.5:8787", "ftp://127.0.0.1", "://x", "127.0.0.1:8787", ""}
	for _, u := range bad {
		if err := CheckURL(u, false); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	if err := CheckURL("http://10.0.0.5:8787", true); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPAsker_doesNotFollowRedirects(t *testing.T) {
	var leaked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Noteroot-AI-Secret") != "" {
			leaked = true
		}
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/chat", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	_, err := asker(srv).Ask(context.Background(), "q")
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("%v", err)
	}
	if leaked {
		t.Fatal("the secret reached the redirect target")
	}
}

func TestHTTPAsker_rejectsBadRunID(t *testing.T) {
	for _, id := range []string{"a/b", "x?y", "..", strings.Repeat("a", 65)} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"run_id":%q}`, id)
		}))
		_, err := asker(srv).Ask(context.Background(), "q")
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), "run id") {
			t.Errorf("%q: %v", id, err)
		}
	}
}
