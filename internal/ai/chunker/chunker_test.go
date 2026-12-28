package chunker

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

func para(words int) string {
	var b strings.Builder
	for i := 0; i < words; i++ {
		fmt.Fprintf(&b, "word%d ", i)
	}
	return strings.TrimSpace(b.String())
}

func mustParse(t *testing.T, raw string) Doc {
	t.Helper()
	d, err := Parse("n/x.md", []byte(raw), DefaultOptions())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return d
}

// checkInvariants asserts what every caller relies on: the offsets address the
// fetched bytes exactly, no chunk is over the ceiling, and order is stable.
func checkInvariants(t *testing.T, raw string, d Doc, opt Options) {
	t.Helper()
	prevStart := -1
	for i, c := range d.Chunks {
		if c.Ordinal != i {
			t.Errorf("chunk %d ordinal %d", i, c.Ordinal)
		}
		if raw[c.ByteStart:c.ByteEnd] != c.Text {
			t.Errorf("chunk %d: raw[%d:%d] != Text", i, c.ByteStart, c.ByteEnd)
		}
		if c.Tokens > opt.Ceiling {
			t.Errorf("chunk %d has %d tokens, ceiling %d", i, c.Tokens, opt.Ceiling)
		}
		if !utf8.ValidString(c.Text) {
			t.Errorf("chunk %d is not valid UTF-8", i)
		}
		if c.ByteStart < prevStart {
			t.Errorf("chunk %d starts before its predecessor", i)
		}
		prevStart = c.ByteStart
		first := 1 + strings.Count(raw[:c.ByteStart], "\n")
		if c.LineStart != first {
			t.Errorf("chunk %d LineStart %d want %d", i, c.LineStart, first)
		}
		if c.LineEnd < c.LineStart {
			t.Errorf("chunk %d line range inverted", i)
		}
		if strings.TrimSpace(c.Text) == "" {
			t.Errorf("chunk %d is blank", i)
		}
	}
}

func TestParse_headingsGiveBreadcrumbsAndOffsets(t *testing.T) {
	raw := "# Top\nintro text\n\n## Sub\nbody of sub\n\n### Deep\ndeep body\n\n## Other\nother body\n"
	opt := Options{TargetMin: 1, TargetMax: 5, Ceiling: 20, Overlap: 0}
	d, err := Parse("notes/a.md", []byte(raw), opt)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, raw, d, opt)
	var crumbs []string
	for _, c := range d.Chunks {
		crumbs = append(crumbs, c.Breadcrumb)
	}
	want := []string{
		"notes/a.md > Top", "notes/a.md > Top > Sub", "notes/a.md > Top > Sub > Deep", "notes/a.md > Top > Other",
	}
	if strings.Join(crumbs, "|") != strings.Join(want, "|") {
		t.Fatalf("breadcrumbs = %q\nwant %q", crumbs, want)
	}
	if !strings.HasPrefix(d.Chunks[1].EmbedText, want[1]+"\n\n") {
		t.Errorf("embed text lacks breadcrumb prefix: %q", d.Chunks[1].EmbedText)
	}
	if d.Chunks[1].Hash == "" || d.Chunks[1].Hash == d.Chunks[2].Hash {
		t.Errorf("hash not content specific")
	}
}

func TestParse_offsetsAreOnFetchedBytesIncludingFrontmatter(t *testing.T) {
	// noteroot injects an id: key on read; whatever it sent back is what counts.
	raw := "---\nid: 0193f2a4\ntitle: Raft notes\ntags: [dist, \"#consensus\"]\n---\n# Raft\nleader election\n"
	d := mustParse(t, raw)
	checkInvariants(t, raw, d, DefaultOptions())
	if len(d.Chunks) != 1 {
		t.Fatalf("chunks = %d", len(d.Chunks))
	}
	c := d.Chunks[0]
	if c.LineStart != 6 || raw[c.ByteStart:c.ByteEnd] != "# Raft\nleader election" {
		t.Errorf("chunk = %+v", c)
	}
	if d.Meta.Title != "Raft notes" || strings.Join(d.Meta.Tags, ",") != "dist,consensus" {
		t.Errorf("meta = %+v", d.Meta)
	}
	if strings.Contains(c.Text, "id:") {
		t.Errorf("frontmatter leaked into chunk text")
	}
}

func TestParse_BOMAndCRLF(t *testing.T) {
	raw := "\xef\xbb\xbf---\r\ntitle: T\r\n---\r\n# H\r\nline one\r\nline two\r\n"
	d := mustParse(t, raw)
	checkInvariants(t, raw, d, DefaultOptions())
	if len(d.Chunks) != 1 || d.Chunks[0].Text != "# H\r\nline one\r\nline two" {
		t.Fatalf("chunks = %+v", d.Chunks)
	}
	if d.Meta.Title != "T" {
		t.Errorf("title %q", d.Meta.Title)
	}
}

func TestParse_fenceIsNeverSplit(t *testing.T) {
	code := "```go\n" + strings.Repeat("x := 1 // a line of code in a fence\n", 60) + "# not a heading\n```"
	raw := "# Doc\n" + para(120) + "\n\n" + code + "\n\n" + para(120) + "\n"
	opt := Options{TargetMin: 100, TargetMax: 400, Ceiling: 800, Overlap: 60}
	d, err := Parse("a.md", []byte(raw), opt)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, raw, d, opt)
	holders := 0
	for _, c := range d.Chunks {
		if o, cl := strings.Count(c.Text, "```go"), strings.Count(c.Text, "\n```"); o != cl {
			t.Errorf("fence split across chunks: opens=%d closes=%d", o, cl)
		}
		if strings.Contains(c.Text, "x := 1") {
			holders++
			if c.Split {
				t.Errorf("fence under the ceiling marked split")
			}
		}
	}
	if holders < 1 {
		t.Fatal("fence not found in any chunk")
	}
	for _, c := range d.Chunks {
		if strings.Contains(c.Breadcrumb, "not a heading") {
			t.Errorf("heading inside a fence was honoured: %q", c.Breadcrumb)
		}
	}
}

func TestParse_tildeAndUnclosedFences(t *testing.T) {
	raw := "intro\n\n~~~\n# inside\n~~~\n\n```\nnever closed\n# also inside\n"
	d := mustParse(t, raw)
	checkInvariants(t, raw, d, DefaultOptions())
	if len(d.Chunks) != 1 {
		t.Fatalf("chunks = %d", len(d.Chunks))
	}
	if strings.Contains(d.Chunks[0].Breadcrumb, "inside") {
		t.Errorf("breadcrumb %q", d.Chunks[0].Breadcrumb)
	}
	// A backtick fence whose info string holds a backtick is not a fence.
	raw2 := "```a`b\n# Real\n"
	d2, err := Parse("a.md", []byte(raw2), Options{TargetMin: 1, TargetMax: 50, Ceiling: 100})
	if err != nil || len(d2.Chunks) != 2 || !strings.HasSuffix(d2.Chunks[1].Breadcrumb, "Real") {
		t.Errorf("not-a-fence line swallowed the heading: %+v %v", d2.Chunks, err)
	}
}

func TestParse_tableIsNeverSplit(t *testing.T) {
	var tb strings.Builder
	tb.WriteString("| col a | col b |\n|---|:--:|\n")
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&tb, "| row%d | value %s |\n", i, para(3))
	}
	table := strings.TrimRight(tb.String(), "\n")
	raw := para(90) + "\n\n" + table + "\n\n" + para(90) + "\n"
	opt := Options{TargetMin: 100, TargetMax: 400, Ceiling: 900, Overlap: 50}
	d, err := Parse("a.md", []byte(raw), opt)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, raw, d, opt)
	for _, c := range d.Chunks {
		if strings.Contains(c.Text, "row0 ") != strings.Contains(c.Text, "row49 ") {
			t.Fatalf("table split: chunk has %d bytes", len(c.Text))
		}
	}
	// A table without a leading pipe and a one-column table are tables too.
	raw2 := "a | b\n--|--\n1 | 2\n3 | 4\n\ntail\n"
	d2 := mustParse(t, raw2)
	if len(d2.Chunks) != 1 {
		t.Errorf("chunks = %d", len(d2.Chunks))
	}
}

func TestParse_oversizeFenceAndTableAreSplitAtLinesAndFlagged(t *testing.T) {
	big := "```\n" + strings.Repeat("0123456789 0123456789 0123456789\n", 400) + "```"
	opt := Options{TargetMin: 100, TargetMax: 300, Ceiling: 600, Overlap: 40}
	d, err := Parse("a.md", []byte("# H\n"+big+"\n"), opt)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, "# H\n"+big+"\n", d, opt)
	if len(d.Chunks) < 3 {
		t.Fatalf("chunks = %d", len(d.Chunks))
	}
	splits := 0
	for _, c := range d.Chunks {
		if c.Split {
			splits++
		}
	}
	if splits < 2 {
		t.Errorf("split flag set on %d chunks", splits)
	}
}

func TestParse_hugeHeadingStaysUnderCeiling(t *testing.T) {
	huge := strings.Repeat("H", 30000)
	raw := "# " + huge + "\n\nsome text\n\n## " + huge + "\nmore text\n"
	d := mustParse(t, raw)
	checkInvariants(t, raw, d, DefaultOptions())
	for _, c := range d.Chunks {
		if len(c.Breadcrumb) > 400 {
			t.Fatalf("breadcrumb is %d bytes", len(c.Breadcrumb))
		}
	}
	if len(d.Chunks) < 2 {
		t.Errorf("chunks = %d", len(d.Chunks))
	}
}

func TestParse_headingCannotStrandBeforeLargeBlock(t *testing.T) {
	opt := Options{TargetMin: 100, TargetMax: 300, Ceiling: 600, Overlap: 30}
	body := strings.Repeat("0123456789 0123456789 0123456789 0123456789\n", 50) // ~560 tokens, over target
	raw := "# Title\n```\n" + body + "```\n"
	d, err := Parse("a.md", []byte(raw), opt)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, raw, d, opt)
	if len(d.Chunks) == 0 || !strings.HasPrefix(d.Chunks[0].Text, "# Title\n```") {
		t.Errorf("heading was left alone: %q", d.Chunks[0].Text[:20])
	}
}

func TestParse_multibyteHugeLineSplitsOnRuneBoundaries(t *testing.T) {
	raw := strings.Repeat("日本語のテキスト", 4000) + "\n"
	d := mustParse(t, raw)
	checkInvariants(t, raw, d, DefaultOptions())
	var total int
	for _, c := range d.Chunks {
		total += len(c.Text)
	}
	if total != len(strings.TrimRight(raw, "\n")) {
		t.Errorf("pieces cover %d of %d bytes", total, len(raw)-1)
	}
}

func TestParse_overlapWithinASectionOnly(t *testing.T) {
	var paras []string
	for i := 0; i < 40; i++ {
		paras = append(paras, fmt.Sprintf("p%d %s", i, para(25)))
	}
	raw := "# A\n\n" + strings.Join(paras, "\n\n") + "\n\n# B\n\n" + para(30) + "\n"
	opt := Options{TargetMin: 100, TargetMax: 300, Ceiling: 500, Overlap: 45}
	d, err := Parse("a.md", []byte(raw), opt)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, raw, d, opt)
	overlaps := 0
	for i := 1; i < len(d.Chunks); i++ {
		p, c := d.Chunks[i-1], d.Chunks[i]
		if c.ByteStart < p.ByteEnd {
			overlaps++
			if shared := Tokens(raw[c.ByteStart:p.ByteEnd]); shared > opt.Overlap {
				t.Errorf("chunk %d shares %d tokens, budget %d", i, shared, opt.Overlap)
			}
			if strings.HasSuffix(c.Breadcrumb, "> B") {
				t.Errorf("overlap crossed a heading boundary")
			}
		}
	}
	if overlaps == 0 {
		t.Error("no chunk overlaps its predecessor")
	}
	last := d.Chunks[len(d.Chunks)-1]
	if !strings.HasSuffix(last.Breadcrumb, "> B") || last.ByteStart < strings.Index(raw, "# B") {
		t.Errorf("section B chunk = %+v", last)
	}
}

func TestParse_smallSectionsMergeUntilMinimum(t *testing.T) {
	raw := "# A\none\n\n# B\ntwo\n\n# C\nthree\n"
	d := mustParse(t, raw)
	if len(d.Chunks) != 1 {
		t.Fatalf("chunks = %d", len(d.Chunks))
	}
	checkInvariants(t, raw, d, DefaultOptions())
}

func TestParse_emptyAndFrontmatterOnly(t *testing.T) {
	for name, raw := range map[string]string{
		"empty": "", "blank": "\n\n  \n", "fm only": "---\ntitle: x\n---\n",
	} {
		d := mustParse(t, raw)
		if len(d.Chunks) != 0 {
			t.Errorf("%s: chunks = %d", name, len(d.Chunks))
		}
	}
}

func TestParse_frontmatterErrors(t *testing.T) {
	for name, raw := range map[string]string{
		"unterminated": "---\ntitle: x\n# H\n",
		"bad yaml":     "---\ntitle: [unclosed\n---\nbody\n",
		"not a map":    "---\njust text\n---\nbody\n",
		"too big":      "---\n" + strings.Repeat("k: v\n", 20000) + "---\nbody\n",
	} {
		if _, err := Parse("a.md", []byte(raw), DefaultOptions()); !errors.Is(err, ErrFrontmatter) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// A leading rule that is not frontmatter-shaped is plain text.
	d := mustParse(t, "--- not frontmatter\ntext\n")
	if len(d.Chunks) != 1 {
		t.Errorf("chunks = %d", len(d.Chunks))
	}
}

func TestSkip(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"---\nsource: ai\n---\nx\n", SkipAIGenerated},
		{"---\nsource: AI\n---\nx\n", SkipAIGenerated},
		{"---\ntags: [notes, ai-unreviewed]\n---\nx\n", SkipUnreviewed},
		{"---\ntags: ai-unreviewed, other\n---\nx\n", SkipUnreviewed},
		{"---\ntags: [\"#AI-Unreviewed\"]\n---\nx\n", SkipUnreviewed},
		{"---\nsource: web\ntags: [ai]\n---\nx\n", ""},
		// what Mark reviewed leaves behind (web/lib/ai-review.js): indexable again
		{"---\nmodel: m\nrun_id: r1\ntags: []\nreviewed: 2026-12-28\n---\nx\n", ""},
		{"plain\n", ""},
	}
	for _, c := range cases {
		d := mustParse(t, c.raw)
		if got := Skip(d.Meta); got != c.want {
			t.Errorf("%q: skip = %q, want %q", c.raw, got, c.want)
		}
	}
}

func TestParse_deterministicAndRandomizedInvariants(t *testing.T) {
	atoms := []string{
		"# Heading one", "## Sub heading", "```", "~~~", "| a | b |", "|---|---|", "| 1 | 2 |",
		"", "", "plain words here and there", para(80), "- list item", "> quote", "####### seven", "日本語 text",
	}
	opt := Options{TargetMin: 40, TargetMax: 120, Ceiling: 200, Overlap: 18}
	rng := rand.New(rand.NewSource(7))
	for n := 0; n < 300; n++ {
		var lines []string
		for i := rng.Intn(60); i >= 0; i-- {
			lines = append(lines, atoms[rng.Intn(len(atoms))])
		}
		raw := strings.Join(lines, "\n")
		d1, err := Parse("r.md", []byte(raw), opt)
		if err != nil {
			t.Fatal(err)
		}
		d2, _ := Parse("r.md", []byte(raw), opt)
		if fmt.Sprint(d1.Chunks) != fmt.Sprint(d2.Chunks) {
			t.Fatalf("non-deterministic output for %q", raw)
		}
		checkInvariants(t, raw, d1, opt)
		covered := make([]bool, len(raw))
		for _, c := range d1.Chunks {
			for i := c.ByteStart; i < c.ByteEnd; i++ {
				covered[i] = true
			}
		}
		for i, b := range []byte(raw) {
			if !covered[i] && b != ' ' && b != '\n' && b != '\t' {
				t.Fatalf("byte %d (%q) of %q is in no chunk", i, b, raw)
			}
		}
	}
}

func TestOptionsFor(t *testing.T) {
	o := OptionsFor(1200)
	if o != DefaultOptions() {
		t.Errorf("OptionsFor(1200) = %+v", o)
	}
	o = OptionsFor(300)
	if o.TargetMax != 200 || o.TargetMin != 100 || o.Overlap != 30 || o.Ceiling != 300 {
		t.Errorf("OptionsFor(300) = %+v", o)
	}
}

func TestTokens(t *testing.T) {
	if Tokens("") != 0 || Tokens("abcd") != 1 || Tokens("abcde") != 2 {
		t.Error("token estimate changed")
	}
}
