package save

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"noteroot/internal/frontmatter"
)

var day = time.Date(2026, 3, 9, 15, 4, 5, 0, time.UTC)

func TestPath(t *testing.T) {
	cases := []struct {
		name, q, run string
		n            int
		want         string
	}{
		{"basic", "What is Go?", "ABCDEF123456", 1, "ai/2026-03-09-what-is-go-abcdef12.md"},
		{"n zero", "hi", "r1", 0, "ai/2026-03-09-hi-r1.md"},
		{"n>1", "hi", "r1", 2, "ai/2026-03-09-hi-r1-2.md"},
		{"fallback slug", "日本語 !!!", "abc", 1, "ai/2026-03-09-answer-abc.md"},
		{"empty run", "x", "", 1, "ai/2026-03-09-x-run.md"},
		{"run filtered", "x", "--__--", 1, "ai/2026-03-09-x-run.md"},
		{"run strips punct", "x", "a-b_c.d:efghij", 1, "ai/2026-03-09-x-abcdefgh.md"},
		{"slug trim", "  --Hello,   World--  ", "r", 1, "ai/2026-03-09-hello-world-r.md"},
		{"slug max 40", strings.Repeat("a", 100), "r", 1, "ai/2026-03-09-" + strings.Repeat("a", 40) + "-r.md"},
		{"slug max trims dash", strings.Repeat("a", 39) + " b", "r", 1, "ai/2026-03-09-" + strings.Repeat("a", 39) + "-r.md"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Path(day, c.q, c.run, c.n)
			if got != c.want {
				t.Fatalf("got %q want %q", got, c.want)
			}
			if err := ValidatePath(got); err != nil {
				t.Fatalf("derived path invalid: %v", err)
			}
		})
	}
}

func TestPathHostileAlwaysValid(t *testing.T) {
	qs := []string{"", "../../etc/passwd", `..\..\x`, "a/b\\c", "%2e%2e", "\x00\n\r", "ÀÉÎ", "😀😀", "---", ".md", strings.Repeat("é", 500), "A B\u2028C"}
	runs := []string{"", "../..", "A/B", "\x00", "ÀÉ", strings.Repeat("Z", 100), "%00"}
	for _, q := range qs {
		for _, r := range runs {
			for _, n := range []int{-1, 0, 1, 2, 99} {
				p := Path(day, q, r, n)
				if err := ValidatePath(p); err != nil {
					t.Errorf("Path(%q,%q,%d)=%q invalid: %v", q, r, n, p, err)
				}
			}
		}
	}
}

func TestValidatePath(t *testing.T) {
	ok := []string{"ai/a.md", "ai/x/y.md", "ai/a.b_c-d.md", "ai/a/b/c/d.md"}
	for _, p := range ok {
		if err := ValidatePath(p); err != nil {
			t.Errorf("%q should be valid: %v", p, err)
		}
	}
	bad := map[string]string{
		"dotdot":       "ai/../x.md",
		"dotdot in":    "ai/a..b.md",
		"backslash":    `ai\a.md`,
		"backslash2":   `ai/a\b.md`,
		"double slash": "ai//a.md",
		"absolute":     "/ai/a.md",
		"uppercase":    "ai/A.md",
		"other prefix": "notes/a.md",
		"ai only":      "ai",
		"ai prefix":    "aix/a.md",
		"depth 6":      "ai/a/b/c/d/e.md",
		"dotfile":      "ai/.hidden.md",
		"dotdir":       "ai/.d/x.md",
		"no md":        "ai/a.txt",
		"no ext":       "ai/a",
		"percent":      "ai/a%20b.md",
		"unicode":      "ai/é.md",
		"nul":          "ai/a\x00.md",
		"newline":      "ai/a\n.md",
		"space":        "ai/a b.md",
		"trailing /":   "ai/a/",
		"too long":     "ai/" + strings.Repeat("a", 200) + ".md",
		"empty":        "",
	}
	for name, p := range bad {
		t.Run(name, func(t *testing.T) {
			err := ValidatePath(p)
			if err == nil {
				t.Fatalf("%q should be rejected", p)
			}
			if p != "" && strings.Contains(err.Error(), p) {
				t.Fatalf("error echoes input: %v", err)
			}
		})
	}
	if err := ValidatePath("ai/" + strings.Repeat("a", 196) + ".md"); err == nil {
		t.Error("203 chars should fail")
	}
	if err := ValidatePath("ai/" + strings.Repeat("a", 194) + ".md"); err != nil {
		t.Errorf("200 chars should pass: %v", err)
	}
}

func TestConfidence(t *testing.T) {
	ret := map[string]bool{"a.md": true, "dir/b.md": true}
	cases := []struct {
		name, ans, want string
	}{
		{"all cited", "Claim one (a.md:1-3).\n\nClaim two (dir/b.md:7).", "grounded"},
		{"one uncited", "Claim one (a.md:1-3).\n\nNo cite here.", "partial"},
		{"none", "Nothing cited.\n\nAt all.", "speculative"},
		{"empty", "", "speculative"},
		{"only headings", "# Title\n\n---\n\n```\ncode\n```", "speculative"},
		{"ignores headings hr code", "# T\n\nFact (a.md:2).\n\n***\n\n```go\nx\n\ny\n```\n\n## H", "grounded"},
		{"unretrieved path", "Fact (other.md:1-2).", "speculative"},
		{"unretrieved partial", "Fact (a.md:1).\n\nFact (zzz.md:1-2).", "partial"},
		{"reversed range", "Fact (a.md:9-3).", "grounded"},
		{"no parens", "Fact a.md:1-2.", "speculative"},
		{"overflow", "Fact (a.md:99999999999999999999).", "speculative"},
		{"multi-line paragraph", "Line one\nstill (a.md:1)", "grounded"},
		{"nil retrieved", "Fact (a.md:1).", "speculative"},
		{"crlf blank", "Fact (a.md:1).\r\n\r\nUncited", "partial"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := ret
			if c.name == "nil retrieved" {
				r = nil
			}
			if got := Confidence(c.ans, r); got != c.want {
				t.Fatalf("got %q want %q", got, c.want)
			}
		})
	}
}

var hostile = []string{
	"plain question",
	"line1\nline2",
	"---",
	"a: b",
	"# comment",
	`say "hi" and 'bye'`,
	"emoji 😀 here",
	"sep\u2028two\u2029three\u0085four",
	"yes",
	"null",
	"- item",
	"key: [1, 2]\n---\nfoo: bar",
	"zero\u200bwidth\u202eRTL\x00ctrl\x07",
	"!!binary x",
	"&anchor *alias",
	"{a: b}",
	"",
}

func note(q string) Note {
	return Note{
		Model:       "gpt-test",
		GeneratedAt: time.Date(2026, 3, 9, 15, 4, 5, 0, time.FixedZone("x", 3600)),
		RunID:       "run-01HZ:abc",
		Question:    q,
		Confidence:  "grounded",
		Sources:     []Source{{Path: "a.md", From: 1, To: 4, ETag: `"abc"`}},
		Answer:      "  The answer (a.md:1-4).\n\n",
	}
}

func TestBuildRoundTrip(t *testing.T) {
	for _, q := range hostile {
		out, err := Build(note(q))
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		block, body, ok := frontmatter.Split(out)
		if !ok {
			t.Fatalf("%q: no frontmatter", q)
		}
		if string(body) != "\nThe answer (a.md:1-4).\n" {
			t.Fatalf("%q: body %q", q, body)
		}
		var m map[string]any
		if err := yaml.Unmarshal(block, &m); err != nil {
			t.Fatalf("%q: %v\n%s", q, err, out)
		}
		keys := map[string]bool{"source": true, "model": true, "generated_at": true, "run_id": true, "prompt_hash": true, "question": true, "retrieved_from": true, "confidence": true, "tags": true}
		if len(m) != len(keys) {
			t.Fatalf("%q: keys %v", q, m)
		}
		for k := range keys {
			if _, ok := m[k]; !ok {
				t.Fatalf("missing %s", k)
			}
		}
		for _, k := range []string{"source", "model", "generated_at", "run_id", "prompt_hash", "question", "confidence"} {
			if _, ok := m[k].(string); !ok {
				t.Fatalf("%q: %s not string: %#v", q, k, m[k])
			}
		}
		if m["source"] != "ai" || m["model"] != "gpt-test" || m["run_id"] != "run-01HZ:abc" || m["confidence"] != "grounded" {
			t.Fatalf("values: %v", m)
		}
		if m["generated_at"] != "2026-03-09T14:04:05Z" {
			t.Fatalf("generated_at %v", m["generated_at"])
		}
		sum := sha256.Sum256([]byte(q))
		if m["prompt_hash"] != hex.EncodeToString(sum[:]) {
			t.Fatalf("hash")
		}
		qs := m["question"].(string)
		if strings.ContainsAny(qs, "\n\r\x00\u2028\u2029\u0085") || qs != strings.TrimSpace(qs) || strings.Contains(qs, "  ") {
			t.Fatalf("question not collapsed: %q", qs)
		}
		tags, ok := m["tags"].([]any)
		if !ok || len(tags) != 1 || tags[0] != "ai-unreviewed" {
			t.Fatalf("tags %v", m["tags"])
		}
		rf, ok := m["retrieved_from"].([]any)
		if !ok || len(rf) != 1 {
			t.Fatalf("retrieved_from %v", m["retrieved_from"])
		}
		e := rf[0].(map[string]any)
		lines := e["lines"].([]any)
		if e["path"] != "a.md" || e["etag"] != `"abc"` || len(lines) != 2 || lines[0] != 1 || lines[1] != 4 {
			t.Fatalf("entry %v", e)
		}
	}
}

func TestBuildFrontmatterParser(t *testing.T) {
	allowed := map[string]bool{"source": true, "model": true, "generated_at": true, "run_id": true, "prompt_hash": true, "question": true, "retrieved_from": true, "confidence": true, "tags": true, "title": true, "id": true}
	for _, q := range hostile {
		out, err := Build(note(q))
		if err != nil {
			t.Fatal(err)
		}
		doc := frontmatter.Parse(out)
		if doc.Err != nil {
			t.Fatalf("%q: %v", q, doc.Err)
		}
		for k := range doc.Meta {
			if !allowed[k] {
				t.Fatalf("unexpected key %s", k)
			}
		}
		rf := doc.Meta["retrieved_from"].([]any)
		for _, r := range rf {
			for _, l := range r.(map[string]any)["lines"].([]any) {
				if _, ok := l.(int); !ok {
					t.Fatalf("line not int: %#v", l)
				}
			}
		}
	}
}

func TestBuildKeyOrder(t *testing.T) {
	out, err := Build(note("q"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"source:", "model:", "generated_at:", "run_id:", "prompt_hash:", "question:", "retrieved_from:", "confidence:", "tags:"}
	s := string(out)
	if !strings.HasPrefix(s, "---\n") || !strings.Contains(s, "\n---\n\n") {
		t.Fatalf("shape: %s", s)
	}
	pos := -1
	for _, k := range want {
		i := strings.Index(s, "\n"+k)
		if k == "source:" {
			i = strings.Index(s, k)
		}
		if i <= pos {
			t.Fatalf("order of %s in\n%s", k, s)
		}
		pos = i
	}
	if !strings.HasSuffix(s, "The answer (a.md:1-4).\n") {
		t.Fatalf("suffix: %q", s)
	}
}

func TestBuildQuestionTruncation(t *testing.T) {
	q := strings.Repeat("é", 400) // 800 bytes
	out, err := Build(note(q))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	block, _, _ := frontmatter.Split(out)
	if err := yaml.Unmarshal(block, &m); err != nil {
		t.Fatal(err)
	}
	got := m["question"].(string)
	if len(got) > 500 || !utf8.ValidString(got) || len(got) < 498 {
		t.Fatalf("len %d valid=%v", len(got), utf8.ValidString(got))
	}
}

func TestBuildSources(t *testing.T) {
	n := note("q")
	n.Sources = nil
	for i := 0; i < 80; i++ {
		n.Sources = append(n.Sources, Source{Path: "p" + string(rune('a'+i%26)) + ".md", From: i, To: i + 1, ETag: "e"})
	}
	n.Sources = append(n.Sources, n.Sources[0], n.Sources[1])
	out, err := Build(n)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	block, _, _ := frontmatter.Split(out)
	if err := yaml.Unmarshal(block, &m); err != nil {
		t.Fatal(err)
	}
	if got := len(m["retrieved_from"].([]any)); got != 50 {
		t.Fatalf("got %d", got)
	}

	n.Sources = []Source{{Path: "a.md", From: 1, To: 2, ETag: "e"}, {Path: "a.md", From: 1, To: 2, ETag: "e"}, {Path: "a.md", From: 3, To: 4, ETag: "e"}}
	out, _ = Build(n)
	block, _, _ = frontmatter.Split(out)
	m = nil
	_ = yaml.Unmarshal(block, &m)
	if got := len(m["retrieved_from"].([]any)); got != 2 {
		t.Fatalf("dedup got %d", got)
	}

	n.Sources = nil
	out, err = Build(n)
	if err != nil {
		t.Fatal(err)
	}
	if doc := frontmatter.Parse(out); doc.Err != nil {
		t.Fatal(doc.Err)
	}
}

func TestBuildHostileSourceStrings(t *testing.T) {
	n := note("q")
	n.Sources = []Source{{Path: "a\n---\nb: c", From: 1, To: 2, ETag: "x\u2028y: z"}}
	out, err := Build(n)
	if err != nil {
		t.Fatal(err)
	}
	if doc := frontmatter.Parse(out); doc.Err != nil || len(doc.Meta) != 9 {
		t.Fatalf("err=%v meta=%v", doc.Err, doc.Meta)
	}
}

func TestBuildValidation(t *testing.T) {
	bad := map[string]func(*Note){
		"confidence":    func(n *Note) { n.Confidence = "certain" },
		"confidence ws": func(n *Note) { n.Confidence = "grounded\n" },
		"model nl":      func(n *Note) { n.Model = "a\nb" },
		"model cr":      func(n *Note) { n.Model = "a\rb" },
		"model u2028":   func(n *Note) { n.Model = "a\u2028b" },
		"model long":    func(n *Note) { n.Model = strings.Repeat("m", 257) },
		"model utf8":    func(n *Note) { n.Model = "a\xffb" },
		"run empty":     func(n *Note) { n.RunID = "" },
		"run long":      func(n *Note) { n.RunID = strings.Repeat("r", 65) },
		"run space":     func(n *Note) { n.RunID = "a b" },
		"run nl":        func(n *Note) { n.RunID = "a\n" },
		"run slash":     func(n *Note) { n.RunID = "a/b" },
		"too big":       func(n *Note) { n.Answer = strings.Repeat("x", 256<<10) },
	}
	for name, mut := range bad {
		t.Run(name, func(t *testing.T) {
			n := note("q")
			mut(&n)
			if out, err := Build(n); err == nil {
				t.Fatalf("expected error, got %d bytes", len(out))
			}
		})
	}
	for _, c := range []string{"grounded", "partial", "speculative"} {
		n := note("q")
		n.Confidence = c
		if _, err := Build(n); err != nil {
			t.Errorf("%s: %v", c, err)
		}
	}
	n := note("q")
	n.Model = strings.Repeat("m", 256)
	if _, err := Build(n); err != nil {
		t.Errorf("256-byte model: %v", err)
	}
}

func TestBuildStringTypesPinned(t *testing.T) {
	for _, v := range []string{"yes", "null", "123", "---", "true", "a: b", "~"} {
		n := note("q")
		n.Model = v
		n.Question = v
		out, err := Build(n)
		if err != nil {
			t.Fatal(err)
		}
		doc := frontmatter.Parse(out)
		if doc.Err != nil {
			t.Fatal(doc.Err)
		}
		if _, ok := doc.Meta["model"].(string); !ok {
			t.Fatalf("model %q lost string type: %#v", v, doc.Meta["model"])
		}
		if _, ok := doc.Meta["question"].(string); !ok {
			t.Fatalf("question %q lost string type: %#v", v, doc.Meta["question"])
		}
	}
}

func TestAnswerWithDelimitersStaysBody(t *testing.T) {
	n := note("q")
	n.Answer = "---\nfake: x\n---\n\nmore"
	out, err := Build(n)
	if err != nil {
		t.Fatal(err)
	}
	doc := frontmatter.Parse(out)
	if doc.Err != nil || doc.Meta["source"] != "ai" || !strings.Contains(string(doc.Body), "fake: x") {
		t.Fatalf("err=%v meta=%v", doc.Err, doc.Meta)
	}
	if _, ok := doc.Meta["fake"]; ok {
		t.Fatal("answer leaked into meta")
	}
}
