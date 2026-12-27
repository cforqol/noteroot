package retrieve

import (
	"strings"
	"testing"
)

func TestFTSQuery_quotedOrWithoutStopwords(t *testing.T) {
	got := FTSQuery("How does the Raft leader election work?")
	want := `"raft" OR "leader" OR "election" OR "work"`
	if got != want {
		t.Fatalf("FTSQuery = %q, want %q", got, want)
	}
}

func TestFTSQuery_syntaxCharactersNeverSurvive(t *testing.T) {
	for _, in := range []string{
		`"unbalanced quote`, `a AND (b OR`, `NEAR(x y, 3)`, `col:val*`, `^start -minus +plus`, `x" OR "y`,
		"semi;colon 'single' back`tick`", `{json: "x"}`, "tab\tnew\nline", `\`, `*`, `""`, "(((", `--`,
	} {
		q := FTSQuery(in)
		for _, term := range strings.Split(q, " OR ") {
			if term == "" {
				continue
			}
			if len(term) < 3 || term[0] != '"' || term[len(term)-1] != '"' || strings.ContainsAny(term[1:len(term)-1], `"*():^+-{}'`+"`;\\ \t\n") {
				t.Errorf("FTSQuery(%q) = %q: bad term %q", in, q, term)
			}
		}
	}
}

func TestFTSQuery_boundaries(t *testing.T) {
	if FTSQuery("") != "" || FTSQuery("   ") != "" || FTSQuery("the and of a") != "" || FTSQuery("???") != "" {
		t.Error("an empty or stopword-only question must give an empty query")
	}
	if got := FTSQuery("Raft raft RAFT"); got != `"raft"` {
		t.Errorf("duplicates not collapsed: %q", got)
	}
	if got := FTSQuery("x go"); got != `"go"` { // one-letter terms carry nothing
		t.Errorf("short term kept: %q", got)
	}
	if got := FTSQuery("snake_case kebab-case ünïcode 2024"); got != `"snake" OR "case" OR "kebab" OR "ünïcode" OR "2024"` {
		t.Errorf("tokenization: %q", got)
	}
	long := strings.Repeat("word1 word2 word3 ", 100)
	for i := 0; i < 100; i++ {
		long += " term" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	if n := strings.Count(FTSQuery(long), " OR ") + 1; n > maxTerms {
		t.Errorf("%d terms, cap is %d", n, maxTerms)
	}
}

func TestStripFences(t *testing.T) {
	in := "before\n```go\nfunc secret() {}\n```\nmiddle\n~~~\ntilde code\n~~~\nafter\n```\nunterminated code"
	got := StripFences(in)
	for _, bad := range []string{"secret", "tilde", "unterminated", "```"} {
		if strings.Contains(got, bad) {
			t.Errorf("StripFences kept %q: %q", bad, got)
		}
	}
	for _, keep := range []string{"before", "middle", "after"} {
		if !strings.Contains(got, keep) {
			t.Errorf("StripFences lost %q: %q", keep, got)
		}
	}
	if StripFences("no fences here") != "no fences here" {
		t.Error("plain text changed")
	}
}

func TestShape_anchorAddsPathAndHeadingAndFencesStayLexicalOnly(t *testing.T) {
	q := "why does this fail?\n```\npanic_marker_xyz\n```"
	lex, sem := Shape(q, "projects/raft-notes.md", "Leader election")
	if !strings.Contains(lex, "panic_marker_xyz") {
		t.Error("code fence must stay in the lexical query")
	}
	if strings.Contains(sem, "panic_marker_xyz") {
		t.Error("code fence must be stripped from the embedding query")
	}
	for _, s := range []string{lex, sem} {
		for _, want := range []string{"projects/raft-notes.md", "Leader election"} {
			if !strings.Contains(s, want) {
				t.Errorf("shaped query lacks %q: %q", want, s)
			}
		}
	}
	lex, sem = Shape("plain", "", "")
	if lex != "plain" || sem != "plain" {
		t.Errorf("no anchor must leave the question alone: %q %q", lex, sem)
	}
}

func TestValidAnchor(t *testing.T) {
	good := []string{"a.md", "dir/sub/note.md", "dir with space/n.md"}
	bad := []string{"", "/abs.md", "../x.md", "a/../b.md", `a\b.md`, "a//b.md", "x.txt", "ai/x.md/..", "a\x00.md", strings.Repeat("a", 600) + ".md"}
	for _, p := range good {
		if !ValidAnchor(p) {
			t.Errorf("ValidAnchor(%q) = false", p)
		}
	}
	for _, p := range bad {
		if ValidAnchor(p) {
			t.Errorf("ValidAnchor(%q) = true", p)
		}
	}
}
