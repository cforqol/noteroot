package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"noteroot/internal/config"
)

const aiNoteHead = "---\nsource: ai\nmodel: m\ngenerated_at: 2026-01-02T03:04:05Z\nrun_id: r1\nconfidence: grounded\ntags: [a, b]\n"

func aiNote(extra string) string { return aiNoteHead + extra + "---\nbody\n" }

func TestValidateAINote_accepts(t *testing.T) {
	for name, src := range map[string]string{
		"minimal": aiNote(""),
		"full": aiNote("prompt_hash: abc\ntitle: T\nid: 01ARZ3NDEKTSV4RRFFQ69G5FAVXY\nquestion: why\n" +
			"retrieved_from:\n  - path: a.md\n    etag: e1\n    lines: [1, 2]\n"),
		"string time": strings.Replace(aiNote(""), "2026-01-02T03:04:05Z", `"2026-01-02T03:04:05Z"`, 1),
	} {
		if err := validateAINote([]byte(src)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestValidateAINote_rejects(t *testing.T) {
	long := strings.Repeat("x", 600)
	var many strings.Builder
	for i := 0; i < 51; i++ {
		many.WriteString("  - path: a.md\n")
	}
	var tags strings.Builder
	for i := 0; i < 21; i++ {
		tags.WriteString("t, ")
	}
	sub := func(old, repl string) string { return strings.Replace(aiNote(""), old, repl, 1) }
	cases := map[string]string{
		"no block":           "just text\n",
		"bad yaml":           "---\nkey: [unclosed\n---\n",
		"unknown key":        aiNote("extra: 1\n"),
		"missing model":      sub("model: m\n", ""),
		"missing tags":       sub("tags: [a, b]\n", ""),
		"source not ai":      sub("source: ai", "source: human"),
		"model not string":   sub("model: m", "model: 5"),
		"model too long":     sub("model: m", "model: "+long),
		"model control":      sub("model: m", `model: "a\nb"`),
		"prompt_hash list":   aiNote("prompt_hash: [1]\n"),
		"title not string":   aiNote("title: 3\n"),
		"question not str":   aiNote("question: 3\n"),
		"question too long":  aiNote("question: " + strings.Repeat("q", 1001) + "\n"),
		"generated_at bad":   sub("2026-01-02T03:04:05Z", `"yesterday"`),
		"generated_at int":   sub("2026-01-02T03:04:05Z", "5"),
		"confidence unknown": sub("grounded", "certain"),
		"confidence number":  sub("confidence: grounded", "confidence: 1"),
		"tags not list":      sub("[a, b]", "a"),
		"too many tags":      sub("[a, b]", "["+tags.String()+"t]"),
		"tag invalid":        sub("[a, b]", `["a b"]`),
		"tag not string":     sub("[a, b]", "[1]"),
		"sources not list":   aiNote("retrieved_from: x\n"),
		"too many sources":   aiNote("retrieved_from:\n" + many.String()),
		"source not map":     aiNote("retrieved_from:\n  - x\n"),
		"source bad key":     aiNote("retrieved_from:\n  - url: u\n"),
		"source path long":   aiNote("retrieved_from:\n  - path: " + strings.Repeat("p", 513) + "\n"),
		"source etag ctrl":   aiNote("retrieved_from:\n  - etag: \"a\\tb\"\n"),
		"lines not list":     aiNote("retrieved_from:\n  - lines: 3\n"),
		"lines wrong len":    aiNote("retrieved_from:\n  - lines: [1]\n"),
		"lines not ints":     aiNote("retrieved_from:\n  - lines: [1, a]\n"),
	}
	for name, src := range cases {
		if err := validateAINote([]byte(src)); err == nil {
			t.Errorf("%s: accepted", name)
		} else if name != "bad yaml" && strings.Contains(err.Error(), "not valid YAML") {
			t.Errorf("%s: rejected as bad YAML, not for its own defect", name)
		}
	}
}

func TestLoopbackOnly_badAddress(t *testing.T) {
	if err := loopbackOnly("tcp", "no-port", (syscall.RawConn)(nil)); err == nil {
		t.Error("an address without a port was accepted")
	}
	if err := loopbackOnly("tcp", "localhost:80", (syscall.RawConn)(nil)); err == nil {
		t.Error("an unresolved host name was accepted")
	}
}

func TestIsDigits(t *testing.T) {
	for s, want := range map[string]bool{"": true, "0123": true, "12a": false, "a": false, "1.2": false, "-1": false} {
		if got := isDigits(s); got != want {
			t.Errorf("isDigits(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestAIGuard_refusesABrokenNotebookOnly(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	called := 0
	h := srv.aiGuard(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called++ }))
	run := func(slug string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		if slug != "" {
			r.SetPathValue("slug", slug)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	if run("").Code != http.StatusOK || run("work").Code != http.StatusOK || called != 2 {
		t.Fatalf("healthy requests were not passed through (called=%d)", called)
	}
	for i := 0; i < 100; i++ {
		srv.breakers.Failure("work", "boom")
	}
	rec := run("work")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || called != 2 {
		t.Errorf("broken notebook: code=%d retry-after=%q called=%d", rec.Code, rec.Header().Get("Retry-After"), called)
	}
	if run("").Code != http.StatusOK {
		t.Error("a request without a slug was refused")
	}
}

func TestListTokens_shapesAndErrors(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	if rec := doReq(t, srv, http.MethodGet, "/n/nope/tokens", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown notebook = %d, want 404", rec.Code)
	}
	ai := mintAI(t, srv, `"expires_in":"1h"`)
	plain := issueToken(t, srv, `{"name":"plain","scopes":"note:read"}`)
	bearer := map[string]string{"Authorization": "Bearer " + ai.Token}
	if rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path=a.md", "", bearer); rec.Code != http.StatusOK {
		t.Fatalf("token use = %d", rec.Code)
	}
	if rec := doReq(t, srv, http.MethodDelete, "/n/work/tokens?id="+plain.ID, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d", rec.Code)
	}
	body := doReq(t, srv, http.MethodGet, "/n/work/tokens", "", nil).Body.String()
	for _, want := range []string{`"expires_at"`, `"last_used_at"`, `"revoked_at"`, `"label":"ai"`} {
		if !strings.Contains(body, want) {
			t.Errorf("list lacks %s: %s", want, body)
		}
	}
}
